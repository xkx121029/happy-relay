package store

import "testing"

// 删渠道后模型的上游引用必须同步清理：inputs（权威字段）与 provider_ids 都不能残留死渠道。
func TestDeleteProviderDetachesModelInputs(t *testing.T) {
	s := newCacheTestStore(t)
	p1, err := s.SaveProvider(Provider{Name: "p1", Kind: KindOpenAI, BaseURLs: []string{"https://a.example.com/v1"}, APIKeys: []string{"sk-a"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.SaveProvider(Provider{Name: "p2", Kind: KindOpenAI, BaseURLs: []string{"https://b.example.com/v1"}, APIKeys: []string{"sk-b"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.SaveModel(Model{Name: "m-multi", UpstreamName: "glm-x", Capability: CapChat, Enabled: true,
		Inputs: []ModelInput{
			{ProviderID: p1.ID, UpstreamName: "glm-a"},
			{ProviderID: p2.ID, UpstreamName: "glm-b"},
		}})
	if err != nil {
		t.Fatal(err)
	}

	// 删除 p1：模型的 inputs 必须只剩 p2，provider_ids 同步。
	if err := s.DeleteProvider(p1.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetModel(m.ID)
	if err != nil {
		t.Fatalf("多渠道绑定的模型不应被删除：%v", err)
	}
	if len(got.Inputs) != 1 || got.Inputs[0].ProviderID != p2.ID || got.Inputs[0].UpstreamName != "glm-b" {
		t.Fatalf("inputs 残留死渠道：%+v", got.Inputs)
	}
	if ids := got.AllProviderIDs(); len(ids) != 1 || ids[0] != p2.ID {
		t.Fatalf("provider_ids 未同步：%v", ids)
	}

	// 删除 p2：模型仅剩这一处绑定 → 整行级联删除。
	if err := s.DeleteProvider(p2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetModel(m.ID); err == nil {
		t.Fatal("仅绑定已删渠道的模型应被级联删除")
	}
}
