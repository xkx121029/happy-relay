package api

// ---------- 组合式建模编排接口 ----------
//
// 面板的操作是「探测 → 勾选 → 导入模型库 → 再去模型页建对外模型」，
// 四步分开点。脚本化调用时这四步就是四轮 HTTP，写脚本很啰嗦，
// 而且中间状态容易半途失败留下垃圾配置。
//
// 这里提供三个编排接口，把多步合成一次调用，全部支持 dry_run 预演：
//
//	POST /open/v1/catalog/discover  探测渠道上游并直接入库模型库
//	POST /open/v1/models/aggregate  按筛选条件从模型库批量生成对外模型
//	POST /open/v1/provision        建渠道 → 探测入库 → 建模型 → 建密钥，一条龙

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// ---------- 探测并入库 ----------

type discoverRequest struct {
	ProviderID int64 `json:"provider_id"`
	// Capability 只入库该能力的模型；空表示全部（探测阶段未识别能力的会被剔除）。
	Capability string `json:"capability"`
	// Filter 是模型名的子串过滤，如 "llama" 只入库名字里含 llama 的。
	Filter string `json:"filter"`
	// OnlyNew 为 true 时只入库模型库里还没有的，不更新已存在条目的能力/上下文标注。
	OnlyNew bool `json:"only_new"`
	// DisableModels 为 true 时入库但标记为停用（先囤着不参与建模）。
	DisableModels bool `json:"disable_models"`
	// DryRun 只探测不落库，返回将要写入的条目。
	DryRun bool `json:"dry_run"`
}

// openCatalogDiscover 探测渠道并把上游模型写进模型库。
// 这是「新建模型库」的主入口：不需要人工去渠道页点「发现模型」。
func (s *Server) openCatalogDiscover(w http.ResponseWriter, r *http.Request) {
	var req discoverRequest
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	if req.ProviderID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "缺少 provider_id")
		return
	}
	p, err := s.st.GetProvider(req.ProviderID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}

	targets, err := s.probeTargets(probeRequest{ID: p.ID})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	results := s.runProbes(r, targets)

	// 汇总所有入口探测到的模型，按模型名去重（多入口时同一模型只留一条）。
	picked := map[string]store.CatalogModel{}
	failed := []string{}
	for _, res := range results {
		if !res.OK {
			failed = append(failed, res.URL)
			continue
		}
		for _, m := range res.Models {
			if m.Capability == "" {
				continue // 非四类能力的模型（whisper/moderation 等）不入库
			}
			if req.Capability != "" && m.Capability != req.Capability {
				continue
			}
			if req.Filter != "" && !strings.Contains(strings.ToLower(m.ID), strings.ToLower(req.Filter)) {
				continue
			}
			if _, dup := picked[m.ID]; dup {
				continue
			}
			picked[m.ID] = store.CatalogModel{
				ProviderID:      p.ID,
				ModelID:         m.ID,
				Capability:      m.Capability,
				ContextLength:   m.ContextLength,
				InputModalities: m.InputModalities,
				OutputModalities: m.OutputModalities,
				Enabled:         !req.DisableModels,
				Remark:          m.Hint,
			}
		}
	}
	items := make([]store.CatalogModel, 0, len(picked))
	for _, v := range picked {
		items = append(items, v)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ModelID < items[j].ModelID })

	resp := map[string]any{
		"provider":   map[string]any{"id": p.ID, "name": p.Name, "kind": p.Kind},
		"probed":     len(results),
		"discovered": len(items),
		"models":     items,
		"probe":      results,
	}
	if len(failed) > 0 {
		resp["unreachable"] = failed
	}
	if len(items) == 0 {
		resp["message"] = "没有发现符合条件的模型：确认渠道密钥有效，或放宽 capability / filter 条件"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if req.DryRun {
		resp["committed"] = false
		resp["message"] = "dry_run=true，仅探测未入库"
		writeJSON(w, http.StatusOK, resp)
		return
	}

	if req.OnlyNew {
		existing, err := s.st.ListCatalogModels(p.ID, "")
		if err != nil {
			writeStoreErr(w, err)
			return
		}
		known := map[string]bool{}
		for _, c := range existing {
			known[c.ModelID] = true
		}
		fresh := items[:0]
		for _, it := range items {
			if !known[it.ModelID] {
				fresh = append(fresh, it)
			}
		}
		items = fresh
	}
	if len(items) == 0 {
		resp["committed"] = true
		resp["created"] = 0
		resp["updated"] = 0
		resp["message"] = "模型库里已有这些模型，only_new=true 未做任何改动"
		writeJSON(w, http.StatusOK, resp)
		return
	}

	created, updated, err := s.st.ImportCatalogModels(p.ID, items)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	resp["committed"] = true
	resp["created"] = created
	resp["updated"] = updated
	writeJSON(w, http.StatusOK, resp)
}

// ---------- 从模型库批量聚合建模 ----------

type aggregateRequest struct {
	ProviderID int64 `json:"provider_id"`
	// Name 是要生成的对外模型名；留空则按能力自动命名（如 nim-chat）。
	Name string `json:"name"`
	// Capability 只聚合该能力的上游；空表示全部。
	Capability string `json:"capability"`
	Filter     string `json:"filter"`
	// MaxUpstreams 限制聚合多少个上游（0 不限）。聚合模型按主备串起来，
	// 上游太多会让单次请求的失败面变大，所以默认给个上限。
	MaxUpstreams int `json:"max_upstreams"`
	// Inputs 显式指定上游清单；给了它就忽略筛选条件。
	Inputs []struct {
		ProviderID      int64    `json:"provider_id"`
		UpstreamName    string   `json:"upstream_name"`
		InputModalities []string `json:"input_modalities"`
	} `json:"inputs"`
	// AllowExisting 允许覆盖同名模型（默认重名时报错，避免脚本误改线上模型）。
	AllowExisting bool `json:"allow_existing"`
	DryRun        bool `json:"dry_run"`
}

// openModelsAggregate 把模型库里的一批上游聚合成一个对外模型（多上游主备）。
func (s *Server) openModelsAggregate(w http.ResponseWriter, r *http.Request) {
	var req aggregateRequest
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}

	var inputs []store.ModelInput
	var providerID int64
	var capability string

	if len(req.Inputs) > 0 {
		// 显式指定：逐条校验渠道存在，避免建出一个调不通的模型。
		for _, in := range req.Inputs {
			if in.ProviderID <= 0 || strings.TrimSpace(in.UpstreamName) == "" {
				continue
			}
			if _, err := s.st.GetProvider(in.ProviderID); err != nil {
				writeErr(w, http.StatusBadRequest, "invalid_request_error",
					fmt.Sprintf("渠道 #%d 不存在", in.ProviderID))
				return
			}
			inputs = append(inputs, store.ModelInput{
				ProviderID:      in.ProviderID,
				UpstreamName:    strings.TrimSpace(in.UpstreamName),
				InputModalities: store.CleanModalities(in.InputModalities),
			})
		}
	} else {
		if req.ProviderID <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid_request_error",
				"请提供 provider_id 或 inputs")
			return
		}
		providerID = req.ProviderID
		cat, err := s.st.ListCatalogModels(providerID, req.Capability)
		if err != nil {
			writeStoreErr(w, err)
			return
		}
		for _, c := range cat {
			if !c.Enabled {
				continue
			}
			if req.Filter != "" && !strings.Contains(strings.ToLower(c.ModelID), strings.ToLower(req.Filter)) {
				continue
			}
			if capability == "" {
				capability = c.Capability
			} else if capability != c.Capability {
				// 跨能力的上游不能聚成一个模型：请求体格式都不一样。
				continue
			}
			inputs = append(inputs, store.ModelInput{
				ProviderID:      c.ProviderID,
				UpstreamName:    c.ModelID,
				InputModalities: c.InputModalities,
				OutputModalities: c.OutputModalities,
			})
		}
	}
	if len(inputs) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error",
			"没有符合条件的上游：先跑 /open/v1/catalog/discover 把模型导进模型库，或用 inputs 显式指定")
		return
	}
	// 纯文本上游排前面、多模态排后面：纯文本请求优先走便宜的上游。
	sort.SliceStable(inputs, func(i, j int) bool {
		return modalityRank(inputs[i].InputModalities) < modalityRank(inputs[j].InputModalities)
	})
	truncated := 0
	if req.MaxUpstreams > 0 && len(inputs) > req.MaxUpstreams {
		truncated = len(inputs) - req.MaxUpstreams
		inputs = inputs[:req.MaxUpstreams]
	}

	if capability == "" {
		capability = store.CapChat
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = uniqueModelName(s, s.aggregateName(providerID, capability))
	}
	if capability == store.CapVideo || capability == store.CapImage ||
		capability == store.CapEmbedding {
		// 图片/视频/向量接口的请求体里只有一个 model 字段，
		// 把多个不同能力上游聚在一起会串味，这里只允许同能力（上面已过滤）。
	}

	m := store.Model{
		Name:         name,
		Capability:   capability,
		UpstreamName: inputs[0].UpstreamName,
		Enabled:      true,
		Remark: fmt.Sprintf("聚合 %d 个上游（API 创建）", len(inputs)),
		Inputs:       inputs,
	}
	m.Config.RouteStrategy = "failover"

	resp := map[string]any{"model": m, "upstreams": len(inputs)}
	if truncated > 0 {
		resp["truncated"] = truncated
		resp["message"] = fmt.Sprintf("上游总数超过 max_upstreams，仅聚合前 %d 个", len(inputs))
	}

	if existing, err := s.st.GetModelByName(name); err == nil && !req.AllowExisting {
		writeErr(w, http.StatusConflict, "invalid_request_error",
			"模型名已存在："+name+"（要覆盖请加 allow_existing=true，或换个 name）")
		return
	} else if err == nil && req.AllowExisting {
		m.ID = existing.ID
	}

	if req.DryRun {
		resp["committed"] = false
		resp["message"] = "dry_run=true，仅预演未落库"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	saved, err := s.st.SaveModel(m)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	resp["committed"] = true
	resp["model"] = saved
	writeJSON(w, http.StatusOK, resp)
}

// modalityRank 给模态组合打分：纯文本最便宜，排最前。
func modalityRank(mods []string) int {
	switch len(mods) {
	case 0:
		return 1 // 未标注，按纯文本处理（由 GuessModalities 兜底推断）
	case 1:
		if mods[0] == store.ModalityText {
			return 0
		}
		return 2
	default:
		return 3
	}
}

// aggregateName 按渠道与能力生成一个默认模型名。
func (s *Server) aggregateName(providerID int64, capability string) string {
	prefix := "prov"
	if p, err := s.st.GetProvider(providerID); err == nil && p.Name != "" {
		prefix = sanitizeModelName(p.Name)
	}
	return prefix + "-" + capability
}

// uniqueModelName 在 base 后缀上递增直到不重名。
func uniqueModelName(s *Server, base string) string {
	list, err := s.st.ListModels()
	if err != nil {
		return base
	}
	taken := map[string]bool{}
	for _, m := range list {
		taken[m.Name] = true
	}
	if !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d", base, i)
		if !taken[candidate] {
			return candidate
		}
	}
}

// sanitizeModelName 把渠道名转成合法模型名片段：非字母数字一律换下划线。
func sanitizeModelName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.' || r == ' ':
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "model"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return strings.Trim(out, "-")
}

// ---------- 一站式 provisioning ----------

type provisionRequest struct {
	Provider *store.Provider `json:"provider"`
	// Discover 为 true 时建完渠道立刻探测并入库模型库。
	Discover   bool `json:"discover"`
	Model      *struct {
		Name         string `json:"name"`
		Capability   string `json:"capability"`
		Filter       string `json:"filter"`
		MaxUpstreams int    `json:"max_upstreams"`
	} `json:"model"`
	// APIKey 为真时建完模型再发一把对外密钥。
	APIKey *struct {
		Name      string   `json:"name"`
		RPM       int      `json:"rpm"`
		Quota     int      `json:"daily_quota"`
		DailyToks int      `json:"daily_tokens"`
		ExpiresAt string   `json:"expires_at"`
		Models    []string `json:"models"`
	} `json:"api_key"`
	// RollbackOnError 失败时回滚已创建的渠道/模型，避免留下半成品配置。
	RollbackOnError bool `json:"rollback_on_error"`
	DryRun          bool `json:"dry_run"`
}

// openProvision 一条龙：建渠道 → 探测入库 → 建对外模型 → 建密钥。
// 典型场景是「拿到一个新上游厂商的地址与密钥，想一次性接入」。
func (s *Server) openProvision(w http.ResponseWriter, r *http.Request) {
	var req provisionRequest
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	if req.Provider == nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "缺少 provider")
		return
	}
	p := *req.Provider
	if strings.TrimSpace(p.Name) == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请填写渠道名称 provider.name")
		return
	}
	if len(p.BaseURLs) == 0 {
		if def := defaultBaseForKind(p.Kind); def != "" {
			p.BaseURLs = []string{def}
		}
	}
	if len(p.BaseURLs) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error",
			"请填写入口地址 provider.base_urls（或指定 kind 由系统补默认地址）")
		return
	}

	steps := []map[string]any{}
	// created 记录本流程已落库的实体，失败时按逆序回滚。
	type createdRef struct {
		kind string // provider | model | key
		id   int64
	}
	var created []createdRef
	rollback := func() {
		for i := len(created) - 1; i >= 0; i-- {
			switch created[i].kind {
			case "provider":
				_ = s.st.DeleteProvider(created[i].id)
			case "model":
				_ = s.st.DeleteModel(created[i].id)
			}
		}
	}

	// ---- 步骤 1：建渠道 ----
	if req.DryRun {
		steps = append(steps, map[string]any{
			"step": "provider", "action": "create", "dry_run": true,
			"payload": redactProviders([]store.Provider{p}, false)[0],
		})
		steps = append(steps, map[string]any{
			"step": "catalog", "action": "discover", "dry_run": true,
		})
		if req.Model != nil {
			steps = append(steps, map[string]any{
				"step": "model", "action": "aggregate", "dry_run": true,
				"payload": req.Model,
			})
		}
		if req.APIKey != nil {
			steps = append(steps, map[string]any{
				"step": "api_key", "action": "create", "dry_run": true,
				"payload": map[string]any{"name": req.APIKey.Name, "rpm": req.APIKey.RPM},
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"committed": false,
			"message":   "dry_run=true，以下是执行计划，未做任何改动",
			"steps":     steps,
		})
		return
	}

	saved, err := s.st.SaveProvider(p)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "创建渠道失败："+err.Error())
		return
	}
	created = append(created, createdRef{"provider", saved.ID})
	steps = append(steps, map[string]any{
		"step": "provider", "action": "create", "ok": true,
		"result": redactProviders([]store.Provider{saved}, false)[0],
	})

	// ---- 步骤 2：探测并入库模型库 ----
	var discovered []store.CatalogModel
	if req.Discover {
		drec := discoverRequest{ProviderID: saved.ID}
		rec := &captureWriter{header: http.Header{}}
		s.openCatalogDiscover(rec, r2JSON(drec))
		if rec.status >= 400 {
			if req.RollbackOnError {
				rollback()
			}
			w.WriteHeader(rec.status)
			_, _ = w.Write(rec.body.Bytes())
			return
		}
		var dresp map[string]any
		_ = decodeBytes(rec.body.Bytes(), &dresp)
		if items, ok := dresp["models"].([]any); ok {
			for _, it := range items {
				if m, ok := it.(map[string]any); ok {
					raw, _ := jsonMarshal(m)
					var cm store.CatalogModel
					if decodeBytes(raw, &cm) == nil {
						discovered = append(discovered, cm)
					}
				}
			}
		}
		steps = append(steps, map[string]any{
			"step": "catalog", "action": "discover", "ok": true,
			"discovered": dresp["discovered"], "created": dresp["created"], "updated": dresp["updated"],
		})
	}

	// ---- 步骤 3：建对外模型 ----
	var modelID int64
	if req.Model != nil {
		if len(discovered) == 0 && req.Discover {
			if req.RollbackOnError {
				rollback()
			}
			writeErr(w, http.StatusBadRequest, "invalid_request_error",
				"探测未发现任何可用上游，已回滚新建的渠道；可改用 model.inputs 显式指定上游")
			return
		}
		inputs := make([]store.ModelInput, 0, len(discovered))
		capability := strings.TrimSpace(req.Model.Capability)
		for _, cm := range discovered {
			if capability == "" {
				capability = cm.Capability
			}
			if capability != "" && cm.Capability != capability {
				continue
			}
			if req.Model.Filter != "" &&
				!strings.Contains(strings.ToLower(cm.ModelID), strings.ToLower(req.Model.Filter)) {
				continue
			}
			inputs = append(inputs, store.ModelInput{
				ProviderID:      saved.ID,
				UpstreamName:    cm.ModelID,
				InputModalities: cm.InputModalities,
				OutputModalities: cm.OutputModalities,
			})
		}
		if req.Model.MaxUpstreams > 0 && len(inputs) > req.Model.MaxUpstreams {
			inputs = inputs[:req.Model.MaxUpstreams]
		}
		if len(inputs) == 0 {
			if req.RollbackOnError {
				rollback()
			}
			writeErr(w, http.StatusBadRequest, "invalid_request_error",
				"筛选后没有可用上游，未创建模型")
			return
		}
		sort.SliceStable(inputs, func(i, j int) bool {
			return modalityRank(inputs[i].InputModalities) < modalityRank(inputs[j].InputModalities)
		})
		if capability == "" {
			capability = store.CapChat
		}
		name := strings.TrimSpace(req.Model.Name)
		if name == "" {
			name = uniqueModelName(s, sanitizeModelName(saved.Name)+"-"+capability)
		}
		m := store.Model{
			Name: name, Capability: capability,
			UpstreamName: inputs[0].UpstreamName, Enabled: true,
			Remark: fmt.Sprintf("provision 创建，聚合 %d 个上游", len(inputs)),
			Inputs: inputs,
		}
		m.Config.RouteStrategy = "failover"
		savedModel, err := s.st.SaveModel(m)
		if err != nil {
			if req.RollbackOnError {
				rollback()
			}
			writeErr(w, http.StatusBadRequest, "invalid_request_error",
				"创建模型失败："+err.Error()+"（已回滚新建渠道）")
			return
		}
		modelID = savedModel.ID
		created = append(created, createdRef{"model", modelModelID(savedModel)})
		steps = append(steps, map[string]any{
			"step": "model", "action": "create", "ok": true, "upstreams": len(inputs),
			"result": savedModel,
		})
	}

	// ---- 步骤 4：建对外密钥 ----
	var keyValue string
	if req.APIKey != nil {
		name := strings.TrimSpace(req.APIKey.Name)
		if name == "" {
			name = sanitizeModelName(saved.Name) + "-key"
		}
		allowed := req.APIKey.Models
		if len(allowed) == 0 && modelID > 0 {
			// 默认只允许调用刚建好的这个模型：一条龙建出来的密钥直接发出去用，
			// 不该顺带获得全站模型的调用权。
			if m, err := s.st.GetModel(modelID); err == nil {
				allowed = []string{m.Name}
			}
		}
		k, err := s.st.SaveAPIKey(store.APIKey{
			Name: name, Models: normalizeList(allowed), Enabled: true,
			RPM: req.APIKey.RPM, DailyQuota: req.APIKey.Quota,
			DailyTokens: req.APIKey.DailyToks, ExpiresAt: req.APIKey.ExpiresAt,
		})
		if err != nil {
			if req.RollbackOnError {
				rollback()
			}
			writeErr(w, http.StatusBadRequest, "invalid_request_error",
				"创建密钥失败："+err.Error()+"（已回滚）")
			return
		}
		created = append(created, createdRef{"key", k.ID})
		keyValue = k.Key
		steps = append(steps, map[string]any{
			"step": "api_key", "action": "create", "ok": true,
			"result": redactKeys([]store.APIKey{k}, false)[0],
			"key":    k.Key, // 明文只在这里返回一次
		})
	}

	resp := map[string]any{"committed": true, "steps": steps}
	if keyValue != "" {
		resp["api_key"] = keyValue
		resp["note"] = "api_key 明文只返回这一次，请立即保存"
	}
	writeJSON(w, http.StatusOK, resp)
}

// modelModelID 取出模型 id（独立函数便于回滚处阅读）。
func modelModelID(m store.Model) int64 { return m.ID }

// defaultBaseForKind 给常见协议一个默认入口地址，减少调用方填参负担。
func defaultBaseForKind(kind string) string {
	return relay.DefaultBaseURL(kind)
}

// r2JSON 把结构体包成一个请求，供内部转发给复用面板 handler 的组合逻辑。
// 用完记得 Close：Body 是内存 reader，不会泄漏文件句柄。
func r2JSON(v any) *http.Request {
	raw, err := json.Marshal(v)
	if err != nil {
		raw = []byte("{}")
	}
	return &http.Request{
		Method: http.MethodPost,
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   io.NopCloser(bytes.NewReader(raw)),
	}
}

// jsonMarshal 是 json.Marshal 的薄包装（组合逻辑里读 JSON 对象需要转回字节）。
func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }