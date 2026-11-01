package store

import "time"

// wbactivity.go — workbuddy 账号的活动流水。
//
// 为什么单独建表而不是塞进渠道 Meta：
//  1. Meta 只存得下「最近一条」，而面板要的是「发过什么、回了什么」的历史；
//  2. 心跳每天一次、签到每天一次，一年下来单个账号也就几百行，成本可忽略，
//     但排查「这个号为什么被封」时这几百行就是全部证据；
//  3. 与 usage_logs 分开：那是对外 API 的调用账单，这是账号自己的活动，
//     混在一起会让两边的统计口径都变脏。

// WBActivityKind 是活动类型（存字符串，便于日后加新种类而不改表）。
const (
	WBActHeartbeat = "heartbeat" // 保活消息（发一条真实对话）
	WBActCheckin   = "checkin"   // 每日签到
	WBActRename    = "rename"    // 改昵称
	WBActTrial     = "trial"     // 观察期满的探测
	WBActProxy     = "proxy"     // 出口代理变更
	WBActTravel    = "travel"    // 派猫猫旅行（派出/归来/领取）
	WBActGrowth    = "growth"    // 成长计划任务奖励领取
)

// WBActivity 是一条活动记录。
type WBActivity struct {
	ID         int64  `json:"id"`
	ProviderID int64  `json:"provider_id"`
	Kind       string `json:"kind"`
	OK         bool   `json:"ok"`
	Model      string `json:"model,omitempty"`
	// Prompt 是发出去的内容（心跳才有），Reply 是上游回复的摘要。
	// 两者都截断保存：这里是「看得懂发生过什么」，不是原文归档。
	Prompt    string `json:"prompt,omitempty"`
	Reply     string `json:"reply,omitempty"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Error     string `json:"error,omitempty"`
	At        string `json:"at"`
}

// AddWBActivity 追加一条活动。失败只返回错误，不 panic——活动流水是旁路，
// 记账失败绝不能影响主流程（心跳该发还是要发）。
func (s *Store) AddWBActivity(a WBActivity) error {
	if a.At == "" {
		a.At = time.Now().Format(time.RFC3339)
	}
	if len(a.Prompt) > 500 {
		a.Prompt = a.Prompt[:500]
	}
	if len(a.Reply) > 500 {
		a.Reply = a.Reply[:500]
	}
	if len(a.Error) > 500 {
		a.Error = a.Error[:500]
	}
	ok := 0
	if a.OK {
		ok = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO wb_activity(provider_id,kind,ok,model,prompt,reply,latency_ms,error,at)
		 VALUES(?,?,?,?,?,?,?,?,?)`,
		a.ProviderID, a.Kind, ok, a.Model, a.Prompt, a.Reply, a.LatencyMS, a.Error, a.At)
	return err
}

// ListWBActivity 按时间倒序取某账号的活动；providerID 传 0 表示全账号。
// kind 非空时只取该类型。
func (s *Store) ListWBActivity(providerID int64, kind string, limit int) ([]WBActivity, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id,provider_id,kind,ok,model,prompt,reply,latency_ms,error,at
	      FROM wb_activity WHERE 1=1`
	args := []any{}
	if providerID > 0 {
		q += ` AND provider_id=?`
		args = append(args, providerID)
	}
	if kind != "" {
		q += ` AND kind=?`
		args = append(args, kind)
	}
	q += ` ORDER BY at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]WBActivity, 0, limit)
	for rows.Next() {
		var a WBActivity
		var ok int
		if err := rows.Scan(&a.ID, &a.ProviderID, &a.Kind, &ok, &a.Model,
			&a.Prompt, &a.Reply, &a.LatencyMS, &a.Error, &a.At); err != nil {
			return nil, err
		}
		a.OK = ok == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

// CountWBActivitySince 统计某账号在指定时间之后的活动条数（面板上显示「今日活跃」）。
func (s *Store) CountWBActivitySince(providerID int64, since string) (int, error) {
	var n int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM wb_activity WHERE provider_id=? AND at>=?`,
		providerID, since).Scan(&n)
	return n, err
}

// TrimWBActivity 每个账号只保留最近 keep 条。
//
// 用「每个 provider 各自裁剪」而不是全局按时间切：某些账号可能几个月没活动，
// 全局按时间会把它们的历史全清掉，而它们恰恰是最需要回溯的（长期不动 = 可疑）。
func (s *Store) TrimWBActivity(keep int) error {
	if keep <= 0 {
		keep = 500
	}
	_, err := s.db.Exec(`
		DELETE FROM wb_activity WHERE id NOT IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (PARTITION BY provider_id ORDER BY at DESC, id DESC) AS rn
				FROM wb_activity
			) WHERE rn <= ?
		)`, keep)
	return err
}

// DeleteWBActivity 删掉某渠道的全部活动（删除渠道时调用）。
func (s *Store) DeleteWBActivity(providerID int64) error {
	_, err := s.db.Exec(`DELETE FROM wb_activity WHERE provider_id=?`, providerID)
	return err
}
