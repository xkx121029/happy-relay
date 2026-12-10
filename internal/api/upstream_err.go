package api

// upstream_err.go —— 上游失败的「加工层」。
//
// 背景：上游（尤其 WorkBuddy / 腾讯系网关）失败时回的 body 是自己的一套形状，
// 比如：
//
//	{"code":-102,"message":"network request failed: system exception (code: -102)",
//	 "request_id":"req_b98411c5-..."}
//
// 以前中继把 err.Error() 直接塞进 message 字段原样透传，IDE 客户端（TRAE、Cursor
// 这类）弹出来就是「code=-102 system exception」，用户根本分不清是模型名写错了、
// 内网地址不通，还是上游抖了一下。这里统一加工：
//
//   - message：一句中文人话 + 上游可读原因 + 上游状态码，能重试的明确标「可重试」
//   - upstream：原始状态码 / 上游业务码 / 上游 request_id / body 截断留存
//   - request_id：中继自己的 ID（writeErr 自动补），用来在中继日志里定位这次调用
//
// 加工掉的是噪音，留下的证据一样不少——出事时照样能把上游 body 翻出来对账。

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"happy-relay/internal/relay"
)

// upstreamBodyLimit 是回给客户端的原始 body 截断长度（按字符算）。
// 上游有时回整页 HTML（网关错误页），不截断会把客户端日志刷爆。
const upstreamBodyLimit = 400

// upstreamClientStatus 决定这次上游失败该用哪个 HTTP 状态码回给客户端。
//
// 关键取舍：上游的 401/403 往往是「我们这条渠道的密钥坏了」，不是客户端
// 的 sk- 有问题。原样透传会让客户端误以为自己的密钥失效、去重置配置；
// 所以 4xx 里只有「请求本身不合法」（400/422）和限流/超限（429/413）值得透传，
// 其余一律按 502「上游异常」上报。
func upstreamClientStatus(err error) int {
	return relay.ClientStatusFor(err)
}

// setRetryAfter 在上游给了 Retry-After 时把它透传给客户端，
// 让客户端按上游真实节奏退避，而不是自己瞎猜一个间隔反复重试。
func setRetryAfter(w http.ResponseWriter, err error) {
	if d := relay.RetryAfterOf(err); d > 0 {
		secs := int(d.Seconds())
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
}

// upstreamErrFields 把一次上游失败翻译成「人话 + 结构化细节」。
// 返回的 map 直接作为 writeErr / codec.Error 的 extra 使用，nil 表示没有额外信息。
func upstreamErrFields(err error) (string, map[string]any) {
	if err == nil {
		return "上游返回错误", nil
	}
	// 多渠道全失败的聚合错误：message 用「#渠道号:错误码」汇总（一眼看出哪几个
	// 渠道在拖后腿），extra 里带每个渠道的结构化明细。request_id 由 writeErr
	// 统一回填到 error.request_id，流式分支另行拼进 message，这里不重复。
	if fe, ok := relay.AsFailover(err); ok {
		msg := relay.FailoverSummary(fe.Attempts)
		extra := map[string]any{
			"attempts": fe.Attempts,
			"codes":    relay.FailoverCodes(fe.Attempts),
		}
		// 最后一条上游错误的细节（status/上游业务码/上游 request_id/body）照旧带，
		// 方便拿它去和中转站日志对账。
		var ue *relay.UpstreamError
		if errors.As(fe.Last, &ue) {
			detail := map[string]any{}
			if ue.StatusCode > 0 {
				detail["status"] = ue.StatusCode
			}
			raw := strings.TrimSpace(ue.Body)
			if raw == "" && strings.HasPrefix(strings.TrimSpace(ue.Message), "{") {
				raw = strings.TrimSpace(ue.Message)
			}
			if raw != "" {
				detail["body"] = truncateRunes(raw, upstreamBodyLimit)
				if code, _, reqID, ok := parseUpstreamBody(raw); ok {
					if code != nil {
						detail["code"] = code
					}
					if reqID != "" {
						detail["request_id"] = reqID
					}
				}
			}
			if hint := upstreamHint(ue.StatusCode); hint != "" {
				detail["hint"] = hint
			}
			if len(detail) > 0 {
				extra["upstream"] = detail
			}
		}
		return msg, extra
	}
	var ue *relay.UpstreamError
	if !errors.As(err, &ue) {
		// 不是上游错误（本地构造错误、序列化失败等）：保持原样，别硬套上游话术。
		return err.Error(), nil
	}

	readable := strings.TrimSpace(ue.Message)
	detail := map[string]any{}
	if ue.StatusCode > 0 {
		detail["status"] = ue.StatusCode
	}

	raw := strings.TrimSpace(ue.Body)
	if raw == "" && strings.HasPrefix(strings.TrimSpace(ue.Message), "{") {
		// 少数适配器只把 body 记进 Message，这里兜一遍。
		raw = strings.TrimSpace(ue.Message)
	}
	if raw != "" {
		detail["body"] = truncateRunes(raw, upstreamBodyLimit)
		if code, msg, reqID, ok := parseUpstreamBody(raw); ok {
			if code != nil {
				detail["code"] = code
			}
			if reqID != "" {
				detail["request_id"] = reqID
			}
			// 从信封里解析出来的原因比 ue.Message 更准（后者可能只是 "系统异常"）。
			if msg != "" {
				readable = msg
			}
		}
	}
	if readable == "" {
		readable = "上游没有给出原因"
	}

	retryable := ue.StatusCode == 0 || ue.StatusCode >= 500 || ue.StatusCode == 429
	if retryable {
		detail["retryable"] = true
	}
	if hint := upstreamHint(ue.StatusCode); hint != "" {
		detail["hint"] = hint
	}

	var msg string
	if ue.StatusCode > 0 {
		msg = fmt.Sprintf("上游渠道异常（HTTP %d）：%s", ue.StatusCode, readable)
	} else {
		msg = "上游网络异常：" + readable
	}
	if retryable {
		msg += "（可直接重试）"
	}
	if len(detail) == 0 {
		return msg, nil
	}
	return msg, map[string]any{"upstream": detail}
}

// parseUpstreamBody 从上游错误体里抠出 code / 可读原因 / request_id。
// 兼容三种常见信封：{"code":..,"message":..}、{"code":..,"msg":..,"displayMsg":{"zh":..}}、
// 以及 OpenAI 原生 {"error":{"message":..,"code":..}}。
func parseUpstreamBody(raw string) (code any, msg, reqID string, ok bool) {
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return nil, "", "", false
	}
	ok = true

	// OpenAI 原生信封先展开一层。
	target := m
	if inner, isMap := m["error"].(map[string]any); isMap {
		target = inner
	}
	if c, exists := target["code"]; exists {
		switch v := c.(type) {
		case float64:
			code = int64(v)
		case string:
			if strings.TrimSpace(v) != "" {
				code = v
			}
		}
	}
	msg = firstNonEmpty(
		nestedString(target, "displayMsg", "zh"),
		nestedString(target, "displayMsg", "en"),
		str(target["message"]),
		str(target["msg"]),
		str(target["detail"]),
	)
	reqID = firstNonEmpty(
		str(target["request_id"]), str(target["requestId"]), str(target["req_id"]),
		str(m["request_id"]), str(m["requestId"]),
	)
	return code, strings.TrimSpace(msg), reqID, ok
}

// upstreamHint 按状态码给一句排障方向，省得用户拿着 401 去查模型名。
func upstreamHint(status int) string {
	switch {
	case status == 0:
		return "中继到上游的网络层失败（DNS/连接/TLS/超时），先确认上游地址与出口代理"
	case status == 401, status == 403:
		return "上游鉴权失败：检查该渠道的密钥/授权是否过期，或模型是否被该账号允许"
	case status == 404:
		return "上游没有这个接口或模型：检查渠道 BaseURL 里的版本段与模型名"
	case status == 429:
		return "上游限流或额度用尽，稍后重试或换渠道"
	case status == 400, status == 422:
		return "上游认为请求不合法：多为模型名、参数或协议不匹配"
	case status >= 500:
		return "上游服务侧故障，通常重试或换渠道即可恢复"
	}
	return ""
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func str(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func nestedString(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[k]
	}
	return str(cur)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
