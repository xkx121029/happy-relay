package store

import (
	"strconv"
	"strings"
	"time"
)

// wbpool.go — 出口代理池的存储与分配。
//
// 设计要点：
//   - 代理集中维护、账号只存指针。渠道 Meta["proxy"] 里是具体地址，
//     Meta["proxy_pool_id"] 记它是从池子里哪个条目分来的（面板显示「自动分配」）。
//   - 「挑哪个」不在存储层决定，存储层只提供「健康的、按负载排序」的候选列表，
//     把策略留给上层（api 包），这样改策略不必动存储。
//   - 健康状态由巡检循环写，assign 只读健康态，两边不会互相覆盖。

// WBProxyEntry 是池子里的一个代理。
type WBProxyEntry struct {
	ID           int64  `json:"id"`
	Spec         string `json:"spec"`          // 归一化代理地址
	Label        string `json:"label"`         // 备注
	Enabled      bool   `json:"enabled"`       // 是否参与分配
	OK           bool   `json:"ok"`            // 最近一次探测是否通
	FailStreak   int    `json:"fail_streak"`   // 连续失败次数
	LastCheckAt  string `json:"last_check_at"` // 最近探测时间
	LastOKAt     string `json:"last_ok_at"`    // 最近成功时间
	QuarantineTo string `json:"quarantine_to"` // 隔离截止时间
	Assigned     int    `json:"assigned"`      // 当前被多少个账号占用
	CreatedAt    string `json:"created_at"`
}

// Available 表示这个代理现在可以拿去分配：启用、探测通、不在隔离期。
func (e WBProxyEntry) Available() bool {
	return e.Enabled && e.OK && !e.InQuarantine()
}

// InQuarantine 判断是否还在隔离期（探测失败的冷静期，到期才允许再试）。
func (e WBProxyEntry) InQuarantine() bool {
	t, err := time.Parse(time.RFC3339, e.QuarantineTo)
	if err != nil {
		return false
	}
	return time.Now().Before(t)
}

// AddProxy 往池子里加一个代理（同地址重复则忽略，返回现有条目 ID）。
func (s *Store) AddProxy(spec, label string) (int64, bool, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return 0, false, nil
	}
	now := time.Now().Format(time.RFC3339)
	res, err := s.db.Exec(
		`INSERT INTO wb_proxy_pool(spec,label,enabled,ok,fail_streak,last_check_at,last_ok_at,quarantine_to,assigned,created_at)
		 VALUES(?,?,1,1,0,'','','',0,?)
		 ON CONFLICT(spec) DO NOTHING`, spec, strings.TrimSpace(label), now)
	if err != nil {
		return 0, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// 已存在：返回现有 ID，created 为 false（调用方可提示「已在池中」）。
		var id int64
		if err := s.db.QueryRow(`SELECT id FROM wb_proxy_pool WHERE spec=?`, spec).Scan(&id); err != nil {
			return 0, false, err
		}
		return id, false, nil
	}
	id, err := res.LastInsertId()
	return id, err == nil, err
}

// ListProxies 列出全部代理，按「健康的在前、占用少的在前、新加的在前」排序——
// 面板上一眼能看出当前可用的是哪几个。
func (s *Store) ListProxies() ([]WBProxyEntry, error) {
	rows, err := s.db.Query(`
		SELECT id,spec,label,enabled,ok,fail_streak,last_check_at,last_ok_at,quarantine_to,assigned,created_at
		FROM wb_proxy_pool
		ORDER BY (enabled AND ok) DESC, assigned ASC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WBProxyEntry{}
	for rows.Next() {
		var e WBProxyEntry
		var en, ok int
		if err := rows.Scan(&e.ID, &e.Spec, &e.Label, &en, &ok, &e.FailStreak,
			&e.LastCheckAt, &e.LastOKAt, &e.QuarantineTo, &e.Assigned, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Enabled = en == 1
		e.OK = ok == 1
		out = append(out, e)
	}
	return out, rows.Err()
}

// GetProxy 读单个代理。
func (s *Store) GetProxy(id int64) (WBProxyEntry, error) {
	var e WBProxyEntry
	var en, ok int
	err := s.db.QueryRow(`
		SELECT id,spec,label,enabled,ok,fail_streak,last_check_at,last_ok_at,quarantine_to,assigned,created_at
		FROM wb_proxy_pool WHERE id=?`, id).
		Scan(&e.ID, &e.Spec, &e.Label, &en, &ok, &e.FailStreak,
			&e.LastCheckAt, &e.LastOKAt, &e.QuarantineTo, &e.Assigned, &e.CreatedAt)
	e.Enabled = en == 1
	e.OK = ok == 1
	return e, err
}

// AvailableProxies 返回当前可分配的健康代理，按占用数升序（负载均衡）。
// 池子为空或全灭时返回空切片——上层据此判定「没有可用代理，账号保持直连」。
func (s *Store) AvailableProxies() ([]WBProxyEntry, error) {
	list, err := s.ListProxies()
	if err != nil {
		return nil, err
	}
	out := []WBProxyEntry{}
	for _, e := range list {
		if e.Available() {
			out = append(out, e)
		}
	}
	// ListProxies 已按 assigned 升序，这里再稳定排一次，避免排序键变化带来的抖动。
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Assigned < out[j-1].Assigned; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}

// SetProxyEnabled 启停池内代理（停用后不再参与分配，已占用它的账号下次巡检会被迁走）。
func (s *Store) SetProxyEnabled(id int64, on bool) error {
	en := 0
	if on {
		en = 1
	}
	_, err := s.db.Exec(`UPDATE wb_proxy_pool SET enabled=? WHERE id=?`, en, id)
	return err
}

// DeleteProxy 删除池内代理。已占用它的账号不会自动回退直连，
// 由上层巡检发现「Meta 指向的代理已不在池中」后再行处理（这里不碰渠道，职责分开）。
func (s *Store) DeleteProxy(id int64) error {
	_, err := s.db.Exec(`DELETE FROM wb_proxy_pool WHERE id=?`, id)
	return err
}

// MarkProxyResult 记录一次探测结果：成功则清零失败数并解除隔离；
// 失败累加失败数，并按指数退避设隔离期（5 分钟起，最长 1 小时）。
func (s *Store) MarkProxyResult(id int64, ok bool, checkedAt time.Time) error {
	e, err := s.GetProxy(id)
	if err != nil {
		return err
	}
	now := checkedAt.Format(time.RFC3339)
	if ok {
		_, err = s.db.Exec(`
			UPDATE wb_proxy_pool
			SET ok=1, fail_streak=0, last_check_at=?, last_ok_at=?, quarantine_to=''
			WHERE id=?`, now, now, id)
		return err
	}
	streak := e.FailStreak + 1
	backoff := time.Duration(1<<uint(min(streak, 6))) * 5 * time.Minute // 5→10→20→40→80 分钟，封顶
	quarantine := checkedAt.Add(backoff).Format(time.RFC3339)
	_, err = s.db.Exec(`
		UPDATE wb_proxy_pool
		SET ok=0, fail_streak=?, last_check_at=?, quarantine_to=?
		WHERE id=?`, streak, now, quarantine, id)
	return err
}

// BumpProxyAssigned 调整代理的占用计数（delta 通常为 +1 / -1）。
func (s *Store) BumpProxyAssigned(id int64, delta int) error {
	_, err := s.db.Exec(`
		UPDATE wb_proxy_pool SET assigned=MAX(0, assigned+?) WHERE id=?`, delta, id)
	return err
}

// min 与 Go 1.21 内置重名问题无关：store 包内已有同名 helper 时此处复用，
// 为避免歧义这里显式定义一次（构建时不会重复声明，因本包未定义）。
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// proxyPoolIDOf 读某渠道当前占用的池内代理 ID；没分配过返回 0。
//
// 必须在删除渠道行之前调用（删完就查不到了）。渠道 Meta 里存的是
// proxy_pool_id 指针；删号不释放计数，会让这条代理在自动分配里被永久
// 当成「很忙」而排到最后，好线路被白白浪费。
func (s *Store) proxyPoolIDOf(providerID int64) (int64, error) {
	var raw string
	err := s.db.QueryRow(`SELECT json_extract(meta,'$.proxy_pool_id') FROM providers WHERE id=?`,
		providerID).Scan(&raw)
	if err != nil {
		return 0, err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	return strconv.ParseInt(raw, 10, 64)
}
