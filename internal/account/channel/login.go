package channel

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// 平台登录模块：LoginSpec（登录方式元数据）+ LoginFlow（登录流程实现）注册表。
//
// 每个平台一个模块：渠道包在自己的 login.go 里用 init() 调 RegisterLoginFlow
// 自注册。新接一个平台 = 渠道适配器 + 一次注册，relay / api 层零改动（可插拔）。
//
// 三类登录方式（Mode）：
//   - sms     短信验证码（loomy / autoclaw 专属流程）
//   - device  设备码 / OAuth 授权码（minimax / qoder / officeace / codearts / trae）
//   - browser 网页内授权：共享代理引擎代理官方登录页抓 Cookie（dumate 等五家），
//             平台只需在 spec 里给出 StartURL + Hosts 白名单，无需实现 LoginFlow
//   - manual  手动粘贴凭据（无站内流程，spec 仅作文案用）
// ---------------------------------------------------------------------------

const (
	LoginModeSMS     = "sms"
	LoginModeDevice  = "device"
	LoginModeBrowser = "browser"
	LoginModeManual  = "manual"
)

// LoginSpec 描述一个平台的登录方式（单一事实源：前端向导、api 白名单、
// 一致性校验都从这里取，不在调用方硬编码）。
type LoginSpec struct {
	Channel string // 渠道 ID（与 Adapter.ID() 一致）
	Name    string // 展示名
	Mode    string // sms | device | browser | manual
	Hint    string // 给用户的操作提示

	// browser 模式专用：
	StartURL   string   // 官方登录起始页
	Hosts      []string // 允许代理的官方 host 白名单（精确匹配，防 SSRF）
	CookieOnly bool     // 无 Refresher，Cookie 落库即可用（无需换票）
}

// LoginStart 是 start 阶段返回给前端的展示数据。
type LoginStart struct {
	Mode     string // sms | device
	Hint     string
	AuthURL  string // 设备码：授权链接
	UserCode string // 设备码：展示给用户的授权码
	Interval int    // 轮询间隔（秒）
	Expires  int    // 会话有效期（秒）
}

// LoginSession 是 start 与 poll 之间要暂存的状态。
// State 是平台自定的键值对（msgid / verifier / device_code / oauth_state 等），
// 键名由各平台模块自己定义，服务端只透传存储，不落库、重启即失。
type LoginSession struct {
	Channel   string
	ExpiresAt time.Time
	State     map[string]string
}

// LoginResult 是 poll 成功后的凭据（调用方写入渠道 Meta）。
type LoginResult struct {
	AccessToken  string
	RefreshToken string
	Cookie       string
	UserID       string
	UserName     string
	ExpiresAt    string
}

// LoginFlow 是一个平台的站内登录流程（sms / device 型实现；browser 型不需要）。
type LoginFlow interface {
	// Spec 返回平台登录元数据。
	Spec() LoginSpec
	// Start 发起登录。phone 短信渠道用；callbackURL 是 OAuth 回调基址（trae 用）。
	// 返回展示信息 + 要暂存的会话状态。
	Start(ctx context.Context, phone, callbackURL string) (*LoginStart, *LoginSession, error)
	// Poll 完成登录。code 是短信验证码（sms 型）；设备码型轮询授权结果。
	Poll(ctx context.Context, sess *LoginSession, code string) (*LoginResult, error)
}

// ErrPending / ErrSlowDown：poll 尚未完成的两种非错误状态，调用方据此继续轮询。
var (
	ErrPending  = errors.New("authorization_pending")
	ErrSlowDown = errors.New("slow_down")
)

var (
	loginMu    sync.RWMutex
	loginFlows = map[string]LoginFlow{}
	loginOrder []string
	loginSpecs = map[string]LoginSpec{}
	specOrder  []string
)

// RegisterLoginFlow 注册平台登录流程（含 spec）。同 Channel 后注册者覆盖。
func RegisterLoginFlow(f LoginFlow) {
	if f == nil {
		return
	}
	spec := f.Spec()
	if spec.Channel == "" || spec.Mode == "" {
		return
	}
	loginMu.Lock()
	defer loginMu.Unlock()
	if _, ok := loginFlows[spec.Channel]; !ok {
		loginOrder = append(loginOrder, spec.Channel)
	}
	loginFlows[spec.Channel] = f
	loginSpecs[spec.Channel] = spec
	if _, ok := specOrderKey(spec.Channel); !ok {
		specOrder = append(specOrder, spec.Channel)
	}
}

func specOrderKey(id string) (struct{}, bool) {
	for _, k := range specOrder {
		if k == id {
			return struct{}{}, true
		}
	}
	return struct{}{}, false
}

// RegisterLoginSpec 只注册 spec（browser / manual 型，无 LoginFlow 实现）。
func RegisterLoginSpec(spec LoginSpec) {
	if spec.Channel == "" || spec.Mode == "" {
		return
	}
	loginMu.Lock()
	defer loginMu.Unlock()
	if _, ok := specOrderKey(spec.Channel); !ok {
		specOrder = append(specOrder, spec.Channel)
	}
	loginSpecs[spec.Channel] = spec
}

// LookupLoginFlow 取平台登录流程。
func LookupLoginFlow(id string) (LoginFlow, bool) {
	loginMu.RLock()
	defer loginMu.RUnlock()
	f, ok := loginFlows[id]
	return f, ok
}

// LookupLogin 取平台登录元数据（含 browser 型）。
func LookupLogin(id string) (LoginSpec, bool) {
	loginMu.RLock()
	defer loginMu.RUnlock()
	spec, ok := loginSpecs[id]
	return spec, ok
}

// LoginSpecs 返回全部平台登录元数据（按注册顺序）。
func LoginSpecs() []LoginSpec {
	loginMu.RLock()
	defer loginMu.RUnlock()
	out := make([]LoginSpec, 0, len(specOrder))
	for _, id := range specOrder {
		if spec, ok := loginSpecs[id]; ok {
			out = append(out, spec)
		}
	}
	return out
}

// IsPendingErr 判断 poll 错误是否只是「还没授权」。
func IsPendingErr(err error) bool {
	return errors.Is(err, ErrPending) || errors.Is(err, ErrSlowDown)
}

// ---------------------------------------------------------------------------
// 通用 HTTP 工具（各平台 login.go 复用，避免每个包重复实现）
// ---------------------------------------------------------------------------

// ParseJSONError 构造带 HTTP 状态的上游错误信息。
func DescribeUpstreamStatus(status int, body []byte) string {
	if len(body) > 200 {
		body = body[:200]
	}
	return http.StatusText(status) + "：" + string(body)
}

// SortKeys 返回排序后的 map 键（调试输出稳定用）。
func SortKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
