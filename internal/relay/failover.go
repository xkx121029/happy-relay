package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/store"
)

// ---------- 故障自愈事件（relay → api 的单向通知） ----------
//
// relay 层不依赖 api 层（会循环引用），这里只定义事件与回调签名，
// 具体处理由 api 层注入（见 agent_fault.go）。回调是只读通知：relay 照常走
// 故障转移/熔断，不等待、不依赖 Agent 的处理结果，Agent 挂掉也不影响转发。

// AnomalyKind 区分异常类型，供 Agent 采用不同处理策略。
type AnomalyKind string

const (
	// AnomalyNonStandard 表示「HTTP 200 但响应里藏 error 信封」这类伪成功：
	// 过去被当空流吞掉，客户端零输出、日志 200/0 token。
	AnomalyNonStandard AnomalyKind = "non_standard"
)

// AnomalyEvent 是一次值得 Agent 介入的渠道异常。
type AnomalyEvent struct {
	ProviderID   int64       `json:"provider_id"`
	ProviderName string      `json:"provider_name"`
	Model        string      `json:"model"`    // 对外模型名
	Upstream     string      `json:"upstream"` // 命中的上游模型名
	Kind         AnomalyKind `json:"kind"`
	Code         string      `json:"code"`    // 上游业务码（get_channel_failed / model_not_found 等）
	Message      string      `json:"message"` // 可读原因
	At           time.Time   `json:"at"`
}

// anomalyFromError 从一次渠道失败里提取异常事件。
// 只有带 NonStandard 标记的 UpstreamError 才产生事件——普通 401/429/5xx
// 由既有熔断/自动禁用处理，不需要惊动 Agent。
func anomalyFromError(p store.Provider, model, upstream string, err error) *AnomalyEvent {
	var ue *UpstreamError
	if !errors.As(err, &ue) || !ue.NonStandard {
		return nil
	}
	return &AnomalyEvent{
		ProviderID:   p.ID,
		ProviderName: p.Name,
		Model:        model,
		Upstream:     upstream,
		Kind:         AnomalyNonStandard,
		Code:         bizCodeFromBody(ue.Body),
		Message:      ue.Message,
		At:           time.Now(),
	}
}

// failover.go —— 「遍历所有渠道后再报错」的错误收集与透传格式。
//
// 旧行为：某个渠道报错就把它原样返回（尤其 400/422 会立刻中断），客户端
// 只看得到最后一条错误，既不知道前面试过哪些渠道，也无法判断是不是个别
// 渠道配置错了。这里改成：一次调用里尝试过的每个渠道都留一条记录，全部
// 失败后统一用「渠道号+上游错误码」的格式回报，方便一眼定位是哪几个渠道
// 在拖后腿。
//
// 只做「收集 + 格式化」，不改调度顺序、不改健康度计分。

// FailoverAttempt 是一次渠道尝试的失败记录。
type FailoverAttempt struct {
	ProviderID   int64  `json:"provider_id"`   // 渠道号（面板里的 #N）
	ProviderName string `json:"provider_name"` // 渠道名，便于人读
	Upstream     string `json:"upstream"`      // 命中的上游模型名
	StatusCode   int    `json:"status"`        // 上游 HTTP 状态码；0 表示传输层/本地错误
	BizCode      string `json:"code"`          // 上游业务码（如 -102 / insufficient_quota），可能为空
	Message      string `json:"message"`       // 上游可读原因（截断）
}

// FailoverError 聚合一次调用里所有渠道的失败，实现 error 接口。
// 它同时 Unwrap 到 lastErr，保证 errors.As(err, &UpstreamError{}) 仍能取到
// 最后一条上游错误——熔断、自动禁用、Retry-After 等既有判定不用改。
type FailoverError struct {
	Attempts []FailoverAttempt
	Last     error
}

func (e *FailoverError) Error() string { return FailoverSummary(e.Attempts) }

// Unwrap 让 errors.Is/As 穿透到最后一条真实错误。
func (e *FailoverError) Unwrap() error { return e.Last }

// AsFailover 从错误链里取出 FailoverError，供 api 层结构化透传。
func AsFailover(err error) (*FailoverError, bool) {
	var fe *FailoverError
	ok := errors.As(err, &fe)
	return fe, ok
}

// FailoverSummary 把尝试记录格式化成「#渠道号:错误码」的一行汇总。
// 例：所有 3 个渠道均失败：#4:400 #7:429 #12:-102
// 无记录或非 HTTP 错误时用 net 标记，不会返回空串。
func FailoverSummary(attempts []FailoverAttempt) string {
	if len(attempts) == 0 {
		return "所有渠道均失败"
	}
	parts := make([]string, 0, len(attempts))
	for _, a := range attempts {
		code := a.BizCode
		if code == "" {
			code = statusCodeLabel(a.StatusCode)
		}
		parts = append(parts, fmt.Sprintf("#%d:%s", a.ProviderID, code))
	}
	return fmt.Sprintf("所有 %d 个渠道均失败：%s", len(attempts), strings.Join(parts, " "))
}

// FailoverCodes 返回「#渠道号:错误码」列表（不含前缀），供结构化字段使用。
func FailoverCodes(attempts []FailoverAttempt) []string {
	out := make([]string, 0, len(attempts))
	for _, a := range attempts {
		code := a.BizCode
		if code == "" {
			code = statusCodeLabel(a.StatusCode)
		}
		out = append(out, fmt.Sprintf("#%d:%s", a.ProviderID, code))
	}
	return out
}

func statusCodeLabel(status int) string {
	if status == 0 {
		return "net"
	}
	return strconv.Itoa(status)
}

// attemptFromError 从一次失败里提取渠道号与错误码，构造尝试记录。
// 业务码优先取 UpstreamError.Body 里的 code（数字或字符串都认）。
func attemptFromError(p store.Provider, upstream string, err error) FailoverAttempt {
	a := FailoverAttempt{
		ProviderID:   p.ID,
		ProviderName: p.Name,
		Upstream:     upstream,
	}
	if err == nil {
		return a
	}
	var ue *UpstreamError
	if errors.As(err, &ue) {
		a.StatusCode = ue.StatusCode
		a.BizCode = bizCodeFromBody(ue.Body)
		msg := strings.TrimSpace(ue.Message)
		if msg == "" {
			msg = strings.TrimSpace(ue.Body)
		}
		// JSON body 不塞进消息，避免客户端弹一坨原始报文。
		if strings.HasPrefix(msg, "{") {
			msg = ""
		}
		if len(msg) > 160 {
			msg = msg[:160]
		}
		a.Message = msg
	} else {
		a.Message = err.Error()
		if len(a.Message) > 160 {
			a.Message = a.Message[:160]
		}
	}
	return a
}

// attemptCollector 在一次调用里收集各渠道的失败记录。
// 按渠道号去重：同一渠道内换入口/密钥的多次失败只保留最后一条（错误码口径一致），
// 这样「#渠道号:错误码」列表里每个渠道只出现一次。
type attemptCollector struct {
	byID  map[int64]int // providerID -> attempts 下标
	list  []FailoverAttempt
	limit int // 0 不限
}

func newAttemptCollector(limit int) *attemptCollector {
	return &attemptCollector{byID: map[int64]int{}, limit: limit}
}

// add 记录一次失败。返回 true 表示还能继续尝试下一个渠道，false 表示已达上限。
func (c *attemptCollector) add(p store.Provider, upstream string, err error) bool {
	if c.reachedLimit() {
		// 已达上限：不再接纳新渠道。同渠道的最后一次覆盖仍允许，
		// 保证「#渠道号:错误码」反映的是该渠道最后一次真实结果。
		if _, exists := c.byID[p.ID]; !exists {
			return false
		}
	}
	a := attemptFromError(p, upstream, err)
	if idx, ok := c.byID[p.ID]; ok {
		c.list[idx] = a // 同渠道覆盖为最后一条
	} else {
		c.byID[p.ID] = len(c.list)
		c.list = append(c.list, a)
	}
	return c.limit <= 0 || len(c.list) < c.limit
}

// reachedLimit 判断是否已经用满渠道额度（用于跳过后续 target）。
func (c *attemptCollector) reachedLimit() bool {
	return c.limit > 0 && len(c.list) >= c.limit
}

// wrap 把收集到的失败包装成 FailoverError；若一条都没有则用 lastErr 原样返回。
func (c *attemptCollector) wrap(lastErr error) error {
	if len(c.list) == 0 {
		if lastErr == nil {
			return errors.New("没有可用的上游渠道")
		}
		return lastErr
	}
	return &FailoverError{Attempts: c.list, Last: lastErr}
}

// bizCodeFromBody 从上游 JSON body 里取业务码（code 字段）。
// 兼容顶层与 error 信封两种形状；解析失败返回空串（退回 HTTP 状态码）。
func bizCodeFromBody(body string) string {
	body = strings.TrimSpace(body)
	if body == "" || !strings.HasPrefix(body, "{") {
		return ""
	}
	var m map[string]any
	if json.Unmarshal([]byte(body), &m) != nil {
		return ""
	}
	if inner, ok := m["error"].(map[string]any); ok {
		m = inner
	}
	switch v := m["code"].(type) {
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return v.String()
	}
	return ""
}
