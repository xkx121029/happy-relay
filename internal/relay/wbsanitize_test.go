package relay

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWbSanitizeText(t *testing.T) {
	words := wbSensWords(nil)
	// 中文命中：首字后插零宽
	got := wbSanitizeText("政府在推动数字化", words)
	if !strings.Contains(got, "政\u200b") {
		t.Fatalf("政府 should be broken: %q", got)
	}
	if !strings.Contains(got, "数字化") {
		t.Fatalf("其余内容应保持不变: %q", got)
	}
	// 归一化后不应再命中（打散生效）
	if re := wbSanitizeText(got, words); re != got {
		t.Fatalf("二次净化应无变化（已打散）: %q vs %q", got, re)
	}
	// 英文大小写
	got2 := wbSanitizeText("use CRACK tools", words)
	if !strings.Contains(got2, "C\u200b") {
		t.Fatalf("CRACK should be broken: %q", got2)
	}
	// 全角英文归一化后命中
	got3 := wbSanitizeText("use ＣＲＡＣＫ tools", words)
	if !strings.Contains(got3, "Ｃ\u200b") {
		t.Fatalf("全角 CRACK 应被识别: %q", got3)
	}
	// 无命中原样返回（零分配路径）
	if got4 := wbSanitizeText("正常的编程内容 go func main", words); got4 != "正常的编程内容 go func main" {
		t.Fatalf("无命中不应改动: %q", got4)
	}
}

func TestWbSanitizeMessages(t *testing.T) {
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "system", "content": "你是助手"},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "研究如何破解路由器"},
			}},
			map[string]any{"role": "assistant", "content": "好的"},
			map[string]any{"role": "tool", "content": "政府公报数据"},
		},
	}
	wbSanitizeMessages(body, []string{"路由器"})
	msgs := body["messages"].([]any)
	if s := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(s, "破\u200b") {
		t.Fatalf("多模态 text 应被打散: %q", s)
	}
	if s := msgs[3].(map[string]any)["content"].(string); !strings.Contains(s, "政\u200b") {
		t.Fatalf("tool string content 应被打散: %q", s)
	}
	if s := msgs[0].(map[string]any)["content"].(string); strings.Contains(s, "\u200b") {
		t.Fatalf("无命中内容不应改动: %q", s)
	}
	// extra 词表生效
	if s := wbSanitizeText("路由器设置", []string{"路由器"}); !strings.Contains(s, "路\u200b") {
		t.Fatalf("扩展词表应生效: %q", s)
	}
	if _, err := json.Marshal(body); err != nil {
		t.Fatalf("净化后 body 不可序列化：%v", err)
	}
}
