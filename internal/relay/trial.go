package relay

import (
	"strings"
	"time"

	"happy-relay/internal/store"
)

// trial.go — 新账号「观察期」与「受限」状态的元数据约定。
//
// 背景：一批同源的账号被上游识别并整批封禁时（403 code=11140），
// 如果它们已经在生产路由里，会造成两个后果：
//  1. 每次调用都要先撞一次 403 再 failover，白白拉高延迟；
//  2. 失败计数污染 upstream_stats 画像，好的渠道被连带降权。
//
// 所以新导入的账号不直接入池，而是先进入观察期：
//   - 观察期内继续每日签到（签到是拿额度的，与入池无关）
//   - 观察期内不参与生产路由（engine.providersFor 会跳过）
//   - 观察期满做一次温和探测：通过则入池，返回 11140 则标记受限并保持隔离
//
// 这不是「伪装真人」，只是让新号的上线有个可控的闸门——
// 一个号被封不该影响整池稳定性。
const (
	MetaTrialUntil       = "trial_until"       // RFC3339，观察期截止时间；空 = 不在观察期
	MetaTrialDays        = "trial_days"        // 观察期天数（仅记录，便于面板回显）
	MetaRestrictedAt     = "restricted_at"     // RFC3339，检测到账号被封的时间
	MetaRestrictedReason = "restricted_reason" // 被封时的上游原文
	MetaVerifiedAt       = "verified_at"       // RFC3339，最近一次探测通过的时间
	MetaLastProbe        = "last_probe"        // YYYY-MM-DD，最近一次探测日期（避免同日重复探测）

	// MetaAddMethod 记录账号是怎么加进来的：credential（凭据文件导入）/ auth（网页授权）/ manual。
	// 面板要显示「添加方法」，而这个信息只存在于「加进来的那一刻」，
	// 事后无法从令牌反推，所以必须在写入时记下来。
	MetaAddMethod = "add_method"
)

// 每日心跳（网页端活跃）相关的元数据。
//
// 与「观察期」是两件事：观察期决定能不能进路由，心跳只影响账号的活跃痕迹。
// 两个是正交的——已入池的号也照常心跳，受限的号则停掉（打过去只会 403）。
const (
	MetaHeartbeatNext  = "heartbeat_next"  // RFC3339，下次该发消息的时间
	MetaHeartbeatLast  = "heartbeat_last"  // RFC3339，上次成功发出并发回的时间
	MetaHeartbeatOK    = "heartbeat_ok"    // 累计成功次数
	MetaHeartbeatFail  = "heartbeat_fail"  // 连续失败次数（成功后清零）
	MetaHeartbeatReply = "heartbeat_reply" // 上游最近一次回复摘要（供面板展示）
	MetaHeartbeatOff   = "heartbeat_off"   // "1" = 该账号不参与心跳
	// MetaHeartbeatLastPrompt 是最近一次心跳发出的话题原文。挑新话题时避开它——
	// 「随机数连续两天撞同一条」是小概率但可观测的雷同，挡掉几乎零成本。
	MetaHeartbeatLastPrompt = "heartbeat_last_prompt"
)

// 每日签到相关的元数据。
//
// 「签到活动未开启或已过期」（国际版就是这样）属于地区差异，不是故障：
// 认一次之后就该永久跳过，否则每 30 分钟重试一次、永远失败，纯噪音。
const (
	MetaCheckinOff     = "checkin_off"      // "1" = 上游没有签到活动，永久跳过
	MetaCheckinOffAt   = "checkin_off_at"   // RFC3339，判定为不可用的时间
	MetaCheckinOffWhy  = "checkin_off_why"  // 上游原文，面板回显用
)

// WBTrialDaysDefault 是新导入账号默认的观察期天数。
// 太短起不到隔离作用，太长又让新号闲置；3 天是个折中。
const WBTrialDaysDefault = 3

// WBTrialUntil 解析渠道的观察期截止时间；未设置或格式非法时返回零值。
func WBTrialUntil(p store.Provider) time.Time {
	if p.Meta == nil {
		return time.Time{}
	}
	raw := strings.TrimSpace(p.Meta[MetaTrialUntil])
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

// WBInTrial 判断渠道是否仍在观察期内。
func WBInTrial(p store.Provider) bool {
	until := WBTrialUntil(p)
	return !until.IsZero() && time.Now().Before(until)
}

// WBTrialExpired 判断观察期是否已到（曾经设置过、且现在已过期）。
func WBTrialExpired(p store.Provider) bool {
	until := WBTrialUntil(p)
	return !until.IsZero() && !time.Now().Before(until)
}

// WBIsRestricted 判断渠道是否被标记为「上游账号受限」。
func WBIsRestricted(p store.Provider) bool {
	if p.Meta == nil {
		return false
	}
	return strings.TrimSpace(p.Meta[MetaRestrictedAt]) != ""
}

// WBHeartbeatDue 判断该渠道现在是否该发心跳。
// 没排期（首次）、被显式关闭、或未到时间都返回 false。
func WBHeartbeatDue(p store.Provider) bool {
	if p.Meta == nil {
		return false
	}
	if p.Meta[MetaHeartbeatOff] == "1" {
		return false
	}
	raw := strings.TrimSpace(p.Meta[MetaHeartbeatNext])
	if raw == "" {
		return false // 没有排期说明还没开始，交给导入流程或手动开启
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return true // 排期写坏了就当到期，让它自动重排
	}
	return !time.Now().Before(t)
}
