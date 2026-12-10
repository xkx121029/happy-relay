package relay

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/account/channel"
)

// 账号类渠道的「站内一键登录」入口：薄薄一层注册表分发。
//
// 每个平台的登录流程（LoginFlow）与登录方式（LoginSpec）由各平台模块
// 自注册到 channel 包的注册表（channels/<name>/login.go 的 init()），
// 这一层只负责：会话存取（内存，10 分钟，重启即失）、pending → provider
// id 的绑定、OAuth 回调写回。新增平台不需要改这里。
//
// 各平台实现位置：
//   - loomy / minimax / qoder：channels/<name>/login.go（完整流程）
//   - officeace / codearts / trae：本包 login_flow_oauth.go 的适配器
//     （核心换票在 oauth_login.go，后续可平移进各自渠道包）
//   - dumate 等五家 browser 型：共享代理引擎（api/account_browser.go），
//     平台只注册 spec，不走 LoginFlow

// AccountLoginSession 是一次进行中的登录（State 由各平台流程自定）。
type AccountLoginSession struct {
	Channel   string
	ExpiresAt time.Time
	State     map[string]string
}

// AccountLoginStart 是 start 返回给前端的展示数据。
type AccountLoginStart struct {
	Channel  string `json:"channel"`
	Mode     string `json:"mode"`                // sms | device
	Hint     string `json:"hint"`                // 给用户的操作提示
	AuthURL  string `json:"auth_url,omitempty"`  // 设备码：让用户打开授权
	UserCode string `json:"user_code,omitempty"` // 设备码：展示给用户
	Interval int    `json:"interval,omitempty"`  // 轮询间隔（秒）
	Expires  int    `json:"expires_in,omitempty"`
}

// AccountLoginResult 是 poll 成功后的凭据（写入 Provider.Meta）。
type AccountLoginResult struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Cookie       string `json:"cookie,omitempty"`
	UserID       string `json:"user_id,omitempty"`
	UserName     string `json:"user_name,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
}

// AccountLoginStore 保存进行中的登录会话，按 provider ID 索引。
//
// 线程安全：除 HTTP handler 外还有后台完成器 goroutine 并发轮询，
// 所有 map 访问必须持锁。
type AccountLoginStore struct {
	mu       sync.Mutex
	sessions map[int64]*AccountLoginSession
	// pending 是 start 阶段暂存的会话（此刻还不知道 provider id），
	// API 层 connect 时会 re-key 到真实渠道 id。
	pending *AccountLoginSession
	// completed 记录已成功换到凭据的登录（并发双轮询时，输家靠它补收；
	// 前端 poll 到来时会话可能已被完成器销毁）。15 分钟后自动过期。
	completed map[int64]completedLogin
}

type completedLogin struct {
	res *AccountLoginResult
	at  time.Time
}

func NewAccountLoginStore() *AccountLoginStore {
	return &AccountLoginStore{
		sessions:  map[int64]*AccountLoginSession{},
		completed: map[int64]completedLogin{},
	}
}

func (s *AccountLoginStore) put(id int64, sess *AccountLoginSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[id] = sess
}

func (s *AccountLoginStore) get(id int64) (*AccountLoginSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok || time.Now().After(sess.ExpiresAt) {
		delete(s.sessions, id)
		return nil, false
	}
	return sess, true
}

func (s *AccountLoginStore) drop(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, id)
}

// recordCompleted 记录一次成功换到的凭据（15 分钟内可被并发方补收）。
func (s *AccountLoginStore) recordCompleted(id int64, res *AccountLoginResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completed[id] = completedLogin{res: res, at: time.Now()}
}

// Completed 取已完成的登录结果；超过 15 分钟视为不存在。
func (s *AccountLoginStore) Completed(id int64) (*AccountLoginResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.completed[id]
	if !ok || time.Since(c.at) > 15*time.Minute {
		delete(s.completed, id)
		return nil, false
	}
	return c.res, true
}

// SetOAuthCallback 把 OAuth 回调里拿到的凭据写回进行中的会话（按 state 匹配）。
// trae 授权完成后会 redirect 到中转站回调地址，带上 refreshToken / userJwt。
// 返回是否找到匹配的会话。
func (s *AccountLoginStore) SetOAuthCallback(state, refreshToken string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sess *AccountLoginSession
	// pending（start 后还没 adopt）优先。
	if s.pending != nil && s.pending.State["oauth_state"] == state {
		sess = s.pending
	} else {
		for _, v := range s.sessions {
			if v.State["oauth_state"] == state {
				sess = v
				break
			}
		}
	}
	if sess == nil {
		return false
	}
	if refreshToken != "" {
		sess.State["oauth_refresh_token"] = refreshToken
	}
	return true
}

// SubmitOAuthCode 用用户粘回来的授权码完成 OAuth 换票。
// codearts 授权完成后浏览器被重定向到 127.0.0.1 回环（桌面客户端行为），
// 页面打不开是预期的——用户把地址栏完整链接粘回来，服务端用会话里的
// PKCE verifier + DPoP JWK 直接向华为 STS 换凭据（官方客户端同款流程）。
// 返回凭据；成功后会话即刻销毁（凭据 15 分钟内可经 Completed 补收）。
func (s *AccountLoginStore) SubmitOAuthCode(ctx context.Context, providerID int64, callbackURL string) (*AccountLoginResult, error) {
	sess, ok := s.get(providerID)
	if !ok {
		if res, ok := s.Completed(providerID); ok {
			return res, nil
		}
		return nil, fmt.Errorf("登录会话已过期，请重新发起登录")
	}
	u, err := url.Parse(strings.TrimSpace(callbackURL))
	if err != nil {
		return nil, fmt.Errorf("无法解析回调链接：%w", err)
	}
	code := u.Query().Get("code")
	if code == "" {
		return nil, fmt.Errorf("链接里没有 code 参数，请复制地址栏完整链接（含 ?code=... 部分）")
	}
	var res *AccountLoginResult
	switch sess.Channel {
	case "codearts":
		o := oauthStartResultFromState(sess.State)
		if o == nil {
			return nil, fmt.Errorf("授权会话已失效，请重新发起")
		}
		res, err = codeartsExchange(ctx, o, code)
	default:
		return nil, fmt.Errorf("%s 不支持授权码提交", sess.Channel)
	}
	if err != nil {
		return nil, err
	}
	out := &AccountLoginResult{
		AccessToken:  res.AccessToken,
		RefreshToken: res.RefreshToken,
		Cookie:       res.Cookie,
		UserID:       res.UserID,
		UserName:     res.UserName,
		ExpiresAt:    res.ExpiresAt,
	}
	s.recordCompleted(providerID, out)
	s.drop(providerID)
	return out, nil
}

// AdoptStart 把 start 阶段暂存的会话绑定到具体 provider id。
// start 时前端可能还没确定渠道 id（尤其新渠道），所以先存 pending。
func (s *AccountLoginStore) AdoptStart(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		return false
	}
	s.sessions[id] = s.pending
	s.pending = nil
	return true
}

// ExpiresAt 返回会话截止时间（后台完成器据此决定轮询多久）；会话不存在返回零值。
func (s *AccountLoginStore) ExpiresAt(id int64) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	if !ok {
		return time.Time{}
	}
	return sess.ExpiresAt
}

// AccountLoginSupported 判断某渠道是否支持站内一键登录。
func AccountLoginSupported(ch string) bool {
	_, ok := channel.LookupLoginFlow(ch)
	return ok
}

// AccountLoginStart 发起登录：按渠道 ID 从注册表取平台流程并调 Start。
// callbackURL 是中转站对外地址（来自 cfg.PublicURL），trae 授权码回调会打到它。
func (s *AccountLoginStore) AccountLoginStart(ctx context.Context, ch, phone, callbackURL string) (*AccountLoginStart, error) {
	flow, ok := channel.LookupLoginFlow(ch)
	if !ok {
		return nil, fmt.Errorf("%s 暂不支持站内登录，请按渠道说明粘贴凭据", ch)
	}
	start, sess, err := flow.Start(ctx, phone, callbackURL)
	if err != nil {
		return nil, err
	}
	if sess.ExpiresAt.IsZero() {
		expires := start.Expires
		if expires <= 0 {
			expires = 600
		}
		sess.ExpiresAt = time.Now().Add(time.Duration(expires) * time.Second)
	}
	// 会话先挂在 pending 上；API 层拿到返回后会 re-key 到真实 provider id。
	s.pending = &AccountLoginSession{
		Channel: ch, ExpiresAt: sess.ExpiresAt, State: sess.State,
	}
	return &AccountLoginStart{
		Channel: ch, Mode: start.Mode, Hint: start.Hint,
		AuthURL: start.AuthURL, UserCode: start.UserCode,
		Interval: start.Interval, Expires: start.Expires,
	}, nil
}

// AccountLoginPoll 完成登录：短信提交验证码，设备码轮询授权结果。
//
// 前端轮询与后台完成器可能并发调用同一会话：凭据只发一次（device_code
// 通常单次兑换），输家会拿到非 pending 错误——此时若另一方已完成，
// 直接返回完成结果兜底。
func (s *AccountLoginStore) AccountLoginPoll(ctx context.Context, providerID int64, code string) (*AccountLoginResult, error) {
	sess, ok := s.get(providerID)
	if !ok {
		// 会话不在了：可能已被并发方完成并销毁，补收完成结果。
		if res, ok := s.Completed(providerID); ok {
			return res, nil
		}
		return nil, fmt.Errorf("登录会话已过期，请重新发起登录")
	}
	flow, ok := channel.LookupLoginFlow(sess.Channel)
	if !ok {
		return nil, fmt.Errorf("未知登录渠道：%s", sess.Channel)
	}
	res, err := flow.Poll(ctx, &channel.LoginSession{
		Channel: sess.Channel, ExpiresAt: sess.ExpiresAt, State: sess.State,
	}, code)
	if err != nil {
		if !IsPending(err) {
			if r, ok := s.Completed(providerID); ok {
				return r, nil
			}
		}
		return nil, err
	}
	out := &AccountLoginResult{
		AccessToken:  res.AccessToken,
		RefreshToken: res.RefreshToken,
		Cookie:       res.Cookie,
		UserID:       res.UserID,
		UserName:     res.UserName,
		ExpiresAt:    res.ExpiresAt,
	}
	s.recordCompleted(providerID, out)
	s.drop(providerID)
	return out, nil
}

// IsPending 判断 poll 错误是否只是「还没授权」，前端据此继续轮询。
func IsPending(err error) bool { return channel.IsPendingErr(err) }
