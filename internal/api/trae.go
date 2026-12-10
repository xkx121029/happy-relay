package api

// trae.go — TRAE / TraeWork 账号的每日自动签到。
//
// 与 workbuddy 签到（workbuddy.go 的 wbCheckin*）是两套独立体系，共用的只有
// 轮内错峰（wbStaggerSleep）与活动流水（wb_activity 表）。TRAE 账号只签到、
// 不进路由、不反代——反代需要完整的 chat 协议适配，那不是签到功能的事。
//
// 凭证模型：token + device_id 由用户手动粘贴（中转站在 NAS 上，读不到用户
// 桌面 app 的 storage.json）。没有刷新令牌：过期（业务码 1001）只能重新贴，
// 系统标记出来、当天不再重试即可。

import (
	"context"
	"encoding/json"
	"log"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// TRAE 渠道 Meta 字段。
const (
	MetaTraeToken       = "trae_token"
	MetaTraeDeviceID    = "trae_device_id"
	MetaTraeReqSource   = "trae_req_source"    // "1" 普通版 / "2" SOLO
	MetaTraeCheckinOff  = "trae_checkin_off"   // "1" = 该账号没有签到活动，永久跳过
	MetaTraeCheckinWhy  = "trae_checkin_why"   // 判定原因（面板回显）
	MetaTraeTokenDeadAt = "trae_token_dead_at" // RFC3339，最近一次 1001 的日期
	MetaTraeCredits     = "trae_credits"       // 最近一次查到的剩余积分
	MetaTraeCreditsAt   = "trae_credits_at"    // 积分快照时间
	MetaTraeCheckinOK   = "trae_checkin_ok"    // 累计签到成功次数
	MetaTraeEntPacks    = "trae_ent_packs"     // 积分包快照（JSON，宽松解析，可能为空）
	MetaTraeRateLimitedAt = "trae_ratelimited_at" // RFC3339，最近一次 9074 限流时间（退避用）
	MetaTraeRateLimitedN  = "trae_ratelimited_n"  // 连续撞限流次数（退避窗口翻倍用）
)

// traeRateLimitBackoffBase 是 9074 限流退避的起步窗口；之后每次连续撞墙翻倍，封顶 4h。
const traeRateLimitBackoffBase = 20 * time.Minute

// traeCheckinLoop 每日自动签到：每 30 分钟扫一遍，「今天还没签」的补上。
// 启动后等 2 分钟，避开启动自检与 workbuddy 签到轮。
func (s *Server) traeCheckinLoop(ctx context.Context) {
	select {
	case <-time.After(2 * time.Minute):
	case <-ctx.Done():
		return
	}
	for {
		s.traeCheckinAll()
		select {
		case <-time.After(30 * time.Minute):
		case <-ctx.Done():
			return
		}
	}
}

// traeAccountFrom 从渠道 Meta 组装 TRAE 账号凭证。
func traeAccountFrom(p store.Provider) relay.TraeAccount {
	src, _ := strconv.Atoi(strings.TrimSpace(p.Meta[MetaTraeReqSource]))
	return relay.TraeAccount{
		Token:     strings.TrimSpace(p.Meta[MetaTraeToken]),
		DeviceID:  strings.TrimSpace(p.Meta[MetaTraeDeviceID]),
		ReqSource: src,
		Proxy:     strings.TrimSpace(p.Meta["proxy"]),
	}
}

// traeSkipReason 返回跳过该账号的原因（空串 = 不跳）。三种跳过：
// 没配 token、今天已签、今天已知 token 过期、没有签到活动。
func traeSkipReason(p store.Provider) string {
	if strings.TrimSpace(p.Meta[MetaTraeToken]) == "" {
		return "未配置 token"
	}
	// 9074 限流退避窗口内：本轮跳过，避免高峰期反复撞墙。窗口从最近一次限流时间
	// 算起、按连续撞墙次数翻倍；真正签上（ok/already）时由 traeMarkChecked 清标记。
	if rl := strings.TrimSpace(p.Meta[MetaTraeRateLimitedAt]); rl != "" {
		if t, err := time.Parse(time.RFC3339, rl); err == nil {
			if time.Since(t) < traeRateLimitedBackoff(p) {
				return "TRAE 签到限流中，稍后自动重试"
			}
		}
	}
	if p.Meta["last_checkin"] == relay.WBToday() {
		return "今日已签"
	}
	// 1001 当天不再打：token 过期重试无意义，还多一次风控信号。
	if dead := strings.TrimSpace(p.Meta[MetaTraeTokenDeadAt]); dead != "" {
		if t, err := time.Parse(time.RFC3339, dead); err == nil && time.Since(t) < 24*time.Hour {
			// 授权账号的「过期」多半是 refresh 被拒，补救动作是重新授权，
			// 跟手动号「换个 token」不是一回事，提示要分开说。
			if strings.TrimSpace(p.Meta[MetaTraeRefresh]) != "" {
				return "授权已失效，请重新走官方授权"
			}
			return "token 已过期（今日暂停，请更新 token）"
		}
	}
	if p.Meta[MetaTraeCheckinOff] == "1" {
		return "该账号没有签到活动"
	}
	return ""
}

// traeCheckinAll 扫全表执行当轮 TRAE 签到。账号之间错峰（与 workbuddy
// 签到同一套 wbStaggerSleep）：一批号同一分钟齐签是最典型的机器特征。
// 开头先跑续期：临期的授权账号在这里换 token，与签到解耦——
// 今天已签过的号不会再进签到流程，但它的 token 照样在走向过期。
func (s *Server) traeCheckinAll() {
	s.traeRenewAll()
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	budget := wbCheckinStaggerBudget
	first := true
	for _, p := range list {
		if p.Kind != store.KindTrae || !p.Enabled {
			continue
		}
		// 用户在签到中心关了这个号的自动签到（或全局总闸）：后台不再补签。
		// 手动签走 handleTraeCheckin，不经过这里。续期不受影响——
		// token 该续还得续，否则关掉签到的号会自己烂掉。
		if s.checkinAutoPaused(p) {
			continue
		}
		if why := traeSkipReason(p); why != "" {
			continue
		}
		if !first {
			d := time.Duration(15+rand.Intn(61)) * time.Second
			if d > budget {
				log.Printf("[trae] 本轮签到错峰预算用完，剩余账号下一轮再签")
				return
			}
			budget -= d
			if !wbStaggerSleep(context.Background(), d) {
				return
			}
		}
		first = false
		status, err := s.traeCheckinProvider(p)
		switch {
		case err != nil:
			if relay.TraeNotEnabled(err) {
				continue // 已标记永久跳过，别再写「下轮重试」
			}
			log.Printf("WARN: [trae] 渠道「%s」每日签到失败（下轮重试）：%v", p.Name, err)
		case status == "already":
			log.Printf("[trae] 渠道「%s」今日已签到", p.Name)
		case status == "ratelimited":
			log.Printf("[trae] 渠道「%s」今日签到遇 TRAE 9074 限流，已安排退避后重试", p.Name)
		default:
			log.Printf("[trae] 渠道「%s」每日签到成功", p.Name)
		}
	}
}

// traeCheckinProvider 给单个 TRAE 渠道执行签到，返回 ok / already。
// 流程：临期续期 → 查状态 →（没签且活动开着）→ 签到 → 复核 → 落库 + 流水 + 顺带查积分。
func (s *Server) traeCheckinProvider(p store.Provider) (status string, err error) {
	// 临期先续期再签到（放在注入分支之前：续期有自己的注入点，不会真打上游；
	// 注入假签到时也先过一遍续期，流程才是真的）。续过则重新读库拿新 token。
	if s.traeRenewIfNeeded(p) {
		if fresh, ferr := s.st.GetProvider(p.ID); ferr == nil {
			p = fresh
		}
	}
	if s.traeCheckin != nil {
		// 单测注入：不真的打上游。落库与流水照走——签到状态是主流程的一部分。
		status, err = s.traeCheckin(p)
		if err != nil {
			if relay.TraeNotEnabled(err) {
				s.traeMarkCheckinOff(p, err)
			}
			if relay.TraeAuthExpired(err) {
				s.traeMarkTokenDead(p, err)
			}
			s.traeLogCheckin(p, false, wbErrorText(err))
			return "", err
		}
		s.traeMarkChecked(p, status == "already", relay.TraeCheckinCredits{})
		s.traeLogCheckin(p, true, "")
		return status, nil
	}
	acc := traeAccountFrom(p)
	if acc.Token == "" {
		return "", errTraeNoToken
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// token 过期：标记 + 流水，当天不再打（traeSkipReason 拦后续轮次）。
	if _, serr := relay.TraeStatus(ctx, acc); serr != nil && relay.TraeAuthExpired(serr) {
		s.traeMarkTokenDead(p, serr)
		return "", serr
	}

	already, credits, cerr := relay.TraeCheckin(ctx, acc)
	if cerr != nil {
		if relay.TraeNotEnabled(cerr) {
			s.traeMarkCheckinOff(p, cerr)
			s.traeLogCheckin(p, false, wbErrorText(cerr))
			return "", cerr
		}
		if relay.TraeAuthExpired(cerr) {
			s.traeMarkTokenDead(p, cerr)
			s.traeLogCheckin(p, false, wbErrorText(cerr))
			return "", cerr
		}
		if relay.TraeRateLimited(cerr) {
			// 9074 高峰期限流：瞬态，不当失败。记一次退避标记，自动轮下轮再试；
			// 不写失败流水（限流不是故障），返回软状态让上层按「稍后重试」处理。
			s.traeMarkRateLimited(p)
			return "ratelimited", nil
		}
		s.traeLogCheckin(p, false, wbErrorText(cerr))
		return "", cerr
	}

	// 签到（或确认已签）成功：落日期、累计、顺带刷一次积分余额。
	s.traeMarkChecked(p, already, credits)
	s.traeLogCheckin(p, true, "")
	if !already {
		s.traeRefreshEntitlements(p)
	}
	if already {
		return "already", nil
	}
	return "ok", nil
}

// errTraeNoToken 是账号没配 token 的哨兵。
var errTraeNoToken = &traeError{"该账号未配置 TRAE token"}

type traeError struct{ msg string }

func (e *traeError) Error() string { return e.msg }

// traeMarkChecked 落签到日期与累计次数。already=true（TRAE 侧今日已签，含用户在
// 官网手动签的）也按一个签到日记，保证面板如实反映「今天签了」；同时清掉
// 过期标记与限流退避标记，避免限流窗口把后续轮次一直卡住。
func (s *Server) traeMarkChecked(p store.Provider, already bool, credits relay.TraeCheckinCredits) {
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m["last_checkin"] = relay.WBToday()
		n, _ := strconv.Atoi(m[MetaTraeCheckinOK])
		m[MetaTraeCheckinOK] = strconv.Itoa(n + 1)
		if !already && (credits.Credits > 0 || credits.ExtraCredits > 0) {
			total := credits.Credits + credits.ExtraCredits
			m["trae_last_reward"] = strconv.FormatInt(total, 10)
		}
		delete(m, MetaTraeTokenDeadAt)   // 签上了说明 token 是好的，清掉过期标记
		delete(m, MetaTraeRateLimitedAt) // 清掉限流退避标记
		delete(m, MetaTraeRateLimitedN)
	})
}

// traeMarkTokenDead 标记登录态过期（业务码 1001）。
func (s *Server) traeMarkTokenDead(p store.Provider, cause error) {
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[MetaTraeTokenDeadAt] = time.Now().Format(time.RFC3339)
	})
	log.Printf("WARN: [trae] 渠道「%s」登录态已过期，请更新 token：%v", p.Name, cause)
}

// traeMarkRateLimited 记一次 9074 限流：更新最近限流时间与连续次数，供
// traeSkipReason 算退避窗口。连续撞墙会让窗口翻倍（20min→40→80…封顶 4h），
// 避免高峰期每 30 分钟死命重试把风控越撞越死。
func (s *Server) traeMarkRateLimited(p store.Provider) {
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		if strings.TrimSpace(m[MetaTraeRateLimitedAt]) == "" {
			m[MetaTraeRateLimitedN] = "1"
		} else {
			n, _ := strconv.Atoi(m[MetaTraeRateLimitedN])
			m[MetaTraeRateLimitedN] = strconv.Itoa(n + 1)
		}
		m[MetaTraeRateLimitedAt] = time.Now().Format(time.RFC3339)
	})
	log.Printf("WARN: [trae] 渠道「%s」签到遇 TRAE 9074 限流，已安排退避后重试", p.Name)
}

// traeRateLimitedBackoff 返回当前限流退避窗口（从最近一次限流算起还要等多久才重试）。
func traeRateLimitedBackoff(p store.Provider) time.Duration {
	n, _ := strconv.Atoi(p.Meta[MetaTraeRateLimitedN])
	if n < 1 {
		n = 1
	}
	d := traeRateLimitBackoffBase
	for i := 1; i < n; i++ {
		d *= 2
	}
	if d > 4*time.Hour {
		d = 4 * time.Hour
	}
	return d
}

// traeMarkCheckinOff 标记「该账号没有签到活动」，永久跳过（同 wbMarkCheckinOff）。
func (s *Server) traeMarkCheckinOff(p store.Provider, cause error) {
	if p.Meta[MetaTraeCheckinOff] == "1" {
		return
	}
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[MetaTraeCheckinOff] = "1"
		m[MetaTraeCheckinWhy] = relay.TruncateText(wbErrorText(cause), 200)
	})
	log.Printf("[trae] 渠道「%s」没有签到活动，已停止自动签到", p.Name)
}

// traeRefreshEntitlements 顺带查一次权益明细（尽力而为，失败不影响签到结果）：
// 总积分 + 各积分包快照落 meta。面板的「该充值了」判断与积分包到期提醒
// 全靠这份快照——TRAE 没有充值 API，能看到哪个号快空了比能自动充更实在。
func (s *Server) traeRefreshEntitlements(p store.Provider) {
	acc := traeAccountFrom(p)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ent, err := traeEntitlementsFn(ctx, acc)
	if err != nil {
		return
	}
	packsJSON, merr := json.Marshal(ent.Packs)
	if merr != nil {
		packsJSON = []byte("[]")
	}
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[MetaTraeCredits] = strconv.FormatInt(ent.Total, 10)
		m[MetaTraeCreditsAt] = time.Now().Format(time.RFC3339)
		m[MetaTraeEntPacks] = string(packsJSON)
	})
}

// traeEntitlementsFn 查权益明细的网络层，可注入（单测假上游，同 traeExchangeCred）。
var traeEntitlementsFn = relay.TraeEntitlements

// traeLogCheckin 记一条签到流水。失败按天限流（同 wbLogCheckin 的理由：
// 免得同一原因的失败每天灌 48 条，把有用记录淹掉）。
func (s *Server) traeLogCheckin(p store.Provider, ok bool, errMsg string) {
	if !ok {
		if p.Meta["checkin_fail_logged"] == relay.WBToday() {
			return
		}
		_ = s.wbPatchMeta(p, func(m map[string]string) { m["checkin_fail_logged"] = relay.WBToday() })
	}
	detail := "签到成功"
	if !ok {
		detail = ""
	}
	s.wbLogActivity(p, store.WBActCheckin, ok, "", detail, "", 0, errMsg)
}

// ---------- HTTP ----------

// traeAccountStage 是 TRAE 账号的列表行（token 打码，敏感不裸奔）。
type traeAccountStage struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Remark       string `json:"remark"`
	TokenMask    string `json:"token_mask"`
	DeviceID     string `json:"device_id"`
	ReqSource    int    `json:"req_source"`
	ReqSourceLbl string `json:"req_source_label"`
	Enabled      bool   `json:"enabled"`
	CheckedToday bool   `json:"checked_today"`
	LastCheckin  string `json:"last_checkin"`
	CheckinOK    int    `json:"checkin_ok"`
	Credits      int64  `json:"credits"`
	CreditsAt    string `json:"credits_at"`
	CheckinOff   bool   `json:"checkin_off"`
	CheckinWhy   string `json:"checkin_off_why"`
	TokenDead    bool   `json:"token_dead"`
	CreatedAt    string `json:"created_at"`
	// 官方授权流账号特有：realm、账号昵称、token 有效期、能否自动续期。
	Realm       string `json:"realm"`
	AccountName string `json:"account_name"`
	UID         string `json:"uid"`
	ExpiresAt   string `json:"expires_at"`
	HasRefresh  bool   `json:"has_refresh"`
	RenewOK     int    `json:"renew_ok"`
	// 积分/权益：总剩余、各积分包快照、是否低于预警线（供「该充值了」判断）。
	CreditPacks []traePackStage `json:"credit_packs"`
	LowCredits  bool            `json:"low_credits"`
}

// traePackStage 是积分包的列表行（快照自 Meta 里的 JSON）。
type traePackStage struct {
	Name    string `json:"name"`
	Credits int64  `json:"credits"`
	Total   int64  `json:"total"`
	Expire  string `json:"expire"` // YYYY-MM-DD，空 = 未知
}

// traeLowCreditsWarn 是「积分不足」的预警线。这些号大多是签到农场，
// 线放低一点别天天报警；只有真查到过快照才判——从没查到过的不算
// （免得解析失败造成的 0 误报）。
const traeLowCreditsWarn = 1000

// traeCreditPacksStage 从 Meta 快照解析积分包行。解析失败按没有包处理
// （总积分那条路不受影响）。
func traeCreditPacksStage(p store.Provider) []traePackStage {
	raw := strings.TrimSpace(p.Meta[MetaTraeEntPacks])
	if raw == "" {
		return nil
	}
	var packs []relay.TraeCreditPack
	if err := json.Unmarshal([]byte(raw), &packs); err != nil {
		return nil
	}
	out := make([]traePackStage, 0, len(packs))
	for _, pk := range packs {
		row := traePackStage{Name: pk.Name, Credits: pk.Credits, Total: pk.Total}
		if pk.ExpireAt != nil {
			row.Expire = pk.ExpireAt.Format("2006-01-02")
		}
		out = append(out, row)
	}
	return out
}

// handleTraeAccounts 列出全部 TRAE 账号。
//
//	GET /api/trae/accounts
func (s *Server) handleTraeAccounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListProviders()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	today := relay.WBToday()
	out := []traeAccountStage{}
	for _, p := range list {
		if p.Kind != store.KindTrae {
			continue
		}
		src, _ := strconv.Atoi(strings.TrimSpace(p.Meta[MetaTraeReqSource]))
		if src != relay.TraeReqSourceSolo {
			src = relay.TraeReqSourceNormal
		}
		credits, _ := strconv.ParseInt(strings.TrimSpace(p.Meta[MetaTraeCredits]), 10, 64)
		ok, _ := strconv.Atoi(p.Meta[MetaTraeCheckinOK])
		renewOK, _ := strconv.Atoi(p.Meta[MetaTraeRenewOK])
		dead := false
		if t, perr := time.Parse(time.RFC3339, strings.TrimSpace(p.Meta[MetaTraeTokenDeadAt])); perr == nil {
			dead = time.Since(t) < 24*time.Hour
		}
		// 积分不足：查到过快照、剩余 >0 且低于预警线才报（0 或从没查到
		// 都不报——前者用户自己看得见，后者怕是解析失败误报）。
		lowCredits := credits > 0 && credits < traeLowCreditsWarn &&
			strings.TrimSpace(p.Meta[MetaTraeCreditsAt]) != ""
		out = append(out, traeAccountStage{
			ID:           p.ID,
			Name:         p.Name,
			Remark:       p.Remark,
			TokenMask:    maskSecret(p.Meta[MetaTraeToken]),
			DeviceID:     maskSecret(p.Meta[MetaTraeDeviceID]),
			ReqSource:    src,
			ReqSourceLbl: map[int]string{1: "普通版", 2: "SOLO"}[src],
			Enabled:      p.Enabled,
			CheckedToday: p.Meta["last_checkin"] == today,
			LastCheckin:  p.Meta["last_checkin"],
			CheckinOK:    ok,
			Credits:      credits,
			CreditsAt:    p.Meta[MetaTraeCreditsAt],
			CheckinOff:   p.Meta[MetaTraeCheckinOff] == "1",
			CheckinWhy:   p.Meta[MetaTraeCheckinWhy],
			TokenDead:    dead,
			CreatedAt:    p.CreatedAt,
			Realm:        p.Meta[MetaTraeRealm],
			AccountName:  p.Meta[MetaTraeAccountName],
			UID:          p.Meta[MetaTraeUID],
			ExpiresAt:    p.Meta[MetaTraeExpireAt],
			HasRefresh:   strings.TrimSpace(p.Meta[MetaTraeRefresh]) != "",
			RenewOK:      renewOK,
			CreditPacks:  traeCreditPacksStage(p),
			LowCredits:   lowCredits,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": out, "count": len(out)})
}

// handleTraeAccountAdd 添加一个 TRAE 签到账号（token 手动粘贴）。
//
//	POST /api/trae/accounts  {"token":"...","device_id":"...","req_source":1,"name":"...","remark":"..."}
func (s *Server) handleTraeAccountAdd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token     string `json:"token"`
		DeviceID  string `json:"device_id"`
		ReqSource int    `json:"req_source"`
		Name      string `json:"name"`
		Remark    string `json:"remark"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "token 不能为空")
		return
	}
	if req.ReqSource != relay.TraeReqSourceSolo {
		req.ReqSource = relay.TraeReqSourceNormal
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "trae-" + shortID()
	}
	p, err := s.st.SaveProvider(store.Provider{
		Name: name, Kind: store.KindTrae,
		BaseURLs: []string{relay.TraeBaseURL}, NoVersionPath: true,
		Enabled: true, Remark: strings.TrimSpace(req.Remark),
		Meta: map[string]string{
			MetaTraeToken:     token,
			MetaTraeDeviceID:  strings.TrimSpace(req.DeviceID),
			MetaTraeReqSource: strconv.Itoa(req.ReqSource),
		},
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	log.Printf("[trae] 已添加签到账号「%s」", p.Name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": p.ID, "name": p.Name})
}

// handleTraeAccountDelete 删除一个 TRAE 账号。
//
//	DELETE /api/trae/accounts/{id}
func (s *Server) handleTraeAccountDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	p, err := s.st.GetProvider(id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindTrae {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "该渠道不是 TRAE 账号")
		return
	}
	if err := s.st.DeleteProvider(id); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleTraeCheckin 手动触发一次签到（面板按钮）。
//
//	POST /api/providers/{id}/trae-checkin
func (s *Server) handleTraeCheckin(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindTrae {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 TRAE 账号支持签到")
		return
	}
	// 手动触发给一次翻身机会：清掉「token 过期」和「没有签到活动」标记重试。
	if p.Meta[MetaTraeTokenDeadAt] != "" || p.Meta[MetaTraeCheckinOff] == "1" {
		_ = s.wbPatchMeta(p, func(m map[string]string) {
			delete(m, MetaTraeTokenDeadAt)
			delete(m, MetaTraeCheckinOff)
			delete(m, MetaTraeCheckinWhy)
			delete(m, "checkin_fail_logged")
		})
		fresh, _ := s.st.GetProvider(p.ID)
		p = fresh
	}
	status, cerr := s.traeCheckinProvider(p)
	if cerr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "reason": cerr.Error(),
			"auth_expired": relay.TraeAuthExpired(cerr),
			"not_enabled":  relay.TraeNotEnabled(cerr),
		})
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	credits, _ := strconv.ParseInt(fresh.Meta[MetaTraeCredits], 10, 64)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "status": status, "date": relay.WBToday(), "credits": credits,
	})
}
