package relay

import (
	"context"
	"fmt"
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
type AccountLoginStore struct {
	sessions map[int64]*AccountLoginSession
	// pending 是 start 阶段暂存的会话（此刻还不知道 provider id），
	// API 层 connect 时会 re-key 到真实渠道 id。
	pending *AccountLoginSession
}

func NewAccountLoginStore() *AccountLoginStore {
	return &AccountLoginStore{sessions: map[int64]*AccountLoginSession{}}
}

func (s *AccountLoginStore) put(id int64, sess *AccountLoginSession) {
	s.sessions[id] = sess
}

func (s *AccountLoginStore) get(id int64) (*AccountLoginSession, bool) {
	sess, ok := s.sessions[id]
	if !ok || time.Now().After(sess.ExpiresAt) {
		delete(s.sessions, id)
		return nil, false
	}
	return sess, true
}

func (s *AccountLoginStore) drop(id int64) { delete(s.sessions, id) }

// SetOAuthCallback 把 OAuth 回调里拿到的凭据写回进行中的会话（按 state 匹配）。
// trae 授权完成后会 redirect 到中转站回调地址，带上 refreshToken / userJwt。
// 返回是否找到匹配的会话。
func (s *AccountLoginStore) SetOAuthCallback(state, refreshToken string) bool {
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

// AdoptStart 把 start 阶段暂存的会话绑定到具体 provider id。
// start 时前端可能还没确定渠道 id（尤其新渠道），所以先存 pending。
func (s *AccountLoginStore) AdoptStart(id int64) bool {
	if s.pending == nil {
		return false
	}
	s.sessions[id] = s.pending
	s.pending = nil
	return true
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
func (s *AccountLoginStore) AccountLoginPoll(ctx context.Context, providerID int64, code string) (*AccountLoginResult, error) {
	sess, ok := s.get(providerID)
	if !ok {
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
		return nil, err
	}
	s.drop(providerID)
	return &AccountLoginResult{
		AccessToken:  res.AccessToken,
		RefreshToken: res.RefreshToken,
		Cookie:       res.Cookie,
		UserID:       res.UserID,
		UserName:     res.UserName,
		ExpiresAt:    res.ExpiresAt,
	}, nil
}

// IsPending 判断 poll 错误是否只是「还没授权」，前端据此继续轮询。
func IsPending(err error) bool { return channel.IsPendingErr(err) }
