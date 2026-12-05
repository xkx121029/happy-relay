// Package channel 定义所有上游渠道适配器共用的契约。
package channel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/account/oai"
)

// Account 是一个上游账号的凭据集合。
// 各渠道只会用到其中一部分字段，多余字段留空即可。
type Account struct {
	ID           string `json:"id"`
	Token        string `json:"token"`        // access_token / api_key / Bearer
	RefreshToken string `json:"refreshToken"` // 换票用
	Cookie       string `json:"cookie"`       // Cookie 登录类渠道
	UserID       string `json:"userId"`
	Name         string `json:"name"`
	Email        string `json:"email"`
	OrgCode      string `json:"orgCode"`      // raccoon
	EnterpriseID string `json:"enterpriseId"` // trae 租户
	MachineID    string `json:"machineId"`
	DeviceID     string `json:"deviceId"`
	ExpiresAt    int64  `json:"expiresAt"` // 毫秒时间戳

	// 华为云 / STS 系
	AK        string `json:"ak"`
	SK        string `json:"sk"`
	ST        string `json:"st"`
	ProjectID string `json:"pid"`
	AppKey    string `json:"appKey"`
	AppSecret string `json:"appSecret"`
	Gateway   string `json:"gateway"`
	ClientID  string `json:"cid"`
	JWK       string `json:"jwk"`

	// 渠道自定义配置覆盖（host / authHost / ua / epChat ...）
	Options map[string]string `json:"options"`

	// 运行时缓存（换票后的新 token）
	mu sync.RWMutex
}

// Conf 读取渠道配置覆盖项，未配置则返回默认值。
func (a *Account) Conf(key, def string) string {
	if a.Options != nil {
		if v, ok := a.Options[key]; ok && v != "" {
			return v
		}
	}
	return def
}

// SetToken 线程安全地更新 access_token。
func (a *Account) SetToken(v string) {
	a.mu.Lock()
	a.Token = v
	a.mu.Unlock()
}

// GetToken 线程安全地读取 access_token。
func (a *Account) GetToken() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.Token
}

// TokenSet 是换票结果。
type TokenSet struct {
	AccessToken  string            `json:"access_token"`
	RefreshToken string            `json:"refresh_token,omitempty"`
	ExpiresAt    int64             `json:"expires_at,omitempty"` // 毫秒
	Extra        map[string]string `json:"extra,omitempty"`      // 华为云: ak/sk/st/exp
}

// Stream 是上游返回的 SSE 流。
// Translate 为空表示按 OpenAI 格式直接透传；非空时由渠道自己把上游事件转成 OpenAI chunk。
type Stream struct {
	ContentType string
	Body        io.ReadCloser
	Translate   func(w io.Writer, body io.Reader) error
}

// Error 是上游/本地错误，Status 会透传给调用方。
type Error struct {
	Status     int
	Code       any
	Message    string
	RetryAfter int // 秒
}

func (e *Error) Error() string { return e.Message }

// NewError 构造错误。
func NewError(status int, code any, msg string) *Error {
	return &Error{Status: status, Code: code, Message: msg}
}

// Adapter 是一个上游渠道的反代实现。
type Adapter interface {
	// ID 返回渠道标识（与 APK 内的渠道 ID 一致）。
	ID() string
	// DefaultModel 返回源码里的默认模型。
	DefaultModel() string
	// Chat 发起聊天请求并返回 SSE 流。
	Chat(ctx context.Context, acc *Account, req *oai.Request) (*Stream, error)
	// Models 拉取模型列表。
	Models(ctx context.Context, acc *Account) ([]oai.Model, error)
}

// Refresher 是有上游换票逻辑的渠道实现的附加能力。
type Refresher interface {
	Refresh(ctx context.Context, acc *Account) (*TokenSet, error)
}

// Registry 渠道注册表。
type Registry struct {
	mu       sync.RWMutex
	adapters map[string]Adapter
	order    []string
}

// NewRegistry 创建注册表。
func NewRegistry() *Registry {
	return &Registry{adapters: map[string]Adapter{}}
}

// Register 注册渠道。
func (r *Registry) Register(a Adapter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.adapters[a.ID()]; !ok {
		r.order = append(r.order, a.ID())
	}
	r.adapters[a.ID()] = a
}

// Get 取渠道。
func (r *Registry) Get(id string) (Adapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[id]
	return a, ok
}

// IDs 返回全部渠道 ID（按注册顺序）。
func (r *Registry) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// ---------------------------------------------------------------------------
// 上游错误解析工具（对齐各渠道 mo219 的 code 提取方式）
// ---------------------------------------------------------------------------

// ParseUpstreamError 从非 2xx 响应里尽量提取 code 与可读信息。
func ParseUpstreamError(status int, header http.Header, body []byte) *Error {
	text := strings.TrimSpace(string(body))
	code := any(nil)
	msg := text

	var m map[string]any
	if err := json.Unmarshal(body, &m); err == nil {
		if c, ok := m["code"]; ok && c != nil {
			code = c
		}
		if code == nil {
			if e, ok := m["error"].(map[string]any); ok {
				if c, ok := e["code"]; ok {
					code = c
				}
				if s, ok := e["message"].(string); ok && s != "" {
					msg = s
				}
			}
		}
		if code == nil {
			if c, ok := m["errCode"]; ok {
				code = c
			}
		}
		if s, ok := m["message"].(string); ok && s != "" {
			msg = s
		}
		if s, ok := m["msg"].(string); ok && s != "" {
			msg = s
		}
		if s, ok := m["desc"].(string); ok && s != "" {
			msg = s
		}
		if s, ok := m["error_msg"].(string); ok && s != "" {
			msg = s
		}
		if code == nil {
			if br, ok := m["base_resp"].(map[string]any); ok {
				if c, ok := br["status_code"]; ok {
					code = c
				}
				if s, ok := br["status_msg"].(string); ok && s != "" {
					msg = s
				}
			}
		}
		if code == nil {
			if c, ok := m["statusCodeValue"]; ok {
				code = c
			}
		}
	}

	if msg == "" {
		msg = fmt.Sprintf("上游返回 HTTP %d", status)
	}
	if len(msg) > 600 {
		msg = msg[:600]
	}
	return &Error{Status: status, Code: code, Message: msg, RetryAfter: RetryAfter(header, m)}
}

// RetryAfter 读取 Retry-After 或 resetTime/expire_time 等字段，返回秒数。
func RetryAfter(h http.Header, m map[string]any) int {
	if h != nil {
		if v := h.Get("Retry-After"); v != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
				return n
			}
		}
	}
	if m == nil {
		return 0
	}
	keys := []string{"resetTime", "reset_at", "resetAt", "expire_time", "expireTime", "expired_time", "end_date"}
	var ms int64
	for _, k := range keys {
		v, ok := m[k]
		if !ok {
			continue
		}
		switch t := v.(type) {
		case float64:
			ms = int64(t)
		case string:
			if n, err := strconv.ParseInt(t, 10, 64); err == nil {
				ms = n
			} else if ts, err := time.Parse(time.RFC3339, t); err == nil {
				ms = ts.UnixMilli()
			}
		}
		if ms > 0 {
			break
		}
	}
	if ms > 1e12 {
		ms /= 1000
	}
	if ms <= 0 {
		return 0
	}
	d := ms - time.Now().Unix()
	if d <= 0 {
		return 0
	}
	return int(d)
}
