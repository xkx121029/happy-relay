package api

// ---------- OpenAPI 规格生成 ----------
//
// 规格由 openEndpointCatalog() 单一数据源生成，保证「文档 = 实现」。
// 以后新增接口只要在目录里加一行，文档自动同步，不会出现文档落后于实现。

import (
	"net/http"
	"strings"
)

// openOpenAPISpec 输出 OpenAPI 3.1 规格。
// 供 Postman/Insomnia/codegen 直接导入，脚本不用手抄接口列表。
func (s *Server) openOpenAPISpec(w http.ResponseWriter, r *http.Request) {
	base := strings.TrimRight(s.cfg.PublicURL, "/")
	if base == "" {
		// 没配对外链接时用相对路径，导入工具仍可自行填 host。
		base = ""
	}

	paths := map[string]map[string]any{}
	for _, ep := range openEndpointCatalog() {
		method := strings.ToLower(ep["method"])
		path := ep["path"]
		op := map[string]any{
			"summary":     ep["desc"],
			"operationId": operationID(method, path),
			"tags":        []string{ep["group"]},
			"responses": map[string]any{
				"200": map[string]any{
					"description": "成功",
					"content": map[string]any{
						"application/json": map[string]any{
							"schema": map[string]any{"type": "object"},
						},
					},
				},
				"401": map[string]any{
					"description": "Token 缺失或无效",
					"content": map[string]any{
						"application/json": map[string]any{
							"schema": refSchema("Error"),
						},
					},
				},
			},
		}
		if body := requestBodyFor(path); body != nil {
			op["requestBody"] = body
		}
		// 路径参数
		if params := pathParams(path); len(params) > 0 {
			op["parameters"] = params
		}
		if _, dup := paths[path]; !dup {
			paths[path] = map[string]any{}
		}
		paths[path][method] = op
	}

	spec := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "happy-relay 开放管理 API",
			"version":     openAPIVersion,
			"description": "把中转站的全部管理能力开放给程序调用：渠道、模型、模型库、密钥、任务、日志、设置、备份，以及组合式的探测入库与批量建模编排。\n\n鉴权：请求头带 `Authorization: Bearer <token>`（也接受 `X-Admin-Token`）。\n\n安全：未配置 Token 时全部接口返回 401（fail-closed），绝不会因为漏配而敞开管理面。列表类接口默认对上游密钥与对外密钥脱敏，需要明文时加 `?reveal=1`。",
		},
		"servers": []map[string]any{
			{"url": base + "/open/v1", "description": "当前服务"},
		},
		"security": []map[string]any{
			{"bearerAuth": []string{}},
		},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{
					"type": "http", "scheme": "bearer",
					"description": "开放 API Token，用 /open/v1/auth/tokens 生成",
				},
			},
			"schemas": openAPISchemas(),
		},
		"paths": paths,
		"tags":  openAPITags(),
	}
	writeJSON(w, http.StatusOK, spec)
}

// operationID 生成稳定的操作 ID（codegen 用它命名方法）。
func operationID(method, path string) string {
	var b strings.Builder
	b.WriteString(method)
	for _, seg := range strings.Split(strings.Trim(path, "/"), "/") {
		seg = strings.NewReplacer("{", "", "}", "", "-", "_").Replace(seg)
		if seg == "" {
			continue
		}
		b.WriteString(strings.ToUpper(seg[:1]))
		b.WriteString(seg[1:])
	}
	return b.String()
}

// pathParams 抽出路径里的 {xxx} 作为参数声明。
func pathParams(path string) []map[string]any {
	var out []map[string]any
	for _, seg := range strings.Split(path, "/") {
		if !strings.HasPrefix(seg, "{") || !strings.HasSuffix(seg, "}") {
			continue
		}
		name := seg[1 : len(seg)-1]
		schema := map[string]any{"type": "string"}
		if name == "id" {
			schema["type"] = "integer"
		}
		out = append(out, map[string]any{
			"name": name, "in": "path", "required": true, "schema": schema,
		})
	}
	return out
}

// requestBodyFor 给需要请求体的接口挂上 schema。
func requestBodyFor(path string) map[string]any {
	var schema map[string]any
	switch {
	case path == "/open/v1/providers" || path == "/open/v1/providers/{id}":
		schema = refSchema("Provider")
	case strings.HasPrefix(path, "/open/v1/catalog"):
		switch path {
		case "/open/v1/catalog", "/open/v1/catalog/{id}":
			schema = refSchema("CatalogModel")
		case "/open/v1/catalog/discover":
			schema = refSchema("DiscoverRequest")
		case "/open/v1/catalog/import":
			schema = map[string]any{
				"type": "object",
				"properties": map[string]any{
					"provider_id": map[string]any{"type": "integer"},
					"models": map[string]any{
						"type":  "array",
						"items": refSchema("CatalogModel"),
					},
				},
				"required": []string{"provider_id", "models"},
			}
		}
	case path == "/open/v1/models" || path == "/open/v1/models/{id}":
		schema = refSchema("Model")
	case path == "/open/v1/models/aggregate":
		schema = refSchema("AggregateRequest")
	case path == "/open/v1/models/ai-create":
		schema = refSchema("PromptRequest")
	case path == "/open/v1/models/ai-create/commit":
		schema = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt": map[string]any{"type": "string"},
				"dry_run": map[string]any{"type": "boolean"},
			},
			"required": []string{"prompt"},
		}
	case path == "/open/v1/providers/test":
		schema = refSchema("ProbeRequest")
	case path == "/open/v1/providers/{id}/test":
		schema = map[string]any{"type": "object"}
	case path == "/open/v1/keys" || path == "/open/v1/keys/{id}":
		schema = refSchema("APIKey")
	case strings.HasPrefix(path, "/open/v1/skills"):
		schema = refSchema("Skill")
	case path == "/open/v1/settings":
		schema = map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
	case path == "/open/v1/settings/public-url-check":
		schema = map[string]any{
			"type":       "object",
			"properties": map[string]any{"url": map[string]any{"type": "string"}},
		}
	case strings.HasSuffix(path, "/batch"):
		schema = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ids":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
				"action": map[string]any{"type": "string", "enum": []string{"enable", "disable", "delete"}},
			},
			"required": []string{"ids", "action"},
		}
	case path == "/open/v1/provision":
		schema = refSchema("ProvisionRequest")
	}
	if schema == nil {
		return nil
	}
	return map[string]any{
		"required": true,
		"content": map[string]any{
			"application/json": map[string]any{"schema": schema},
		},
	}
}

func refSchema(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

func openAPISchemas() map[string]any {
	return map[string]any{
		"Error": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"error": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"message": map[string]any{"type": "string"},
						"type":    map[string]any{"type": "string"},
						"code":    map[string]any{"type": "integer"},
					},
				},
			},
		},
		"Provider":    schemaFromDoc("渠道（上游服务商）", providerDocItems()),
		"CatalogModel": schemaFromDoc("模型库条目（上游模型候选，不直接对外）", catalogDocItems()),
		"Model":       schemaFromDoc("对外模型（客户端实际调用的对象）", modelDocItems()),
		"ModelInput": schemaFromDoc("模型的上游绑定", modelInputDocItems()),
		"APIKey":      schemaFromDoc("对外密钥", apiKeyDocItems()),
		"Skill":       schemaFromDoc("站内技能", skillDocItems()),

		"ProbeRequest": map[string]any{
			"type": "object",
			"description": "渠道连通性探测：给 id 用库里配置，否则用 kind/base_url/api_key 试临时地址",
			"properties": map[string]any{
				"id":              map[string]any{"type": "integer"},
				"kind":            map[string]any{"type": "string"},
				"base_url":        map[string]any{"type": "string"},
				"api_key":         map[string]any{"type": "string"},
				"no_version_path": map[string]any{"type": "boolean"},
			},
		},
		"PromptRequest": map[string]any{
			"type":        "object",
			"description": "自然语言建模",
			"properties":  map[string]any{"prompt": map[string]any{"type": "string"}},
			"required":    []string{"prompt"},
		},
		"DiscoverRequest": map[string]any{
			"type":        "object",
			"description": "探测渠道上游并写入模型库（新建模型库的主入口）",
			"properties": map[string]any{
				"provider_id":     map[string]any{"type": "integer"},
				"capability":      map[string]any{"type": "string"},
				"filter":          map[string]any{"type": "string", "description": "模型名子串过滤"},
				"only_new":        map[string]any{"type": "boolean"},
				"disable_models":  map[string]any{"type": "boolean"},
				"dry_run":         map[string]any{"type": "boolean"},
			},
			"required": []string{"provider_id"},
		},
		"AggregateRequest": map[string]any{
			"type":        "object",
			"description": "从模型库批量聚合成一个对外模型（多上游主备故障转移）",
			"properties": map[string]any{
				"provider_id":    map[string]any{"type": "integer"},
				"name":           map[string]any{"type": "string"},
				"capability":     map[string]any{"type": "string"},
				"filter":         map[string]any{"type": "string"},
				"max_upstreams":  map[string]any{"type": "integer"},
				"allow_existing": map[string]any{"type": "boolean"},
				"dry_run":        map[string]any{"type": "boolean"},
				"inputs":         map[string]any{"type": "array", "items": refSchema("ModelInput")},
			},
		},
		"ProvisionRequest": map[string]any{
			"type":        "object",
			"description": "一条龙：建渠道 → 探测入库 → 建对外模型 → 建对外密钥",
			"properties": map[string]any{
				"provider":         refSchema("Provider"),
				"discover":         map[string]any{"type": "boolean"},
				"model":            map[string]any{"type": "object"},
				"api_key":          map[string]any{"type": "object"},
				"rollback_on_error": map[string]any{"type": "boolean"},
				"dry_run":          map[string]any{"type": "boolean"},
			},
			"required": []string{"provider"},
		},
	}
}

// jsonTypeOf 把字段说明里的类型串映射成 OpenAPI 类型。
func jsonTypeOf(t string) any {
	switch {
	case strings.HasPrefix(t, "[]"):
		return map[string]any{"type": "array", "items": map[string]any{"type": "object"}}
	case strings.Contains(t, "int"):
		return map[string]any{"type": "integer"}
	case strings.Contains(t, "bool"):
		return map[string]any{"type": "boolean"}
	case strings.Contains(t, "map["):
		return map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
	case t == "object":
		return map[string]any{"type": "object"}
	default:
		return map[string]any{"type": "string"}
	}
}

// schemaFromDoc 由字段说明生成 schema——规格与 /schema 文档同源。
func schemaFromDoc(desc string, items []fieldDocItem) map[string]any {
	props := map[string]any{}
	required := []string{}
	for _, f := range items {
		props[f.Name] = map[string]any{
			"type":        "object",
			"description": f.Desc,
		}
		// fieldDocItem 的字段名与类型在 openSchema 里成对，这里重建类型映射。
		if t := lookupFieldType(f.Name); t != "" {
			props[f.Name] = map[string]any{
				"type":        jsonTypeOf(t),
				"description": f.Desc,
			}
		}
		if f.Name == "name" || f.Name == "kind" || f.Name == "model_id" ||
			f.Name == "prompt" || f.Name == "provider_id" {
			required = append(required, f.Name)
		}
	}
	out := map[string]any{
		"type":       "object",
		"description": desc,
		"properties": props,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func openAPITags() []map[string]string {
	groups := []string{}
	seen := map[string]bool{}
	for _, ep := range openEndpointCatalog() {
		if !seen[ep["group"]] {
			seen[ep["group"]] = true
			groups = append(groups, ep["group"])
		}
	}
	out := make([]map[string]string, 0, len(groups))
	for _, g := range groups {
		out = append(out, map[string]string{"name": g})
	}
	return out
}

// ---------- 字段说明的单一数据源 ----------
//
// openSchema（人类可读）与 openOpenAPISpec（机器可读）都从这里取字段，
// 保证「文档里写的字段」和「规格里声明的字段」永远是同一份。

func providerDocItems() []fieldDocItem {
	return []fieldDocItem{
		{Name: "name", Type: "string", Desc: "渠道名称，如 NVIDIA NIM"},
		{Name: "kind", Type: "string", Desc: "协议：openai / zhipu / gemini / anthropic / template"},
		{Name: "base_urls", Type: "[]string", Desc: "入口地址列表，可配多个做冗余"},
		{Name: "api_keys", Type: "[]string", Desc: "上游密钥列表；列表接口默认脱敏"},
		{Name: "headers", Type: "map[string]string", Desc: "附加请求头"},
		{Name: "strategy", Type: "string", Desc: "选路策略：round_robin / random / failover / weighted"},
		{Name: "weight", Type: "int", Desc: "加权策略的权重，<=0 视为 1"},
		{Name: "timeout_sec", Type: "int", Desc: "单次上游请求超时秒数，0 用全局值"},
		{Name: "no_version_path", Type: "bool", Desc: "入口已含版本段时置 true，探测不再补 /v1"},
		{Name: "enabled", Type: "bool", Desc: "是否启用"},
		{Name: "remark", Type: "string", Desc: "备注"},
	}
}

func catalogDocItems() []fieldDocItem {
	return []fieldDocItem{
		{Name: "provider_id", Type: "int", Desc: "所属渠道 id"},
		{Name: "model_id", Type: "string", Desc: "上游模型名，如 meta/llama-3.1-70b"},
		{Name: "capability", Type: "string", Desc: "能力：chat / image / video / embedding"},
		{Name: "context_length", Type: "int", Desc: "上下文窗口（token），探测不到填 0"},
		{Name: "input_modalities", Type: "[]string", Desc: "输入模态：text / image / file / audio"},
		{Name: "output_modalities", Type: "[]string", Desc: "输出模态"},
		{Name: "source", Type: "string", Desc: "来源：probe（探测）/ manual（手工）"},
		{Name: "enabled", Type: "bool", Desc: "是否可用于建模"},
		{Name: "remark", Type: "string", Desc: "备注"},
	}
}

func modelDocItems() []fieldDocItem {
	return []fieldDocItem{
		{Name: "name", Type: "string", Desc: "对外模型名，客户端用它调用，全局唯一"},
		{Name: "capability", Type: "string", Desc: "能力：chat / image / video / embedding / speech / transcription"},
		{Name: "inputs", Type: "[]ModelInput", Desc: "上游列表，绑多个实现故障转移"},
		{Name: "enabled", Type: "bool", Desc: "是否对外可用"},
		{Name: "remark", Type: "string", Desc: "备注"},
		{Name: "config", Type: "ModelConfig", Desc: "路由策略、上下文策略、参数覆盖等高级配置"},
	}
}

func modelInputDocItems() []fieldDocItem {
	return []fieldDocItem{
		{Name: "provider_id", Type: "int", Desc: "渠道 id"},
		{Name: "upstream_name", Type: "string", Desc: "上游模型名，需与模型库里的一致"},
		{Name: "input_modalities", Type: "[]string", Desc: "该上游的输入模态，留空自动推断"},
		{Name: "output_modalities", Type: "[]string", Desc: "该上游的输出模态"},
	}
}

func apiKeyDocItems() []fieldDocItem {
	return []fieldDocItem{
		{Name: "name", Type: "string", Desc: "密钥用途名，会出现在日志里"},
		{Name: "key", Type: "string", Desc: "密钥本体；新建时返回一次，之后列表只给脱敏值"},
		{Name: "models", Type: "[]string", Desc: "允许调用的模型名，空或含 * 表示不限"},
		{Name: "rpm", Type: "int", Desc: "每分钟请求上限，0 不限"},
		{Name: "daily_quota", Type: "int", Desc: "每日请求上限，0 不限"},
		{Name: "daily_tokens", Type: "int", Desc: "每日 token 上限，0 不限"},
		{Name: "expires_at", Type: "string", Desc: "到期时间，如 2026-12-31；空表示不过期"},
		{Name: "enabled", Type: "bool", Desc: "是否启用"},
	}
}

func skillDocItems() []fieldDocItem {
	return []fieldDocItem{
		{Name: "name", Type: "string", Desc: "技能名"},
		{Name: "prompt", Type: "string", Desc: "技能提示词正文"},
		{Name: "builtin", Type: "bool", Desc: "是否内置技能（内置技能不可删除）"},
		{Name: "enabled", Type: "bool", Desc: "是否启用"},
	}
}

// lookupFieldType 在字段清单里查出某个字段的类型描述。
func lookupFieldType(name string) string {
	for _, set := range [][]fieldDocItem{
		providerDocItems(), catalogDocItems(), modelDocItems(),
		modelInputDocItems(), apiKeyDocItems(), skillDocItems(),
	} {
		for _, f := range set {
			if f.Name == name {
				return f.Type
			}
		}
	}
	return ""
}