package api

// ---------- 开放 API 的路由表 ----------
//
// 单独一个 mux 挂载，好处有三：
//  1. 整族由 withOpenToken 一次性守卫，新增接口不可能漏加鉴权；
//  2. 与 /api/* 天然隔离，两套鉴权互不干扰（面板密码 vs API Token）；
//  3. 未注册的路径落到 notFound，给出明确提示而不是 SPA 回落页。

import "net/http"

// registerOpenRoutes 注册全部 /open/v1/* 路由。
// 路径一律以 /open/v1 为前缀，与面板的 /api/* 一一对应。
func (s *Server) registerOpenRoutes(mux *http.ServeMux) {
	// ---- 自描述：不查文档也知道能调什么 ----
	mux.HandleFunc("GET /open/v1", s.openMeta)
	mux.HandleFunc("GET /open/v1/meta", s.openMeta)
	mux.HandleFunc("GET /open/v1/schema", s.openSchema)
	mux.HandleFunc("GET /open/v1/openapi.json", s.openOpenAPISpec)

	// ---- 一站式接入 ----
	mux.HandleFunc("POST /open/v1/provision", s.openProvision)

	// ---- 令牌管理 ----
	mux.HandleFunc("GET /open/v1/auth/status", s.openTokenStatus)
	mux.HandleFunc("POST /open/v1/auth/tokens", s.openTokenCreate)
	mux.HandleFunc("DELETE /open/v1/auth/tokens/{hash}", s.openTokenRevoke)

	// ---- 渠道 ----
	mux.HandleFunc("GET /open/v1/providers", s.openProviderList)
	mux.HandleFunc("POST /open/v1/providers", s.openProviderSave)
	mux.HandleFunc("GET /open/v1/providers/health", s.openProviderHealth)
	mux.HandleFunc("POST /open/v1/providers/test", s.openProviderTest)
	mux.HandleFunc("POST /open/v1/providers/batch", s.openProviderBatch)
	mux.HandleFunc("POST /open/v1/providers/reset", s.openProviderResetAll)
	// 这两条必须放在 {id} 之前：ServeMux 的模式按最具体的匹配，
	// 但保持书写顺序与文档目录一致更好读。
	mux.HandleFunc("POST /open/v1/providers/{id}/test", s.openProviderTest)
	mux.HandleFunc("POST /open/v1/providers/{id}/reset", s.openProviderReset)
	mux.HandleFunc("GET /open/v1/providers/{id}", s.openProviderGet)
	mux.HandleFunc("PUT /open/v1/providers/{id}", s.openProviderSave)
	mux.HandleFunc("DELETE /open/v1/providers/{id}", s.openProviderDelete)

	// ---- 前向代理（中继自托管）----
	mux.HandleFunc("GET /open/v1/proxies", s.openProxyList)
	mux.HandleFunc("POST /open/v1/proxies", s.openProxySave)
	mux.HandleFunc("PUT /open/v1/proxies/{id}", s.openProxySave)
	mux.HandleFunc("DELETE /open/v1/proxies/{id}", s.openProxyDelete)
	mux.HandleFunc("POST /open/v1/proxies/{id}/reset-key", s.openProxyResetKey)

	// ---- 模型库 ----
	mux.HandleFunc("GET /open/v1/catalog", s.openCatalogList)
	mux.HandleFunc("POST /open/v1/catalog", s.openCatalogSave)
	mux.HandleFunc("POST /open/v1/catalog/import", s.openCatalogImport)
	mux.HandleFunc("POST /open/v1/catalog/discover", s.openCatalogDiscover)
	mux.HandleFunc("POST /open/v1/catalog/wb-refresh", s.handleWBCatalogRefresh)
	mux.HandleFunc("GET /open/v1/catalog/{id}", s.openCatalogGet)
	mux.HandleFunc("PUT /open/v1/catalog/{id}", s.openCatalogSave)
	mux.HandleFunc("DELETE /open/v1/catalog/{id}", s.openCatalogDelete)

	// ---- 意图路由 ----
	mux.HandleFunc("GET /open/v1/intent", s.handleIntentGet)
	mux.HandleFunc("POST /open/v1/intent", s.handleIntentSave)
	mux.HandleFunc("POST /open/v1/intent/resolve", s.handleIntentResolve)

	// ---- 免费模型识别 ----
	mux.HandleFunc("GET /open/v1/free", s.handleFreeModels)
	mux.HandleFunc("GET /open/v1/models/blocked", s.handleModelsBlocked)

	// ---- 模型 ----
	mux.HandleFunc("GET /open/v1/models", s.openModelList)
	mux.HandleFunc("POST /open/v1/models", s.openModelSave)
	mux.HandleFunc("POST /open/v1/models/batch", s.openModelBatch)
	mux.HandleFunc("POST /open/v1/models/preset", s.openModelPreset)
	mux.HandleFunc("POST /open/v1/models/aggregate", s.openModelsAggregate)
	// WorkBuddy 渠道聚合建模（与面板共用同一套实现，鉴权由外层统一处理）。
	mux.HandleFunc("GET /open/v1/models/wb-aggregate/options", s.handleWBAggregateOptions)
	mux.HandleFunc("POST /open/v1/models/wb-aggregate", s.handleWBAggregate)
	mux.HandleFunc("POST /open/v1/models/ai-create", s.openModelAICreate)
	mux.HandleFunc("POST /open/v1/models/ai-create/commit", s.openModelAICreateCommit)
	mux.HandleFunc("POST /open/v1/models/benchmark", s.openModelBenchmark)
	mux.HandleFunc("GET /open/v1/models/{id}", s.openModelGet)
	mux.HandleFunc("PUT /open/v1/models/{id}", s.openModelSave)
	mux.HandleFunc("DELETE /open/v1/models/{id}", s.openModelDelete)

	// ---- 对外密钥 ----
	mux.HandleFunc("GET /open/v1/keys", s.openKeyList)
	mux.HandleFunc("POST /open/v1/keys", s.openKeyCreate)
	mux.HandleFunc("POST /open/v1/keys/batch", s.openKeyBatch)
	mux.HandleFunc("PUT /open/v1/keys/{id}", s.openKeyUpdate)
	mux.HandleFunc("DELETE /open/v1/keys/{id}", s.openKeyDelete)

	// ---- 技能 ----
	mux.HandleFunc("GET /open/v1/skills", s.openSkillList)
	mux.HandleFunc("POST /open/v1/skills", s.openSkillSave)
	mux.HandleFunc("POST /open/v1/skills/generate", s.openSkillGenerate)
	mux.HandleFunc("DELETE /open/v1/skills/{id}", s.openSkillDelete)

	// ---- 任务 ----
	mux.HandleFunc("GET /open/v1/tasks", s.openTaskList)
	mux.HandleFunc("DELETE /open/v1/tasks/{id}", s.openTaskDelete)

	// ---- 日志 ----
	mux.HandleFunc("GET /open/v1/logs", s.openLogList)
	mux.HandleFunc("DELETE /open/v1/logs", s.openLogClear)
	mux.HandleFunc("GET /open/v1/logs/{id}", s.openLogGet)

	// ---- 统计 ----
	mux.HandleFunc("GET /open/v1/overview", s.openOverview)
	mux.HandleFunc("GET /open/v1/stats", s.openStats)
	mux.HandleFunc("GET /open/v1/upstreams", s.openUpstreamStats)

	// ---- 设置 ----
	mux.HandleFunc("GET /open/v1/settings", s.openSettingsGet)
	mux.HandleFunc("POST /open/v1/settings", s.openSettingsSave)
	mux.HandleFunc("GET /open/v1/setup", s.openSetupStatus)
	mux.HandleFunc("POST /open/v1/settings/public-url-check", s.openPublicURLCheck)

	// ---- 备份 ----
	mux.HandleFunc("GET /open/v1/backup", s.openBackupExport)
	mux.HandleFunc("POST /open/v1/backup", s.openBackupImport)

	// ---- 运维 ----
	mux.HandleFunc("POST /open/v1/selfcheck", s.openSelfCheck)
	mux.HandleFunc("GET /open/v1/health/history", s.openHealthHistory)
	mux.HandleFunc("POST /open/v1/notify/test", s.openNotifyTest)

	// 未匹配的路径给明确提示：开放 API 下 404 一定是调用方拼错了路径，
	// 返回 SPA 的 index.html 会让人以为接口「返回了但内容不对」。
	mux.HandleFunc("/", s.openNotFound)
}

func (s *Server) openNotFound(w http.ResponseWriter, r *http.Request) {
	writeErr(w, http.StatusNotFound, "invalid_request_error",
		"开放 API 没有这个接口："+r.Method+" "+r.URL.Path+"；可用 GET /open/v1/meta 查看全部接口")
}
