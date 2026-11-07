package api

import (
	"testing"

	"happy-relay/internal/store"
)

func addWBProvider(t *testing.T, s *Server, name string) store.Provider {
	t.Helper()
	p, err := s.st.SaveProvider(store.Provider{
		Name: name, Kind: store.KindWorkBuddy, Enabled: true,
		BaseURLs: []string{"https://example.com"},
		Meta:     map[string]string{"access_token": "tok-" + name},
	})
	if err != nil {
		t.Fatalf("建 WB 渠道失败：%v", err)
	}
	return p
}

// 一个对外模型 = N 渠道 × M 上游模型；重复应用保持幂等。
func TestWBAggregateCartesianAndIdempotent(t *testing.T) {
	s := newTestServer(t)
	p1, p2 := addWBProvider(t, s, "wb-a"), addWBProvider(t, s, "wb-b")
	req := wbAggregateReq{
		Name:          "HY4",
		ProviderIDs:   []int64{p1.ID, p2.ID},
		UpstreamNames: []string{"hy4-preview", "hy4-preview-ctrl", "abc", "def"},
	}
	plan, err := s.wbAggregatePlan(req)
	if err != nil {
		t.Fatalf("出计划失败：%v", err)
	}
	if plan.Exists || len(plan.Inputs) != 8 || plan.TotalCount != 8 {
		t.Fatalf("期望 2×4=8 条新上游，实际 exists=%v inputs=%d total=%d",
			plan.Exists, len(plan.Inputs), plan.TotalCount)
	}
	saved, added, created, err := s.wbAggregateApply(req, plan)
	if err != nil || !created || added != 8 || len(saved.AllInputs()) != 8 {
		t.Fatalf("新建聚合模型异常：err=%v created=%v added=%d inputs=%d",
			err, created, added, len(saved.AllInputs()))
	}
	// 再算一次计划：0 条新增，再应用不写库、组合数不变。
	plan2, err := s.wbAggregatePlan(req)
	if err != nil || len(plan2.Inputs) != 0 || !plan2.Exists {
		t.Fatalf("重复计划应 0 新增：err=%v inputs=%d exists=%v", err, len(plan2.Inputs), plan2.Exists)
	}
	saved2, added2, created2, err := s.wbAggregateApply(req, plan2)
	if err != nil || added2 != 0 || created2 || len(saved2.AllInputs()) != 8 {
		t.Fatalf("重复应用应保持幂等：err=%v added=%d created=%v inputs=%d",
			err, added2, created2, len(saved2.AllInputs()))
	}
}

// 同名模型已存在时只追加缺失组合，原有 inputs 一条都不能丢。
func TestWBAggregateAppendKeepsExisting(t *testing.T) {
	s := newTestServer(t)
	p1, p2 := addWBProvider(t, s, "wb-a"), addWBProvider(t, s, "wb-b")
	old, err := s.st.SaveModel(store.Model{
		Name: "HY4", UpstreamName: "legacy-only", Capability: store.CapChat, Enabled: true,
		Inputs: []store.ModelInput{{ProviderID: p1.ID, UpstreamName: "legacy-only"}},
		Remark: "原有备注",
	})
	if err != nil {
		t.Fatalf("建旧模型失败：%v", err)
	}
	req := wbAggregateReq{
		Name: "HY4", ProviderIDs: []int64{p1.ID, p2.ID},
		UpstreamNames: []string{"m1", "m2"},
	}
	plan, err := s.wbAggregatePlan(req)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Exists || plan.ExistingCount != 1 || len(plan.Inputs) != 4 {
		t.Fatalf("期望保留 1 条 + 新增 4 条：exists=%v existing=%d new=%d",
			plan.Exists, plan.ExistingCount, len(plan.Inputs))
	}
	saved, added, created, err := s.wbAggregateApply(req, plan)
	if err != nil || created || added != 4 || len(saved.AllInputs()) != 5 {
		t.Fatalf("追加异常：err=%v created=%v added=%d inputs=%d", err, created, added, len(saved.AllInputs()))
	}
	if saved.Remark != old.Remark {
		t.Fatalf("原有备注被覆盖：%q", saved.Remark)
	}
	if saved.AllInputs()[0].UpstreamName != "legacy-only" {
		t.Fatal("原有上游顺序/内容被改动")
	}
}

// 只允许 WorkBuddy 渠道参与聚合。
func TestWBAggregateRejectsNonWB(t *testing.T) {
	s := newTestServer(t)
	wb := addWBProvider(t, s, "wb-a")
	other, err := s.st.SaveProvider(store.Provider{
		Name: "openai-x", Kind: store.KindOpenAI, Enabled: true,
		BaseURLs: []string{"https://api.example.com/v1"}, APIKeys: []string{"sk-x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.wbAggregatePlan(wbAggregateReq{
		Name: "HY4", ProviderIDs: []int64{wb.ID, other.ID}, UpstreamNames: []string{"m1"},
	})
	if err == nil {
		t.Fatal("混合非 WorkBuddy 渠道应被拒绝")
	}
}

// 新授权渠道自动接入：只动纯 WB 模型，按模型已有的上游模型名各补一条，幂等。
func TestWBAttachProviderToModels(t *testing.T) {
	s := newTestServer(t)
	p1, p2, p3 := addWBProvider(t, s, "wb-a"), addWBProvider(t, s, "wb-b"), addWBProvider(t, s, "wb-new")
	other, err := s.st.SaveProvider(store.Provider{
		Name: "openai-x", Kind: store.KindOpenAI, Enabled: true,
		BaseURLs: []string{"https://api.example.com/v1"}, APIKeys: []string{"sk-x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 纯 WB 聚合模型：2 渠道 × 2 上游模型。
	if _, err := s.st.SaveModel(store.Model{
		Name: "HY4", UpstreamName: "m1", Capability: store.CapChat, Enabled: true,
		Inputs: []store.ModelInput{
			{ProviderID: p1.ID, UpstreamName: "m1"}, {ProviderID: p1.ID, UpstreamName: "m2"},
			{ProviderID: p2.ID, UpstreamName: "m1"}, {ProviderID: p2.ID, UpstreamName: "m2"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// 混了非 WB 渠道的模型：不该被动。
	if _, err := s.st.SaveModel(store.Model{
		Name: "mixed", UpstreamName: "m1", Capability: store.CapChat, Enabled: true,
		Inputs: []store.ModelInput{
			{ProviderID: p1.ID, UpstreamName: "m1"}, {ProviderID: other.ID, UpstreamName: "m1"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	attached, added, err := s.wbAttachProviderToModels(p3.ID)
	if err != nil || attached != 1 || added != 2 {
		t.Fatalf("期望接入 1 个模型 / 新增 2 条：err=%v attached=%d added=%d", err, attached, added)
	}
	hy4, err := s.st.GetModelByName("HY4")
	if err != nil {
		t.Fatal(err)
	}
	if len(hy4.AllInputs()) != 6 {
		t.Fatalf("HY4 应有 6 条上游，实际 %d", len(hy4.AllInputs()))
	}
	mixed, _ := s.st.GetModelByName("mixed")
	if len(mixed.AllInputs()) != 2 {
		t.Fatalf("混合模型不该被改动，实际 %d 条", len(mixed.AllInputs()))
	}
	// 再来一次必须完全幂等。
	attached2, added2, err := s.wbAttachProviderToModels(p3.ID)
	if err != nil || attached2 != 0 || added2 != 0 {
		t.Fatalf("重复接入应无变化：err=%v attached=%d added=%d", err, attached2, added2)
	}
}

// 建模时自动带上渠道模型库的模态标注：视觉上游不用再手工声明。
func TestWBAggregateFillsCatalogModalities(t *testing.T) {
	s := newTestServer(t)
	p := addWBProvider(t, s, "wb-mod")
	if _, _, err := s.st.ImportCatalogModels(p.ID, []store.CatalogModel{
		{ModelID: "hy4-preview", Capability: store.CapChat, Enabled: true, InputModalities: []string{"text", "image"}},
		{ModelID: "plain", Capability: store.CapChat, Enabled: true},
	}); err != nil {
		t.Fatalf("导入模型库失败：%v", err)
	}
	req := wbAggregateReq{
		Name:          "MODAGG",
		ProviderIDs:   []int64{p.ID},
		UpstreamNames: []string{"hy4-preview", "plain"},
	}
	plan, err := s.wbAggregatePlan(req)
	if err != nil {
		t.Fatalf("出计划失败：%v", err)
	}
	byName := map[string]store.ModelInput{}
	for _, in := range plan.Inputs {
		byName[in.UpstreamName] = in
	}
	if got := byName["hy4-preview"].InputModalities; !equalStrings(got, []string{"text", "image"}) {
		t.Fatalf("建模未自动带上模型库模态标注：%v", got)
	}
	if got := byName["plain"].InputModalities; len(got) != 0 {
		t.Fatalf("无标注的上游应留空走名字推断，实际 %v", got)
	}
	saved, _, created, err := s.wbAggregateApply(req, plan)
	if err != nil || !created {
		t.Fatalf("应用失败：err=%v created=%v", err, created)
	}
	for _, in := range saved.AllInputs() {
		if in.UpstreamName == "hy4-preview" && !equalStrings(in.InputModalities, []string{"text", "image"}) {
			t.Fatalf("落库后模态标注丢失：%+v", in)
		}
	}
}
