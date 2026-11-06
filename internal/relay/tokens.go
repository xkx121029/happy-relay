package relay

import (
	"encoding/json"
	"unicode"
)

// imageTokensMedium 是单张图片的上下文开销估值（中档）。
// 各供应商算法差异较大（低细节约 85，高细节可达数千），这里按图片体积分档取
// 偏保守的中间值，仅用于容量规划，不参与计费。
const (
	imageTokensSmall  = 800  // ≤100KB：截图 / 缩略图
	imageTokensMedium = 1400 // ≤700KB：常规照片
	imageTokensLarge  = 2200 // 更大：高分辨率原图
)

// imageTokenCost 按解码后的图片字节量选档；URL 引用看不到体积，按中档估。
func imageTokenCost(bytesLen int) int {
	switch {
	case bytesLen <= 100*1024:
		return imageTokensSmall
	case bytesLen <= 700*1024:
		return imageTokensMedium
	default:
		return imageTokensLarge
	}
}

// EstimateTokens 估算一段文本的 token 数。
// 采用「CJK 每字约 1 token、其余每 4 字符约 1 token」的通用经验值，
// 对中英混排足够接近，且不引入 tokenizer 依赖。
func EstimateTokens(s string) int {
	if s == "" {
		return 0
	}
	cjk, other := 0, 0
	for _, r := range s {
		switch {
		case isCJK(r):
			cjk++
		case !unicode.IsSpace(r):
			other++
		}
	}
	n := cjk + (other+3)/4
	if n == 0 {
		n = 1
	}
	return n
}

// isCJK 判断是否为中日韩文字或全角标点（这类字符普遍接近 1 字 1 token）。
func isCJK(r rune) bool {
	switch {
	case r >= 0x4E00 && r <= 0x9FFF, // 中日韩统一表意文字
		r >= 0x3400 && r <= 0x4DBF, // 扩展 A 区
		r >= 0x3000 && r <= 0x303F, // 中文标点
		r >= 0xFF00 && r <= 0xFFEF, // 全角字符
		r >= 0x3040 && r <= 0x30FF, // 日文假名
		r >= 0xAC00 && r <= 0xD7AF: // 韩文
		return true
	}
	return false
}

// messageTokens 估算单条消息的 token 开销：角色/分隔符 + 正文 + 思考 +
// 图片 + 工具调用。裁剪循环按条累减，避免每删一条都把整段会话重扫一遍。
func messageTokens(msg ChatMessage) int {
	total := 4 // 每条消息的角色与分隔符开销
	total += EstimateTokens(msg.Content)
	total += EstimateTokens(msg.Reasoning)
	for _, part := range msg.Parts {
		if part.Type == "image" {
			total += imageTokenCost(len(part.Data))
		}
	}
	for _, tc := range msg.ToolCalls {
		total += EstimateTokens(tc.Name) + EstimateTokens(tc.Arguments) + 8
	}
	return total
}

// fixedTokens 估算与消息列表无关、随请求整体透传的开销：tools 定义，
// 以及 Options 里的其它对象/长字符串。典型是 response_format 的 json_schema，
// 动辄上千 token，漏算会让容量规划明显偏乐观。
// 数字 / 布尔等标量只占几个 token，忽略不计。
func fixedTokens(in *ChatInput) int {
	if in == nil {
		return 0
	}
	total := 0
	for k, v := range in.Options {
		if k == "tools" {
			if tools, ok := v.([]any); ok && len(tools) > 0 {
				if b, err := json.Marshal(tools); err == nil {
					total += EstimateTokens(string(b))
				}
			}
			continue
		}
		switch x := v.(type) {
		case string:
			total += EstimateTokens(x)
		case map[string]any, []any:
			if b, err := json.Marshal(x); err == nil {
				total += EstimateTokens(string(b))
			}
		}
	}
	return total
}

// EstimateChatTokens 估算一次对话请求的输入 token 总量。
// 结果恒等于「固定开销 + 各条消息开销之和」，因此裁剪时可以 O(1) 累减，
// 不必每删一条消息就重新估算整个会话（旧实现在超长会话下是 O(n²)）。
func EstimateChatTokens(in *ChatInput) int {
	if in == nil {
		return 0
	}
	total := fixedTokens(in)
	for _, msg := range in.Messages {
		total += messageTokens(msg)
	}
	return total
}
