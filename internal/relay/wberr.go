package relay

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// wberr.go — WorkBuddy 上游错误码分类。
//
// 官方上游把业务错误塞在 400/403 的响应体里，形如：
//
//	{"code":11140,"msg":"request illegal","displayMsg":{"en":"...","zh":"账号存在异常行为，已被限制使用"}}
//
// 这三种码的处理方式完全不同，混在一起判会做错决定：
//
//	11128 request illegal —— 渠道/请求构造问题（缺会话头族、首条非 system、
//	                        缺 X-IDE-Version 等）。改代码就能修，不该惩罚账号。
//	11140 账号被限制使用 —— 上游风控封号。改代码无用、重试无用，
//	                        只能把该账号摘出路由，等人工换号。
//	11101 参数/协议不符 —— 请求体翻译没做到位，同样属于可修的渠道问题。
//
// 识别出来之后，路由层才能做到「可修的继续试、被封的直接退场」，
// 而不是像以前那样把 11140 和网络抖动一起计入渠道健康度。
const (
	WBErrParamInvalid       = 11101 // 参数/协议不符（可修）
	WBErrRequestIllegal     = 11128 // 请求构造非法（可修）
	WBErrAccountRestricted  = 11140 // 账号被限制使用（不可修）
	WBErrCheckinUnavailable = 10001 // 签到活动未开启/已过期（该地区没有这个活动，不可修）
	WBErrChannelUnapproved  = 4028  // 渠道调用被风控拒绝（间歇性窗口，锁几天自动恢复）
)

// wbErrPayload 是上游错误信封里我们关心的字段。
type wbErrPayload struct {
	Code       any    `json:"code"`
	Msg        string `json:"msg"`
	DisplayMsg struct {
		En string `json:"en"`
		Zh string `json:"zh"`
	} `json:"displayMsg"`
}

// wbParseErr 从 error（含 UpstreamError 的响应体）里解析出 code 与可读文案。
func wbParseErr(err error) (code int, readable string, ok bool) {
	if err == nil {
		return 0, "", false
	}
	var raw string
	var ue *UpstreamError
	if errors.As(err, &ue) {
		raw = ue.Body
	}
	if strings.TrimSpace(raw) == "" {
		return 0, "", false
	}
	var p wbErrPayload
	if json.Unmarshal([]byte(raw), &p) != nil {
		return 0, "", false
	}
	switch v := p.Code.(type) {
	case float64:
		code = int(v)
	case string:
		if n, cerr := strconv.Atoi(strings.TrimSpace(v)); cerr == nil {
			code = n
		}
	}
	switch {
	case p.DisplayMsg.Zh != "":
		readable = p.DisplayMsg.Zh
	case p.DisplayMsg.En != "":
		readable = p.DisplayMsg.En
	default:
		readable = p.Msg
	}
	return code, readable, code != 0 || readable != ""
}

// WBUpstreamCode 返回上游业务错误码；不是业务错误（网络问题、非 JSON 响应）时返回 0。
func WBUpstreamCode(err error) int {
	code, _, _ := wbParseErr(err)
	return code
}

// WBErrReadable 返回上游给的人类可读文案（中文优先），取不到时返回空串。
func WBErrReadable(err error) string {
	_, s, _ := wbParseErr(err)
	return s
}

// WBAccountRestricted 判断这次失败是否「账号被上游封禁」。
// 命中后应把渠道标记为受限并摘出路由——重试和改请求头都不会有结果。
func WBAccountRestricted(err error) bool {
	if WBUpstreamCode(err) == WBErrAccountRestricted {
		return true
	}
	// 兜底：有些环境只回 displayMsg 不带 code，按文案识别。
	s := WBErrReadable(err)
	return strings.Contains(s, "账号存在异常行为") || strings.Contains(s, "限制使用") ||
		strings.Contains(strings.ToLower(s), "unusual activity")
}

// WBChannelConfigError 判断这次失败是否「渠道配置/请求构造问题」，
// 属于改代码能修、不该计入账号健康度的那一类。
func WBChannelConfigError(err error) bool {
	switch WBUpstreamCode(err) {
	case WBErrParamInvalid, WBErrRequestIllegal:
		return true
	}
	return false
}

// WBChannelUnapproved 判断这次失败是否「渠道调用被上游风控拒绝」（4028，
// Illegal API invocation from an unapproved channel）。
//
// 实测（2026-11-26）：这是按账号滚动触发的间歇性窗口风控——同一个号 19:47
// 被拒、21:52 前后自动解除；停手几个小时窗口就过去。所以它和 11140 完全不同：
// 不该永久标记账号受限，而应把渠道锁定几天让风控窗口过去，到期自动恢复。
func WBChannelUnapproved(err error) bool {
	if err == nil {
		return false
	}
	if WBUpstreamCode(err) == WBErrChannelUnapproved {
		return true
	}
	// 兜底按文案识别：body 可能是嵌套信封，顶层解析拿不到 code。
	s := strings.ToLower(WBErrReadable(err) + " " + err.Error())
	return strings.Contains(s, "illegal api invocation") ||
		strings.Contains(s, "unapproved channel")
}

// WBCheckinUnavailable 判断这次签到失败是否「该账号所在地区本来就没有签到活动」。
//
// 国际版就是这种情况：端点回 400 + {"code":10001,"msg":"签到活动未开启或已过期"}。
// 这类失败重试一万次也是同一句话，只会每 30 分钟往日志和流水里灌一条噪音，
// 所以命中后应当永久跳过该账号的签到，而不是继续按周期重试。
func WBCheckinUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if WBUpstreamCode(err) == WBErrCheckinUnavailable {
		return true
	}
	s := WBErrReadable(err) + " " + err.Error()
	for _, kw := range []string{"签到活动未开启", "签到活动已过期", "签到活动不存在", "checkin is not available"} {
		if strings.Contains(strings.ToLower(s), strings.ToLower(kw)) {
			return true
		}
	}
	return false
}
