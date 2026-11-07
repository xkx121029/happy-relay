package api

import (
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"

	"happy-relay/internal/store"
)

// WorkBuddy 聚合建模。
//
// 一个对外模型 = 「选中的 N 个 WorkBuddy 渠道」×「选中的 M 个上游模型」的
// 笛卡尔积，调用这个模型名就能在所有渠道 / 所有上游之间故障转移。
// 例如对外模型名 HY4、7 个渠道、4 个上游模型 → 28 条 Inputs。
//
// 与之配套的是「新渠道自动接入」：一个 WorkBuddy 渠道授权成功后，所有
// 「上游全部来自 WorkBuddy 渠道」的对外模型会自动追加这个新渠道，
// 且保留原有全部模型与渠道（纯追加、幂等）。

const wbAggregateMaxInputs = 1000 // 防止笛卡尔积失控

type wbAggregateReq struct {
	Name          string   `json:"name"`
	ProviderIDs   []int64  `json:"provider_ids"`
	UpstreamNames []string `json:"upstream_names"`
	Capability    string   `json:"capability"`
	Apply         bool     `json:"apply"` // false = 只出计划不落库
}

type wbAggProviderOpt struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Enabled    bool   `json:"enabled"`
	Authorized bool   `json:"authorized"`
}

type wbAggModelOpt struct {
	ModelID    string `json:"model_id"`
	Capability string `json:"capability"`
	Providers  int    `json:"providers"` // 有多少个 WorkBuddy 渠道的模型库里有它
}

type wbAggregateOptions struct {
	Providers []wbAggProviderOpt `json:"providers"`
	Models    []wbAggModelOpt    `json:"models"`
}

type wbAggregatePlan struct {
	Name          string             `json:"name"`
	Exists        bool               `json:"exists"`
	Providers     []wbAggProviderOpt `json:"providers"`
	UpstreamNames []string           `json:"upstream_names"`
	Inputs        []store.ModelInput `json:"inputs"` // 本次要新增的组合
	ExistingCount int                `json:"existing_count"`
	TotalCount    int                `json:"total_count"`
}

// handleWBAggregateOptions 给出可选的 WorkBuddy 渠道与上游模型：
// 模型按「有多少个 WB 渠道的模型库里有它」倒序，方便优先挑全渠道通用的那几个。
func (s *Server) handleWBAggregateOptions(w http.ResponseWriter, r *http.Request) {
	provs, err := s.st.ListProviders()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	out := wbAggregateOptions{Providers: []wbAggProviderOpt{}, Models: []wbAggModelOpt{}}
	wbIDs := map[int64]bool{}
	for _, p := range provs {
		if p.Kind != store.KindWorkBuddy {
			continue
		}
		wbIDs[p.ID] = true
		out.Providers = append(out.Providers, wbAggProviderOpt{
			ID: p.ID, Name: p.Name, Enabled: p.Enabled,
			Authorized: p.Meta["access_token"] != "",
		})
	}
	cat, err := s.st.ListCatalogModels(0, "")
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	type modelStat struct {
		capability string
		byProvider map[int64]bool
	}
	stats := map[string]*modelStat{}
	for _, c := range cat {
		if !wbIDs[c.ProviderID] || !c.Enabled || strings.TrimSpace(c.ModelID) == "" {
			continue
		}
		st := stats[c.ModelID]
		if st == nil {
			st = &modelStat{capability: c.Capability, byProvider: map[int64]bool{}}
			stats[c.ModelID] = st
		}
		st.byProvider[c.ProviderID] = true
	}
	for id, st := range stats {
		out.Models = append(out.Models, wbAggModelOpt{
			ModelID: id, Capability: st.capability, Providers: len(st.byProvider),
		})
	}
	sort.Slice(out.Models, func(i, j int) bool {
		if out.Models[i].Providers != out.Models[j].Providers {
			return out.Models[i].Providers > out.Models[j].Providers
		}
		return out.Models[i].ModelID < out.Models[j].ModelID
	})
	writeJSON(w, http.StatusOK, out)
}

// handleWBAggregate 出计划（apply=false）或真正建/追加对外模型（apply=true）。
func (s *Server) handleWBAggregate(w http.ResponseWriter, r *http.Request) {
	var req wbAggregateReq
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	plan, err := s.wbAggregatePlan(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if !req.Apply {
		writeJSON(w, http.StatusOK, plan)
		return
	}
	saved, added, created, err := s.wbAggregateApply(req, plan)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "created": created, "added": added, "model": saved,
	})
}

// wbAggregatePlan 校验参数并算出「要新增哪些上游组合」，不落库。
func (s *Server) wbAggregatePlan(req wbAggregateReq) (wbAggregatePlan, error) {
	plan := wbAggregatePlan{
		Name: strings.TrimSpace(req.Name), Exists: false,
		Providers: []wbAggProviderOpt{}, UpstreamNames: []string{}, Inputs: []store.ModelInput{},
	}
	if plan.Name == "" {
		return plan, fmt.Errorf("对外模型名不能为空")
	}
	if len(plan.Name) > 128 {
		return plan, fmt.Errorf("对外模型名过长（最多 128 字符）")
	}

	// 渠道：必须是 WorkBuddy，去重且保持用户选择顺序。
	provs, err := s.st.ListProviders()
	if err != nil {
		return plan, err
	}
	byID := map[int64]store.Provider{}
	for _, p := range provs {
		byID[p.ID] = p
	}
	seenID := map[int64]bool{}
	var ids []int64
	for _, id := range req.ProviderIDs {
		if id <= 0 || seenID[id] {
			continue
		}
		p, ok := byID[id]
		if !ok {
			return plan, fmt.Errorf("渠道 #%d 不存在", id)
		}
		if p.Kind != store.KindWorkBuddy {
			return plan, fmt.Errorf("渠道「%s」不是 WorkBuddy 渠道，聚合建模只支持 WorkBuddy", p.Name)
		}
		seenID[id] = true
		ids = append(ids, id)
		plan.Providers = append(plan.Providers, wbAggProviderOpt{
			ID: p.ID, Name: p.Name, Enabled: p.Enabled,
			Authorized: p.Meta["access_token"] != "",
		})
	}
	if len(ids) == 0 {
		return plan, fmt.Errorf("请至少选择一个 WorkBuddy 渠道")
	}

	// 上游模型名：去重、去空，保持顺序。
	seenName := map[string]bool{}
	for _, n := range req.UpstreamNames {
		n = strings.TrimSpace(n)
		if n == "" || seenName[n] {
			continue
		}
		seenName[n] = true
		plan.UpstreamNames = append(plan.UpstreamNames, n)
	}
	if len(plan.UpstreamNames) == 0 {
		return plan, fmt.Errorf("请至少选择一个上游模型")
	}
	if len(ids)*len(plan.UpstreamNames) > wbAggregateMaxInputs {
		return plan, fmt.Errorf("组合数 %d×%d=%d 超过上限 %d，请减少渠道或模型",
			len(ids), len(plan.UpstreamNames), len(ids)*len(plan.UpstreamNames), wbAggregateMaxInputs)
	}

	// 已有同名模型时，只补它缺的组合，原有 inputs 一条不动。
	existing := map[string]bool{}
	if cur, err := s.st.GetModelByName(plan.Name); err == nil {
		plan.Exists = true
		curInputs := cur.AllInputs()
		plan.ExistingCount = len(curInputs)
		for _, in := range curInputs {
			existing[upstreamKey(in.ProviderID, in.UpstreamName)] = true
		}
	}
	// 渠道模型库里的模态标注（探测时从上游元信息得到）在建模时自动带上，
	// 视觉 / 音频上游不用再手工声明模态。
	catByProvider := map[int64][]store.CatalogModel{}
	catalogInputsFor := func(providerID int64, upstream string) []string {
		items, ok := catByProvider[providerID]
		if !ok {
			items, _ = s.st.ListCatalogModels(providerID, "")
			catByProvider[providerID] = items
		}
		return catalogInputsOf(items, upstream)
	}
	for _, id := range ids {
		for _, n := range plan.UpstreamNames {
			if existing[upstreamKey(id, n)] {
				continue
			}
			in := store.ModelInput{ProviderID: id, UpstreamName: n}
			if mods := catalogInputsFor(id, n); len(mods) > 0 {
				in.InputModalities = mods
			}
			plan.Inputs = append(plan.Inputs, in)
		}
	}
	plan.TotalCount = plan.ExistingCount + len(plan.Inputs)
	return plan, nil
}

// wbAggregateApply 建新模型或往已有模型追加 inputs（保留原有全部字段）。
func (s *Server) wbAggregateApply(req wbAggregateReq, plan wbAggregatePlan) (store.Model, int, bool, error) {
	var m store.Model
	created := false
	// 全部组合都已存在：直接原样返回，不写库（重复点「应用」保持幂等）。
	if plan.Exists && len(plan.Inputs) == 0 {
		cur, err := s.st.GetModelByName(plan.Name)
		return cur, 0, false, err
	}
	if plan.Exists {
		cur, err := s.st.GetModelByName(plan.Name)
		if err != nil {
			return m, 0, false, err
		}
		m = cur
		m.Inputs = append(cur.AllInputs(), plan.Inputs...)
	} else {
		created = true
		capability := req.Capability
		switch capability {
		case store.CapChat, store.CapImage, store.CapVideo, store.CapEmbedding, store.CapSpeech, store.CapTranscription:
		default:
			capability = store.CapChat
		}
		m = store.Model{
			Name:         plan.Name,
			UpstreamName: plan.UpstreamNames[0],
			Capability:   capability,
			Enabled:      true,
			Inputs:       plan.Inputs,
			Remark: fmt.Sprintf("WorkBuddy 聚合建模：%d 渠道 × %d 上游模型",
				len(plan.Providers), len(plan.UpstreamNames)),
		}
		m.Config.RouteStrategy = "failover"
	}
	if len(m.AllInputs()) == 0 {
		return m, 0, created, fmt.Errorf("没有可新增的上游组合（可能已经全部接好了）")
	}
	saved, err := s.st.SaveModel(m)
	if err != nil {
		return m, 0, created, err
	}
	log.Printf("[workbuddy] 聚合建模「%s」：%s，新增 %d 条上游，共 %d 条",
		plan.Name, map[bool]string{true: "新建", false: "追加"}[created], len(plan.Inputs), len(saved.AllInputs()))
	return saved, len(plan.Inputs), created, nil
}

// catalogInputsOf 从渠道模型库条目里找该上游的输入模态标注；
// 无标注时返回 nil，由建模路径按名字推断兜底（见 aggregate.go 的 catalogInputs）。
func catalogInputsOf(items []store.CatalogModel, upstream string) []string {
	for _, c := range items {
		if c.ModelID == upstream && len(c.InputModalities) > 0 {
			return c.InputModalities
		}
	}
	return nil
}

// wbAttachProviderToModels 把「刚授权成功的 WorkBuddy 渠道」接到所有纯 WB 对外模型上。
//
// 纯 WB = 模型现有全部 Inputs 都指向 WorkBuddy 渠道；混了任何非 WB 渠道的模型不动。
// 追加规则：取该模型已出现的上游模型名（去重保序），为新渠道每个名字补一条 Input，
// 于是「一个模型挂多个上游模型」的聚合模型也会完整接上，而不是只补一个。
// 全程纯追加、按 (渠道, 上游名) 幂等去重，原有模型 / 渠道 / 配置一律保留。
func (s *Server) wbAttachProviderToModels(providerID int64) (int, int, error) {
	provs, err := s.st.ListProviders()
	if err != nil {
		return 0, 0, err
	}
	wbIDs := map[int64]bool{}
	for _, p := range provs {
		if p.Kind == store.KindWorkBuddy {
			wbIDs[p.ID] = true
		}
	}
	if !wbIDs[providerID] {
		return 0, 0, nil // 不是 WB 渠道，或已被删除
	}
	models, err := s.st.ListModels()
	if err != nil {
		return 0, 0, err
	}
	attached, added := 0, 0
	for _, m := range models {
		inputs := m.AllInputs()
		if len(inputs) == 0 {
			continue
		}
		pureWB := true
		for _, in := range inputs {
			if !wbIDs[in.ProviderID] {
				pureWB = false
				break
			}
		}
		if !pureWB {
			continue
		}
		existing := map[string]bool{}
		seenName := map[string]bool{}
		var names []string
		for _, in := range inputs {
			existing[upstreamKey(in.ProviderID, in.UpstreamName)] = true
			if in.UpstreamName != "" && !seenName[in.UpstreamName] {
				seenName[in.UpstreamName] = true
				names = append(names, in.UpstreamName)
			}
		}
		// 模型库里有该上游的模态标注时自动带上（探测时从上游元信息得到）。
		cat, _ := s.st.ListCatalogModels(providerID, "")
		var add []store.ModelInput
		for _, n := range names {
			if existing[upstreamKey(providerID, n)] {
				continue
			}
			in := store.ModelInput{ProviderID: providerID, UpstreamName: n}
			if mods := catalogInputsOf(cat, n); len(mods) > 0 {
				in.InputModalities = mods
			}
			add = append(add, in)
		}
		if len(add) == 0 {
			continue
		}
		m.Inputs = append(inputs, add...)
		if _, err := s.st.SaveModel(m); err != nil {
			log.Printf("WARN: [workbuddy] 自动接入模型「%s」失败：%v", m.Name, err)
			continue
		}
		attached++
		added += len(add)
	}
	if attached > 0 {
		log.Printf("[workbuddy] 新渠道 #%d 已自动接入 %d 个纯 WorkBuddy 对外模型，新增 %d 条上游",
			providerID, attached, added)
	}
	return attached, added, nil
}
