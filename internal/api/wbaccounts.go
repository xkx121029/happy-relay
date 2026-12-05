package api

import (
	"net/http"
	"strconv"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbaccounts.go — 概览页「账号养成进展」的数据源。
//
// 每个 workbuddy 账号当前处在哪个阶段、还差几天入池、今天签到没有、
// 最近一次活跃消息是什么时候发的——这些散落在 Meta 里的状态需要
// 一个统一出口，否则面板只能靠猜。
//
// 阶段划分（互斥，按优先级从高到低）：
//
//	unauthorized 未授权：没有令牌，什么都做不了
//	restricted   已受限：上游判定账号被封，已摘出路由，等人工换号/清除
//	disabled     已停用：手动关掉，不参与路由
//	trial        观察期：正在隔离观察，期间照常签到与心跳，期满自动探测
//	active       已在池：正常参与路由
type wbAccountStage struct {
	ProviderID int64  `json:"provider_id"`
	Name       string `json:"name"`
	Nickname   string `json:"nickname,omitempty"`
	UID        string `json:"uid,omitempty"`
	Realm      string `json:"realm"`
	Stage      string `json:"stage"`
	Enabled    bool   `json:"enabled"`

	// 观察期
	TrialUntil     string  `json:"trial_until,omitempty"`
	TrialDaysLeft  int     `json:"trial_days_left"`
	TrialTotalDays int     `json:"trial_total_days"`
	TrialProgress  float64 `json:"trial_progress"` // 0~1，已走过观察期的比例

	// 探测 / 受限
	VerifiedAt       string `json:"verified_at,omitempty"`
	RestrictedAt     string `json:"restricted_at,omitempty"`
	RestrictedReason string `json:"restricted_reason,omitempty"`

	// 4028 渠道风控自动锁定（到期自动恢复，渠道保持启用、令牌照常续期）
	AutoLockUntil  string `json:"auto_lock_until,omitempty"`
	AutoLockReason string `json:"auto_lock_reason,omitempty"`

	// 签到
	LastCheckin  string `json:"last_checkin,omitempty"`
	CheckinToday bool   `json:"checkin_today"`
	// 上游没有签到活动（国际版）→ 已停止自动签到，面板据此别再显示「待签到」
	CheckinOff    bool   `json:"checkin_off"`
	CheckinOffWhy string `json:"checkin_off_why,omitempty"`

	// 活跃心跳
	HeartbeatOn    bool   `json:"heartbeat_on"`
	HeartbeatLast  string `json:"heartbeat_last,omitempty"`
	HeartbeatNext  string `json:"heartbeat_next,omitempty"`
	HeartbeatReply string `json:"heartbeat_reply,omitempty"`
	HeartbeatOK    int    `json:"heartbeat_ok"`
	HeartbeatFail  int    `json:"heartbeat_fail"`

	// 昵称 / 改名
	NicknamePrev string `json:"nickname_prev,omitempty"`
	NicknameAuto bool   `json:"nickname_auto"` // 当前昵称是否由本系统生成
	RenamedAt    string `json:"renamed_at,omitempty"`
	RenameNext   string `json:"rename_next,omitempty"` // 已排期、尚未执行
	RenameOn     bool   `json:"rename_on"`
	RenameOff    bool   `json:"rename_off"`
	RenameErr    string `json:"rename_err,omitempty"`

	// 出口与余额
	Proxy string `json:"proxy,omitempty"`
	// ProxyPoolID 记录这个代理来自代理池的哪一条（面板据此显示「池内分配」），
	// 空表示手工指定。系统只自动迁移池内分配的账号，不碰手工填的。
	ProxyPoolID string `json:"proxy_pool_id,omitempty"`
	CreditsRemain int64 `json:"credits_remain"`
	CreditsSize   int64 `json:"credits_size"`
	CreditsOK     bool  `json:"credits_ok"`

	// 派猫猫旅行（relay/wbtravel.go 每 30 分钟巡检一轮）
	TravelOn       bool   `json:"travel_on"`
	TravelState    string `json:"travel_state,omitempty"` // traveling | claimed | limit | error
	TravelLastMsg  string `json:"travel_last_msg,omitempty"`
	TravelLastAt   string `json:"travel_last_at,omitempty"`
	TravelCredit   string `json:"travel_credit,omitempty"` // 最近一次到账积分
	TravelTotal    int    `json:"travel_total"`            // 累计领取次数
	TravelArriveAt int64  `json:"travel_arrive_at"`        // 在途时预计到达（Unix 秒），面板算剩余时间
	TravelLocation string `json:"travel_location,omitempty"`
	TravelOff      bool   `json:"travel_off"` // 上游没有该活动 → 已永久跳过
	TravelOffWhy   string `json:"travel_off_why,omitempty"`

	// 成长计划（新手任务/领小猫）
	GrowthBuddyName   string `json:"growth_buddy_name,omitempty"`
	GrowthBuddyRarity string `json:"growth_buddy_rarity,omitempty"`
	GrowthClaimed     int    `json:"growth_claimed"` // 累计领取任务数
	GrowthLastMsg     string `json:"growth_last_msg,omitempty"`
	GrowthOff         bool   `json:"growth_off"`
	GrowthOffWhy      string `json:"growth_off_why,omitempty"`

	// 今日（北京时区）该账号被路由调用过几次，用来判断它是不是真的在干活
	CallsToday int `json:"calls_today"`
	// 今日活动流水条数（心跳 + 签到 + 改名），今天是「动过还是没动」的直接判据
	ActivityToday int `json:"activity_today"`
}

// handleWBAccounts 返回全部 workbuddy 账号的养成进展。
func (s *Server) handleWBAccounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListProviders()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	credits, _ := s.wbCreditsSnapshot()
	today := relay.WBToday()
	// 今日各渠道调用次数：一次查询拿全表，避免每个账号各查一遍。
	callsToday, _ := s.st.ProviderCallsSince(todayStartRFC3339())

	out := make([]wbAccountStage, 0, len(list))
	for _, p := range list {
		if p.Kind != store.KindWorkBuddy {
			continue
		}
		a, _, acts := s.wbStageOf(p, credits, callsToday, today)
		a.ActivityToday = acts
		out = append(out, a)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"accounts": out,
		"today":    today,
	})
}

// wbStageOf 算单个账号的面板状态。
// 抽出来是为了让「账号列表」与「账号详情」共用同一套判定——
// 两处各写一份必然会出现「列表说在池、详情说观察期」这种矛盾。
//
// 第二个返回值是该账号的积分快照（可能为空），第三个是今日活动条数。
func (s *Server) wbStageOf(
	p store.Provider,
	credits map[int64]wbCreditEntry,
	callsToday map[string]int,
	today string,
) (wbAccountStage, wbCreditEntry, int) {
	a := wbAccountStage{
		ProviderID:     p.ID,
		ProxyPoolID:    p.Meta["proxy_pool_id"],
		Name:           p.Name,
		Nickname:       p.Meta["nickname"],
		UID:            p.Meta["uid"],
		Realm:          wbRealmLabel(p.Meta["realm"]),
		Enabled:        p.Enabled,
		VerifiedAt:     p.Meta[relay.MetaVerifiedAt],
		LastCheckin:    p.Meta["last_checkin"],
		CheckinToday:   p.Meta["last_checkin"] == today,
		CheckinOff:     p.Meta[relay.MetaCheckinOff] == "1",
		CheckinOffWhy:  p.Meta[relay.MetaCheckinOffWhy],
		HeartbeatLast:  p.Meta[relay.MetaHeartbeatLast],
		HeartbeatNext:  p.Meta[relay.MetaHeartbeatNext],
		HeartbeatReply: p.Meta[relay.MetaHeartbeatReply],
	}
	a.HeartbeatOK, _ = strconv.Atoi(p.Meta[relay.MetaHeartbeatOK])
	a.HeartbeatFail, _ = strconv.Atoi(p.Meta[relay.MetaHeartbeatFail])
	a.HeartbeatOn = p.Meta[relay.MetaHeartbeatOff] != "1" && a.HeartbeatNext != ""

	// 派猫猫旅行：状态直接来自巡检落库的 Meta。
	a.TravelState = p.Meta[relay.MetaTravelState]
	a.TravelLastMsg = p.Meta[relay.MetaTravelLastMsg]
	a.TravelLastAt = p.Meta[relay.MetaTravelLastAt]
	a.TravelCredit = p.Meta[relay.MetaTravelCredit]
	a.TravelTotal, _ = strconv.Atoi(p.Meta[relay.MetaTravelTotal])
	a.TravelArriveAt, _ = strconv.ParseInt(p.Meta[relay.MetaTravelArriveAt], 10, 64)
	a.TravelLocation = p.Meta[relay.MetaTravelLocation]
	a.TravelOff = p.Meta[relay.MetaTravelOff] == "1"
	a.TravelOffWhy = p.Meta[relay.MetaTravelOffWhy]
	a.TravelOn = p.Meta["access_token"] != "" && !a.TravelOff

	// 成长计划：小猫与领取进展。
	a.GrowthBuddyName = p.Meta[relay.MetaGrowthBuddyName]
	a.GrowthBuddyRarity = p.Meta[relay.MetaGrowthBuddyRarity]
	a.GrowthClaimed, _ = strconv.Atoi(p.Meta[relay.MetaGrowthClaimed])
	a.GrowthLastMsg = p.Meta[relay.MetaGrowthLastMsg]
	a.GrowthOff = p.Meta[relay.MetaGrowthOff] == "1"
	a.GrowthOffWhy = p.Meta[relay.MetaGrowthOffWhy]

	// 改名状态：已改（renamed_at 有值）/ 已排期（rename_next 有值）/ 关掉
	a.NicknamePrev = p.Meta[relay.MetaNicknamePrev]
	a.NicknameAuto = p.Meta[relay.MetaNicknameIsAuto] == "1"
	a.RenamedAt = p.Meta[relay.MetaRenamedAt]
	a.RenameNext = p.Meta[relay.MetaRenameNext]
	a.RenameErr = p.Meta[relay.MetaRenameErr]
	a.RenameOff = p.Meta[relay.MetaRenameOff] == "1"
	a.RenameOn = !a.RenameOff && a.RenameNext != ""

	// 阶段判定
	switch {
	case p.Meta["access_token"] == "":
		a.Stage = "unauthorized"
	case relay.WBIsRestricted(p):
		a.Stage = "restricted"
		a.RestrictedAt = p.Meta[relay.MetaRestrictedAt]
		a.RestrictedReason = p.Meta[relay.MetaRestrictedReason]
	case relay.WBAutoLocked(p):
		a.Stage = "autolock"
		a.AutoLockUntil = p.Meta[relay.MetaAutoLockUntil]
		a.AutoLockReason = p.Meta[relay.MetaAutoLockReason]
	case !p.Enabled:
		a.Stage = "disabled"
	case relay.WBInTrial(p):
		a.Stage = "trial"
	default:
		a.Stage = "active"
	}

	// 观察期进度：剩余天数与已走比例（面板画进度条用）
	if until := relay.WBTrialUntil(p); !until.IsZero() {
		a.TrialUntil = until.Format(time.RFC3339)
		total := relay.WBTrialDaysDefault
		if n, cerr := strconv.Atoi(p.Meta[relay.MetaTrialDays]); cerr == nil && n > 0 {
			total = n
		}
		a.TrialTotalDays = total
		left := time.Until(until)
		if left > 0 {
			a.TrialDaysLeft = int((left + 23*time.Hour) / (24 * time.Hour))
		}
		if total > 0 {
			elapsed := float64(total) - left.Hours()/24
			if elapsed < 0 {
				elapsed = 0
			}
			if elapsed > float64(total) {
				elapsed = float64(total)
			}
			a.TrialProgress = elapsed / float64(total)
		}
	}

	// 打码后的代理：口令不出网
	if p.WBAuth != nil {
		a.Proxy = p.WBAuth.Proxy
	}

	// 余额（来自 5 分钟缓存，拿不到就留 0 并由 CreditsOK=false 表示）
	var cred wbCreditEntry
	if e, ok := credits[p.ID]; ok {
		cred = e
		if e.OK {
			a.CreditsRemain, a.CreditsSize, a.CreditsOK = e.Remain, e.Size, true
		}
	}

	a.CallsToday = callsToday[p.Name]

	// 今日活动条数（心跳 / 签到 / 改名都算）——列表里用来判断「这个号今天动过没」
	n, _ := s.st.CountWBActivitySince(p.ID, todayStartRFC3339())
	return a, cred, n
}

// todayStartRFC3339 返回北京时区当天 00:00 的 RFC3339 字符串，
// 与 usage_logs.created_at 的存储格式一致，便于直接做字符串比较。
func todayStartRFC3339() string {
	now := time.Now()
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, now.Location()).Format(time.RFC3339)
}

// wbRealmLabel 把 realm 转成面板可读的中文。
func wbRealmLabel(realm string) string {
	if realm == "global" {
		return "global"
	}
	return "cn"
}
