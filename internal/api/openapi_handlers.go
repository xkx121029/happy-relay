package api

// ---------- 开放管理 API 的接口实现 ----------
//
// 这一层刻意做得很薄：绝大多数接口直接复用面板已有的 handler，
// 只在两处做适配——
//  1. 路径前缀不同（/open/v1/... vs /api/...）
//  2. 返回体默认脱敏（渠道上游密钥、对外密钥明文）
// 这样保证「面板能做的，API 一定能做，且行为完全一致」，
// 不会出现两套实现各自漂移、面板改了 API 没跟上的问题。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/store"
)

// captureWriter 是个内存 ResponseWriter：让「复用面板 handler 再加工返回体」
// 这类组合写法不用起真实 HTTP 连接。handler 只会调 WriteHeader 与 Write。
type captureWriter struct {
	header  http.Header
	body    bytes.Buffer
	status  int
	written bool
}

func (c *captureWriter) Header() http.Header { return c.header }

func (c *captureWriter) Write(p []byte) (int, error) {
	if !c.written {
		// handler 忘了显式 WriteHeader 时默认 200，与真实 server 行为一致。
		c.status = http.StatusOK
		c.written = true
	}
	return c.body.Write(p)
}

func (c *captureWriter) WriteHeader(status int) {
	if c.written {
		return
	}
	c.status = status
	c.written = true
}

// openMeta 返回开放 API 的能力清单：能调哪些接口、鉴权怎么传、有哪些枚举值。
// 让调用方不查文档也能自我发现。
func (s *Server) openMeta(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"service":       "happy-relay 开放管理 API",
		"version":       openAPIVersion,
		"base_path":     "/open/v1",
		"auth":          "Authorization: Bearer <token>（也接受 X-Admin-Token 头）",
		"reveal_secrets": "列表类接口默认脱敏上游密钥与对外密钥，加 ?reveal=1 才返回明文",
		"enums": map[string]any{
			"provider_kind":     []string{store.KindOpenAI, store.KindZhipu, store.KindGemini, store.KindAnthropic, store.KindTemplate, store.KindWorkBuddy},
			"capability":        []string{store.CapChat, store.CapImage, store.CapVideo, store.CapEmbedding, store.CapSpeech, store.CapTranscription},
			"route_strategy":    []string{"round_robin", "random", "failover", "weighted"},
			"batch_action":      []string{"enable", "disable", "delete"},
			"modality":          []string{store.ModalityText, store.ModalityImage, store.ModalityVideo, store.ModalityFile, store.ModalityAudio},
			"catalog_source":    []string{"probe", "manual"},
			"api_key_auth_modes": []string{"bearer", "admin_token"},
		},
		"endpoints": openEndpointCatalog(),
		"quickstart": []string{
			"curl -H 'Authorization: Bearer $TOKEN' $BASE/open/v1/meta",
			"curl -H 'Authorization: Bearer $TOKEN' -H 'Content-Type: application/json' " +
				"-d '{\"kind\":\"openai\",\"name\":\"NIM\",\"base_urls\":[\"https://api.nvidia.com\"],\"api_keys\":[\"nvapi-xxx\"]}' " +
				"$BASE/open/v1/providers",
			"curl -X POST -H 'Authorization: Bearer $TOKEN' $BASE/open/v1/catalog/discover " +
				"-d '{\"provider_id\":1}'",
			"curl -X POST -H 'Authorization: Bearer $TOKEN' $BASE/open/v1/models/aggregate " +
				"-d '{\"provider_id\":1,\"name\":\"nim-all\",\"capability\":\"chat\"}'",
		},
	})
}

// ---------- 渠道 ----------

func (s *Server) openProviderList(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListProviders()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, redactProviders(list, revealRequested(r)))
}

func (s *Server) openProviderGet(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, redactProviders([]store.Provider{p}, revealRequested(r))[0])
}

func (s *Server) openProviderSave(w http.ResponseWriter, r *http.Request) {
	s.handleProviderSave(w, r)
}

func (s *Server) openProviderDelete(w http.ResponseWriter, r *http.Request) {
	s.handleProviderDelete(w, r)
}

// ---------- 前向代理（中继自托管） ----------

func (s *Server) openProxyList(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListProxies()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	// 列表默认脱敏：不回显密钥明文，只给打码值。开放 API 下不接受 ?reveal。
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) openProxySave(w http.ResponseWriter, r *http.Request) {
	s.handleProxySave(w, r)
}

func (s *Server) openProxyDelete(w http.ResponseWriter, r *http.Request) {
	s.handleProxyDelete(w, r)
}

func (s *Server) openProxyResetKey(w http.ResponseWriter, r *http.Request) {
	s.handleProxyResetKey(w, r)
}

func (s *Server) openProviderTest(w http.ResponseWriter, r *http.Request) {
	s.handleProviderTest(w, r)
}

func (s *Server) openProviderBatch(w http.ResponseWriter, r *http.Request) {
	handleProvidersBatch(s, w, r)
}

func (s *Server) openProviderHealth(w http.ResponseWriter, r *http.Request) {
	s.handleProviderHealth(w, r)
}

// openProviderReset 清除单个渠道的熔断/不可用状态。
func (s *Server) openProviderReset(w http.ResponseWriter, r *http.Request) {
	s.handleProviderReset(w, r)
}

// openProviderResetAll 清除全部渠道的熔断状态。
func (s *Server) openProviderResetAll(w http.ResponseWriter, r *http.Request) {
	s.handleProviderResetAll(w, r)
}

// ---------- 模型库 ----------

func (s *Server) openCatalogList(w http.ResponseWriter, r *http.Request) {
	s.handleCatalogList(w, r)
}

func (s *Server) openCatalogGet(w http.ResponseWriter, r *http.Request) {
	m, err := s.st.GetCatalogModel(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) openCatalogSave(w http.ResponseWriter, r *http.Request) {
	s.handleCatalogSave(w, r)
}

func (s *Server) openCatalogDelete(w http.ResponseWriter, r *http.Request) {
	s.handleCatalogDelete(w, r)
}

func (s *Server) openCatalogImport(w http.ResponseWriter, r *http.Request) {
	s.handleCatalogImport(w, r)
}

// ---------- 模型 ----------

func (s *Server) openModelList(w http.ResponseWriter, r *http.Request) {
	s.handleModelList(w, r)
}

func (s *Server) openModelGet(w http.ResponseWriter, r *http.Request) {
	m, err := s.st.GetModel(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) openModelSave(w http.ResponseWriter, r *http.Request) {
	s.handleModelSave(w, r)
}

func (s *Server) openModelDelete(w http.ResponseWriter, r *http.Request) {
	s.handleModelDelete(w, r)
}

func (s *Server) openModelBatch(w http.ResponseWriter, r *http.Request) {
	handleModelsBatch(s, w, r)
}

// openModelPreset 按内置预设一键建模型。
func (s *Server) openModelPreset(w http.ResponseWriter, r *http.Request) {
	s.handleModelFromPreset(w, r)
}

// openModelAutoAggregate 扫描渠道已绑定的上游并自动聚合建模。
func (s *Server) openModelAutoAggregate(w http.ResponseWriter, r *http.Request) {
	s.handleAutoAggregate(w, r)
}

// openModelAICreate 用系统级 AI 把自然语言转成模型配置草案（不落库）。
func (s *Server) openModelAICreate(w http.ResponseWriter, r *http.Request) {
	s.handleModelAICreate(w, r)
}

// openModelAICreateCommit 一步到位：AI 出草案并直接落库（ drafts 可先 dry_run 预演）。
func (s *Server) openModelAICreateCommit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Prompt string `json:"prompt"`
		DryRun bool   `json:"dry_run"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请用一句话描述你想要的模型")
		return
	}
	// 复用草案接口的完整校验链路（幻觉剔除、重名规避、模态清洗），
	// 只在其后决定是否落库，避免两套校验逻辑走样。
	rec := &captureWriter{header: http.Header{}}
	s.handleModelAICreate(rec, r)
	if rec.status >= 400 {
		w.WriteHeader(rec.status)
		_, _ = w.Write(rec.body.Bytes())
		return
	}
	var draft aiCreateResponse
	if err := decodeBytes(rec.body.Bytes(), &draft); err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", "解析 AI 草案失败："+err.Error())
		return
	}
	out := map[string]any{
		"reply": draft.Reply, "warnings": draft.Warnings,
		"system_model": draft.SystemModel, "latency_ms": draft.LatencyMS,
		"planned": draft.Models,
	}
	if req.DryRun {
		out["committed"] = false
		out["message"] = "dry_run=true，仅返回草案，未写入数据库"
		writeJSON(w, http.StatusOK, out)
		return
	}
	created := make([]store.Model, 0, len(draft.Models))
	var failed []string
	for _, m := range draft.Models {
		saved, err := s.st.SaveModel(m)
		if err != nil {
			failed = append(failed, m.Name)
			continue
		}
		created = append(created, saved)
	}
	out["committed"] = true
	out["models"] = created
	if len(failed) > 0 {
		out["failed"] = failed
	}
	writeJSON(w, http.StatusOK, out)
}

// openModelBenchmark 对模型做压测。
func (s *Server) openModelBenchmark(w http.ResponseWriter, r *http.Request) {
	s.handleModelBenchmark(w, r)
}

// ---------- 对外密钥 ----------

func (s *Server) openKeyList(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListAPIKeys()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, redactKeys(list, revealRequested(r)))
}

// openKeyCreate 新建对外密钥：响应里返回一次明文（与面板一致），之后列表默认脱敏。
func (s *Server) openKeyCreate(w http.ResponseWriter, r *http.Request) {
	rec := &captureWriter{header: http.Header{}}
	s.handleKeySave(rec, r)
	if rec.status >= 400 {
		w.WriteHeader(rec.status)
		_, _ = w.Write(rec.body.Bytes())
		return
	}
	var k store.APIKey
	if err := decodeBytes(rec.body.Bytes(), &k); err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", "解析密钥失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, k)
}

func (s *Server) openKeyUpdate(w http.ResponseWriter, r *http.Request) {
	s.handleKeySave(w, r)
}

func (s *Server) openKeyDelete(w http.ResponseWriter, r *http.Request) {
	s.handleKeyDelete(w, r)
}

func (s *Server) openKeyBatch(w http.ResponseWriter, r *http.Request) {
	handleKeysBatch(s, w, r)
}

// ---------- 技能 ----------

func (s *Server) openSkillList(w http.ResponseWriter, r *http.Request) {
	s.handleSkillList(w, r)
}

func (s *Server) openSkillSave(w http.ResponseWriter, r *http.Request) {
	s.handleSkillSave(w, r)
}

func (s *Server) openSkillDelete(w http.ResponseWriter, r *http.Request) {
	s.handleSkillDelete(w, r)
}

func (s *Server) openSkillGenerate(w http.ResponseWriter, r *http.Request) {
	s.handleSkillGenerate(w, r)
}

// ---------- 任务 ----------

func (s *Server) openTaskList(w http.ResponseWriter, r *http.Request) {
	s.handleTaskList(w, r)
}

func (s *Server) openTaskDelete(w http.ResponseWriter, r *http.Request) {
	s.handleTaskDelete(w, r)
}

// ---------- 日志 ----------

func (s *Server) openLogList(w http.ResponseWriter, r *http.Request) {
	s.handleLogList(w, r)
}

func (s *Server) openLogGet(w http.ResponseWriter, r *http.Request) {
	s.handleLogDetail(w, r)
}

// openLogClear 清空调用日志。可用 ?days=N 只清理 N 天前的，保留近期便于排查。
func (s *Server) openLogClear(w http.ResponseWriter, r *http.Request) {
	if v := strings.TrimSpace(r.URL.Query().Get("days")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "days 必须是正整数")
			return
		}
		cut := time.Now().AddDate(0, 0, -n).Format("2006-01-02 15:04:05")
		if err := s.st.ClearUsageLogsBefore(cut); err != nil {
			writeStoreErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "before": cut})
		return
	}
	s.handleLogClear(w, r)
}

// ---------- 设置与元信息 ----------

func (s *Server) openSettingsGet(w http.ResponseWriter, r *http.Request) {
	s.handleSettingsGet(w, r)
}

func (s *Server) openSettingsSave(w http.ResponseWriter, r *http.Request) {
	s.handleSettingsSave(w, r)
}

func (s *Server) openMetaInfo(w http.ResponseWriter, r *http.Request) {
	s.handleMeta(w, r)
}

func (s *Server) openOverview(w http.ResponseWriter, r *http.Request) {
	s.handleOverview(w, r)
}

func (s *Server) openStats(w http.ResponseWriter, r *http.Request) {
	s.handleStats(w, r)
}

func (s *Server) openUpstreamStats(w http.ResponseWriter, r *http.Request) {
	s.handleUpstreamStats(w, r)
}

// openSetupStatus 返回首配引导状态。
func (s *Server) openSetupStatus(w http.ResponseWriter, r *http.Request) {
	s.handleSetupStatus(w, r)
}

// openPublicURLCheck 校验穿透后的对外链接是否真的可达。
func (s *Server) openPublicURLCheck(w http.ResponseWriter, r *http.Request) {
	s.handlePublicURLCheck(w, r)
}

// ---------- 备份 ----------

func (s *Server) openBackupExport(w http.ResponseWriter, r *http.Request) {
	s.handleBackupExport(w, r)
}

func (s *Server) openBackupImport(w http.ResponseWriter, r *http.Request) {
	s.handleBackupImport(w, r)
}

// ---------- 运维 ----------

// openSelfCheck 立即跑一次自检巡检。
func (s *Server) openSelfCheck(w http.ResponseWriter, r *http.Request) {
	s.handleSelfCheck(w, r)
}

// openHealthHistory 巡检历史。
func (s *Server) openHealthHistory(w http.ResponseWriter, r *http.Request) {
	s.handleHealthHistory(w, r)
}

// openNotifyTest 测试告警推送。
func (s *Server) openNotifyTest(w http.ResponseWriter, r *http.Request) {
	s.handleNotifyTest(w, r)
}

// ---------- Token 管理 ----------

// openTokenStatus 报告开放 API 的启用状态与配置来源。
func (s *Server) openTokenStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       s.openAPIEnabled(),
		"source":        s.openTokenSource(),
		"token_count":   s.openAPIConfigured(),
		"header":        "Authorization: Bearer <token>",
		"note":          "Token 明文只在生成时返回一次，服务端仅保存哈希",
	})
}

func (s *Server) openTokenSource() string {
	if strings.TrimSpace(s.cfg.AdminAPITokens) != "" {
		return "env"
	}
	if strings.TrimSpace(s.st.GetSetting(SettingAdminAPITokens, "")) != "" {
		return "settings"
	}
	return ""
}

// openTokenCreate 生成一枚新 Token。明文只在本次响应里返回。
func (s *Server) openTokenCreate(w http.ResponseWriter, r *http.Request) {
	plain, hash, err := newOpenToken()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", "生成 Token 失败："+err.Error())
		return
	}
	var cur []string
	if stored := strings.TrimSpace(s.st.GetSetting(SettingAdminAPITokens, "")); stored != "" {
		cur = strings.Split(stored, ",")
	}
	if err := s.setOpenTokens(append(cur, hash)); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token": plain,
		"hash":  hash,
		"usage": "curl -H 'Authorization: Bearer " + plain + "' " +
			strings.TrimRight(s.cfg.PublicURL, "/") + "/open/v1/meta",
	})
}

// openTokenRevoke 吊销一枚 Token。
func (s *Server) openTokenRevoke(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PathValue("hash"))
	if hash == "" {
		hash = strings.TrimSpace(r.URL.Query().Get("hash"))
	}
	ok, err := s.revokeOpenToken(hash)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "invalid_request_error", "没找到这枚 Token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 小工具 ----------

// ---------- 端点目录（自描述用） ----------

const openAPIVersion = "v1"

// openEndpointCatalog 列出全部开放接口，供 /open/v1/meta 与 OpenAPI 文档生成共用。
// 单一数据源：文档、meta、探针测试都从这里取，避免文档与实现漂移。
func openEndpointCatalog() []map[string]string {
	return []map[string]string{
		{"group": "元信息", "method": "GET", "path": "/open/v1/meta", "desc": "接口清单与枚举值"},
		{"group": "元信息", "method": "GET", "path": "/open/v1/schema", "desc": "各实体的字段说明"},
		{"group": "元信息", "method": "GET", "path": "/open/v1/openapi.json", "desc": "OpenAPI 3.1 规格"},

		{"group": "渠道", "method": "GET", "path": "/open/v1/providers", "desc": "渠道列表（密钥默认脱敏）"},
		{"group": "渠道", "method": "POST", "path": "/open/v1/providers", "desc": "新建或更新渠道"},
		{"group": "渠道", "method": "GET", "path": "/open/v1/providers/{id}", "desc": "渠道详情"},
		{"group": "渠道", "method": "PUT", "path": "/open/v1/providers/{id}", "desc": "更新渠道"},
		{"group": "渠道", "method": "DELETE", "path": "/open/v1/providers/{id}", "desc": "删除渠道"},
		{"group": "渠道", "method": "POST", "path": "/open/v1/providers/test", "desc": "探测连通性（可试未入库地址）"},
		{"group": "渠道", "method": "POST", "path": "/open/v1/providers/{id}/test", "desc": "探测某个已入库渠道"},
		{"group": "渠道", "method": "POST", "path": "/open/v1/providers/batch", "desc": "批量启停/删除"},
		{"group": "渠道", "method": "GET", "path": "/open/v1/providers/health", "desc": "渠道健康画像"},
		{"group": "渠道", "method": "POST", "path": "/open/v1/providers/reset", "desc": "清除全部熔断"},
		{"group": "渠道", "method": "POST", "path": "/open/v1/providers/{id}/reset", "desc": "清除单个渠道熔断"},

		{"group": "前向代理", "method": "GET", "path": "/open/v1/proxies", "desc": "代理条目列表（密钥脱敏）"},
		{"group": "前向代理", "method": "POST", "path": "/open/v1/proxies", "desc": "新建代理条目（返回一次明文访问密钥与代理 URL）"},
		{"group": "前向代理", "method": "PUT", "path": "/open/v1/proxies/{id}", "desc": "更新代理条目"},
		{"group": "前向代理", "method": "DELETE", "path": "/open/v1/proxies/{id}", "desc": "删除代理条目"},
		{"group": "前向代理", "method": "POST", "path": "/open/v1/proxies/{id}/reset-key", "desc": "重置访问密钥（旧密钥立即失效）"},

		{"group": "模型库", "method": "GET", "path": "/open/v1/catalog", "desc": "模型库列表（上游模型候选）"},
		{"group": "模型库", "method": "POST", "path": "/open/v1/catalog", "desc": "登记一个上游模型"},
		{"group": "模型库", "method": "GET", "path": "/open/v1/catalog/{id}", "desc": "模型库条目详情"},
		{"group": "模型库", "method": "PUT", "path": "/open/v1/catalog/{id}", "desc": "更新模型库条目"},
		{"group": "模型库", "method": "DELETE", "path": "/open/v1/catalog/{id}", "desc": "删除模型库条目"},
		{"group": "模型库", "method": "POST", "path": "/open/v1/catalog/import", "desc": "批量导入模型"},
		{"group": "模型库", "method": "POST", "path": "/open/v1/catalog/discover", "desc": "探测渠道并入库（一步到位）"},

		{"group": "免费模型", "method": "GET", "path": "/open/v1/free", "desc": "自动识别上游每日限量免费模型（provider_id=N 或 all=1）"},
		{"group": "免费模型", "method": "GET", "path": "/open/v1/models/blocked", "desc": "模型级熔断当前屏蔽的 (渠道, 上游模型) 列表"},

		{"group": "模型", "method": "GET", "path": "/open/v1/models", "desc": "对外模型列表"},
		{"group": "模型", "method": "POST", "path": "/open/v1/models", "desc": "新建或更新模型"},
		{"group": "模型", "method": "GET", "path": "/open/v1/models/{id}", "desc": "模型详情"},
		{"group": "模型", "method": "PUT", "path": "/open/v1/models/{id}", "desc": "更新模型"},
		{"group": "模型", "method": "DELETE", "path": "/open/v1/models/{id}", "desc": "删除模型"},
		{"group": "模型", "method": "POST", "path": "/open/v1/models/batch", "desc": "批量启停/删除"},
		{"group": "模型", "method": "POST", "path": "/open/v1/models/preset", "desc": "按预设建模型"},
		{"group": "模型", "method": "POST", "path": "/open/v1/models/aggregate", "desc": "从模型库批量聚合建模"},
		{"group": "模型", "method": "POST", "path": "/open/v1/models/ai-create", "desc": "自然语言建模（返回草案）"},
		{"group": "模型", "method": "POST", "path": "/open/v1/models/ai-create/commit", "desc": "自然语言建模并直接落库"},
		{"group": "模型", "method": "POST", "path": "/open/v1/models/benchmark", "desc": "模型压测"},

		{"group": "对外密钥", "method": "GET", "path": "/open/v1/keys", "desc": "密钥列表（明文默认脱敏）"},
		{"group": "对外密钥", "method": "POST", "path": "/open/v1/keys", "desc": "新建密钥（响应返回一次明文）"},
		{"group": "对外密钥", "method": "PUT", "path": "/open/v1/keys/{id}", "desc": "更新密钥"},
		{"group": "对外密钥", "method": "DELETE", "path": "/open/v1/keys/{id}", "desc": "删除密钥"},
		{"group": "对外密钥", "method": "POST", "path": "/open/v1/keys/batch", "desc": "批量启停/删除"},

		{"group": "技能", "method": "GET", "path": "/open/v1/skills", "desc": "技能列表"},
		{"group": "技能", "method": "POST", "path": "/open/v1/skills", "desc": "新建或更新技能"},
		{"group": "技能", "method": "DELETE", "path": "/open/v1/skills/{id}", "desc": "删除技能"},
		{"group": "技能", "method": "POST", "path": "/open/v1/skills/generate", "desc": "用 AI 生成技能"},

		{"group": "任务", "method": "GET", "path": "/open/v1/tasks", "desc": "视频任务列表"},
		{"group": "任务", "method": "DELETE", "path": "/open/v1/tasks/{id}", "desc": "删除任务记录"},

		{"group": "日志", "method": "GET", "path": "/open/v1/logs", "desc": "调用日志列表"},
		{"group": "日志", "method": "GET", "path": "/open/v1/logs/{id}", "desc": "日志详情"},
		{"group": "日志", "method": "DELETE", "path": "/open/v1/logs", "desc": "清空日志（?days=N 只清 N 天前）"},

		{"group": "统计", "method": "GET", "path": "/open/v1/overview", "desc": "概览"},
		{"group": "统计", "method": "GET", "path": "/open/v1/stats", "desc": "调用统计"},
		{"group": "统计", "method": "GET", "path": "/open/v1/upstreams", "desc": "上游健康画像"},

		{"group": "设置", "method": "GET", "path": "/open/v1/settings", "desc": "读取设置"},
		{"group": "设置", "method": "POST", "path": "/open/v1/settings", "desc": "保存设置"},
		{"group": "设置", "method": "GET", "path": "/open/v1/setup", "desc": "首配引导状态"},
		{"group": "设置", "method": "POST", "path": "/open/v1/settings/public-url-check", "desc": "校验对外链接可达"},

		{"group": "备份", "method": "GET", "path": "/open/v1/backup", "desc": "导出全量配置"},
		{"group": "备份", "method": "POST", "path": "/open/v1/backup", "desc": "导入全量配置"},

		{"group": "运维", "method": "POST", "path": "/open/v1/selfcheck", "desc": "立即自检巡检"},
		{"group": "运维", "method": "GET", "path": "/open/v1/health/history", "desc": "巡检历史"},
		{"group": "运维", "method": "POST", "path": "/open/v1/notify/test", "desc": "测试告警推送"},

		{"group": "令牌", "method": "GET", "path": "/open/v1/auth/status", "desc": "开放 API 启用状态"},
		{"group": "令牌", "method": "POST", "path": "/open/v1/auth/tokens", "desc": "生成新 Token"},
		{"group": "令牌", "method": "DELETE", "path": "/open/v1/auth/tokens/{hash}", "desc": "吊销 Token"},
	}
}

// openSchema 描述各实体的字段，供脚本生成请求体。
// 字段清单与 OpenAPI 规格同源（见 openapi_spec.go 的 docItems 函数），
// 保证「文档写的字段」与「规格声明的字段」永远是同一份。
func (s *Server) openSchema(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"provider":      fieldDoc("渠道（上游服务商）", providerDocItems()),
		"catalog_model": fieldDoc("模型库条目（上游模型候选，不直接对外）", catalogDocItems()),
		"model":         fieldDoc("对外模型（客户端实际调用的对象）", modelDocItems()),
		"model_input":   fieldDoc("模型的上游绑定", modelInputDocItems()),
		"api_key":       fieldDoc("对外密钥", apiKeyDocItems()),
		"skill":         fieldDoc("站内技能", skillDocItems()),
	})
}

type fieldDocItem struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Desc string `json:"desc"`
}

type fieldDocSet struct {
	Desc   string         `json:"desc"`
	Fields []fieldDocItem `json:"fields"`
}

func fieldDoc(desc string, items []fieldDocItem) fieldDocSet {
	return fieldDocSet{Desc: desc, Fields: items}
}

// decodeBytes 解析 JSON 字节串（给内部复用的 handler 转发用）。
func decodeBytes(raw []byte, out any) error {
	return json.Unmarshal(raw, out)
}