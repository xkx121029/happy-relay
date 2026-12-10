package store

import (
	"fmt"
	"time"
)

// ---------- 用量统计 ----------

func todayStart() string {
	return time.Now().Format("2006-01-02") + "T00:00:00"
}

func daysAgoStart(days int) string {
	if days <= 0 {
		days = 1
	}
	return time.Now().AddDate(0, 0, -(days-1)).Format("2006-01-02") + "T00:00:00"
}

// APIKeyDailyUsage 返回某把秘钥当天的调用次数与 token 用量，供配额校验使用。
// 热路径优化：读内存缓存（随日志写入增量维护），缓存缺失/跨天才回源查一次库；
// 此前每次调用都要对今日日志做 COUNT+SUM，日志量大时是 /v1 最重的隐藏开销。
func (s *Store) APIKeyDailyUsage(name string) (int64, int64, error) {
	today := time.Now().Format("2006-01-02")
	s.keyUsageMu.Lock()
	e := s.keyUsage[name]
	if e != nil && e.day == today {
		calls, tokens := e.calls, e.tokens
		s.keyUsageMu.Unlock()
		return calls, tokens, nil
	}
	s.keyUsageMu.Unlock()

	var calls, tokens int64
	err := s.db.QueryRow(`SELECT COUNT(*),COALESCE(SUM(prompt_tokens+completion_tokens),0)
		FROM usage_logs WHERE api_key_name=? AND created_at>=?`, name, todayStart()).Scan(&calls, &tokens)
	if err != nil {
		return 0, 0, err
	}
	s.keyUsageMu.Lock()
	s.keyUsage[name] = &dailyUsage{day: today, calls: calls, tokens: tokens}
	s.keyUsageMu.Unlock()
	return calls, tokens, nil
}

// ModelStat 是按对外模型维度聚合的用量。
type ModelStat struct {
	Model      string  `json:"model"`
	Calls      int64   `json:"calls"`
	Failed     int64   `json:"failed"`
	Tokens     int64   `json:"tokens"`
	Cost       float64 `json:"cost"`
	AvgLatency float64 `json:"avg_latency_ms"`
}

// ProviderStat 是按渠道维度聚合的用量。
type ProviderStat struct {
	Provider   string  `json:"provider"`
	Calls      int64   `json:"calls"`
	Failed     int64   `json:"failed"`
	Cost       float64 `json:"cost"`
	AvgLatency float64 `json:"avg_latency_ms"`
}

// ModelStats 返回最近 days 天里按模型聚合的用量排行。
// ModelStats 返回最近 days 天里按模型聚合的用量排行。
// 数据来自「usage_daily 归档 + usage_logs 现存明细」的合并：
// 明细被条数上限裁掉的天数仍然能从归档里读到，排行不会凭空缩水。
func (s *Store) ModelStats(days int) ([]ModelStat, error) {
	start := daysAgoStart(days) // 明细按 RFC3339 比较
	day := start[:10]           // 归档表只存到天
	rows, err := s.db.Query(`SELECT model, COALESCE(SUM(calls),0), COALESCE(SUM(failed),0),
		COALESCE(SUM(tokens),0), COALESCE(SUM(cost_sum),0),
		CASE WHEN SUM(calls)>0 THEN SUM(lat_sum)*1.0/SUM(calls) ELSE 0 END
		FROM (
			SELECT model, COUNT(*) AS calls,
				COALESCE(SUM(CASE WHEN status>=400 THEN 1 ELSE 0 END),0) AS failed,
				COALESCE(SUM(prompt_tokens+completion_tokens),0) AS tokens,
				COALESCE(SUM(cost),0) AS cost_sum,
				COALESCE(SUM(latency_ms),0) AS lat_sum
			FROM usage_logs WHERE created_at>=? GROUP BY model
			UNION ALL
			SELECT model, calls, failed, prompt_tokens+completion_tokens, cost_sum, latency_ms_sum
			FROM usage_daily WHERE date>=?
		) GROUP BY model ORDER BY 2 DESC LIMIT 20`, start, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelStat{}
	for rows.Next() {
		var it ModelStat
		if err := rows.Scan(&it.Model, &it.Calls, &it.Failed, &it.Tokens, &it.Cost, &it.AvgLatency); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ProviderStats 返回最近 days 天里按渠道聚合的用量排行。
// ProviderStats 返回最近 days 天里按渠道聚合的用量排行。
// 同样合并「归档 + 明细」，明细被裁掉的历史渠道不会从榜上消失。
func (s *Store) ProviderStats(days int) ([]ProviderStat, error) {
	start := daysAgoStart(days)
	day := start[:10]
	rows, err := s.db.Query(`SELECT provider_name, COALESCE(SUM(calls),0), COALESCE(SUM(failed),0),
		COALESCE(SUM(cost_sum),0),
		CASE WHEN SUM(calls)>0 THEN SUM(lat_sum)*1.0/SUM(calls) ELSE 0 END
		FROM (
			SELECT provider_name, COUNT(*) AS calls,
				COALESCE(SUM(CASE WHEN status>=400 THEN 1 ELSE 0 END),0) AS failed,
				COALESCE(SUM(cost),0) AS cost_sum,
				COALESCE(SUM(latency_ms),0) AS lat_sum
			FROM usage_logs WHERE created_at>=? AND provider_name<>'' GROUP BY provider_name
			UNION ALL
			SELECT provider_name, calls, failed, cost_sum, latency_ms_sum
			FROM usage_daily WHERE date>=? AND provider_name<>''
		) GROUP BY provider_name ORDER BY 2 DESC LIMIT 20`, start, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProviderStat{}
	for rows.Next() {
		var it ProviderStat
		if err := rows.Scan(&it.Provider, &it.Calls, &it.Failed, &it.Cost, &it.AvgLatency); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// MetricRow 是 /metrics 导出所需的聚合行。
type MetricRow struct {
	Capability string
	Model      string
	Status     string
	Calls      int64
	AvgLatency float64
}

// MetricRows 汇总全量调用日志，供 Prometheus 指标导出。
func (s *Store) MetricRows() ([]MetricRow, error) {
	// 归档表按「天 × 能力 × 模型 × 渠道」存，这里再按「能力 × 模型 × 状态」合并：
	// ok 组的延迟 = 总延迟 - 失败延迟，error 组单列。明细被裁掉的天数不会从指标里消失。
	rows, err := s.db.Query(`SELECT capability, model, status,
		COALESCE(SUM(calls),0),
		CASE WHEN SUM(calls)>0 THEN SUM(lat_sum)*1.0/SUM(calls) ELSE 0 END
		FROM (
			SELECT capability, model,
				CASE WHEN status>=400 THEN 'error' ELSE 'ok' END AS status,
				COUNT(*) AS calls, COALESCE(SUM(latency_ms),0) AS lat_sum
			FROM usage_logs GROUP BY 1,2,3
			UNION ALL
			SELECT capability, model, 'ok', calls-failed,
				latency_ms_sum-fail_latency_ms_sum FROM usage_daily
			UNION ALL
			SELECT capability, model, 'error', failed, fail_latency_ms_sum FROM usage_daily
		) GROUP BY capability, model, status ORDER BY capability, model, status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MetricRow{}
	for rows.Next() {
		var it MetricRow
		if err := rows.Scan(&it.Capability, &it.Model, &it.Status, &it.Calls, &it.AvgLatency); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ---------- 配置备份 ----------

// Backup 是一份完整的配置快照（不含调用日志与任务记录）。
type Backup struct {
	Version    int               `json:"version"`
	ExportedAt string            `json:"exported_at"`
	Providers  []Provider        `json:"providers"`
	Models     []Model           `json:"models"`
	APIKeys    []APIKey          `json:"api_keys"`
	Skills     []Skill           `json:"skills"`
	Catalog    []CatalogModel    `json:"catalog"`
	Settings   map[string]string `json:"settings"`
}

// ImportSummary 描述一次合并导入的结果。
type ImportSummary struct {
	Providers int `json:"providers"`
	Models    int `json:"models"`
	Keys      int `json:"keys"`
	Skills    int `json:"skills"`
	Catalog   int `json:"catalog"`
	Settings  int `json:"settings"`
}

// ExportAll 导出全部配置。
func (s *Store) ExportAll() (*Backup, error) {
	providers, err := s.ListProviders()
	if err != nil {
		return nil, err
	}
	models, err := s.ListModels()
	if err != nil {
		return nil, err
	}
	keys, err := s.ListAPIKeys()
	if err != nil {
		return nil, err
	}
	skills, err := s.ListSkills()
	if err != nil {
		return nil, err
	}
	catalog, err := s.ListCatalogModels(0, "")
	if err != nil {
		return nil, err
	}
	settings, err := s.AllSettings()
	if err != nil {
		return nil, err
	}
	return &Backup{
		Version:    1,
		ExportedAt: now(),
		Providers:  providers,
		Models:     models,
		APIKeys:    keys,
		Skills:     skills,
		Catalog:    catalog,
		Settings:   settings,
	}, nil
}

// ImportAll 按名称合并导入配置：同名更新、不删除已有数据。
// 模型与模型库里的渠道引用会按渠道名称重新映射。
func (s *Store) ImportAll(b *Backup) (*ImportSummary, error) {
	summary := &ImportSummary{}

	// 渠道：按名称匹配。
	nameToID := map[string]int64{}
	existingProviders, err := s.ListProviders()
	if err != nil {
		return nil, err
	}
	for _, p := range existingProviders {
		nameToID[p.Name] = p.ID
	}
	oldIDToName := map[int64]string{}
	for _, p := range b.Providers {
		oldIDToName[p.ID] = p.Name
	}
	for _, p := range b.Providers {
		p.ID = nameToID[p.Name] // 不存在时为 0，走新建
		saved, err := s.SaveProvider(p)
		if err != nil {
			return nil, fmt.Errorf("导入渠道「%s」失败：%w", p.Name, err)
		}
		nameToID[saved.Name] = saved.ID
		summary.Providers++
	}

	// 模型：同名更新、否则新建；同时把输入里的旧渠道 ID 换成新 ID。
	existingModels, err := s.ListModels()
	if err != nil {
		return nil, err
	}
	modelByName := map[string]int64{}
	for _, m := range existingModels {
		modelByName[m.Name] = m.ID
	}
	for _, m := range b.Models {
		raw := m.Inputs
		if len(raw) == 0 {
			for _, id := range m.ProviderIDs {
				raw = append(raw, ModelInput{ProviderID: id, UpstreamName: m.UpstreamName})
			}
		}
		mapped := make([]ModelInput, 0, len(raw))
		for _, in := range raw {
			id := in.ProviderID
			if name, ok := oldIDToName[id]; ok {
				if newID, ok := nameToID[name]; ok {
					id = newID
				}
			}
			mapped = append(mapped, ModelInput{ProviderID: id, UpstreamName: in.UpstreamName})
		}
		m.ID = modelByName[m.Name]
		m.ProviderIDs = nil
		m.ProviderID = 0
		m.Inputs = mapped
		if _, err := s.SaveModel(m); err != nil {
			return nil, fmt.Errorf("导入模型「%s」失败：%w", m.Name, err)
		}
		summary.Models++
	}

	// 模型库：按「渠道 + 模型名」去重。
	for _, c := range b.Catalog {
		newID, ok := nameToID[oldIDToName[c.ProviderID]]
		if !ok {
			continue
		}
		if _, err := s.SaveCatalogModel(CatalogModel{
			ProviderID: newID,
			ModelID:    c.ModelID,
			Capability: c.Capability,
			Enabled:    c.Enabled,
			Remark:     c.Remark,
		}); err != nil {
			return nil, fmt.Errorf("导入模型库条目「%s」失败：%w", c.ModelID, err)
		}
		summary.Catalog++
	}

	// 秘钥：按 key 匹配。
	existingKeys, err := s.ListAPIKeys()
	if err != nil {
		return nil, err
	}
	keyToID := map[string]int64{}
	for _, k := range existingKeys {
		keyToID[k.Key] = k.ID
	}
	for _, k := range b.APIKeys {
		k.ID = keyToID[k.Key]
		if _, err := s.SaveAPIKey(k); err != nil {
			return nil, fmt.Errorf("导入秘钥「%s」失败：%w", k.Name, err)
		}
		summary.Keys++
	}

	// 技能：按 slug 匹配。
	existingSkills, err := s.ListSkills()
	if err != nil {
		return nil, err
	}
	slugToID := map[string]int64{}
	for _, sk := range existingSkills {
		slugToID[sk.Slug] = sk.ID
	}
	for _, sk := range b.Skills {
		sk.ID = slugToID[sk.Slug]
		if _, err := s.SaveSkill(sk); err != nil {
			return nil, fmt.Errorf("导入技能「%s」失败：%w", sk.Name, err)
		}
		summary.Skills++
	}

	for k, v := range b.Settings {
		if err := s.SetSetting(k, v); err != nil {
			return nil, fmt.Errorf("导入设置「%s」失败：%w", k, err)
		}
		summary.Settings++
	}

	return summary, nil
}

// ProviderCallsSince 统计每个渠道自 since（RFC3339）起的调用次数。
// 概览页用它回答「这个号今天到底有没有真的在干活」——
// 光看「启用」状态不够，一个绑了 11 个渠道的模型可能轮不到它。
//
// 归档表的精度是天，所以归档段按 date>=substr(since,1,10) 取。现有两个调用方
// 都传「今天 0 点」，正好等价；若将来传当天中间的时刻，会多算当天已归档的部分
// ——宁可多算也不要因为明细被裁而显示 0。
func (s *Store) ProviderCallsSince(since string) (map[string]int, error) {
	if since == "" {
		return map[string]int{}, nil
	}
	rows, err := s.db.Query(`SELECT provider_name,SUM(n) FROM (
		SELECT provider_name,COUNT(*) AS n FROM usage_logs
			WHERE created_at>=? AND provider_name<>'' GROUP BY provider_name
		UNION ALL
		SELECT provider_name,calls AS n FROM usage_daily
			WHERE date>=substr(?,1,10) AND provider_name<>''
	) GROUP BY provider_name`, since, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var name string
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			return nil, err
		}
		out[name] = n
	}
	return out, rows.Err()
}

// DayUsage 是单天的调用量聚合（按 created_at 的日期部分分组）。
type DayUsage struct {
	Day    string `json:"day"` // "10-31" 形式的月-日
	Calls  int64  `json:"calls"`
	Failed int64  `json:"failed"`
}

// ModelDayPoint 是「某模型在某天」的一个点，用于折线图。
type ModelDayPoint struct {
	Date   string `json:"date"` // 2006-01-02
	Model  string `json:"model"`
	Calls  int64  `json:"calls"`
	Failed int64  `json:"failed"`
	Tokens int64  `json:"tokens"`
}

// ModelDailySeries 返回最近 days 天里按「模型 × 日」展开的调用时序，
// 只取调用量最高的 topN 个模型（其余模型画进折线图只会糊成一团）。
//
// 与 ModelStats 同一口径：usage_daily 归档 + usage_logs 现存明细，
// 明细被条数上限裁掉的历史天数仍然有数据。
// 后端只返回有数据的天，缺天由前端补齐为 0（后端补零要多一次循环，没必要）。
func (s *Store) ModelDailySeries(days, topN int) ([]ModelDayPoint, error) {
	if days <= 0 {
		days = 7
	}
	if topN <= 0 {
		topN = 8
	}
	start := daysAgoStart(days)
	day := start[:10]
	rows, err := s.db.Query(`SELECT d, model, COALESCE(SUM(calls),0), COALESCE(SUM(failed),0), COALESCE(SUM(tokens),0)
		FROM (
			SELECT SUBSTR(created_at,1,10) AS d, model, COUNT(*) AS calls,
				COALESCE(SUM(CASE WHEN status>=400 THEN 1 ELSE 0 END),0) AS failed,
				COALESCE(SUM(prompt_tokens+completion_tokens),0) AS tokens
			FROM usage_logs WHERE created_at>=? GROUP BY d, model
			UNION ALL
			SELECT date, model, calls, failed, prompt_tokens+completion_tokens
			FROM usage_daily WHERE date>=?
		)
		WHERE model IN (
			SELECT model FROM (
				SELECT model, COUNT(*) AS calls FROM usage_logs WHERE created_at>=? GROUP BY model
				UNION ALL
				SELECT model, calls FROM usage_daily WHERE date>=?
			) GROUP BY model ORDER BY SUM(calls) DESC LIMIT ?
		)
		GROUP BY d, model ORDER BY d, model`, start, day, start, day, topN)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelDayPoint{}
	for rows.Next() {
		var it ModelDayPoint
		if err := rows.Scan(&it.Date, &it.Model, &it.Calls, &it.Failed, &it.Tokens); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// DailyUsage 返回最近 days 天（含今天）逐日的调用量与失败量，按天升序。
// 供日报做趋势条与环比。
func (s *Store) DailyUsage(days int) ([]DayUsage, error) {
	if days <= 0 {
		days = 7
	}
	start := daysAgoStart(days)
	day := start[:10]
	rows, err := s.db.Query(`SELECT d, COALESCE(SUM(calls),0), COALESCE(SUM(failed),0) FROM (
		SELECT SUBSTR(created_at,1,10) AS d, COUNT(*) AS calls,
			COALESCE(SUM(CASE WHEN status>=400 THEN 1 ELSE 0 END),0) AS failed
		FROM usage_logs WHERE created_at>=? GROUP BY d
		UNION ALL
		SELECT date, calls, failed FROM usage_daily WHERE date>=?
	) GROUP BY d ORDER BY d`, start, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DayUsage{}
	for rows.Next() {
		var it DayUsage
		var day string
		if err := rows.Scan(&day, &it.Calls, &it.Failed); err != nil {
			return nil, err
		}
		// created_at 是 "2006-01-02T15:04:05" 形态，取后 5 位即 "10-31"。
		if len(day) >= 10 {
			it.Day = day[5:10]
		} else {
			it.Day = day
		}
		out = append(out, it)
	}
	return out, rows.Err()
}
