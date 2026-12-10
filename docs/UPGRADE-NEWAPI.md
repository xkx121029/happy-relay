# 对标 New API 的升级记录

参照仓库：`Calcium-Ion/new-api`（`QuantumNous/new-api` fork，拉取于 2026-12，深度 1）。
本文件记录「对标结论 → 本轮落地 → 遗留清单」，避免下次重头调研。

---

## 一、结论先说

两个项目定位不同，**不要整体照搬**：

| 维度 | New API | 本项目（happy-relay） |
| --- | --- | --- |
| 定位 | 多租户商业化 API 网关（用户/分组/额度/充值/兑换码） | 自用聚合中转（大量上游账号 + 反代 + 防风控） |
| 上游协议 | 40+ 适配器（openai/claude/gemini/bedrock/vertex/realtime…） | 8 类适配器 + 12 家账号渠道 + 模板渠道 |
| 账号生态 | Codex OAuth 等少量 | WorkBuddy / TRAE / 12 家账号授权 / 签到 / 积分 / 出口代理（远超） |
| 调度 | 分组 + 优先级 + 权重 + 亲和 | 策略排序 + WB 余额加权 + 再平衡 + 画像降权 + 两级熔断 + 会话亲和（更细） |
| 商业化 | 计费会话预扣、倍率、订阅、支付 | 单价成本统计（无多租户计费） |
| 工程化 | 状态码驱动的自动禁用/重试决策、审计、限流中间件 | 熔断/受限/隔离有，缺「确定性坏掉的持久摘除」与「错误可重试判定」 |

所以本轮只吸收**与定位无关、纯工程质量**的部分。

## 二、本轮已落地（5 项）

### 1. 统一错误分类与重试决策（参考 `service/relay_error.go:DecideRelayRetry`）

- 新文件 `internal/relay/retry.go`：
  - `DecideRetry(err)`：`400/422`（且不是「模型不存在」）判定 `RetryStop`，就地收敛；
    其余（401/403/404/413/429/5xx/传输层）`RetryNext`。
  - `IsAuthFailure` / `IsQuotaExhausted`：确定性故障判定，供自动禁用使用。
  - `ClientStatusFor(err)`：上游状态码 → 客户端状态码映射。
  - `parseRetryAfter` / `RetryAfterOf`：解析 `Retry-After`（秒数与 HTTP 日期，封顶 10 分钟）。
- 接入 5 个故障转移循环（Chat/Image/Embedding/runAudio/Video）：
  请求不合法时不再把整池渠道试穿，且**不计渠道健康度**（此前 400 会把健康渠道熔断）。
- 客户端状态码修正（`internal/api/v1.go`、`server.go:writeUpstreamErr`）：
  400/422 透传、429 透传并带 `Retry-After`、上游 401/403 统一 502、渠道全不可用 503。

### 2. 密钥级健康与坏 key 隔离（参考 `controller/channel_multi_key` 思路）

- 新文件 `internal/relay/keyguard.go`：按 `(渠道, 密钥指纹 sha256 前 8 字节)` 记冷却。
  - 401/凭据失效 → 冷却 30 分钟；额度耗尽 → 6 小时；429 → 按 `Retry-After`（缺省 60 秒）。
  - 成功即清除，冷却到期惰性恢复，连续失败冷却时长最多放大 4 倍。
- `Engine.candidates()` 末尾用 `splitByKeyHealth` 把冷却密钥**沉底而不剔除**（故障转移语义不变）。
- 5xx / 传输层不计密钥冷却（那是渠道问题，交给熔断）。
- 新接口 `GET /api/keys/blocked`；`POST /api/providers/{id}/reset` 一并清密钥冷却。

### 3. 通用渠道自动禁用 + 自动恢复（参考 `service/channel.go:DisableChannel/ShouldDisableChannel`）

- 新文件 `internal/relay/autodisable.go`：
  - Meta 键 `auto_disabled_at` / `auto_disabled_reason` / `auto_disabled_kind`。
  - 只有「凭据失效」「额度耗尽」触发；限流/5xx 不触发。
  - WorkBuddy 渠道跳过（已有 `restricted_at` / 4028 锁定两套更细机制）。
  - 落库去抖 2 分钟，避免并发请求把 Meta 写穿。
- `providersFor` / `RoutePreview` 都会摘出自动禁用的渠道，并给出人话原因。
- 巡检探通 → `ClearAutoDisabled` 自动入池（受 `health_recover` 控制）。
- 面板：渠道卡片徽章「已自动禁用」+ 原因 tooltip + 「恢复」按钮；设置页新增 `auto_disable` 开关。
- 保存渠道时若换了密钥/请求头，自动解除禁用（用户换钥就是在修问题）。

### 4. 缓存 token 单独计价（参考 `service/billing_usage.go`）

- `ModelConfig` 新增 `price_cache_read` / `price_cache_write`（每 1K）。
- `relay.Usage` 新增 `CacheInPrompt`：OpenAI 的 `prompt_tokens` 含缓存命中，
  Anthropic 的 `input_tokens` 不含——口径不同必须标出来，否则减错。
- `computeCost` 改为收 `Usage`：命中缓存先减出再按缓存单价计。
  **未配置缓存单价时完全退化为旧算法**，历史成本口径不变。

### 5. TPM 预估算 + SQLite 调优

- `checkModelLimit(w, m, estTokens)`：chat 用 `relay.EstimateChatTokens`、embeddings/图片各自估算。
  此前传 0，TPM 只能事后累加，等于永不拦截。
- DSN 追加 `cache_size(-16384)` / `mmap_size(256MB)` / `temp_store(MEMORY)`：
  日志表到几十万行后，统计页与 GROUP BY 不再反复读盘/落临时文件。

## 三、刻意没做的

| New API 能力 | 为什么不做 |
| --- | --- |
| 用户/分组/额度/充值/兑换码/支付 | 自用工具没有多租户计费场景，引入只会加表加复杂度 |
| 计费预扣（PreConsume + Settle） | 无余额体系；密钥只有次数/token 日限额，事后记账够用 |
| Casbin 权限、审计日志、i18n | 单管理员场景收益低 |
| 任务插件 / JS 插件 / 多节点同步 | 我们的「插件」形态是 Agent 工具 + 技能，另有体系 |
| 40+ 协议适配器 | 已有账号渠道体系覆盖实际需求；适配器数量不是瓶颈 |

## 四、后续可继续（按价值排序）

1. **透传类接口也做故障转移**：`moderations / rerank / images/edits / files` 目前
   `resolveForPassthrough` 单点直连，失败没有 failover（`internal/api/passthrough.go`）。
2. **渠道余额自动查询**（New API `controller/channel_balance.go`）：对 OpenAI 兼容渠道
   定期查 `/dashboard/billing/subscription`，余额见底直接沉底/禁用；我们目前只有 WB 积分。
3. **参数覆盖体系**（New API `relay/common/override.go`）：按渠道强制/禁用某些请求参数
   （如统一 `max_tokens` 上限、剥掉某上游不认的字段），现在只能靠模型 `defaults`。
4. **限流响应头**：给 `/v1/*` 响应带 `X-RateLimit-*`，客户端可自行退避。
5. **半开熔断**：冷却到期只放一个探针，而不是全部并发一起冲（`breaker.go` 现为直接放行）。
6. **用量日志的策略决策记录**：参考 New API `PolicyDecision`，把「为什么换渠道/为什么停」
   写进日志，排障时不用看代码。

## 五、验证方式

```bash
go build ./...
go test ./...            # 全量
go test ./internal/relay -run 'TestDecideRetry|TestKeyGuard|TestAutoDisable' -v
go test ./internal/api  -run TestComputeCost -v
cd web && npm run build
```

端到端（假上游冒烟，已验证后删除脚本）：

| 场景 | 期望 |
| --- | --- |
| 上游 401 Invalid API key | 客户端 502；渠道出现 `auto_ban`（auth）；`/api/keys/blocked` 有该 key，冷却 30 分钟 |
| 再次请求 | 503「渠道均不可用」，不再打到上游 |
| 上游 429 insufficient_quota | 客户端 429；`auto_ban`（quota）；key 冷却 6 小时 |
| 上游 400 bad param | 客户端 400 `invalid_request_error`；**不**自动禁用、不计渠道健康 |
| `POST /api/providers/{id}/reset` | 自动禁用与密钥冷却一并清除，渠道重新入池 |
