package relay

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ---------- 上游失败后的「要不要换下一个再试」 ----------
//
// 参考 New API 的 DecideRelayRetry 思路：故障转移不是无脑把整条渠道池试穿。
// 有些错误是「这一次请求本身不合法」（400 参数错、422 校验错、413 超限），
// 换个上游照样拒绝，继续转移只会白烧账号、把健康渠道的画像拉黑。
// 有些错误则明确该换（401/403 鉴权、429 限流、5xx、传输层）。
//
// 本文件只做判定，不碰调度顺序；engine 的五个故障转移循环按判定结果决定
// 「继续下一个候选」还是「就地收敛返回」。

// RetryDecision 是故障转移循环对一个错误的处置结论。
type RetryDecision int

const (
	// RetryNext 换下一个候选（入口/密钥/渠道）继续尝试。
	RetryNext RetryDecision = iota
	// RetryStop 不要再试：错误与上游无关（请求不合法），或继续试没有意义。
	RetryStop
)

func (d RetryDecision) String() string {
	if d == RetryStop {
		return "stop"
	}
	return "next"
}

// DecideRetry 判断一次上游失败是否值得继续故障转移。
//
// 返回 RetryStop 的场景（换渠道也不会变好）：
//   - 请求被取消（客户端已经走了，再试只是浪费上游配额）
//   - 400／422：请求体不合法。唯一例外是错误体里明确写着「模型不存在」，
//     那属于「这个上游没有这个模型」，换渠道有意义，仍返回 RetryNext。
//
// 其余（401/403/404/408/413/429/5xx/传输层/本地错误）一律 RetryNext：
// 404 在我们这里常常是「该上游没有这个模型/路径」，换渠道是主要解法。
func DecideRetry(err error) RetryDecision {
	if err == nil {
		return RetryStop
	}
	if errors.Is(err, context.Canceled) {
		return RetryStop
	}
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		// 非上游错误（本地构造：模板缺失、令牌刷新失败、适配器内部错误等）。
		// 这类错误往往与「这一条渠道」绑死（如某个账号未授权），换下一条渠道
		// 仍可能成功，所以保持原有的故障转移行为——不要在这里扩大停止范围。
		return RetryNext
	}
	switch ue.StatusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		// 「模型不存在」是渠道差异，换渠道有意义；其余 400 类不再试。
		if modelMissingError(ue) {
			return RetryNext
		}
		return RetryStop
	}
	return RetryNext
}

// modelMissingError 判断 400/422 是否其实是「该上游没有这个模型」。
// 各家文案不统一，这里只认最典型的几种，宁可漏判也不要误判。
func modelMissingError(ue *UpstreamError) bool {
	s := strings.ToLower(ue.Body + " " + ue.Message)
	for _, kw := range []string{
		"model not found", "model_not_found", "model does not exist",
		"no such model", "unknown model", "invalid model", "unsupported model",
		"模型不存在", "模型未找到", "不支持的模型", "未知模型",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	// OpenAI 的原生写法是带反引号的："The model `gpt-x` does not exist"，
	// 单词之间被模型名隔开，上面的整串匹配接不住，这里按「model + 语义」再兜一次。
	if strings.Contains(s, "model") {
		for _, kw := range []string{"does not exist", "not found", "not supported", "not available"} {
			if strings.Contains(s, kw) {
				return true
			}
		}
	}
	return false
}

// RetryAfterOf 从上游错误里取 Retry-After 建议的冷却时长。
// 上游没给或给的是非法值时返回 0。
func RetryAfterOf(err error) time.Duration {
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		return 0
	}
	return ue.RetryAfter
}

// parseRetryAfter 解析 Retry-After 头，支持「秒数」与 HTTP 日期两种写法。
func parseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs <= 0 {
			return 0
		}
		// 上限 10 分钟：上游给个离谱的大数时不要真把它关那么久。
		if secs > 600 {
			secs = 600
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(raw); err == nil {
		d := time.Until(t)
		if d <= 0 {
			return 0
		}
		if d > 10*time.Minute {
			d = 10 * time.Minute
		}
		return d
	}
	return 0
}

// IsAuthFailure 判断这次失败是否「该渠道的凭据不可用」：
// 401/403，或错误体明确写了 key 无效 / 账号被停用。
// 命中时调用方应把该渠道标记为「自动禁用」，等巡检或人工恢复。
func IsAuthFailure(err error) bool {
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		return false
	}
	if ue.StatusCode == http.StatusUnauthorized || ue.StatusCode == http.StatusForbidden {
		// 403 也可能是「模型不在该账号权限内」或内容风控，这几种换渠道能救，
		// 只有明确指向「密钥/账号本身」的才自动禁用。
		s := strings.ToLower(ue.Body + " " + ue.Message)
		if ue.StatusCode == http.StatusUnauthorized {
			return true
		}
		for _, kw := range []string{
			"invalid api key", "invalid_api_key", "incorrect api key",
			"api key not valid", "api key is invalid", "invalid token",
			"invalid api-key", "unauthorized", "permission denied",
			"account disabled", "account suspended", "account deactivated",
			"organization has been disabled", "your account is not authorized",
			"密钥无效", "密钥已失效", "账号已被禁用", "账号被停用", "未授权",
		} {
			if strings.Contains(s, kw) {
				return true
			}
		}
		return false
	}
	return false
}

// IsQuotaExhausted 判断这次失败是否「该渠道额度/余额耗尽」。
// 与限流（429 稍后能再来）不同：额度耗尽在充值/换号前不会恢复，
// 应自动禁用并告警，避免每个请求都白撞一次。
func IsQuotaExhausted(err error) bool {
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		return false
	}
	s := strings.ToLower(ue.Body + " " + ue.Message)
	for _, kw := range []string{
		"insufficient_quota", "insufficient quota", "exceeded your current quota",
		"credit balance is too low", "insufficient balance",
		"余额不足", "额度不足", "配额已用尽", "配额不足", "欠费",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return ue.StatusCode == http.StatusPaymentRequired
}

// ClientStatusFor 把上游错误映射成应该返回给客户端的 HTTP 状态码。
//
// 上游的 401/403 是「我们这条渠道的凭据坏了」，不是客户端的密钥有问题，
// 直接透传会让客户端以为自己的 sk- 失效；所以统一按 502 报「上游异常」。
// 只有「请求本身的问题」（400 类）与限流（429，附带 Retry-After）值得原样透传。
func ClientStatusFor(err error) int {
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		return http.StatusBadGateway
	}
	switch {
	case ue.StatusCode == http.StatusTooManyRequests:
		return http.StatusTooManyRequests
	case ue.StatusCode == http.StatusRequestEntityTooLarge:
		return http.StatusRequestEntityTooLarge
	case ue.StatusCode == http.StatusBadRequest, ue.StatusCode == http.StatusUnprocessableEntity:
		return ue.StatusCode
	case ue.StatusCode >= 400 && ue.StatusCode < 500:
		return http.StatusBadGateway
	default:
		return http.StatusBadGateway
	}
}
