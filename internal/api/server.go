// Package api 提供两层 HTTP 接口：
//   - /v1/*  对外统一接口，需 Bearer 秘钥，供第三方客户端调用
//   - /api/* 面板管理接口，仅供自用网页面板调用
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"happy-relay/internal/config"
	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

type Server struct {
	cfg     *config.Config
	st      *store.Store
	eng     *relay.Engine
	static  fs.FS
	limiter *keyLimiter
	// cache 是统一的非流式响应缓存（按模型+请求体 hash）。
	cache *responseCache
	// mlimiter 是按对外模型的 RPM/TPM 滑动窗口限速器。
	mlimiter *modelLimiter
	// ag 是告警去抖闸门：按 scope（模型名）统计近期失败次数，达到阈值才推送。
	ag *alertGate
	// fault 是 Agent 驱动的故障自愈调度器：接收 relay 层的异常通知，
	// 在后台调用 Agent 诊断/停用/监控/恢复渠道。见 agent_fault.go。
	fault *agentFaultScheduler
	// opts 缓存当前生效的运行参数，保存设置后热更新，读取无锁。
	opts atomic.Pointer[Options]
	// us 缓存渠道可用性集合（带 TTL），供模型列表过滤与引擎选路共用。
	us usableCache
	// wbCred 缓存 workbuddy 渠道积分快照（TTL 5 分钟），
	// 面板展示与引擎的余额感知选路共用，避免面板刷新打上游。
	wbCred wbCreditsCache
	// wbProbe 是账号上线探测的实现，nil 时走真实上游（wbProbeProvider）。
	// 抽成字段只为了单测能把「探测结果」注入进去，验证观察期状态机。
	wbProbe func(ctx context.Context, p store.Provider, model string) error
	// wbHeartbeat 同理：单测注入假心跳，避免真打上游。
	wbHeartbeat func(ctx context.Context, p store.Provider) (relay.WBHeartbeatResult, error)
	// wbCheckin 同理：单测注入假签到，验证错峰与跳过逻辑，避免真打上游。
	wbCheckin func(p store.Provider) (string, error)
	// traeCheckin 同理：TRAE 签到的可注入实现，nil 时走真实上游。
	traeCheckin func(p store.Provider) (string, error)
	// accountLogin 保存 账号类渠道进行中的登录会话（短信 msgid / 设备码 verifier）。
	accountLogin *relay.AccountLoginStore
	// browserLogin 保存网页内授权会话（代理官方登录页 + 捕获 Cookie）。
	browserLogin *BrowserLoginStore
	// wbRename 同理：单测注入假改名，验证排期与失败重试逻辑。
	wbRename func(ctx context.Context, p store.Provider, name string) error

	// wbProxyMaxAccounts 是「单代理最多挂几个账号」上限（0 = 不限，兼容旧行为）。
	// 由环境变量 RELAY_WB_PROXY_MAX_ACCOUNTS 在启动时载入，避免一个出口被系统
	// 分配太多号、重新形成小同源群体。只约束池子自动分配的账号，手工填的代理不算。
	wbProxyMaxAccounts int

	// pushMu 保护下面推送增强状态（push.go）。
	pushMu sync.Mutex
	// errSeen 是已见过的错误签名集合（新错误类型播报用），带插入顺序用于容量淘汰。
	errSeen     map[string]struct{}
	errSeenKeys []string
	// mbKnown 是模型级熔断播报的上一帧快照（渠道ID\x00上游 → 视图），用于差分出新增/恢复。
	mbKnown map[string]relay.ModelBlockView
}

func New(cfg *config.Config, st *store.Store, eng *relay.Engine, static fs.FS) *Server {
	s := &Server{
		cfg:          cfg,
		st:           st,
		eng:          eng,
		static:       static,
		limiter:      newKeyLimiter(),
		cache:        newResponseCache(),
		mlimiter:     newModelLimiter(),
		ag:           newAlertGate(),
		accountLogin: relay.NewAccountLoginStore(),
		browserLogin: NewBrowserLoginStore(),
	}
	// Agent 故障自愈调度器：接收 relay 的异常通知，后台驱动 Agent 处理。
	s.fault = newAgentFaultScheduler(s)
	// relay 侧遇到「非标准错误」（HTTP 200 + SSE error 帧等）时通知自愈调度器。
	// 开关在此判断：关闭时事件根本不投递，零额外开销、零 Agent 调用。
	eng.SetAnomalyHook(func(ev relay.AnomalyEvent) {
		if s.options().AgentFaultHeal {
			s.fault.enqueue(ev)
		}
	})
	// 引擎选路时跳过「不可能调通」的渠道：没配密钥、连通巡检也没通过过的
	// 内置渠道。这让 Chat/auto 的故障转移不再把尝试浪费在注定 401 的渠道上。
	eng.UsableFilter = func(p store.Provider) bool {
		set, _, err := s.usableSnapshot()
		if err != nil {
			return true // 判定失败时不拦，保持可用
		}
		return set[p.ID]
	}
	// 渠道被自动禁用（凭据失效/额度耗尽）时推一条告警：
	// 这种故障不会自己好，沉默地摘掉渠道等于让用户「莫名其妙少了一个上游」。
	eng.SetAutoDisableHook(func(p store.Provider, kind, reason string) {
		title := "渠道已自动禁用"
		if kind == "quota" {
			title = "渠道额度耗尽，已自动禁用"
		} else if kind == "auth" {
			title = "渠道凭据失效，已自动禁用"
		}
		s.notifyAlert("autodisable:"+p.Name, title, fmt.Sprintf("渠道：%s\n原因：%s\n巡检探通或面板「恢复」后会自动重新入池。", p.Name, reason))
	})
	s.reloadOptions()
	// 代理池单代理账号上限：RELAY_WB_PROXY_MAX_ACCOUNTS，0 或不设 = 不限（兼容旧行为）。
	if v := strings.TrimSpace(os.Getenv("RELAY_WB_PROXY_MAX_ACCOUNTS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			s.wbProxyMaxAccounts = n
		}
	}
	if s.wbProxyMaxAccounts > 0 {
		log.Printf("INFO: [proxy-pool] 单代理最多挂 %d 个账号（RELAY_WB_PROXY_MAX_ACCOUNTS）", s.wbProxyMaxAccounts)
	}
	// 前向代理绑定需要中继对外地址：优先环境变量 RELAY_PUBLIC_URL，否则用设置页的
	// public_url（与 proxies 页面同源，保证展示与实际改写一致）。缺失时绑定等效失效。
	pub := s.cfg.PublicURL
	if pub == "" {
		pub = s.options().PublicURL
	}
	eng.SetPublicURL(pub)
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// ---------- 健康检查与运维 ----------
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /metrics", s.handleMetrics)

	// ---------- 对外 v1 ----------
	mux.HandleFunc("GET /v1/models", s.withKey(s.handleModels))
	mux.HandleFunc("GET /v1/reasoning", s.withKey(s.handleReasoningCatalog))
	mux.HandleFunc("GET /v1/skills", s.withKey(s.handleSkillCatalog))
	mux.HandleFunc("POST /v1/chat/completions", s.withKey(s.handleChat))
	// 多协议输出：Anthropic Messages 与 Gemini generateContent。
	// 两者共用同一套引擎/鉴权/限流/日志，只是请求响应形状不同。
	mux.HandleFunc("POST /v1/messages", s.withKey(s.handleAnthropicMessages))
	mux.HandleFunc("POST /v1beta/messages", s.withKey(s.handleAnthropicMessages))
	// Go 1.22 的 ServeMux 不允许通配符段后接字面后缀（{model}:generateContent），
	// 所以用 {rest...} 捕获整段，再由 handler 去掉 :generateContent 后缀取模型名。
	mux.HandleFunc("POST /v1beta/models/{rest...}", s.withKey(s.handleGeminiGenerate))
	mux.HandleFunc("POST /v1/models/{rest...}", s.withKey(s.handleGeminiGenerate))
	mux.HandleFunc("POST /v1/completions", s.withKey(s.handleLegacyCompletion))
	mux.HandleFunc("POST /v1/embeddings", s.withKey(s.handleEmbeddings))
	mux.HandleFunc("POST /v1/audio/speech", s.withKey(s.handleSpeech))
	mux.HandleFunc("POST /v1/audio/transcriptions", s.withKey(s.handleTranscription))
	mux.HandleFunc("POST /v1/images/generations", s.withKey(s.handleImage))
	mux.HandleFunc("GET /v1/videos", s.withKey(s.handleVideoList))
	mux.HandleFunc("POST /v1/videos", s.withKey(s.handleVideoCreate))
	mux.HandleFunc("GET /v1/videos/{id}", s.withKey(s.handleVideoGet))
	mux.HandleFunc("DELETE /v1/videos/{id}", s.withKey(s.handleVideoDelete))
	mux.HandleFunc("GET /v1/videos/{id}/stream", s.withKey(s.handleVideoStream))
	// 兼容以 /generations 结尾的创建写法（查询统一走 /v1/videos/{id}）
	mux.HandleFunc("POST /v1/videos/generations", s.withKey(s.handleVideoCreate))

	// ---------- 透传类接口（仅 OpenAI 兼容上游） ----------
	mux.HandleFunc("POST /v1/responses", s.withKey(s.handleResponses))
	mux.HandleFunc("GET /v1/batches", s.withKey(s.handleBatchesList))
	mux.HandleFunc("POST /v1/batches", s.withKey(s.handleBatchesCreate))
	mux.HandleFunc("GET /v1/batches/{id}", s.withKey(s.handleBatchesGet))
	mux.HandleFunc("POST /v1/batches/{id}/cancel", s.withKey(s.handleBatchesCancel))
	mux.HandleFunc("GET /v1/batches/{id}/content", s.withKey(s.handleBatchesContent))
	// 内容审核与重排序
	mux.HandleFunc("POST /v1/moderations", s.withKey(s.handleModerations))
	mux.HandleFunc("POST /v1/rerank", s.withKey(s.handleRerank))
	// 语音翻译与图片编辑（multipart 表单）
	mux.HandleFunc("POST /v1/audio/translations", s.withKey(s.handleAudioTranslations))
	mux.HandleFunc("POST /v1/images/edits", s.withKey(s.handleImageEdits))
	mux.HandleFunc("POST /v1/images/variations", s.withKey(s.handleImageVariations))
	// 文件管理（路由渠道由 ?model= 指定）
	mux.HandleFunc("GET /v1/files", s.withKey(s.handleFilesList))
	mux.HandleFunc("POST /v1/files", s.withKey(s.handleFilesCreate))
	mux.HandleFunc("GET /v1/files/{id}", s.withKey(s.handleFilesGet))
	mux.HandleFunc("DELETE /v1/files/{id}", s.withKey(s.handleFilesDelete))
	mux.HandleFunc("GET /v1/files/{id}/content", s.withKey(s.handleFilesContent))

	// ---------- 面板管理 ----------
	mux.HandleFunc("GET /api/meta", s.handleMeta)
	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/stats", s.handleStats)
	mux.HandleFunc("GET /api/backup", s.handleBackupExport)
	mux.HandleFunc("POST /api/backup", s.handleBackupImport)

	mux.HandleFunc("GET /api/providers", s.handleProviderList)
	mux.HandleFunc("POST /api/providers", s.handleProviderSave)
	mux.HandleFunc("PUT /api/providers/{id}", s.handleProviderSave)
	mux.HandleFunc("DELETE /api/providers/{id}", s.handleProviderDelete)

	// ---------- 前向代理（中继自托管）：/p/ 路由的条目管理 ----------
	mux.HandleFunc("GET /api/proxies", s.handleProxyList)
	mux.HandleFunc("POST /api/proxies", s.handleProxySave)
	mux.HandleFunc("PUT /api/proxies/{id}", s.handleProxySave)
	mux.HandleFunc("DELETE /api/proxies/{id}", s.handleProxyDelete)
	mux.HandleFunc("POST /api/proxies/{id}/reset-key", s.handleProxyResetKey)
	mux.HandleFunc("POST /api/providers/batch", func(w http.ResponseWriter, r *http.Request) { handleProvidersBatch(s, w, r) })
	mux.HandleFunc("POST /api/providers/test", s.handleProviderTest)
	mux.HandleFunc("GET /api/providers/health", s.handleProviderHealth)
	mux.HandleFunc("GET /api/models/blocked", s.handleModelsBlocked)
	mux.HandleFunc("GET /api/keys/blocked", s.handleKeysBlocked)
	mux.HandleFunc("POST /api/providers/reset", s.handleProviderResetAll)
	mux.HandleFunc("POST /api/providers/{id}/reset", s.handleProviderReset)
	// WorkBuddy 官方网页 CLI 授权与模型导入。
	mux.HandleFunc("GET /api/workbuddy/accounts", s.handleWBAccounts)
	mux.HandleFunc("POST /api/workbuddy/accounts/{id}/travel", s.handleWBTravel)
	mux.HandleFunc("POST /api/workbuddy/accounts/{id}/growth", s.handleWBGrowth)
	mux.HandleFunc("POST /api/providers/wb-credential", s.handleWBCredentialImport)
	mux.HandleFunc("POST /api/providers/wb-credential/batch", s.handleWBCredentialImportBatch)
	mux.HandleFunc("POST /api/providers/{id}/wb-auth-start", s.handleWBAuthStart)
	mux.HandleFunc("POST /api/providers/{id}/wb-auth-poll", s.handleWBAuthPoll)
	mux.HandleFunc("POST /api/providers/{id}/wb-auth-import", s.handleWBAuthImport)
	mux.HandleFunc("POST /api/providers/{id}/wb-auth-logout", s.handleWBAuthLogout)
	mux.HandleFunc("POST /api/providers/{id}/wb-checkin", s.handleWBCheckin)
	mux.HandleFunc("POST /api/providers/{id}/wb-trial", s.handleWBTrial)
	mux.HandleFunc("POST /api/providers/{id}/wb-heartbeat", s.handleWBHeartbeat)
	mux.HandleFunc("POST /api/providers/{id}/wb-rename", s.handleWBRename)
	// 账号详情页：一个接口拿全档案（上游/代理/保活/改名/模型/流水）
	mux.HandleFunc("GET /api/workbuddy/accounts/{id}", s.handleWBAccountDetail)
	mux.HandleFunc("GET /api/workbuddy/accounts/{id}/activity", s.handleWBActivity)
	mux.HandleFunc("POST /api/providers/{id}/wb-proxy", s.handleWBProxy)
	mux.HandleFunc("POST /api/providers/{id}/wb-proxy-probe", s.handleWBProxyProbe)
	// 出口代理池：集中维护代理，账号由系统自动分配、坏了自动换。
	mux.HandleFunc("/api/workbuddy/proxies", s.handleWBProxyPool)
	mux.HandleFunc("/api/workbuddy/proxies/probe", s.handleWBProxyPoolProbe)
	mux.HandleFunc("/api/workbuddy/proxies/toggle", s.handleWBProxyPoolToggle)
	mux.HandleFunc("POST /api/providers/{id}/wb-proxy-assign", s.handleWBAssignProxy)
	// WorkBuddy 积分汇总（国内版 / 国际版两个总统计 + 各账号明细）。
	mux.HandleFunc("GET /api/workbuddy/credits", s.handleWBCredits)
	// TRAE 每日积分签到：账号只签到不进路由（token 手动粘贴）。
	mux.HandleFunc("GET /api/trae/accounts", s.handleTraeAccounts)
	mux.HandleFunc("POST /api/trae/accounts", s.handleTraeAccountAdd)
	mux.HandleFunc("DELETE /api/trae/accounts/{id}", s.handleTraeAccountDelete)
	mux.HandleFunc("GET /api/trae/accounts/{id}/activity", s.handleWBActivity)
	mux.HandleFunc("POST /api/providers/{id}/trae-checkin", s.handleTraeCheckin)
	// TRAE 官方授权登录：授权页链接 → 粘回回调 → 建号；授权账号可手动续期。
	mux.HandleFunc("POST /api/trae/authorize/start", s.handleTraeAuthorizeStart)
	mux.HandleFunc("POST /api/trae/authorize/finish", s.handleTraeAuthorizeFinish)
	// AutoGLM 账号渠道：手机号 + 短信验证码登录，令牌存 Meta、由本站代管续期。
	mux.HandleFunc("GET /api/autoclaw/accounts", s.handleAutoClawAccounts)
	mux.HandleFunc("POST /api/providers/{id}/autoclaw/send-code", s.handleAutoClawSendCode)
	mux.HandleFunc("POST /api/providers/{id}/autoclaw/login", s.handleAutoClawLogin)
	mux.HandleFunc("POST /api/providers/{id}/autoclaw/refresh", s.handleAutoClawRefresh)
	mux.HandleFunc("POST /api/providers/{id}/autoclaw/logout", s.handleAutoClawLogout)
	mux.HandleFunc("POST /api/providers/{id}/autoclaw/diagnose", s.handleAutoClawDiagnose)

	// 账号类渠道通用管理 + 站内一键登录（Loomy 短信 / MiniMax + Qoder 设备码）
	mux.HandleFunc("GET /api/account/accounts", s.handleAccountAccounts)
	mux.HandleFunc("POST /api/providers/{id}/account/connect", s.handleAccountConnect)
	mux.HandleFunc("POST /api/providers/{id}/account/refresh", s.handleAccountRefresh)
	mux.HandleFunc("POST /api/providers/{id}/account/logout", s.handleAccountLogout)
	mux.HandleFunc("POST /api/providers/{id}/account/checkin", s.handleAccountCheckin)
	// 签到中心：三套签到（WorkBuddy / TRAE / 账号渠道）的统一视图与自动开关。
	// 手动签仍走上面各家的单签端点，这里只读聚合 + 改开关。
	mux.HandleFunc("GET /api/checkin/overview", s.handleCheckinOverview)
	mux.HandleFunc("POST /api/checkin/auto", s.handleCheckinAuto)
	mux.HandleFunc("POST /api/providers/{id}/account/login/start", s.handleAccountLoginStart)
	mux.HandleFunc("POST /api/providers/{id}/account/login/poll", s.handleAccountLoginPoll)
	mux.HandleFunc("POST /api/providers/{id}/account/login/code", s.handleAccountLoginCode)
	mux.HandleFunc("GET /api/account/oauth/callback", s.handleAccountOAuthCallback)
	// 网页内授权：代理官方登录页（WebView 抓 Cookie 的 5 家用），同源 iframe 内嵌。
	mux.HandleFunc("POST /api/providers/{id}/account/browser/start", s.handleAccountBrowserStart)
	mux.HandleFunc("POST /api/providers/{id}/account/browser/poll", s.handleAccountBrowserPoll)
	mux.HandleFunc("POST /api/providers/{id}/trae-renew", s.handleTraeRenew)

	// TRAE 官方实时充值：套餐列表 / 下单 / 支付状态（令牌服务端持有，不下发）。
	mux.HandleFunc("GET /api/trae/recharge/products", s.handleTraeRechargeProducts)
	mux.HandleFunc("POST /api/trae/recharge/order", s.handleTraeRechargeOrder)
	mux.HandleFunc("GET /api/trae/recharge/status", s.handleTraeRechargeStatus)
	mux.HandleFunc("POST /api/trae/recharge/probe", s.handleTraeRechargeProbe)
	// TRAE 官网反向代理（内嵌充值用）：放行 admin 锁，上游主机写死防 SSRF。
	mux.HandleFunc("GET /api/trae/proxy", s.handleTraeProxy)
	mux.HandleFunc("GET /api/trae/proxy/{p...}", s.handleTraeProxy)
	mux.HandleFunc("POST /api/trae/proxy/{p...}", s.handleTraeProxy)
	mux.HandleFunc("GET /api/trae/cdn/{p...}", s.handleTraeProxyCDN)

	mux.HandleFunc("GET /api/catalog", s.handleCatalogList)
	mux.HandleFunc("POST /api/catalog", s.handleCatalogSave)
	mux.HandleFunc("PUT /api/catalog/{id}", s.handleCatalogSave)
	mux.HandleFunc("DELETE /api/catalog/{id}", s.handleCatalogDelete)
	mux.HandleFunc("POST /api/catalog/import", s.handleCatalogImport)
	// 立即刷新全部 WorkBuddy 渠道的模型库（后台也会按设置定时自动刷新）。
	mux.HandleFunc("POST /api/catalog/wb-refresh", s.handleWBCatalogRefresh)

	// 免费模型自动识别：实时探测上游 /v1/models，挑出每日限量免费模型。
	mux.HandleFunc("GET /api/free", s.handleFreeModels)
	mux.HandleFunc("POST /api/free/import", s.handleFreeImport)

	mux.HandleFunc("GET /api/models", s.handleModelList)
	mux.HandleFunc("POST /api/models", s.handleModelSave)
	mux.HandleFunc("POST /api/models/preset", s.handleModelFromPreset)
	mux.HandleFunc("POST /api/models/auto-aggregate", s.handleAutoAggregate)
	// WorkBuddy 渠道聚合建模：N 个 WB 渠道 × M 个上游模型 → 一个对外模型。
	mux.HandleFunc("GET /api/models/wb-aggregate/options", s.handleWBAggregateOptions)
	mux.HandleFunc("POST /api/models/wb-aggregate", s.handleWBAggregate)
	mux.HandleFunc("POST /api/models/ai-create", s.handleModelAICreate)
	mux.HandleFunc("POST /api/agent/chat", s.handleAgentChat)
	mux.HandleFunc("GET /api/stats/upstreams", s.handleUpstreamStats)
	mux.HandleFunc("POST /api/models/benchmark", s.handleModelBenchmark)
	mux.HandleFunc("POST /api/models/test-upstream", s.handleModelTestUpstream)
	mux.HandleFunc("PUT /api/models/{id}", s.handleModelSave)
	mux.HandleFunc("GET /api/models/{id}/route", s.handleModelRoute)
	mux.HandleFunc("DELETE /api/models/{id}", s.handleModelDelete)
	mux.HandleFunc("POST /api/models/batch", func(w http.ResponseWriter, r *http.Request) { handleModelsBatch(s, w, r) })

	// 意图路由配置与调试（对外用模型 intent 触发）。
	mux.HandleFunc("GET /api/intent", s.handleIntentGet)
	mux.HandleFunc("POST /api/intent", s.handleIntentSave)
	mux.HandleFunc("POST /api/intent/resolve", s.handleIntentResolve)

	mux.HandleFunc("GET /api/keys", s.handleKeyList)
	mux.HandleFunc("POST /api/keys", s.handleKeySave)
	mux.HandleFunc("PUT /api/keys/{id}", s.handleKeySave)
	mux.HandleFunc("DELETE /api/keys/{id}", s.handleKeyDelete)
	mux.HandleFunc("POST /api/keys/batch", func(w http.ResponseWriter, r *http.Request) { handleKeysBatch(s, w, r) })
	// ---------- 主模型穿透：AI 诊断 / 自检解读 ----------
	mux.HandleFunc("POST /api/logs/diagnose", func(w http.ResponseWriter, r *http.Request) { s.handleLogDiagnose(w, r) })
	mux.HandleFunc("POST /api/selfcheck/interpret", func(w http.ResponseWriter, r *http.Request) { s.handleSelfcheckInterpret(w, r) })

	mux.HandleFunc("GET /api/skills", s.handleSkillList)
	mux.HandleFunc("POST /api/skills", s.handleSkillSave)
	mux.HandleFunc("PUT /api/skills/{id}", s.handleSkillSave)
	mux.HandleFunc("DELETE /api/skills/{id}", s.handleSkillDelete)
	mux.HandleFunc("POST /api/skills/generate", s.handleSkillGenerate)

	mux.HandleFunc("GET /api/tasks", s.handleTaskList)
	mux.HandleFunc("DELETE /api/tasks/{id}", s.handleTaskDelete)

	mux.HandleFunc("GET /api/logs", s.handleLogList)
	mux.HandleFunc("GET /api/logs/{id}", s.handleLogDetail)
	mux.HandleFunc("DELETE /api/logs", s.handleLogClear)

	mux.HandleFunc("GET /api/setup", s.handleSetupStatus)
	mux.HandleFunc("POST /api/setup", s.handleSetupSave)

	mux.HandleFunc("GET /api/settings", s.handleSettingsGet)
	mux.HandleFunc("POST /api/settings", s.handleSettingsSave)
	// 穿透对外链接连通性校验（用填的地址真实请求 /healthz）
	mux.HandleFunc("POST /api/settings/public-url-check", s.handlePublicURLCheck)

	// ---------- 飞书深度整合：入站事件桥（公开端点，由 Encrypt Key / Token 保护） ----------
	mux.HandleFunc("POST /webhook/feishu", s.handleFeishuWebhook)
	mux.HandleFunc("POST /api/bridge/feishu/test", s.handleBridgeFeishuTest)
	mux.HandleFunc("GET /api/bridge/feishu/status", s.handleBridgeFeishuStatus)

	// ---------- 用户门户：凭对外秘钥认证，只读自己的用量/模型/日志 ----------
	// 公开信息（无需秘钥）：让没拿到秘钥的访客也能看到服务门面，但拿不到任何可调用能力。
	mux.HandleFunc("GET /api/user/public", s.handleUserPublic)
	mux.HandleFunc("GET /api/user/me", s.handleUserMe)
	mux.HandleFunc("GET /api/user/models", s.handleUserModels)
	mux.HandleFunc("GET /api/user/logs", s.handleUserLogs)
	mux.HandleFunc("GET /api/user/model-intro", s.handleUserModelIntro)
	mux.HandleFunc("POST /api/user/model-intro", s.handleUserModelIntro)
	mux.HandleFunc("GET /api/portal/links", s.handlePortalLinks)
	mux.HandleFunc("POST /api/portal/links", s.handlePortalSave)

	// ---------- 无人值守：自检、巡检历史、通知测试 ----------
	mux.HandleFunc("GET /api/selfcheck", s.handleSelfCheck)
	mux.HandleFunc("GET /api/health/history", s.handleHealthHistory)
	mux.HandleFunc("POST /api/notify/test", s.handleNotifyTest)

	mux.HandleFunc("POST /api/playground/chat", s.handlePlaygroundChat)
	mux.HandleFunc("POST /api/playground/image", s.handlePlaygroundImage)
	mux.HandleFunc("POST /api/playground/video", s.handlePlaygroundVideo)
	mux.HandleFunc("POST /api/playground/speech", s.handlePlaygroundSpeech)
	mux.HandleFunc("POST /api/playground/transcriptions", s.handlePlaygroundTranscription)

	mux.HandleFunc("POST /api/connectors/generate", s.handleConnectorGenerate)
	mux.HandleFunc("POST /api/connectors/try", s.handleConnectorTry)

	// ---------- 管理面板锁（10 连点 + 管理员密码，接口逐请求带密码） ----------
	mux.HandleFunc("GET /api/admin/status", s.handleAdminStatus)
	mux.HandleFunc("POST /api/admin/unlock", s.handleAdminUnlock)

	// ---------- 开放 API 令牌管理（用管理员密码进，自带生成/吊销闭环） ----------
	// 不设令牌就没法调 /open/v1/*，而令牌本身只能靠 env 或这里产生。
	// 挂在 /api/* 下即自动受 withAdminGate 保护。
	mux.HandleFunc("GET /api/openapi/tokens", s.handlePanelOpenTokens)
	mux.HandleFunc("POST /api/openapi/tokens", s.handlePanelOpenTokenCreate)
	mux.HandleFunc("DELETE /api/openapi/tokens/{hash}", s.handlePanelOpenTokenRevoke)

	// ---------- 前端静态资源 ----------
	mux.Handle("/", s.staticHandler())

	// ---------- 开放管理 API（/open/v1/*） ----------
	// 面向程序调用的管理面：与面板共用同一套 handler，但走独立 Token 鉴权，
	// 且默认脱敏。用独立 mux 挂载，整族由 withOpenToken 一次性守卫，
	// 以后新增接口只需在 openRoutes 里加一行，不会漏加鉴权。
	openMux := http.NewServeMux()
	s.registerOpenRoutes(openMux)
	mux.Handle("/open/", s.withOpenToken(openMux))

	// withAdminGate 包在最外层：裸路由与 /v1/* 不受影响，只锁管理类 /api/*。
	//
	// 顺序说明（挂 Cloudflare Tunnel 时每个字节都要走隧道，顺序很关键）：
	//   withAdminGate → gzip → apiETag → logRequests → withRequestID → mux
	// ETag 放在 gzip 内层，这样它算哈希时拿到的是**解压后的**完整 JSON，
	// 与客户端 If-None-Match 里的值一致；若放在 gzip 外面，
	// 同一份资源会被算出两个不同哈希（压缩字节不同），304 永远不命中。

	// /p/ 前向代理必须挂在管理面板的 gzip/etag 包裹之外：它是流式转发，
	// 那两层中间件会缓冲响应、破坏 SSE，还会对大响应算 ETag 白白耗 CPU；
	// 同时它也不该被 withAdminGate 拦截（只锁 /api/*），否则中继自己调自己会被挡。
	// withRequestID 紧贴 mux：handler 拿到的 writer 才是带 ID 的那一层，
	// writeErr 才能零改动地把 request_id 回填进错误体。
	panel := s.withAdminGate(gzipMiddleware(s.apiETagMiddleware(logRequests(withRequestID(mux)))))

	// /p/ 前向代理必须挂在管理面板的 gzip/etag/admin-gate 包裹之外（见上）。
	//
	// 不能用 ServeMux 挂载：Go 的 ServeMux 会对含 `//` 的路径做 cleanPath 重定向，
	// 把 /p/https://host/path 307 成 /p/https:/host/path，直接毁掉 raw-URL 形态
	// （这是用户的核心诉求之一）。因此这里用自定义 Handler 直接按前缀分流，
	// 不经过 mux 的路径清理，r.URL.Path 里的 `//` 原样保留给 handleForwardProxy。
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/p/") {
			s.handleForwardProxy(w, r)
			return
		}
		// 账号网页授权代理同样带 https:// 的 raw 路径，必须绕开 ServeMux 的
		// cleanPath（否则 // 被折叠成 /，目标 URL 就废了）。
		if strings.HasPrefix(r.URL.Path, "/api/account/browser/capture/") {
			s.handleAccountBrowserCapture(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/account/browser/p/") {
			s.handleAccountBrowserProxy(w, r)
			return
		}
		panel.ServeHTTP(w, r)
	})
	return root
}

// ---------- 中间件 ----------

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/api/") ||
			strings.HasPrefix(r.URL.Path, "/open/") {
			// 带上 request_id 与状态码：客户端报错时凭 ID 就能一眼找到这一行，
			// 状态码决定「有没有打进来」（比如 404 说明路径错、502 说明上游挂）。
			log.Printf("%s %s %s %d %s", w.Header().Get(headerRequestID), r.Method, r.URL.Path,
				rec.status, time.Since(start).Round(time.Millisecond))
		}
	})
}

// statusRecorder 记录响应状态码，供访问日志使用。
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if code > 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Flush 转发到底层：SSE 靠它逐帧推送，漏了就会攒缓冲。
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// withKey 校验 Bearer 秘钥，并把秘钥信息传给业务处理函数。
func (s *Server) withKey(next func(http.ResponseWriter, *http.Request, store.APIKey)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" {
			writeErr(w, http.StatusUnauthorized, "invalid_request_error", "缺少 API 秘钥，请在请求头带上 Authorization: Bearer sk-xxx")
			return
		}
		key, err := s.st.FindAPIKey(token)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "invalid_request_error", "API 秘钥无效")
			return
		}
		if !key.Enabled {
			writeErr(w, http.StatusForbidden, "invalid_request_error", "该 API 秘钥已被停用")
			return
		}
		if key.ExpiresAt != "" && expired(key.ExpiresAt) {
			writeErr(w, http.StatusForbidden, "invalid_request_error", "该 API 秘钥已过期")
			return
		}
		// 分钟级限流。
		if !s.limiter.allow(key.ID, key.RPM) {
			writeErr(w, http.StatusTooManyRequests, "rate_limit_error",
				fmt.Sprintf("超过每分钟请求上限（%d 次）", key.RPM))
			return
		}
		// 每日配额（次数 / token）。
		if key.DailyQuota > 0 || key.DailyTokens > 0 {
			calls, tokens, err := s.st.APIKeyDailyUsage(key.Name)
			if err == nil {
				if key.DailyQuota > 0 && calls >= int64(key.DailyQuota) {
					writeErr(w, http.StatusTooManyRequests, "quota_exceeded_error",
						fmt.Sprintf("今天的调用次数已达上限（%d 次）", key.DailyQuota))
					return
				}
				if key.DailyTokens > 0 && tokens >= int64(key.DailyTokens) {
					writeErr(w, http.StatusTooManyRequests, "quota_exceeded_error",
						fmt.Sprintf("今天的 token 用量已达上限（%d）", key.DailyTokens))
					return
				}
			}
		}
		s.st.TouchAPIKey(key.Key)
		next(w, r, key)
	}
}

func expired(ts string) bool {
	t := parseTime(ts)
	return !t.IsZero() && time.Now().After(t)
}

func parseTime(ts string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, strings.TrimSpace(ts)); err == nil {
			return t
		}
	}
	return time.Time{}
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if h == "" {
		// 部分客户端用 api-key 头或 query 传参
		if v := r.Header.Get("x-api-key"); v != "" {
			return strings.TrimSpace(v)
		}
		return strings.TrimSpace(r.URL.Query().Get("key"))
	}
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return strings.TrimSpace(h)
}

// keyAllowed 判断秘钥是否被允许调用该模型。
func keyAllowed(k store.APIKey, model string) bool {
	if len(k.Models) == 0 {
		return true
	}
	for _, m := range k.Models {
		if m == model || m == "*" {
			return true
		}
	}
	return false
}

// ---------- 通用工具 ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// writeErr 写标准 OpenAI 形状的错误。
//
// 每个错误都会带上当前请求的 request_id（见 reqid.go）：客户端把界面上的这串 ID
// 发给维护者，就能在中继日志里精确定位这一次调用。
// 可选的 extra 用来附加结构化细节（上游状态码、上游业务码、原始 body 等）。
func writeErr(w http.ResponseWriter, status int, kind, msg string, extra ...map[string]any) {
	e := map[string]any{"message": msg, "type": kind, "code": status}
	if id := requestIDOf(w); id != "" {
		e["request_id"] = id
	}
	mergeExtra(e, extra)
	writeJSON(w, status, map[string]any{"error": e})
}

// writeUpstreamErr 是「上游失败」的统一出口：把上游那套错误形状加工成人话 +
// 结构化细节，再按统一信封写回。业务代码只需要传 err。
//
// 状态码按错误性质映射（见 upstreamClientStatus）：请求不合法透传 400/422、
// 限流透传 429 并附 Retry-After，上游鉴权/服务故障一律 502。
func writeUpstreamErr(w http.ResponseWriter, err error) {
	msg, extra := upstreamErrFields(err)
	status := upstreamClientStatus(err)
	setRetryAfter(w, err)
	kind := "upstream_error"
	if status == http.StatusBadRequest || status == http.StatusUnprocessableEntity ||
		status == http.StatusRequestEntityTooLarge {
		kind = "invalid_request_error"
	}
	writeErr(w, status, kind, msg, extra)
}

func writeStoreErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, store.ErrNotFound) {
		status = http.StatusNotFound
	}
	writeErr(w, status, "server_error", err.Error())
}

func decodeBody(r *http.Request, out any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	return dec.Decode(out)
}

// decodeMap 把请求体读成宽松的 map，便于透传未知字段。
func decodeMap(r *http.Request) (map[string]any, error) {
	defer r.Body.Close()
	var out map[string]any
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

// normalizeList 把前端传来的字符串数组清洗一遍。
func normalizeList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
