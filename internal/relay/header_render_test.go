package relay

import "testing"

func TestRenderHeaderValueKeyPlaceholder(t *testing.T) {
	got := RenderHeaderValue("Bearer {{key}}", "sk-abc")
	if got != "Bearer sk-abc" {
		t.Fatalf("应替换密钥占位，实际 %q", got)
	}
	// 无占位符时原样返回，不应破坏普通头。
	if got := RenderHeaderValue("desktop-windows", "sk-abc"); got != "desktop-windows" {
		t.Fatalf("普通头不应被改动，实际 %q", got)
	}
	// 未配置密钥时占位替换为空串（而不是留下字面量 {{key}}）。
	if got := RenderHeaderValue("Bearer {{key}}", ""); got != "Bearer " {
		t.Fatalf("空密钥应替换为空，实际 %q", got)
	}
}
