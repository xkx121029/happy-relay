package api

import (
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// ---------- 秘钥限流 ----------

// keyLimiter 是每把秘钥的分钟级滑动窗口限流器。
type keyLimiter struct {
	mu   sync.Mutex
	hits map[int64][]time.Time
}

func newKeyLimiter() *keyLimiter {
	return &keyLimiter{hits: map[int64][]time.Time{}}
}

// allow 判断是否放行一次请求；limit <= 0 表示不限制。
func (l *keyLimiter) allow(id int64, limit int) bool {
	if limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	cut := time.Now().Add(-time.Minute)
	kept := make([]time.Time, 0, len(l.hits[id])+1)
	for _, t := range l.hits[id] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limit {
		l.hits[id] = kept
		return false
	}
	l.hits[id] = append(kept, time.Now())
	return true
}

// ---------- 渠道健康 ----------

// handleProviderHealth 返回每个渠道的熔断状态。
func (s *Server) handleProviderHealth(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListProviders()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	out := make([]relay.ProviderHealth, 0, len(list))
	for _, p := range list {
		out = append(out, s.eng.Health(p.ID))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleProviderReset 手动清除某个渠道的熔断状态与自动禁用标记。
// 语义就是「这条渠道从头再来」：熔断、密钥冷却、自动禁用一并清掉。
func (s *Server) handleProviderReset(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	s.eng.ResetHealth(id)
	cleared, err := s.eng.ClearAutoDisabled(id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auto_disabled_cleared": cleared})
}

// handleProviderResetAll 清除全部渠道的熔断状态。
func (s *Server) handleProviderResetAll(w http.ResponseWriter, r *http.Request) {
	s.eng.ResetHealth(0)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleModelRoute 返回指定对外模型的「智能优选排序」预览：
// 干跑真实选路管线（可用性过滤 → 策略排序 → WB 余额加权 → 再平衡 →
// 画像降权 → 两级熔断过滤），供模型页状态面板展示当前会怎么调度。
func (s *Server) handleModelRoute(w http.ResponseWriter, r *http.Request) {
	m, err := s.st.GetModel(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.eng.RoutePreview(m))
}

// handleModelsBlocked 返回当前被「模型级熔断」屏蔽的 (渠道, 上游模型) 列表，
// 附带渠道名，供面板/排查台展示哪些坏上游正在被临时跳过、还剩多少秒冷却。
func (s *Server) handleModelsBlocked(w http.ResponseWriter, r *http.Request) {
	blocked := s.eng.ModelHealth()
	names := map[int64]string{}
	if ps, err := s.st.ListProviders(); err == nil {
		for _, p := range ps {
			names[p.ID] = p.Name
		}
	}
	out := make([]map[string]any, 0, len(blocked))
	for _, b := range blocked {
		out = append(out, map[string]any{
			"provider_id": b.ProviderID,
			"provider":    names[b.ProviderID],
			"upstream":    b.Upstream,
			"remain_sec":  b.RemainSec,
			"last_error":  b.LastError,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleKeysBlocked 返回密钥级冷却快照：哪条渠道的哪把 key 在冷却、为什么。
// 与模型级熔断分开：模型级是「渠道+上游模型」不可用，这里是「这一把密钥」不可用。
func (s *Server) handleKeysBlocked(w http.ResponseWriter, r *http.Request) {
	blocks := s.eng.KeyBlocks()
	names := map[int64]string{}
	if ps, err := s.st.ListProviders(); err == nil {
		for _, p := range ps {
			names[p.ID] = p.Name
		}
	}
	out := make([]map[string]any, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, map[string]any{
			"provider_id": b.ProviderID,
			"provider":    names[b.ProviderID],
			"fingerprint": b.Fingerprint,
			"fails":       b.Fails,
			"kind":        b.Kind,
			"remain_sec":  b.RemainSec,
			"last_error":  b.LastError,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- 用量报表 ----------

// handleStats 按模型 / 渠道 / 日期返回用量聚合，供面板做报表。
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		fmt.Sscanf(v, "%d", &days)
	}
	if days <= 0 || days > 90 {
		days = 7
	}
	byModel, err := s.st.ModelStats(days)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	byProvider, err := s.st.ProviderStats(days)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	daily, _ := s.st.DailyCalls(days)
	// 折线图要的是「模型 × 日」时序；top 取 8，再多曲线就认不出谁是谁了。
	series, err := s.st.ModelDailySeries(days, 8)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days":        days,
		"by_model":    byModel,
		"by_provider": byProvider,
		"by_day":      daily,
		"model_daily": series,
	})
}

// ---------- Prometheus 指标 ----------

// handleMetrics 以 Prometheus 文本格式导出调用统计与运行时指标。
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	rows, err := s.st.MetricRows()
	if err != nil {
		writeStoreErr(w, err)
		return
	}

	var b strings.Builder
	b.WriteString("# HELP relay_requests_total 累计调用次数（按能力 / 模型 / 状态）\n")
	b.WriteString("# TYPE relay_requests_total counter\n")
	for _, row := range rows {
		fmt.Fprintf(&b, "relay_requests_total{capability=%q,model=%q,status=%q} %d\n",
			row.Capability, row.Model, row.Status, row.Calls)
	}

	b.WriteString("# HELP relay_request_duration_ms_avg 平均耗时（毫秒）\n")
	b.WriteString("# TYPE relay_request_duration_ms_avg gauge\n")
	for _, row := range rows {
		fmt.Fprintf(&b, "relay_request_duration_ms_avg{capability=%q,model=%q} %.2f\n",
			row.Capability, row.Model, row.AvgLatency)
	}

	b.WriteString("# HELP relay_goroutines 当前 goroutine 数量\n")
	b.WriteString("# TYPE relay_goroutines gauge\n")
	fmt.Fprintf(&b, "relay_goroutines %d\n", runtime.NumGoroutine())

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	b.WriteString("# HELP relay_memory_bytes 已分配的内存字节数\n")
	b.WriteString("# TYPE relay_memory_bytes gauge\n")
	fmt.Fprintf(&b, "relay_memory_bytes %d\n", ms.Alloc)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}

// ---------- 配置备份 ----------

// handleBackupExport 导出全部配置为 JSON 文件。
func (s *Server) handleBackupExport(w http.ResponseWriter, r *http.Request) {
	backup, err := s.st.ExportAll()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="happy-relay-backup.json"`)
	writeJSON(w, http.StatusOK, backup)
}

// handleBackupImport 合并导入配置：同名更新，不删除已有数据。
func (s *Server) handleBackupImport(w http.ResponseWriter, r *http.Request) {
	var backup store.Backup
	if err := decodeBody(r, &backup); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "备份文件格式不正确："+err.Error())
		return
	}
	if backup.Version == 0 && len(backup.Providers) == 0 && len(backup.Models) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "备份文件里没有可导入的内容")
		return
	}
	summary, err := s.st.ImportAll(&backup)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}
