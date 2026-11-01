package relay

// 渠道绑定前向代理后，引擎应把出口改写成 https://<中继>/p/<slug> 并注入 X-Proxy-Key。

import (
	"path/filepath"
	"testing"

	"happy-relay/internal/store"
)

func newFPTestEngine(t *testing.T, publicURL string) (*Engine, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "fp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := NewEngine(st, 3, 60, 60)
	e.SetPublicURL(publicURL)
	return e, st
}

func TestForwardProxyRewrite(t *testing.T) {
	e, st := newFPTestEngine(t, "https://relay.example.com")

	px, err := st.SaveProxy(store.ForwardProxy{
		Name:      "test-proxy",
		Slug:      "testslug",
		TargetBase: "https://up.example.com",
		AccessKey: "ak-secret",
		Enabled:   true,
	})
	if err != nil {
		t.Fatal(err)
	}

	p, err := st.SaveProvider(store.Provider{
		Name:           "bound",
		Kind:           "openai",
		BaseURLs:       []string{"https://real.example.com/v1"},
		APIKeys:        []string{"sk-x"},
		Headers:        map[string]string{"X-Foo": "bar"},
		Enabled:        true,
		ForwardProxyID: px.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	cands := e.candidates(p)
	if len(cands) != 1 {
		t.Fatalf("期望 1 个候选，实际 %d", len(cands))
	}
	c := cands[0]
	wantURL := "https://relay.example.com/p/testslug"
	if c.BaseURL != wantURL {
		t.Fatalf("出口应改写成 %s，实际 %s", wantURL, c.BaseURL)
	}
	if c.Headers["X-Proxy-Key"] != "ak-secret" {
		t.Fatalf("应注入 X-Proxy-Key=ak-secret，实际 %q", c.Headers["X-Proxy-Key"])
	}
	if c.Headers["X-Foo"] != "bar" {
		t.Fatalf("原有 Headers 应保留，X-Foo=%q", c.Headers["X-Foo"])
	}
}

func TestForwardProxyDisabledSkipsRewrite(t *testing.T) {
	e, st := newFPTestEngine(t, "https://relay.example.com")

	px, err := st.SaveProxy(store.ForwardProxy{
		Name:      "off",
		Slug:      "offslug",
		TargetBase: "https://up.example.com",
		AccessKey: "ak-off",
		Enabled:   false, // 关键：禁用
	})
	if err != nil {
		t.Fatal(err)
	}

	p, err := st.SaveProvider(store.Provider{
		Name:           "bound-but-off",
		Kind:           "openai",
		BaseURLs:       []string{"https://real.example.com/v1"},
		APIKeys:        []string{"sk-x"},
		Enabled:        true,
		ForwardProxyID: px.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	cands := e.candidates(p)
	if len(cands) != 1 {
		t.Fatalf("期望 1 个候选，实际 %d", len(cands))
	}
	if cands[0].BaseURL != "https://real.example.com/v1" {
		t.Fatalf("代理禁用时不应改写出口，实际 %s", cands[0].BaseURL)
	}
	if _, ok := cands[0].Headers["X-Proxy-Key"]; ok {
		t.Fatalf("代理禁用时不应注入 X-Proxy-Key")
	}
}

func TestForwardProxyNoPublicURLSkipsRewrite(t *testing.T) {
	e, st := newFPTestEngine(t, "") // 未配置对外地址

	px, err := st.SaveProxy(store.ForwardProxy{
		Name:      "p",
		Slug:      "slug",
		TargetBase: "https://up.example.com",
		AccessKey: "ak",
		Enabled:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.SaveProvider(store.Provider{
		Name:           "bound",
		Kind:           "openai",
		BaseURLs:       []string{"https://real.example.com/v1"},
		APIKeys:        []string{"sk-x"},
		Enabled:        true,
		ForwardProxyID: px.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	cands := e.candidates(p)
	if cands[0].BaseURL != "https://real.example.com/v1" {
		t.Fatalf("未配置 PublicURL 时不应改写出口，实际 %s", cands[0].BaseURL)
	}
}

func TestNoForwardProxyUnchanged(t *testing.T) {
	e, st := newFPTestEngine(t, "https://relay.example.com")
	p, err := st.SaveProvider(store.Provider{
		Name:     "plain",
		Kind:     "openai",
		BaseURLs: []string{"https://real.example.com/v1"},
		APIKeys:  []string{"sk-x"},
		Enabled:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cands := e.candidates(p)
	if cands[0].BaseURL != "https://real.example.com/v1" {
		t.Fatalf("未绑定代理时出口应保持不变，实际 %s", cands[0].BaseURL)
	}
	if _, ok := cands[0].Headers["X-Proxy-Key"]; ok {
		t.Fatalf("未绑定代理时不应注入 X-Proxy-Key")
	}
}
