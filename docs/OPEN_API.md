# 开放管理 API（/open/v1/*）

把中转站的**全部管理能力**开放给程序调用：渠道、模型、模型库、对外密钥、技能、任务、
日志、统计、设置、备份、运维，以及专门为「用 API 建模」准备的组合式编排接口。

面板能做的，API 都能做——两者复用同一套 handler，行为一致。

> 本文只讲 `/open/v1/*`。客户端调用接口见 [API.md](API.md)（`/v1/*` 与 `/api/*`）。

---

## 1. 鉴权

### 启用方式

开放 API **默认关闭**。未配置 Token 时所有 `/open/v1/*` 接口一律返回 401
（fail-closed），绝不会因为「忘了配置」就把管理面敞开。

**方式一：设置页生成（推荐，零配置起步）**

面板 **设置 → 通用 → 开放管理 API 令牌**，点「生成新令牌」即可。
明文只显示这一次，页面上有复制按钮；服务端只存哈希，关掉面板再也取不回来。

这条路径不需要任何环境变量，是「先有鸡还是先有蛋」的闭环：
开放 API 用 Token 鉴权且默认关闭，但令牌本身由面板密码保护的面板接口生成。

也可以直接调面板接口（`X-Admin-Password` 鉴权，与开放 API 的 Token 无关）：

```bash
curl -X POST -H "X-Admin-Password: $ADMIN_PW" \
     -H 'Content-Type: application/json' \
     http://127.0.0.1:8787/api/openapi/tokens
# {"token":"hk_...只返回这一次...","hash":"...","usage":"curl ...","note":"..."}

# 列出已配置的令牌（只有哈希前缀，没有明文）
curl -H "X-Admin-Password: $ADMIN_PW" http://127.0.0.1:8787/api/openapi/tokens

# 吊销（short_hash 前 8 位足够定位；前缀撞上多枚会拒绝让你补全）
curl -X DELETE -H "X-Admin-Password: $ADMIN_PW" \
     http://127.0.0.1:8787/api/openapi/tokens/8793c946
```

**方式二：环境变量（容器化部署用）**

```bash
RELAY_ADMIN_API_TOKENS=tok_你的令牌1,tok_你的令牌2
```

多个令牌用逗号分隔，全部有效。
面板生成的令牌与环境变量里的令牌**并存生效**，互不覆盖。

**方式三：用已有令牌再生一枚**

```bash
curl -X POST -H "Authorization: Bearer $TOKEN" \
     -H 'Content-Type: application/json' \
     http://127.0.0.1:8787/open/v1/auth/tokens
# {"token":"hk_...","hash":"...","usage":"curl ..."}
```

适合「令牌要交给 CI / 脚本，不能经过面板」的场景。

三条路径的区别：

| | 设置页 / `/api/openapi/tokens` | 环境变量 | `/open/v1/auth/tokens` |
|---|---|---|---|
| 第一枚令牌从哪来 | 面板密码（本来就有） | 要先有 shell 权限 | 需要已有一枚 |
| 存哪 | settings（只存哈希） | 进程环境变量 | settings（只存哈希） |
| 改完生效 | 立即 | 需重启 | 立即 |
| 能吊销 | 能 | **不能**（需改 env 重启） | 能 |

> 环境变量里的令牌点「吊销」会明确报错，而不是假装删成功——
> 它根本不在库里，假装成功会让人以为已经收回了权限。

### 请求方式

```bash
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8787/open/v1/meta
```

也接受 `X-Admin-Token: <token>` 头。调试时可用 `?admin_token=xxx` query 参数，
但正式脚本请走 Bearer（避免 Token 进 URL 日志）。

### 与面板密码的关系

两者**完全独立**：

| | 面板密码 | 开放 API Token |
|---|---|---|
| 保护的接口 | `/api/*` | `/open/v1/*` |
| 传递方式 | `X-Admin-Password` 头 | `Authorization: Bearer` |
| 存储 | 随机盐 + sha256 | 随机盐 + sha256 |
| 忘记后救场 | `RELAY_ADMIN_PASSWORD` | `RELAY_ADMIN_API_TOKENS` |

互不牵连：Token 泄露不影响面板，忘了面板密码仍能用 Token 救场。

### 吊销

```bash
curl -X DELETE -H "Authorization: Bearer $TOKEN" \
     http://127.0.0.1:8787/open/v1/auth/tokens/<hash>
```

删除全部令牌即彻底关闭开放 API（回到 401）。

---

## 2. 密钥脱敏（重要）

列表类接口**默认对密钥脱敏**：

| 接口 | 脱敏内容 |
|---|---|
| `GET /open/v1/providers` | 渠道的 `api_keys`（上游密钥） |
| `GET /open/v1/keys` | 对外密钥明文 |

形如 `sk-abc********7890`。需要明文时加 `?reveal=1`：

```bash
curl -H "Authorization: Bearer $TOKEN" \
     "http://127.0.0.1:8787/open/v1/keys?reveal=1"
```

**为什么默认脱敏**：脚本常把列表结果打进 CI 日志，默认明文等于凭据泄露。
确实需要时显式声明，是有意识的动作。

新建密钥/生成 Token 时明文**只在响应里返回一次**，之后任何接口都不再返回明文。

---

## 3. 自描述：不用查文档也知道能调什么

```bash
# 接口清单 + 枚举值 + 快速上手示例
curl -H "Authorization: Bearer $TOKEN" $BASE/open/v1/meta

# 各实体的字段说明（name/type/desc）
curl -H "Authorization: Bearer $TOKEN" $BASE/open/v1/schema

# OpenAPI 3.1 规格，可直接导入 Postman / Insomnia / codegen
curl -H "Authorization: Bearer $TOKEN" $BASE/open/v1/openapi.json
```

这三个接口由同一份端点目录生成，保证「文档 = 实现」，不会文档落后于代码。

> **字段名容易踩坑**，写脚本前建议先拉一次 `/open/v1/schema`：
> 模型库条目的上游模型名字段是 `model_id`（不是 `name`），
> 对外模型的模型名字段才是 `name`；`inputs[].upstream_name` 要和模型库的 `model_id` 对上。
> 拿不准时直接查 schema，比猜字段名快。

---

## 4. 组合式建模（核心能力）

面板的操作是「探测 → 勾选 → 导入模型库 → 再去模型页建模型」四步分开点。
下面三个接口把多步合成一次调用，全部支持 `dry_run` 预演。

### 4.1 探测并入库模型库

```bash
curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"provider_id": 1, "capability": "chat", "filter": "llama", "dry_run": true}' \
  $BASE/open/v1/catalog/discover
```

| 参数 | 说明 |
|---|---|
| `provider_id` | 必填，渠道 id |
| `capability` | 只入库该能力的上游（chat/image/video/embedding），空表示全部 |
| `filter` | 模型名子串过滤，如 `"llama"` |
| `only_new` | 只入库模型库里还没有的，不更新已存在条目 |
| `disable_models` | 入库但标记停用（先囤着不参与建模） |
| `dry_run` | 只探测不落库 |

响应含探测结果（每个入口的连通状态、延迟）与将写入的模型清单，并带上自动推断的
能力标注与上下文长度。

### 4.2 从模型库批量聚合成对外模型

把模型库里的一批上游绑成一个对外模型，实现多上游主备故障转移。

```bash
curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"provider_id": 1, "name": "nim-all", "capability": "chat", "max_upstreams": 5}' \
  $BASE/open/v1/models/aggregate
```

- 不给 `name` 时按「渠道名-能力」自动生成，重名自动加后缀
- 不给 `inputs` 时从模型库按筛选条件取；也可显式指定：

```json
{"inputs": [
  {"provider_id": 1, "upstream_name": "meta/llama-3.1-70b"},
  {"provider_id": 2, "upstream_name": "gpt-4o"}
]}
```

- 默认**拒绝覆盖**同名模型（409），要覆盖加 `allow_existing: true`
- 纯文本上游自动排前面（便宜的先走），跨能力的上游不会被聚合到一起
- `max_upstreams` 限制聚合数量，超出部分会在响应里回报 `truncated`

响应把建好的模型放在 `model` 字段里（不是顶层），另附聚合数量：

```json
{
  "committed": true,
  "upstreams": 2,
  "model": {
    "id": 12,
    "name": "nim-all",
    "provider_ids": [1, 3],
    "inputs": [
      {"provider_id": 1, "upstream_name": "meta/llama-3.1-70b"},
      {"provider_id": 3, "upstream_name": "gpt-4o"}
    ],
    "capability": "chat",
    "config": {"route_strategy": "failover"},
    "catalog_context_length": 131072,
    "enabled": true
  }
}
```

`catalog_context_length` 是从模型库回填的上下文长度——建模时不必再手填一遍。

### 4.3 一站式接入（一条龙）

```bash
curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{
  "provider": {
    "name": "NVIDIA NIM",
    "kind": "openai",
    "base_urls": ["https://integrate.api.nvidia.com"],
    "api_keys": ["nvapi-xxx"]
  },
  "discover": true,
  "model": {"name": "nim-chat", "capability": "chat", "max_upstreams": 8},
  "api_key": {"name": "app-key", "rpm": 60, "daily_quota": 10000},
  "rollback_on_error": true
}' $BASE/open/v1/provision
```

四步一次搞定：

1. 建渠道
2. 探测并导入模型库
3. 建对外模型（自动按能力聚合）
4. 建对外密钥（默认只允许调刚建的模型）

| 参数 | 说明 |
|---|---|
| `provider.name` | 必填 |
| `provider.base_urls` | 留空则按 `kind` 补默认地址 |
| `discover` | 建完渠道立刻探测入库 |
| `model` | 不给则只建渠道 |
| `api_key` | 不给则不发密钥 |
| `rollback_on_error` | 中途失败时回滚已建实体，不留半成品配置 |
| `dry_run` | 返回执行计划，不做任何改动 |

新密钥明文只在响应的 `api_key` 字段回显一次。

### 4.4 自然语言建模

```bash
# 只出草案（不落库）
curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"prompt": "把 NVIDIA 的 chat 模型整合成一个对外模型"}' \
  $BASE/open/v1/models/ai-create

# 出草案并直接落库
curl -X POST ... -d '{"prompt": "...", "dry_run": false}' \
  $BASE/open/v1/models/ai-create/commit
```

需要先在设置里指定「系统级 AI 模型」。草案会剔除幻觉上游（不在模型库里的）、
自动规避重名，等确认无误再落库。

---

## 5. 完整接口清单

### 渠道

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/open/v1/providers` | 渠道列表（密钥脱敏） |
| POST | `/open/v1/providers` | 新建或更新渠道 |
| GET | `/open/v1/providers/{id}` | 渠道详情 |
| PUT | `/open/v1/providers/{id}` | 更新渠道 |
| DELETE | `/open/v1/providers/{id}` | 删除渠道 |
| POST | `/open/v1/providers/test` | 探测连通性（可试未入库地址） |
| POST | `/open/v1/providers/{id}/test` | 探测某个已入库渠道 |
| POST | `/open/v1/providers/batch` | 批量启停/删除 |
| GET | `/open/v1/providers/health` | 渠道健康画像 |
| POST | `/open/v1/providers/reset` | 清除全部熔断 |
| POST | `/open/v1/providers/{id}/reset` | 清除单个渠道熔断 |

探测也可以试还没入库的地址：

```bash
curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"kind":"openai","base_url":"https://api.example.com","api_key":"sk-xxx"}' \
  $BASE/open/v1/providers/test
```

### 模型库

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/open/v1/catalog` | 模型库列表（上游模型候选） |
| POST | `/open/v1/catalog` | 手工登记一个上游模型 |
| GET | `/open/v1/catalog/{id}` | 条目详情 |
| PUT | `/open/v1/catalog/{id}` | 更新条目 |
| DELETE | `/open/v1/catalog/{id}` | 删除条目 |
| POST | `/open/v1/catalog/import` | 批量导入模型 |
| POST | `/open/v1/catalog/discover` | **探测渠道并入库（一步到位）** |

手工登记（无需探测）：

```bash
curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"provider_id":1,"model_id":"my-model-v1","capability":"chat","context_length":128000,"enabled":true}' \
  $BASE/open/v1/catalog
```

### 模型

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/open/v1/models` | 对外模型列表（`?all=1` 返回全量并附 usable 标记） |
| POST | `/open/v1/models` | 新建或更新模型 |
| GET | `/open/v1/models/{id}` | 模型详情 |
| PUT | `/open/v1/models/{id}` | 更新模型 |
| DELETE | `/open/v1/models/{id}` | 删除模型 |
| POST | `/open/v1/models/batch` | 批量启停/删除 |
| POST | `/open/v1/models/preset` | 按内置预设建模型 |
| POST | `/open/v1/models/aggregate` | **从模型库批量聚合建模** |
| POST | `/open/v1/models/ai-create` | 自然语言建模（返回草案） |
| POST | `/open/v1/models/ai-create/commit` | **自然语言建模并直接落库** |
| POST | `/open/v1/models/benchmark` | 模型压测 |

### 对外密钥

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/open/v1/keys` | 密钥列表（明文脱敏） |
| POST | `/open/v1/keys` | 新建密钥（响应返回一次明文） |
| PUT | `/open/v1/keys/{id}` | 更新密钥 |
| DELETE | `/open/v1/keys/{id}` | 删除密钥 |
| POST | `/open/v1/keys/batch` | 批量启停/删除 |

### 技能 / 任务 / 日志

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/open/v1/skills` | 技能列表 |
| POST | `/open/v1/skills` | 新建或更新技能 |
| POST | `/open/v1/skills/generate` | 用 AI 生成技能 |
| DELETE | `/open/v1/skills/{id}` | 删除技能 |
| GET | `/open/v1/tasks` | 视频任务列表 |
| DELETE | `/open/v1/tasks/{id}` | 删除任务记录 |
| GET | `/open/v1/logs` | 调用日志列表 |
| GET | `/open/v1/logs/{id}` | 日志详情 |
| DELETE | `/open/v1/logs` | 清空日志（`?days=N` 只清 N 天前的） |

### 统计 / 设置 / 备份 / 运维

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/open/v1/overview` | 概览 |
| GET | `/open/v1/stats` | 调用统计 |
| GET | `/open/v1/upstreams` | 上游健康画像 |
| GET | `/open/v1/settings` | 读取设置 |
| POST | `/open/v1/settings` | 保存设置 |
| GET | `/open/v1/setup` | 首配引导状态 |
| POST | `/open/v1/settings/public-url-check` | 校验对外链接可达 |
| GET | `/open/v1/backup` | 导出全量配置 |
| POST | `/open/v1/backup` | 导入全量配置 |
| POST | `/open/v1/selfcheck` | 立即自检巡检 |
| GET | `/open/v1/health/history` | 巡检历史 |
| POST | `/open/v1/notify/test` | 测试告警推送 |

### 令牌管理

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/open/v1/auth/status` | 开放 API 启用状态 |
| POST | `/open/v1/auth/tokens` | 生成新 Token（明文只返回一次） |
| DELETE | `/open/v1/auth/tokens/{hash}` | 吊销 Token |

---

## 6. 错误语义

统一 OpenAI 风格错误体：

```json
{"error": {"message": "模型名已存在：foo（要覆盖请加 allow_existing=true）", "type": "invalid_request_error", "code": 409}}
```

| 状态码 | type | 含义 |
|---|---|---|
| 400 | `invalid_request_error` | 参数错误 / 业务校验失败 |
| 401 | `open_api_disabled` | 开放 API 未配置 Token |
| 401 | `open_api_unauthorized` | Token 缺失或无效 |
| 404 | `invalid_request_error` | 资源不存在，或路径拼错 |
| 409 | `invalid_request_error` | 冲突（如模型重名） |
| 429 | `rate_limit_error` | 触发限流（/v1 接口） |

---

## 7. 典型脚本：一键接入新上游

```bash
#!/usr/bin/env bash
set -euo pipefail
BASE=http://127.0.0.1:8787
TOKEN=$RELAY_TOKEN          # 来自 RELAY_ADMIN_API_TOKENS
auth=(-H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json')

# 1. 探测预演：看看这个上游有什么模型（不写库）
curl -sS -X POST "${auth[@]}" -d '{
  "kind":"openai","base_url":"https://integrate.api.nvidia.com","api_key":"nvapi-xxx"
}' "$BASE/open/v1/providers/test" | jq '.results[].models[].id'

# 2. 一条龙接入
curl -sS -X POST "${auth[@]}" -d '{
  "provider":{"name":"NVIDIA NIM","kind":"openai",
              "base_urls":["https://integrate.api.nvidia.com"],
              "api_keys":["nvapi-xxx"]},
  "discover": true,
  "model": {"name":"nim-chat","capability":"chat","max_upstreams":8},
  "api_key": {"name":"app","rpm":60},
  "rollback_on_error": true
}' "$BASE/open/v1/provision" | jq '{committed, api_key}'

# 3. 拿新密钥直接调用
NEW_KEY=$(curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/open/v1/keys?reveal=1" \
          | jq -r '.[]|select(.name=="app")|.key')
curl -sS "$BASE/v1/chat/completions" \
  -H "Authorization: Bearer $NEW_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"nim-chat","messages":[{"role":"user","content":"hi"}]}' \
  | jq -r '.choices[0].message.content'
```

---

## 8. 安全建议

1. **Token 用环境变量注入**，不要写进代码库或 CI 明文变量
2. **定期轮换**：生成新 Token → 更新环境变量 → 吊销旧的
3. **别把 `?reveal=1` 的输出打进日志**
4. 开放 API 暴露的是**全站管理权**（能建渠道、能读上游密钥），只放在内网或用反代加一层 IP 白名单
5. 备份接口（`/open/v1/backup`）包含全部配置与上游密钥，导出文件按机密对待