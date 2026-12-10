# 接口文档

中转站有三套接口，彼此完全隔离：

| 前缀 | 用途 | 鉴权 |
| --- | --- | --- |
| `/v1/*` | 对外统一接口，给第三方客户端（ChatBox、NextChat、Cherry Studio、自写脚本等）调用 | 必须携带 `Authorization: Bearer sk-xxx` |
| `/api/*` | 面板管理接口，仅供自带的网页控制台使用 | 管理员密码（`X-Admin-Password` 头） |
| `/open/v1/*` | **开放管理 API**，把全部管理能力开放给脚本与 CI | 独立 API Token（`Authorization: Bearer`），默认脱敏 |

所有请求与响应均为 JSON（UTF-8）。流式对话使用 SSE。

> **需要用 API 建模、建模型库、批量操作吗？** 看 [OPEN_API.md](OPEN_API.md)——
> `/open/v1/*` 提供了渠道/模型/模型库/密钥/日志/设置的全套管理接口，
> 以及「探测入库 → 批量聚合 → 一键接入」三类组合式编排接口。
> 未配置 `RELAY_ADMIN_API_TOKENS` 时该族接口一律 401（fail-closed）。

---

## 一、对外接口 `/v1`

### 鉴权

三种写法任选其一，值都必须是面板里创建过的秘钥：

```
Authorization: Bearer sk-xxxxxxxx
x-api-key: sk-xxxxxxxx
?key=sk-xxxxxxxx
```

秘钥可以被限定「只能调用哪些模型」；调用未授权的模型返回 `403`。

错误统一返回：

```json
{
  "error": {
    "message": "人类可读的说明",
    "type": "invalid_request_error",
    "code": 401,
    "request_id": "req_b3004365eb41f4c36c6ecf7f"
  }
}
```

常见状态码：`400` 参数错误、`401` 秘钥无效、`403` 秘钥被停用/过期/无模型权限、`404` 模型不存在或未启用、`502` 上游出错。

### 请求 ID（request_id）

每个请求都会分配一个 `request_id`，三处保持同一个值：

- 响应头 `X-Request-Id`（成功与失败都有）
- 错误体的 `error.request_id`
- 服务端访问日志：`req_b300… GET /v1/bogus 404 15ms`

排查问题时把它贴给维护者，日志里 grep 这一串就能定位到唯一那次调用。
也可以在请求头自带 `X-Request-Id`（≤64 字符，仅字母数字与 `-_.:`），中继会沿用它，
便于和自己的网关/链路对齐。

### 上游失败的结构化字段

`5xx`（`type` 为 `upstream_error`）会把上游那套错误形状加工成统一信封，
原始信息不丢，但多了排障线索：

```json
{
  "error": {
    "message": "上游渠道异常（HTTP 500）：network request failed: system exception（可重试）",
    "type": "upstream_error",
    "code": 502,
    "request_id": "req_5d6f042b9b9d761214d0b24f",
    "upstream": {
      "status": 500,
      "code": -102,
      "request_id": "req_b98411c5-4d98-4bce-bd32-a34850a2d234",
      "retryable": true,
      "hint": "上游服务侧故障，通常重试或换渠道即可恢复",
      "body": "{\"code\":-102,\"message\":\"network request failed: system exception\"}"
    }
  }
}
```

| 字段 | 含义 |
|---|---|
| `upstream.status` | 上游真实 HTTP 状态码（传输层失败时没有该字段） |
| `upstream.code` | 上游自定义业务码（如 WorkBuddy 的 `-102` / `11140` / `4028`） |
| `upstream.request_id` | 上游自己的 request id，找上游对账时用 |
| `upstream.retryable` | 中继判断的重试建议（5xx / 429 / 网络层失败为 `true`） |
| `upstream.hint` | 按状态码给出的排障方向（鉴权、模型名、限流等） |
| `upstream.body` | 上游原始返回，超过 400 字符截断 |

---

### 1. 列出模型

```
GET /v1/models
```

响应：

```json
{
  "object": "list",
  "data": [
    { "id": "gpt-4o-mini", "object": "model", "created": 1758800000, "owned_by": "relay" }
  ]
}
```

只返回已启用、且当前秘钥有权调用的模型。

---

### 2. 文本对话

```
POST /v1/chat/completions
```

请求体沿用 OpenAI 规范，未知字段会被原样透传给上游：

```json
{
  "model": "gpt-4o-mini",
  "messages": [
    { "role": "system", "content": "你是一个简洁的助手" },
    { "role": "user", "content": "你好" }
  ],
  "temperature": 0.7,
  "stream": false
}
```

消息内容既可以是字符串，也可以是分段数组（用于图片理解）：

```json
{
  "role": "user",
  "content": [
    { "type": "text", "text": "这张图里是什么？" },
    { "type": "image_url", "image_url": { "url": "https://example.com/a.png" } }
  ]
}
```

非流式响应：

```json
{
  "id": "chatcmpl-xxx",
  "object": "chat.completion",
  "created": 1758800000,
  "model": "gpt-4o-mini",
  "choices": [
    {
      "index": 0,
      "message": { "role": "assistant", "content": "你好，有什么可以帮你？" },
      "finish_reason": "stop"
    }
  ],
  "usage": { "prompt_tokens": 12, "completion_tokens": 9, "total_tokens": 21 }
}
```

流式（`"stream": true`）返回 `text/event-stream`，每个分片：

```
data: {"id":"chatcmpl-xxx","object":"chat.completion.chunk","created":1758800000,"model":"gpt-4o-mini","choices":[{"index":0,"delta":{"role":"assistant"}}]}

data: {"id":"chatcmpl-xxx","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"你好"}}]}

data: {"id":"chatcmpl-xxx","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]
```

无论上游是 OpenAI、Gemini 还是 Anthropic，出去的格式都统一成这样，客户端只需实现一套解析。

**响应头时序**：`stream` 只接受 JSON 布尔值 `true`。前置校验通过后，源站立即写出 `200 + Content-Type: text/event-stream` 并 Flush，不依赖上游首个响应头或正文；上游长时间沉默时 1.2s 抢发首帧，错误通过流内 `data: {"error":...}` 事件返回。未传 `stream:true`（包括字符串 `"true"`）则走非流式，按 OpenAI 语义必须等完整 JSON 生成完才回包。若经第三方反代/内网穿透访问，边缘可能连响应头一起缓冲，需用直连 NAS 与外网域名做 `probe-wire.mjs` 对照，详见 `docs/TUNNEL.md`。

工具调用（function calling）同样按 OpenAI 格式透传与回传；流式下 `tool_calls` 的 `arguments` 已做分片拼接。

思考等级（可选）：请求体里带 `reasoning_effort` 即可，转运层会按渠道类型翻译成上游真正认识的参数。

```json
{ "model": "deepseek-v4.1-flash", "reasoning_effort": "high", "messages": [{ "role": "user", "content": "hi" }] }
```

支持的写法：`reasoning_effort`、`reasoning: {"effort": "high"}`、`reasoning: "high"`、
`thinking: {"type":"enabled","budget_tokens":N}`、`thinking_budget: N`、`enable_thinking: false`。
模型支持的档位用 `GET /v1/reasoning` 查；传入不支持的档位会被收敛到最近的一档，不会报错。

#### 结构化输出 `response_format`

`json_schema` / `json_object` 对**所有上游**生效，不再取决于上游自己认不认这个参数：

```json
{
  "model": "deepseek-v4.1-flash",
  "messages": [{ "role": "user", "content": "给我一个人的信息" }],
  "response_format": {
    "type": "json_schema",
    "json_schema": {
      "name": "person",
      "strict": true,
      "schema": {
        "type": "object",
        "properties": {
          "name": { "type": "string" },
          "age": { "type": "integer" }
        },
        "required": ["name", "age"],
        "additionalProperties": false
      }
    }
  }
}
```

也支持 `"response_format": {"type": "json_object"}`（只要求是 JSON 对象，不给 schema），
以及旧式字符串写法 `"response_format": "json_object"`（会自动规范化成对象）。

工作中的策略是**结果校验驱动降级**，不维护模型能力白名单：

1. 先按原生方式请求：OpenAI 系透传 `response_format`，Gemini 翻译成
   `generationConfig.responseMimeType` + `responseSchema`。原生支持的模型（constrained
   decoding）零额外开销。
2. 中继校验返回内容能否解析成 JSON、是否符合 schema（`type` / `properties` / `required` /
   `additionalProperties` / `enum` / `const` / `items`，含嵌套）。通过则把内容紧凑化后返回。
3. 校验不过 → 说明上游静默忽略了这个参数。中继剥离 `response_format`、把 schema 注入
   system 提示词，在同一上游重发一次并再校验；上游明确报「不支持 response_format」的 400
   也走这条路，不浪费一次故障转移。已探明不支持的 `(渠道, 上游)` 缓存 1 小时，后续直接降级。
4. 输出里的 markdown 代码围栏、前后解释文字会被自动剥掉再解析。

流式（`"stream": true`）下，中继会**先缓冲全部增量、校验通过后再下发**：正文作为一帧完整
JSON 发出，随后照常给 `finish_reason`、`usage` 和 `data: [DONE]`。reasoning 增量仍实时下发。
这样客户端拿到的仍是标准 SSE，但首字延迟会等到全文生成完——结构化输出本来就要等完整 JSON。

**局限**（别当成上游原生 constrained decoding 用）：

- 降级路径靠提示词约束，属于尽力而为，不是 100% 保证。降级后仍不合格时，内容原样返回并
  写一条 `[structured]` 告警日志，不会硬报错——调用方应自行再做一次解析/校验。
- 思考型模型（如 `hy3`）在 `max_tokens` 偏小时会把预算全花在 reasoning 上导致正文为空，
  此时同样拿不到合规 JSON。给足 `max_tokens`，或降低思考档位。
- JSON Schema 只校验常用子集；`$ref` / `oneOf` / `pattern` / `format` 等关键字不解析，
  遇到就放行。
- 降级重发会多消耗一次上游调用（缓存命中后首发即降级，不再重复消耗）。

---

### 3. 旧版补全

```
POST /v1/completions
```

`prompt` 会被包成一条 user 消息转给对话接口，便于老客户端接入：

```json
{ "model": "gpt-4o-mini", "prompt": "写一句诗", "max_tokens": 64 }
```

---

### 4. 文本向量

```
POST /v1/embeddings
```

```json
{ "model": "text-embedding-3-small", "input": "要向量化的文本" }
```

`input` 支持字符串或字符串数组。响应：

```json
{
  "object": "list",
  "model": "text-embedding-3-small",
  "data": [{ "object": "embedding", "index": 0, "embedding": [0.01, -0.02] }],
  "usage": { "prompt_tokens": 6, "total_tokens": 6 }
}
```

---

### 5. 图片生成

```
POST /v1/images/generations
```

```json
{
  "model": "flux-image",
  "prompt": "一只戴墨镜的柴犬，赛博朋克风格",
  "size": "1024x1024",
  "n": 1,
  "response_format": "url"
}
```

响应：

```json
{
  "created": 1758800000,
  "data": [
    { "url": "https://cdn.example.com/a.png" },
    { "b64_json": "iVBORw0KGgo..." }
  ]
}
```

上游直接给地址就返回 `url`，给 base64 就返回 `b64_json`。

---

#### 输入参考图（图生图 / 多图合成）

`/v1/images/generations` 支持传入参考图，字段名兼容 `image` / `images` / `image_url` / `input_image` / `reference_images`，也可以直接写 `extra_body.image`：

```json
{
  "model": "agnes-img",
  "prompt": "把物体改成橙色，保持原有构图",
  "size": "1024x768",
  "image": ["https://example.com/input.png"]
}
```

参考图可以是公共可访问的 URL，也可以是 `data:image/png;base64,...` 形式的 data URI。传一张即为图生图，传多张即为多图合成。

**接入 Agnes Image 2.1 Flash**

该模型有几条非标准约束，按下面配置即可开箱兼容：

| 约束 | 中转站里的做法 |
| --- | --- |
| `size` 必填，推荐 `1K` / `2K` / `3K` / `4K` 档位 | 在模型「默认参数」里填 `{"size": "2K", "ratio": "16:9"}` |
| `response_format` 禁止出现在请求体顶层 | 模型编辑里把「图片请求模式」设为 `extra_body` |
| 图生图必须放在 `extra_body.image` | 同上，设为 `extra_body` 后参考图会自动放进 `extra_body.image` |

`extra_body` 模式下，`response_format` 与参考图都会被合并进 `extra_body`；客户端自己传入的 `extra_body` 字段优先，不会被覆盖。
模板类渠道也能用参考图：`{{images}}` 是完整数组，`{{image}}` / `{{image_url}}` 取第一张。

### 6. 视频生成

视频是异步任务，分两步：先提交，再轮询。

**提交**

```
POST /v1/videos
```

```json
{
  "model": "veo-demo",
  "prompt": "海边日落，镜头缓慢推进",
  "image": "https://example.com/first-frame.png",
  "duration": 5,
  "size": "1280x720"
}
```

`prompt` 与 `image` 至少填一个：只填 `prompt` 是文生视频，带 `image` 是图生视频。其余未知字段原样透传。

需要更精细控制的上游（首尾帧、参考素材等），可以改用下面这组字段：

| 字段 | 说明 |
| --- | --- |
| `mode` | 生成方式，如 Agnes 的 `text` / `keyframe` / `reference`，留空按 `text` 处理 |
| `first_frame` / `last_frame` | 首帧、尾帧图片 URL（`image` 等同于 `first_frame`） |
| `images` | 参考图 URL 数组 |
| `audios` | 参考音频 URL 数组 |
| `aspect_ratio` | 画幅比例，如 `16:9` |
| `size` | 分辨率档位，如 `720P` |
| `duration` / `seconds` | 时长，数字与字符串两种写法都接受 |

这些字段最终如何下发由模型的「视频模板」决定，模板可用占位符见后文。

**接入 Agnes Video 2.5 Flash**

该模型有三处非标准约定，模型编辑页「视频预设」一键套用即可开箱兼容：

| 约定 | 中转站里的做法 |
| --- | --- |
| 查询端点是根路径 `/agnesapi`，不在 `/v1` 下 | 模板路径写 `{{base_root}}/agnesapi`，或直接写绝对 URL |
| `seconds` 必须是字符串 `"4"`–`"12"` | 模板里用 `{{duration_text}}`（`{{seconds}}` 同义） |
| 不同模式只接受对应参数，传空值会报错 | 模板开启 `omit_empty`，空串 / 空数组 / `null` 一律不下发 |

`size` 固定 `720P`、`reference` 模式参考图最多 5 张 / 音频最多 3 段，预设里都已按此配置。轮询频率可在「设置 → 视频轮询间隔」调整，官方建议 1–2 秒。

响应：

```json
{
  "id": "task_f39690e2b6f36f40e055b77f",
  "object": "video.generation",
  "model": "veo-demo",
  "status": "queued",
  "progress": 0,
  "created_at": "2026-09-25T20:31:43+08:00",
  "updated_at": "2026-09-25T20:31:43+08:00",
  "video_url": "",
  "error": ""
}
```

**轮询**

```
GET /v1/videos/{id}
```

```json
{
  "id": "task_f39690e2b6f36f40e055b77f",
  "object": "video.generation",
  "model": "veo-demo",
  "status": "succeeded",
  "progress": 100,
  "video_url": "https://cdn.example.com/out.mp4",
  "created_at": "2026-09-25T20:31:43+08:00",
  "updated_at": "2026-09-25T20:31:48+08:00",
  "error": ""
}
```

`status` 只会是四个值之一：`queued`（排队中）、`running`（生成中）、`succeeded`（成功）、`failed`（失败，`error` 里带原因）。

### 7. 视频任务管理

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/v1/videos` | 列出该秘钥可见的视频任务（最多 50 条） |
| GET | `/v1/videos/{id}` | 查询单个任务 |
| DELETE | `/v1/videos/{id}` | 删除（取消）本地任务记录 |
| GET | `/v1/videos/{id}/stream` | SSE 持续推送任务状态，直到结束或超时 30 分钟 |

`DELETE` 只删除本地记录；上游任务是否随之取消取决于该上游是否提供取消接口。

```bash
# 进度流：状态或进度变化时才推送一条 data，结束时推送 data: [DONE]
curl -N http://127.0.0.1:8787/v1/videos/task_xxxx/stream \
  -H "Authorization: Bearer sk-xxxxxxxx"
```

> 任务提交后由服务端后台定时向上游查询状态，客户端不必自己带上游凭据。

### 8. 技能列表与技能调用

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/v1/skills` | 返回启用的站内技能及其说明与参数定义 |

```json
{
  "object": "list",
  "data": [
    {
      "slug": "polish",
      "name": "文案润色",
      "description": "把口语化或生硬的表达改写成通顺、专业的书面中文。",
      "category": "文本",
      "capability": "chat",
      "params": [{ "key": "input", "label": "原文", "type": "textarea" }]
    }
  ],
  "usage": "在 /v1/chat/completions、/v1/images/generations、/v1/videos 里带上 skill=<slug> 与 skill_params={...} 即可套用"
}
```

调用时把 `skill` 与 `skill_params` 一并带上，服务端会先渲染模板再转发上游：

```bash
curl http://127.0.0.1:8787/v1/chat/completions \
  -H "Authorization: Bearer sk-xxxxxxxx" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o-mini",
    "skill": "translate",
    "skill_params": { "input": "Hello world", "target": "中文" }
  }'
```

- `skill_params` 里未填写的参数会回落到技能定义的默认值。
- 对话类请求中技能会生成一条 `user` 消息；图片与视频请求中会生成 `prompt`。
- `capability` 为 `image` / `video` 的技能请配合对应能力的模型使用。

### 9. 健康检查

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/healthz` | 返回 `{"status":"ok"}`，不需要鉴权，供部署探活 |

### 9.1 思考等级 `GET /v1/reasoning`

列出全部对外模型的思考能力，客户端据此决定是否显示档位选择器。

```bash
curl http://127.0.0.1:8787/v1/reasoning -H "Authorization: Bearer sk-xxxxxxxx"
```

```jsonc
{
  "levels": [
    { "id": "off", "label": "关闭思考", "rank": 0 },
    { "id": "minimal", "label": "最低（极短思考）", "rank": 1 },
    { "id": "low", "label": "低", "rank": 2 },
    { "id": "medium", "label": "中", "rank": 3 },
    { "id": "high", "label": "高（深度思考）", "rank": 4 }
  ],
  "models": [
    {
      "id": "deepseek-v4.1-flash",
      "reasoning": {
        "supported": true,
        "dialect": "reasoning_effort",
        "levels": ["off", "low", "medium", "high"],
        "default": "off",
        "granularity": "levels",
        "param": "reasoning_effort",
        "source": "DeepSeek V3/V4 认 reasoning_effort"
      }
    },
    { "id": "hy3", "reasoning": { "supported": true, "levels": ["high"], "default": "high", "always_on": true } },
    { "id": "kling-video-v3", "reasoning": null }
  ]
}
```

字段含义：

| 字段 | 说明 |
| --- | --- |
| `supported` | 该模型是否支持思考 |
| `levels` | 支持的档位，按强弱排序；`always_on` 时不会包含 `off` |
| `default` | 客户端没指定时实际使用的档位 |
| `granularity` | `levels` 真分档；`toggle` 只有开关，中间档会被当作「开」 |
| `always_on` | 思考恒开、关不掉，客户端应把选择器置灰 |
| `dialect` | 上游方言：`reasoning_effort` / `thinking_toggle` / `anthropic_thinking` / `gemini_thinking` |
| `source` | 识别依据（自动规则或「面板手动配置」），便于排查 |

设置方式见 [文本对话](#2-文本对话) 的「思考等级」一节；识别原理与覆盖方式见 README。

### 10. 自动模型 `auto`

把 `model` 填成 `auto`，服务端会先评估任务难度，再挑选档位匹配的文本模型。

```bash
curl http://127.0.0.1:8787/v1/chat/completions \
  -H "Authorization: Bearer sk-xxxxxxxx" \
  -H "Content-Type: application/json" \
  -d '{"model": "auto", "messages": [{"role": "user", "content": "你好"}]}'
```

难度打分维度：

| 维度 | 加分 |
| --- | --- |
| 输入长度 ≥ 100 / 400 / 1200 字 | +1 / +2 / +3 |
| 含图片 | +2 |
| 带 `tools`（函数调用） | +1 |
| 系统提示 ≥ 500 字 | +1 |
| 命中复杂关键词（重构、算法、证明、架构…） | +1，命中 3 个以上 +2 |

| 总分 | 档位 |
| --- | --- |
| 0 | `light` 轻量 |
| 1–2 | `standard` 标准 |
| ≥ 3 | `pro` 强力 |

模型档位在「模型」编辑里配置，留空时按上游模型名推断（`mini` / `flash` → 轻量，`pro` / `max` / `opus` → 强力）。
目标档位没有可用模型时会向相邻档位降级，最终回退到任意一个可用的文本模型。

面板调试台选中 `auto` 后，回复下方会显示实际选用的模型与打分理由。`GET /v1/models` 会把 `auto` 一并列出（带 `"auto": true`）。

挑选时还会检查上下文容量：同一档位内优先选择窗口装得下本次请求的模型；若都装不下，则退回窗口最大的那个，并在理由里说明。

**逐模型故障转移**：`auto` 拿到的是**一整串候选模型**（按档位优先、容量足够的靠前），调用时会依次尝试：

```
候选：A-Broken → B-Broken → C-Good
实际：A 失败 → B 失败 → C 成功，返回 C 的结果
```

只有全部候选都失败才会报错，错误信息是最后一次失败的原因。

切换的前提是**尚未向客户端下发任何内容**：一旦有 delta 发出就立即停止切换。所以：

- 非流式请求：客户端完全无感，只是响应慢一点
- 流式请求：如果首个模型在吐出任何内容前就失败，可以安全切换；如果已经开始输出正文，则不再切换（避免两个模型的内容拼在一起）

响应与日志里的 `model` 字段记录的是**最终命中的那个模型**，而 `requested` 保留客户端请求的 `auto`。

### 10.1 多协议输出：Anthropic Messages / Gemini

同一个对外模型除了 OpenAI 兼容接口，还能直接用 Anthropic 和 Gemini 的原生格式调用。三者共用同一套鉴权、模型解析、熔断、限流、缓存与日志，只是请求/响应形状不同。

**Anthropic Messages**：

```
POST /v1/messages
POST /v1beta/messages
x-api-key: sk-xxxxxxxx      # 也接受 Authorization: Bearer
anthropic-version: 2023-06-01   # 可选
```

请求体即标准 Anthropic Messages 格式（`system`、`messages`、`max_tokens`、`tools`、`tool_result`、`image` 块等）。`stream: true` 时返回 `event: message_start / content_block_start / content_block_delta / content_block_stop / message_delta / message_stop` 事件序列，不用 OpenAI 的 `[DONE]`。工具调用映射成 `tool_use` 内容块与 `input_json_delta` 增量。

**Gemini generateContent**：

```
POST /v1beta/models/{model}:generateContent?key=sk-xxxxxxxx
POST /v1beta/models/{model}:streamGenerateContent?alt=sse&key=sk-xxxxxxxx
POST /v1/models/{model}:generateContent
```

模型名从 URL 路径取。`contents` / `systemInstruction` / `generationConfig` / `tools.functionDeclarations` 会被翻译进统一链路；响应为 `candidates[].content.parts[]` 与 `usageMetadata`。流式用 `alt=sse` 或 `:streamGenerateContent`，每条 `data:` 是一个 Gemini 响应对象，没有 `[DONE]`。

两种协议的错误体也按各自规范返回（Anthropic `{"type":"error","error":{...}}`，Gemini `{"error":{"code":...,"message":...}}`）。面板调试台仍使用 OpenAI 格式，不受影响。

### 10.2 意图路由 `intent`

`auto` 按输入长度/关键词猜档位；`intent` 则用一个**小模型读每轮的新消息**，按「这句话想干什么」选模型。客户端把 `model` 填成 `intent` 即可：

```bash
curl http://127.0.0.1:8787/v1/chat/completions \
  -H "Authorization: Bearer sk-xxxxxxxx" \
  -H "Content-Type: application/json" \
  -d '{"model": "intent", "messages": [{"role": "user", "content": "帮我写个快速排序"}]}'
```

配置在「设置 → 通用 → 意图路由」（也可调用 `GET/POST /api/intent` 或 `/open/v1/intent`）：

| 字段 | 说明 |
| :-- | :-- |
| 启用 | 打开后才会在 `GET /v1/models` 暴露 `intent` |
| 判定模型 | 负责输出规则名的小快模型，默认 `auto` |
| 默认模型 | 未命中任何规则、或判定失败时使用，默认 `auto` |
| 规则 | 名称 + 用途描述 + 目标模型；目标也可留空并指定 `light/standard/pro` 档位（经 auto 选该档） |
| 新消息截取长度 | 默认 1200 字，只把最后一条用户消息送给判定模型，省 token |

判定模型只需输出规则名，服务端不区分大小写与空白。规则可以嵌套 `auto`：先按意图选中 `auto`，再由 auto 按难度选具体模型。**任何判定失败（超时、输出不认识、目标不可用）都会回退到默认模型**，不会让用户的请求失败。

判定本身也是一次真实上游调用，会单独留一条「意图路由判定」日志；调试台选中 `intent` 时回复下方会显示命中的规则、目标模型与理由。`POST /api/intent/resolve` 可以只做判定不执行目标，方便调规则。

### 上下文长度与容量规划

**自动获取**：探测渠道时，服务端会从上游 `/v1/models` 的返回里读取上下文窗口并写入模型库，识别 `context_length`、`context_window`、`max_input_tokens`、`inputTokenLimit`、`max_tokens` 等字段，以及 `top_provider` / `model_info` 这类嵌套结构。模型库页面可以直接看到并手工修正。**输入/输出模态**同样自动探测：上游条目自带官方标注时优先采用（OpenRouter 的 `architecture.input_modalities`、顶层 `input_modalities`、老式 `modality: "text+image->text"` 字符串均可识别），没有标注才按模型名推断；标注随探测结果入库，建模（WB 聚合建模、一键建模）时自动填充到上游输入模态，视觉/音频上游无需再手工声明。

**生效顺序**：模型编辑里的「上下文窗口」→ 模型库探测值 → 按上游模型名推断（已覆盖 Gemini、Claude、GPT、Qwen、DeepSeek、Llama 等常见系列）。

**调用前校验**：`/v1/chat/completions` 会先估算输入 token（CJK 按 1 字 1 token、其余按 4 字符 1 token，图片、工具调用、工具定义与 `response_format` schema 等透传参数同样计入），再与窗口对比。处理方式由「设置 → 上下文超限策略」决定：

| 策略 | 行为 |
| --- | --- |
| `reject`（默认） | 超出时直接返回 `400 context_length_exceeded`，错误信息写明估算用量与可用预算 |
| `truncate` | 自动裁剪最早的历史，必要时压缩超长单条；裁剪/压缩情况会记入日志预览 |
| `off` | 不做校验，完全交给上游判断 |

可用输入预算为「窗口 × 安全系数」（默认 90%），其余留给输出与估算误差，安全系数可在设置里调整。窗口未知（探测不到且无法推断）时不作拦截，仅记录估算结果。

#### `truncate` 策略的处理顺序

1. **按组裁剪历史**：从最早的非系统消息开始逐条移除，保留 `system` / `developer` 与最近对话。带 `tool_calls` 的 assistant 与它发起的所有 `tool` 结果按 `tool_call id` 视为一组一起删除，避免留下会让上游直接报错的孤儿消息。
2. **压缩超长单条**：如果裁到只剩一条非系统消息仍超预算（典型场景：整篇文档 / 整个代码库塞进一条 `user` 消息），会对该条纯文本做「保留开头 60% + 结尾 40%、中段插入省略标记」的压缩，尽量不丢掉当前问题本身。含图片、工具调用或思考内容的消息不压缩，以免悄悄破坏结构化语义。
3. **复查预算**：裁剪/压缩后重新核对估算用量，仍装不下就返回 `400 context_length_exceeded`，并在错误信息里报告「已尝试自动裁剪后仍需约 N tokens」。不会带着明显超限的请求去撞上游 400。
4. **同步到所有协议**：裁剪结果会同时写回结构化消息与原始请求体的 `messages`，因此 OpenAI 兼容、Anthropic、Gemini 各条上游路径都生效；回写时保留客户端原始的 `reasoning_content`、`name` 等未建模字段。原请求对象不被修改，多上游故障转移与 `auto` 复用同一份输入时不会累积裁剪。

裁剪采用增量 token 账本（预计算每条消息开销，删除时只做减法、最后一次性收集），几千条历史的容量规划仍是线性时间。

**局限**：token 数是启发式估算而非真实 tokenizer，不同模型误差不同；安全系数留出的余量就是为了吸收它。压缩是有损的，被省略的中段内容上游看不到；若业务依赖全文，请改用 `reject` 并在客户端自行分段或摘要。

`GET /v1/models` 在已知时会附带 `context_length`，便于客户端自行规划请求长度。

### 流式输出说明

- `/v1/chat/completions` 的 `stream=true` 与 `/v1/videos/{id}/stream` 都是 SSE。
- 服务端默认把上游的长文本**拆成小段匀速下发**，避免整段突然跳出；速率由 `RELAY_STREAM_RATE`（字符/秒，默认 120）控制，`RELAY_STREAM_SMOOTH=0` 可关闭。
- 长时间无输出时会定期发送 `: keep-alive` 注释行，间隔由 `RELAY_SSE_HEARTBEAT`（秒，默认 15）控制。
- **首发帧不等上游**：上游超过 1.2 秒没吐字（排队、深度思考）时，中转站先补一个只含 `role` 的数据帧，再继续等上游。
  这样做是因为 `: keep-alive` 是 SSE 注释行，绝大多数客户端库只统计 `data:` 行——几十秒收不到数据帧就会被判定挂起，
  然后在客户端自身的超时（常见 55~60 秒）后断开，服务端只能记下一句 `context canceled`。
  有了这个首发帧，`TTFB` 从「上游想多久就多久」变成固定 1.2 秒以内，中间代理也不会再因为空闲断开连接。
- 上游若在首发帧之后才失败，错误以流内 `data: {"error":{...}}` 的形式下发（HTTP 状态已是 200，无法再改）。

#### 大 max_tokens + 长输出的两个坑

1. **思考会吃掉 max_tokens**。OpenAI 兼容上游的 `reasoning_content` 与正文共用同一个 `max_tokens` 预算：
   实测 `gpt-oss-20b`（NVIDIA NIM）在 `reasoning_effort=high` 下把 8000 额度全用在思考上，
   最终 `finish_reason=length` 而正文为空。要长正文就调大 `max_tokens`，或把思考档位降下来。
2. **上游首字节延迟极不稳定**。同一模型同一参数，实测从 1.5 秒到 212 秒都出现过（排队 / 思考深度）。
   客户端请把超时放到 5 分钟以上，并优先用流式（首发帧 1.2 秒内必达，期间有心跳续命）。

#### 长输出保障：思考降档重试

针对上面第 1 条坑，非流式请求有一个自动兜底（`reasoning_fallback`，默认开启，
面板「运行参数 → 长输出保障」可关）：当响应同时满足

- 正文为空、没有工具调用
- 有思考内容
- `finish_reason=length`

时，中转站会**按档位阶梯往下退一档**（high→medium→low→minimal→off，只在该模型支持的档位里找），
然后重试一次。重试拿到正文就用重试结果；重试失败或仍为空，则**沿用原响应**，
不会因为重试失败就把一个本该成功的请求变成 502。

触发与跳过条件：

| 场景 | 行为 |
|---|---|
| 非流式 + 满足上述三条 | 降一档重试一次 |
| 开关关闭 | 不重试，原样返回 |
| 流式 | **不重试**——思考内容早已推给客户端，重试只会收到两份矛盾的数据 |
| `auto` 模式 | 不重试——说不清该降哪个模型的档 |
| 恒开思考的模型（r1 / qwq / kimi-k2-thinking 等） | 不重试——档位表只有一档，没有下降空间 |
| 有正文 / 没思考 / `finish_reason` 不是 `length` | 不重试 |

调试元信息里会带 `reasoning_fallback: true` 标记这次响应来自降档重试，
日志里则是 `降档 high→medium 重试一次`，方便审计「为什么和上次结果不一样」。

代价：触发时会多一次上游调用。但触发条件本身就是「原响应等于没用」，
所以没有更坏的结果。


---

### 11. 语音合成

`POST /v1/audio/speech` 把文本转成语音，响应是**音频字节流**而不是 JSON。

```json
{
  "model": "tts-1",
  "input": "你好，欢迎使用模型中转站。",
  "voice": "alloy",
  "response_format": "mp3",
  "speed": 1.0
}
```

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `model` | 是 | 对外模型名，能力需为「语音合成」 |
| `input` | 是 | 要合成的文本 |
| `voice` | 否 | 音色名，各家不同；固定用一个音色时建议写进模型「默认参数」 |
| `response_format` | 否 | `mp3` / `wav` / `opus` / `aac` / `flac` / `pcm` |
| `speed` | 否 | 语速倍率 |

其余字段原样透传给上游；模型的「默认参数」会自动补齐未传的项（例如统一的音色）。

响应体就是音频，`Content-Type` 取自上游（默认 `audio/mpeg`）。上游报错时返回 JSON 错误，并自动切换到下一个上游。

```bash
curl -s http://127.0.0.1:8080/v1/audio/speech \
  -H "Authorization: Bearer sk-xxx" \
  -H "Content-Type: application/json" \
  -d '{"model":"tts-1","input":"你好","voice":"alloy"}' \
  -o hello.mp3
```

### 12. 语音识别

`POST /v1/audio/transcriptions` 把音频转成文字，请求体是 `multipart/form-data`。

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `file` | 是 | 音频文件，常见格式均可，单个文件上限 64MB |
| `model` | 是 | 对外模型名，能力需为「语音识别」 |
| `language` | 否 | 语言代码，如 `zh`、`en`，留空由上游自动识别 |
| `prompt` | 否 | 提示上下文，可提升专有名词的准确率 |
| `response_format` | 否 | `json` / `text` / `verbose_json` 等 |

除 `file` 与 `model` 外的字段原样转发（`model` 会被换成本次命中的上游模型名）。返回上游的完整响应，通常是 `{"text": "..."}`；`verbose_json` 模式下还会带分段与时长。

```bash
curl -s http://127.0.0.1:8080/v1/audio/transcriptions \
  -H "Authorization: Bearer sk-xxx" \
  -F "file=@meeting.mp3" \
  -F "model=whisper-1" \
  -F "language=zh"
```

> 语音能力目前由 OpenAI 兼容渠道提供（OpenAI、Groq、SiliconFlow、智谱等都有兼容端点，渠道类型选「OpenAI 兼容」即可）。Gemini、Anthropic 原生协议与模板渠道暂不支持，命中时会返回「该渠道不支持此能力」。

## 二、面板接口 `/api`

供网页控制台使用，无鉴权。

### 元信息与概览

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/meta` | 返回渠道类型、能力类型、调度策略、视频模板预设与全部设置项 |
| GET | `/api/overview` | 概览统计、近 14 天调用趋势、最近 8 条日志、最近 5 个视频任务 |
| GET | `/api/setup` | 首次进入的引导状态：内置渠道与模型、是否还缺 API Key、访问秘钥数量 |
| POST | `/api/setup` | 提交引导：写入内置渠道的 API Key，可选顺带生成访问秘钥 |

`/api/setup` 服务于面板首次进入的引导：部署时会把内置的免费模型（「智谱 GLM」渠道 + 6 个免费模型）直接写入数据库，这个接口返回它们目前的就绪情况。提交时可以带 `api_key` 写入内置渠道的密钥，带 `create_access_key` 顺带生成一个访问秘钥（明文只在本次响应里返回，之后列表只显示掩码）。

```json
{
  "seeded": true,
  "provider_id": 1,
  "provider_name": "智谱 GLM",
  "provider_kind": "zhipu",
  "models": ["GLM-4.7-Flash", "GLM-4.6V-Flash", "CogView-3-Flash"],
  "needs_key": true,
  "signup_url": "https://open.bigmodel.cn/usercenter/apikeys",
  "access_keys": 0
}
```

内置渠道与模型只播种一次：用户删掉某个内置模型后，重启不会把它塞回来（标记写在 `settings` 里，与模型本身的存亡无关）。想恢复就删掉数据目录重新部署，或到「模型」页用内置预设重新导入。

`/api/overview` 响应形状：

```json
{
  "stats": {
    "providers": 4, "models": 8, "keys": 2, "skills": 10,
    "today_calls": 14, "total_calls": 14, "success_rate": 100,
    "avg_latency_ms": 1.14, "prompt_tokens": 75, "completion_tokens": 49, "failed_calls": 0
  },
  "daily": [{ "date": "2026-09-25", "total": 14, "failed": 0 }],
  "recent_logs": [],
  "recent_tasks": []
}
```

`/api/meta` 中的 `video_presets` 是可直接套用的视频模板预设，每项形如：

```json
{
  "name": "通用任务式（提交返回 task_id）",
  "description": "适用于「POST 提交返回任务 ID，再 GET 查询」的绝大多数视频接口。",
  "capability": "video",
  "video": { "method": "POST", "path": "...", "body": {}, "response": {} },
  "video_query": { "method": "GET", "path": "...", "response": {} }
}
```

---

### 渠道 providers

一个渠道 = 一个上游供应商，可以填多个入口地址与多个密钥。

**接入智谱 GLM**

渠道类型选「智谱 GLM」，入口地址留空即用官方端点，也可以只填域名（会自动补全为 `/api/paas/v4`）：

| 填写方式 | 最终端点 |
| --- | --- |
| 留空 | `https://open.bigmodel.cn/api/paas/v4` |
| `open.bigmodel.cn` | `https://open.bigmodel.cn/api/paas/v4` |
| `https://open.bigmodel.cn/api/paas/v4` | 原样使用，不会再补 `/v1` |

密钥填开放平台的 API Key，鉴权走 `Authorization: Bearer`。模型编辑里的上游模型名填 `glm-4.7-flash`（官方 200K 上下文，会自动推断出来）。

GLM 的思考模式由顶层 `thinking` 参数控制，中转站原样透传，写进模型的「默认参数」即可全局生效：

```json
{ "thinking": { "type": "enabled" } }
```

流式返回的 `delta.reasoning_content` 会被归一化成 OpenAI 的 `reasoning_content`，调试台可以直接看到思考过程。

### 多上游与模态路由

一个对外模型可以绑定**同一个渠道下的多个上游模型**，例如把 GLM 平台的文本模型与视觉模型挂在同一个对外模型上：

```json
{
  "name": "GLM-Auto",
  "capability": "chat",
  "inputs": [
    { "provider_id": 1, "upstream_name": "glm-4.7-flash", "input_modalities": ["text"] },
    { "provider_id": 1, "upstream_name": "glm-4.6v-flash", "input_modalities": ["text", "image"] }
  ]
}
```

运行时行为：

| 场景 | 结果 |
| --- | --- |
| 纯文本请求 | 命中第一个（`glm-4.7-flash`） |
| 消息里带图片 | 自动跳过不支持读图的模型，改走 `glm-4.6v-flash` |
| 命中的上游报错 | 自动切到列表里的下一个上游模型 |
| 列表内全部失败 | 再按渠道绑定顺序切到其他渠道 |

`input_modalities` / `output_modalities` 留空时会按上游模型名自动推断（`-v` / `4.6v` → 能读图，`vision` → 视觉，`cogview` → 出图，`cogvideox` → 出视频）。探测渠道时也会把推断结果写入模型库，可在面板里查看与修正。

模态取值：`text`、`image`、`video`、`file`、`audio`。

### 调试台：指定上游

面板调试台的请求体支持两个额外字段，用于把本次调用钉到指定上游：

| 字段 | 说明 |
| --- | --- |
| `provider_id` | 只走这个渠道，失败不再切到其它渠道 |
| `upstream_name` | 只走这个上游模型名 |

可以只给 `provider_id`（钉住渠道，保留该渠道下的全部上游），也可以两个都给（精确到某一条）。钉住之后不再自动切换，因此拿到的就是目标上游真实的报错，便于定位问题。

指定的组合即使不在模型配置里也允许尝试，方便调试尚未登记的上游。

```json
{
  "model": "Pin-Test",
  "messages": [{ "role": "user", "content": "你好" }],
  "provider_id": 1,
  "upstream_name": "broken-model"
}
```

这两个字段**只对面板调试台生效**：对外 `/v1` 接口即使传了也会被忽略并从请求体中摘除，客户端无法借此绕过模型配置。调试台选好上游后，界面会提示"只走这一个上游，失败不再切换"。

### 内置免费模型

模型页的「内置模型」按钮提供 6 个智谱 GLM 免费模型，选好渠道即可一键创建，参数（上游模型名、能力、模态、上下文、视频模板）全部自动配好：

| 模型 | 输入 → 输出 | 说明 |
| --- | --- | --- |
| GLM-4.7-Flash | 文本 → 文本 | 200K 上下文，默认开启深度思考 |
| GLM-4.6V-Flash | 文本/图/视频/文档 → 文本 | 128K 上下文 |
| GLM-4V-Flash | 文本/图 → 文本 | 图像理解 |
| GLM-4.1V-Thinking-Flash | 文本/图/视频/文档 → 文本 | 视觉推理 |
| CogView-3-Flash | 文本 → 图片 | 文生图 |
| CogVideoX-Flash | 文本/图 → 视频 | 文生视频 / 图生视频 |

使用前提是先在「渠道」里创建一个「智谱 GLM」类型的渠道并填入 API Key。CogVideoX 的提交与查询模板（`/videos/generations` + `/async-result/{id}`）会随预设自动写入。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/providers` | 列出全部渠道 |
| POST | `/api/providers` | 新建 |
| PUT | `/api/providers/{id}` | 更新 |
| DELETE | `/api/providers/{id}` | 删除（其下模型一并删除） |
| POST | `/api/providers/test` | 连通性探测 |

渠道对象：

```json
{
  "id": 1,
  "name": "主力中转",
  "kind": "openai",
  "base_urls": ["https://api.example.com/v1", "https://backup.example.com/v1"],
  "api_keys": ["sk-aaa", "sk-bbb"],
  "headers": { "X-Custom": "1" },
  "strategy": "round_robin",
  "timeout_sec": 600,
  "enabled": true,
  "remark": ""
}
```

- `kind`

  | 值 | 含义 |
  | --- | --- |
  | `openai` | OpenAI 兼容协议（`/v1/chat/completions` 等），覆盖绝大多数中转商 |
  | `gemini` | Google Gemini 原生 `generateContent`，密钥走 `x-goog-api-key` |
  | `anthropic` | Anthropic 原生 Messages，密钥走 `x-api-key` |
  | `template` | 自定义模板，手填请求体与响应取值路径，可接任意 HTTP 上游 |

- `strategy`：`round_robin` 轮询 / `random` 随机 / `failover` 主备。
  实际调用组合是「入口地址 × 密钥」的笛卡尔积，按策略排序后依次尝试，某个组合失败自动换下一个。

- `base_urls` 只填域名时，OpenAI 类型会自动补 `/v1`。

**探测**

```json
// 请求（id 与 base_url 二选一即可）
{ "id": 1 }
{ "kind": "openai", "base_url": "https://api.example.com/v1", "api_key": "sk-aaa" }
```

```json
{
  "results": [
    {
      "url": "https://api.example.com/v1",
      "ok": true,
      "status": 200,
      "latency_ms": 240,
      "detail": "连通正常，发现 3 个可用模型",
      "models": [
        { "id": "dall-e-3", "capability": "image", "hint": "名称含图片关键词" },
        { "id": "gpt-4o-mini", "capability": "chat", "hint": "未识别到特征，默认按对话处理" },
        { "id": "text-embedding-3-small", "capability": "embedding", "hint": "名称含向量化关键词" }
      ]
    }
  ]
}
```

`models` 是探测到的模型清单，每个条目含推断出的 `capability`（`chat` / `image` / `video` / `embedding`，空表示未识别）与推断依据 `hint`：

- 优先采信上游声明的字段：`capability` / `type` / `model_type`，或 Gemini 的 `supportedGenerationMethods`
- 其次按模型名特征判断：`embed` → 向量；`veo` / `kling` / `video` → 视频；`dall-e` / `flux` / `image` → 图片
- 音频、审核、重排类模型（`whisper` / `tts` / `moderation` / `rerank`）标记为空能力，导入时默认不勾选
- 其余默认按 `chat` 处理

面板可在探测结果里直接勾选并批量导入为对外模型（同名模型会自动跳过）。

---

### 模型库 catalog

模型库保存从渠道探测到（或手工登记）的上游模型，**仅作为配置候选，不直接对外开放**。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/catalog?provider_id=1&capability=chat` | 列出条目（含 `used_by` 引用计数） |
| POST | `/api/catalog` | 手动登记（`provider_id` + `model_id` + `capability`） |
| PUT | `/api/catalog/{id}` | 更新 |
| DELETE | `/api/catalog/{id}` | 移除 |
| POST | `/api/catalog/import` | 批量导入探测结果 |

```json
// POST /api/catalog/import
{ "provider_id": 1, "models": [{ "model_id": "gpt-4o-mini", "capability": "chat" }] }
// -> { "created": 1, "updated": 0 }
```

导入按「渠道 + 模型名」去重，重复导入只更新能力与时间；导入的条目默认可用。

### 模型 models

一个模型 = 对外的模型名，可以指向一个或多个渠道下的真实上游模型名。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/models` | 列出全部模型（含 `provider_name`、`provider_kind`、`provider_ids`） |
| POST | `/api/models` | 新建 |
| PUT | `/api/models/{id}` | 更新 |
| DELETE | `/api/models/{id}` | 删除 |

```json
{
  "provider_id": 1,
  "provider_ids": [1, 2],
  "inputs": [
    { "provider_id": 1, "upstream_name": "gpt-4o-mini" },
    { "provider_id": 2, "upstream_name": "gpt-4o-mini" }
  ],
  "name": "gpt-4o-mini",
  "upstream_name": "gpt-4o-mini",
  "capability": "chat",
  "config": {
    "system_prompt": "",
    "route_strategy": "failover",
    "tier": "standard",
    "defaults": { "temperature": 0.7 }
  },
  "enabled": true
}
```

- `name` 是客户端填的模型名，`upstream_name` 是发给上游的真实名字。两者解耦，因此同一个上游模型可以暴露成多个不同默认参数的对外模型。
- `inputs` 是上游列表（渠道 + 该渠道下的上游模型名），按顺序尝试、失败自动切换；`provider_ids` / `provider_id` 由它推导，兼容旧数据。
- `config.tier` 是模型档位（`light` / `standard` / `pro`），供 `auto` 自动模型挑选，留空按上游模型名推断。
- `capability`：`chat` 文本 / `image` 图片 / `video` 视频 / `embedding` 向量。
- `defaults` 里的键值会合并进上游请求体，可用来固定温度、`max_tokens`、`top_p` 等；客户端显式传入的同名参数优先。
- `route_strategy`：绑定多个渠道时的调度方式，`failover`（默认，按 `provider_ids` 顺序逐个尝试）/ `round_robin` / `random`。每次调用先按该策略排列渠道，再在渠道内按渠道自身的策略排列「入口 × 密钥」；全部失败才返回错误，流式响应一旦开始下发就不再切换。

**模板类模型的额外配置**

当渠道是 `template`，或能力是 `video` 时，需要在 `config` 里补上模板：

```json
{
  "config": {
    "chat": {
      "method": "POST",
      "path": "/chat/completions",
      "headers": { "Authorization": "Bearer {{key}}" },
      "query": {},
      "body": { "model": "{{upstream_model}}", "messages": "{{messages}}" },
      "response": { "content": "choices[0].message.content", "error": "error.message" }
    },
    "video": { "method": "POST", "path": "/videos", "body": {}, "response": {} },
    "video_query": { "method": "GET", "path": "/videos/{{task_id}}", "response": {} }
  }
}
```

占位符（写在整个字段位置时保留原始类型，写在字符串中间时做文本替换）：

| 占位符 | 含义 |
| --- | --- |
| `{{prompt}}` / `{{input}}` | 用户提示词 |
| `{{messages}}` | 完整的消息数组（仅对话） |
| `{{system}}` | system 提示词 |
| `{{image}}` / `{{image_url}}` | 图片地址或 data URL |
| `{{model}}` / `{{upstream_model}}` | 上游模型名 |
| `{{key}}` | 当前渠道密钥 |
| `{{size}}` / `{{n}}` / `{{duration}}` | 尺寸、张数、时长（数字形式） |
| `{{duration_text}}` / `{{seconds}}` | 时长的字符串形式，供要求字符串秒数的上游使用 |
| `{{base_root}}` | 入口地址去掉 `/v1` 等版本后缀后的根地址 |
| `{{mode}}` | 生成方式（如 `text` / `keyframe` / `reference`） |
| `{{first_frame}}` / `{{last_frame}}` | 首帧、尾帧图片地址 |
| `{{images}}` / `{{audios}}` | 参考图、参考音频的数组 |
| `{{aspect_ratio}}` | 画幅比例 |
| `{{task_id}}` | 上游视频任务 ID（仅查询模板） |

`response` 是从上游响应里取值的 JSON 路径，支持 `data.outputs[0].url` 这样的写法：

| 字段 | 用途 |
| --- | --- |
| `task_id` | 上游任务 ID |
| `status` | 任务状态 |
| `progress` | 进度百分比 |
| `video_url` | 视频地址 |
| `image_url` | 图片地址 |
| `content` | 文本内容（仅对话） |
| `error` | 错误信息 |
| `status_map` | 状态值映射，如 `{"processing": "running"}` |
| `success_value` / `pending_value` / `failed_value` | 未命中映射表时的兜底判定 |

状态值会被统一归一化成 `queued` / `running` / `succeeded` / `failed`，常见别名（`processing`、`completed`、`done`、`error`…）已内置识别。

**关于模板路径**：`path` 默认拼在渠道入口地址之后；若渲染结果以 `http://` 或 `https://` 开头，则视为绝对地址直接使用。配合 `{{base_root}}`，即可对接「创建与查询不在同一路径前缀」的上游。

**关于 `omit_empty`**：模板设置 `"omit_empty": true` 后，渲染出的请求体会剔除值为空串、空数组与 `null` 的字段，适合「不同模式只接受对应参数、传空值会被判错」的上游。

### 对外秘钥 keys

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/keys` | 列出全部秘钥 |
| POST | `/api/keys` | 新建（`key` 留空则自动生成 `sk-` + 48 位十六进制） |
| PUT | `/api/keys/{id}` | 更新（不会改动已有的 `key` 值） |
| DELETE | `/api/keys/{id}` | 删除 |

```json
{
  "name": "给手机上的 ChatBox 用",
  "models": ["gpt-4o-mini", "claude-sonnet"],
  "enabled": true,
  "expires_at": "2027-01-01",
  "remark": ""
}
```

- `models` 为空数组表示不限制，可以用 `["*"]` 显式表示全部。
- `expires_at` 支持 `2027-01-01`、`2027-01-01 08:00:00` 或 RFC3339；留空表示永不过期。
- 响应中的 `last_used_at` 由服务端自动维护。

---

### 站内技能 skills

技能是一段带参数的提示词模板，可在调试台里一键套用。软件预置 10 个，可自行增删改。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/skills` | 列出全部技能 |
| POST | `/api/skills` | 新建 |
| PUT | `/api/skills/{id}` | 更新 |
| DELETE | `/api/skills/{id}` | 删除（预置技能不可删除） |

```json
{
  "slug": "polish",
  "name": "文案润色",
  "description": "把口语化表达改写成更专业的书面语",
  "category": "写作",
  "icon": "wand",
  "capability": "chat",
  "prompt": "请把下面的内容改写成{{tone}}的书面表达：\n\n{{text}}",
  "params": [
    { "key": "text", "label": "原始内容", "type": "textarea" },
    { "key": "tone", "label": "语气", "type": "select", "default": "专业", "options": ["专业", "亲切", "简洁"] }
  ],
  "enabled": true,
  "sort_order": 0
}
```

`prompt` 里的 `{{参数名}}` 会被替换成实际取值；参数未填写时回落到 `default`。
`capability` 决定套用后写进哪个字段：`image` / `video` 写入 `prompt`，`chat` 写入 `messages`。

---

### 调试台 playground

在网页里直接试用模型，不需要创建秘钥。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/api/playground/chat` | 对话，请求体与 `/v1/chat/completions` 一致，可加 `stream` |
| POST | `/api/playground/image` | 图片，请求体与 `/v1/images/generations` 一致 |
| POST | `/api/playground/video` | 视频，请求体与 `/v1/videos` 一致 |
| POST | `/api/playground/speech` | 语音合成，请求体与 `/v1/audio/speech` 一致，直接返回音频流 |
| POST | `/api/playground/transcriptions` | 语音识别，multipart 上传，字段与 `/v1/audio/transcriptions` 一致 |

可选加两个字段套用技能：

```json
{
  "model": "gpt-4o-mini",
  "skill": "polish",
  "skill_params": { "text": "把这个句子改好一点", "tone": "简洁" },
  "messages": [{ "role": "user", "content": "占位" }]
}
```

---

### 连接器生成 connectors

用系统级 AI 把一段模糊的接口说明翻译成可用的模板配置，省去手写 JSON 路径。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/api/connectors/generate` | 生成模板草案 |
| POST | `/api/connectors/try` | 用草案真实打一次上游，验证是否配对 |

生成：

```json
{
  "description": "提交返回 task_id，查询接口用 GET /v1/video/status?id=xxx，返回的 data.video 是地址",
  "base_url": "https://api.example.com/v1",
  "sample_request": "curl -X POST ... ",
  "sample_response": "{\"task_id\":\"abc\"}",
  "capability": "video"
}
```

```json
{
  "draft": { "spec": {}, "video_query": {}, "upstream_name": "", "notes": "" },
  "raw_reply": "AI 的原始回复，解析失败时供人工修正",
  "system_model": "gpt-4o-mini"
}
```

试用：

```json
{
  "provider_id": 1,
  "upstream_name": "veo-3",
  "prompt": "海边日落",
  "duration": 5,
  "size": "1280x720",
  "spec": { "method": "POST", "path": "/videos", "body": {}, "response": {} }
}
```

```json
{ "ok": true, "response": { "task_id": "abc123" } }
```

`ok` 为 `false` 时 `error` 里带失败原因。

---

### 运维与备份

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/providers/health` | 各渠道的熔断状态（`open` / `fails` / `remain_sec`） |
| GET | `/api/keys/blocked` | 密钥级冷却快照：哪条渠道的哪把 key 在冷却、原因与剩余时间 |
| POST | `/api/providers/{id}/reset` | 手动恢复某个渠道：清熔断 + 密钥冷却 + 自动禁用标记 |
| POST | `/api/providers/reset` | 清除全部渠道的熔断状态 |

渠道有两种「摘出路由」的持久状态，面板上都会显示徽章：

| 状态 | 触发条件 | 恢复方式 |
| --- | --- | --- |
| 自动禁用（`auto_ban`） | 凭据失效（401 / Invalid API key）、额度耗尽（`insufficient_quota` 等） | 巡检探通自动解除，或点「恢复」；换上新的密钥/请求头保存也会自动解除 |
| 自动锁定（4028） | WorkBuddy 渠道风控窗口 | 锁定期满惰性解除 |

自动禁用可通过设置项 `auto_disable`（on/off，默认 on）关闭；关闭后只保留熔断的临时冷却。
错误响应状态码按性质映射：请求不合法透传 400/422、限流透传 429 并带 `Retry-After`，
上游鉴权/服务故障统一 502（避免客户端误判自己的 `sk-` 失效），渠道全不可用返回 503。
| GET | `/api/stats?days=7` | 用量报表：`by_model` / `by_provider` / `by_day` |
| GET | `/api/backup` | 导出全部配置（JSON 下载） |
| POST | `/api/backup` | 合并导入配置：同名渠道 / 模型 / 秘钥 / 技能会被更新，不删除现有数据 |
| GET | `/metrics` | Prometheus 文本格式指标（无需鉴权） |

熔断由环境变量 `RELAY_BREAKER_FAILS`（默认 5）与 `RELAY_BREAKER_COOLDOWN`（默认 60 秒）控制，设为 `0` 可关闭。
熔断期间该渠道会被跳过；若全部渠道都在熔断中，则会忽略熔断照常尝试，避免出现完全不可用的死局。

秘钥新增三个配额字段（均为 `0` 表示不限制）：`rpm`（每分钟请求上限）、`daily_quota`（每日请求上限）、`daily_tokens`（每日 token 上限）。
超限时接口返回 429，`error.type` 为 `rate_limit_error` 或 `quota_exceeded_error`。

`/metrics` 输出示例：

```
relay_requests_total{capability="chat",model="gpt-4o-mini",status="ok"} 12
relay_request_duration_ms_avg{capability="chat",model="gpt-4o-mini"} 812.40
relay_goroutines 11
relay_memory_bytes 945560
```

### 视频任务、日志与设置

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/tasks?limit=50` | 视频任务列表，字段与 `/v1/videos/{id}` 一致 |
| DELETE | `/api/tasks/{id}` | 删除任务记录（面板取消任务） |
| GET | `/api/logs?limit=200&capability=chat&q=关键词` | 调用日志，按时间倒序 |
| DELETE | `/api/logs` | 清空日志 |
| GET | `/api/settings` | 读取全部设置 |
| POST | `/api/settings` | 写入设置（传 `{"key": "value"}` 形式的对象，只覆盖传入的键） |
| POST | `/api/skills/generate` | 用系统级 AI 依据描述生成技能草案 |

`POST /api/skills/generate` 请求：

```json
{ "description": "把会议记录整理成待办清单，按负责人分组", "capability": "chat" }
```

返回 `{"draft": {...}, "raw_reply": "...", "system_model": "..."}`。`draft` 结构与 `POST /api/skills` 的请求体一致（含 `slug` / `name` / `prompt` / `params`），可直接编辑后保存；AI 未返回合法 JSON 时会把原文填入 `prompt` 并带上 `parse_error`。使用前需先在设置里指定 `system_model`。

已知设置项：

| 键 | 含义 |
| --- | --- |
| `system_model` | 系统级 AI 使用的对外模型名，连接器生成器依赖它 |
| `panel_title` | 面板标题 |

日志对象：

```json
{
  "id": 14,
  "created_at": "2026-09-25T20:31:43+08:00",
  "capability": "chat",
  "model": "gpt-4o-mini",
  "provider_name": "主力中转",
  "api_key_name": "给手机上的 ChatBox 用",
  "status": 200,
  "stream": true,
  "latency_ms": 812,
  "prompt_tokens": 12,
  "completion_tokens": 9,
  "error": "",
  "request_body": "…",
  "response_preview": "…"
}
```

对话的日志会逐轮累积 token，一轮会话结束时写入一条汇总记录。设置环境变量 `RELAY_DISABLE_LOG_BODY=1` 可关闭请求体与响应预览落库。