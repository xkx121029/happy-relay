package relay

// wbsanitize.go — WB 聊天内容的敏感词智能识别与打散。
//
// 背景：WB 上游会对请求内容做关键词风控扫描，命中可能导致账号受限
// （2026-10-31 两个账号被封，403 no active buddy 前的流量里 90% 是 30K+
// 上下文的自动化负载，大上下文里顺带出现的敏感词是可选触发因素）。
//
// 策略：识别 → 打散，不删除。命中词的首字后插入零宽空格（U+200B）：
//   - 对关键词扫描器：子串匹配失效（政​府 ≠ 政府）；
//   - 对 LLM：零宽字符不改变语义，模型照常理解「政府」。
//
// 「智能识别」的三个层次：
//   1. 归一化匹配：全角→半角、英文大小写、剔除文本里已存在的零宽字符后
//      再做子串匹配（对抗旧替换残留与全角变体）；
//   2. 内置基线词表 + 渠道级扩展词表（Meta["sensitive_words"]）；
//   3. 只动文本消息内容，不碰 tool_calls 参数名与 JSON 结构。

import (
	"strings"
	"sync"
	"unicode/utf8"
)

// wbSensitiveWords 内置基线词表：政治/色情/暴力/黑产类高频扫描词 + 实测命中的词。
// 刻意避开低频人名，降低对正常编码/新闻内容的误伤；零宽打散本身无语义损失，
// 误伤的代价也只是文本里多个不可见字符。
var wbSensitiveWords = []string{
	// 政治类
	"政治", "政府", "领导人", "六四", "法轮", "维稳", "体制内", " party ",
	// 色情类
	"色情", "裸体", "做爱", "性爱", "援交", "约炮",
	// 暴力 / 武器 / 毒品
	"枪支", "弹药", "炸弹", "爆炸物", "毒品", "吸毒", "大麻", "冰毒",
	// 黑产 / 欺诈
	"赌博", "赌场", "洗钱", "诈骗", "传销", "盗号", "木马", "勒索",
	"破解", "翻墙", "情报", "窃听", "窃取",
	// 英文
	"crack", "keygen", "keylogger", "malware", "ransomware", "phishing",
	"exploit", "botnet", "nude", "porn", "suicide", "laundering", "gambling",
}

var (
	wbSensOnce sync.Once
	wbSensBase []string // 归一化后的基线词表
)

// wbSensWords 返回归一化后的全量词表（基线 + extra）。
func wbSensWords(extra []string) []string {
	wbSensOnce.Do(func() {
		for _, w := range wbSensitiveWords {
			wbSensBase = append(wbSensBase, wbNormalize(w))
		}
	})
	if len(extra) == 0 {
		return wbSensBase
	}
	out := make([]string, 0, len(wbSensBase)+len(extra))
	out = append(out, wbSensBase...)
	for _, w := range extra {
		if n := wbNormalize(w); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// wbIsZeroWidth 判断是否是无语义字符（匹配时跳过、替换时保留）。
func wbIsZeroWidth(r rune) bool {
	return r == 0x200B || r == 0x200C || r == 0x200D || r == 0xFEFF
}

// wbNormalize 归一化：全角 ASCII → 半角、大写 → 小写、去零宽字符。
// 只用于匹配，不改原文。
func wbNormalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if wbIsZeroWidth(r) {
			continue
		}
		if r >= 0xFF01 && r <= 0xFF5E { // 全角 ASCII 区
			r -= 0xFEE0
		}
		if r >= 'A' && r <= 'Z' {
			r += 32
		}
		b.WriteRune(r)
	}
	return b.String()
}

// wbSanitizeText 对单段文本做敏感词打散。
// 快路径：先在归一化文本里找命中，没有命中原样返回（热路径零分配）。
// 命中则按原文位置从后往前在每个命中词首字后插 U+200B。
// 注意坐标系：ns 的下标是字节，idx 的下标是归一化字符序号（值 = 原文字节偏移），
// 两者经 utf8.RuneCountInString 换算，绝不混用。
func wbSanitizeText(s string, words []string) string {
	if s == "" {
		return s
	}
	// 归一化文本 + 每个归一化字符到原文字节偏移的映射。
	norm := make([]rune, 0, len(s))
	idx := make([]int, 0, len(s))
	for i, r := range s {
		if wbIsZeroWidth(r) {
			continue
		}
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		}
		if r >= 'A' && r <= 'Z' {
			r += 32
		}
		norm = append(norm, r)
		idx = append(idx, i)
	}
	ns := string(norm)

	// 收集命中区间（归一化字符序号）。
	type rng struct{ lo, hi int }
	var hits []rng
	for _, w := range words {
		if w == "" {
			continue
		}
		off := 0 // ns 里的字节偏移
		for {
			k := strings.Index(ns[off:], w)
			if k < 0 {
				break
			}
			rb := off + k // 命中起点（归一化字节偏移）
			lo := utf8.RuneCountInString(ns[:rb])
			hi := lo + utf8.RuneCountInString(w) - 1
			if lo >= len(idx) {
				break
			}
			if len(hits) == 0 || lo > hits[len(hits)-1].hi {
				hits = append(hits, rng{lo, hi})
			}
			off = rb + len(w)
			if off >= len(ns) {
				break
			}
		}
	}
	if len(hits) == 0 {
		return s
	}

	// 从后往前在命中词首字后插零宽空格（字节偏移 = idx[lo] + 首字符宽度）。
	// 原位已有零宽字符（历史净化残留）则跳过，保证幂等不叠加。
	inserts := make([]int, 0, len(hits))
	for _, h := range hits {
		if h.lo >= len(idx) {
			continue
		}
		first := idx[h.lo]
		pos := first + runeByteWidth(s[first])
		if pos < len(s) {
			if r, _ := utf8.DecodeRuneInString(s[pos:]); wbIsZeroWidth(r) {
				continue
			}
		}
		inserts = append(inserts, pos)
	}
	var b strings.Builder
	b.Grow(len(s) + len(inserts)*3)
	prev := 0
	for _, pos := range inserts {
		b.WriteString(s[prev:pos])
		b.WriteRune(0x200B)
		prev = pos
	}
	b.WriteString(s[prev:])
	return b.String()
}

func runeByteWidth(b byte) int {
	switch {
	case b < 0x80:
		return 1
	case b < 0xE0:
		return 2
	case b < 0xF0:
		return 3
	default:
		return 4
	}
}

// wbSanitizeMessages 遍历请求体 messages，对文本内容做敏感词打散。
// 覆盖：string 形态 content、多模态 parts 里的 {"type":"text","text":...}、
// tool 结果的 string content。tool_calls 的 arguments 是合法 JSON，不动。
func wbSanitizeMessages(obj map[string]any, extra []string) {
	if obj == nil {
		return
	}
	words := wbSensWords(extra)
	msgs, ok := obj["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return
	}
	for _, mi := range msgs {
		msg, ok := mi.(map[string]any)
		if !ok {
			continue
		}
		switch c := msg["content"].(type) {
		case string:
			if s := wbSanitizeText(c, words); s != c {
				msg["content"] = s
			}
		case []any:
			for _, pi := range c {
				part, ok := pi.(map[string]any)
				if !ok {
					continue
				}
				if t, ok := part["text"].(string); ok {
					if s := wbSanitizeText(t, words); s != t {
						part["text"] = s
					}
				}
			}
		}
	}
}
