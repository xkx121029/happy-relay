package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// wbheartbeat.go — 以「网页端」形态给账号发一条真实聊天消息。
//
// 为什么要有这个：新导入的账号如果在观察期里一直零活动，就是一个
// 「注册完就扔」的空号形态。每天一条随机内容的真实对话能让账号保持
// 活跃痕迹，也不至于像批量脚本那样密集雷同。
//
// 与正常调用的差别只有两点，都经过线上实测（两种 UA 都回 200）：
//   - UA 用浏览器形态而非 WorkBuddy CLI 三段式，匹配网页端来源；
//   - 不做多轮、不带工具、只发一条，把成本和风险都压到最低。
//
// 注意：这不会让已被风控判定的账号复活——11140 是账号级封禁，
// 换请求头换内容都没用。它只影响「还没被判定」的账号的活跃度画像。

// WBWebUserAgent 是网页端（Chrome on Windows）的 UA。
// 实测该 UA 与 CLI UA 一样能通过上游校验，不必伪装成桌面客户端。
const WBWebUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36"

// WBHeartbeatResult 是一次心跳的结果。
type WBHeartbeatResult struct {
	Model     string
	// Prompt 是这次发出去的话题。带上它，面板的活动流水才能显示
	// 「发的是什么、回的是什么」——Meta 里只存得下一条回复，存不下提问。
	Prompt    string
	Reply     string // 上游回复的正文（已截断）
	LatencyMS int64
}

// WBHeartbeat 用网页端形态发一条单轮聊天，返回上游回复摘要。
// prompt 由调用方挑选（随机话题池），本函数只负责把请求发对。
func WBHeartbeat(ctx context.Context, acc wbAccount, model, prompt string) (WBHeartbeatResult, error) {
	return wbHeartbeatAt(ctx, WBBase(acc.Realm), acc, model, prompt)
}

// wbHeartbeatAt 是 WBHeartbeat 的可注入 base 版本，单测用 httptest 替身校验
// 出站 UA / 请求体形态，不必真的打上游。
func wbHeartbeatAt(ctx context.Context, base string, acc wbAccount, model, prompt string) (WBHeartbeatResult, error) {
	var out WBHeartbeatResult
	out.Model = model
	out.Prompt = prompt
	if strings.TrimSpace(prompt) == "" {
		return out, fmt.Errorf("心跳内容为空")
	}
	if acc.AccessToken == "" {
		return out, fmt.Errorf("账号没有可用令牌")
	}

	// 首条必须是 system：上游会拒掉首条非 system 的请求（11128）。
	// 这里的 system 文案刻意保持通用，像真人在网页端开新对话时的默认设定。
	body := map[string]any{
		"model": model,
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a helpful assistant."},
			map[string]any{"role": "user", "content": prompt},
		},
		"stream": true,
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return out, err
	}

	h := wbChatHeaders(acc)
	h["User-Agent"] = WBWebUserAgent
	h["Accept"] = "text/event-stream"
	// 网页端每开一个新对话就是一个新的会话标识；global 还需要整套 B3 追踪头。
	// 用随机 UUID 而不是稳定值：每次心跳在服务端看起来都该是一个全新对话。
	wbInjectSessionHeadersWithKey(h, acc.Realm, wbUUID())

	url := base + wbChatPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return out, err
	}
	for k, v := range h {
		req.Header.Set(k, v)
	}

	client := &http.Client{Transport: TransportForProxy(acc.Proxy), Timeout: 120 * time.Second}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return out, err
	}
	out.LatencyMS = time.Since(start).Milliseconds()
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
		return out, &UpstreamError{
			StatusCode: resp.StatusCode,
			Body:       string(raw),
			Message:    fmt.Sprintf("上游返回 %d：%s", resp.StatusCode, truncate(upstreamErrorMessage(string(raw)), 200)),
		}
	}

	// 上游强制流式，按 SSE 聚合出正文。只取 delta.content，思考链不要。
	var reply strings.Builder
	rd := newSSEReader(resp.Body)
	for {
		ev, ok, rerr := rd.Next()
		if rerr != nil {
			break // 已经收到内容就算成功，尾部中断不追究
		}
		if !ok {
			break
		}
		data := strings.TrimSpace(ev.Data)
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		for _, c := range chunk.Choices {
			reply.WriteString(c.Delta.Content)
		}
		if reply.Len() > 4096 {
			break
		}
	}
	out.Reply = truncate(reply.String(), 80)
	if out.Reply == "" {
		return out, fmt.Errorf("上游返回成功但没有正文")
	}
	return out, nil
}
