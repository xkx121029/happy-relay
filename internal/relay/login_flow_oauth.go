package relay

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strconv"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/util"
)

// OAuth 授权码型渠道（officeace / codearts / trae）的 LoginFlow 适配器。
//
// 核心换票逻辑在 oauth_login.go（后续可整体平移进各自渠道包）；这里只做
// oauthStartResult ↔ 通用会话 State（map[string]string）的互转并注册到
// channel 注册表。注册后 api 层按渠道 ID 分发，无需感知具体平台。
//
// trae 特殊：refreshToken 由回调端点（/api/account/oauth/callback）写入
// 会话 State["oauth_refresh_token"]，Poll 时读出来换票。

// 保留旧别名，oauth_login.go 里的实现继续可用。
var (
	errPending  = channel.ErrPending
	errSlowDown = channel.ErrSlowDown
)

// ---------- relay 内 OAuth/DPoP 实现共用的小工具 ----------

func uuid() string { return util.UUID() }

func b64url(b []byte) string { return util.Base64URLNoPad(b) }

func sha256Bytes(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

func randomURLSafe(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// firstNonEmpty 复用 types.go 里的实现，这里不重复声明。

func init() {
	channel.RegisterLoginFlow(oauthFlowAdapter{
		spec: channel.LoginSpec{
			Channel: "officeace", Name: "果办", Mode: channel.LoginModeDevice,
			Hint: "打开内嵌授权页完成果办授权",
		},
		startFn: func(ctx context.Context, _ string) (*oauthStartResult, error) { return officeaceStart(ctx) },
		pollFn:  officeacePoll,
	})
	channel.RegisterLoginFlow(oauthFlowAdapter{
		spec: channel.LoginSpec{
			Channel: "codearts", Name: "华为 CodeArts", Mode: channel.LoginModeDevice,
			Hint: "打开内嵌授权页完成华为云授权",
		},
		startFn: func(ctx context.Context, _ string) (*oauthStartResult, error) { return codeartsStart(ctx) },
		pollFn:  codeartsPoll,
	})
	channel.RegisterLoginFlow(oauthFlowAdapter{
		spec: channel.LoginSpec{
			Channel: "trae", Name: "TRAE", Mode: channel.LoginModeDevice,
			Hint: "打开内嵌授权页完成 TRAE 授权（回调回中转站）",
		},
		startFn: func(_ context.Context, callbackURL string) (*oauthStartResult, error) { return traeStart(callbackURL) },
		pollFn:  traePoll,
	})
}

// oauthFlowAdapter 把 oauthStartResult 型实现包装成 channel.LoginFlow。
type oauthFlowAdapter struct {
	spec    channel.LoginSpec
	startFn func(ctx context.Context, callbackURL string) (*oauthStartResult, error)
	pollFn  func(ctx context.Context, o *oauthStartResult) (*AccountLoginResult, error)
}

func (f oauthFlowAdapter) Spec() channel.LoginSpec { return f.spec }

func (f oauthFlowAdapter) Start(ctx context.Context, _, callbackURL string) (*channel.LoginStart, *channel.LoginSession, error) {
	o, err := f.startFn(ctx, callbackURL)
	if err != nil {
		return nil, nil, err
	}
	if o.interval <= 0 {
		o.interval = 3
	}
	expires := o.expiresIn
	if expires <= 0 {
		expires = 600
	}
	st := map[string]string{
		"auth_url": o.authURL, "user_code": o.userCode,
		"interval": strconv.Itoa(o.interval), "expires_in": strconv.Itoa(expires),
		"oauth_state": o.state,
		// officeace
		"verifier": o.verifier, "jwk": o.jwk, "skew": strconv.FormatInt(o.skew, 10),
		// codearts
		"ticket_id": o.ticketID, "secret": o.secret, "challenge": o.challenge,
		"loopback_port": strconv.Itoa(o.loopbackPort),
		// trae
		"machine_id": o.machineID, "device_id": o.deviceID,
	}
	return &channel.LoginStart{
			Mode: channel.LoginModeDevice, Hint: o.hint,
			AuthURL: o.authURL, UserCode: o.userCode,
			Interval: o.interval, Expires: expires,
		}, &channel.LoginSession{
			Channel: f.spec.Channel, ExpiresAt: time.Now().Add(time.Duration(expires) * time.Second),
			State: st,
		}, nil
}

func (f oauthFlowAdapter) Poll(ctx context.Context, sess *channel.LoginSession, _ string) (*channel.LoginResult, error) {
	o := oauthStartResultFromState(sess.State)
	if o == nil {
		return nil, fmt.Errorf("授权会话已失效，请重新发起")
	}
	// trae：回调端点写入的 refreshToken 存在 State 里，填回 userCode（老约定）。
	if rt := sess.State["oauth_refresh_token"]; rt != "" {
		o.userCode = rt
	}
	res, err := f.pollFn(ctx, o)
	if err != nil {
		return nil, err
	}
	return &channel.LoginResult{
		AccessToken:  res.AccessToken,
		RefreshToken: res.RefreshToken,
		Cookie:       res.Cookie,
		UserID:       res.UserID,
		UserName:     res.UserName,
		ExpiresAt:    res.ExpiresAt,
	}, nil
}

// oauthStartResultFromState 从通用会话 State 还原 oauthStartResult。
func oauthStartResultFromState(st map[string]string) *oauthStartResult {
	if st == nil {
		return nil
	}
	get := func(k string) string { return st[k] }
	atoi := func(k string) int {
		n, _ := strconv.Atoi(get(k))
		return n
	}
	skew, _ := strconv.ParseInt(get("skew"), 10, 64)
	return &oauthStartResult{
		authURL: get("auth_url"), userCode: get("user_code"),
		interval: atoi("interval"), expiresIn: atoi("expires_in"),
		state: get("oauth_state"),
		// officeace
		verifier: get("verifier"), jwk: get("jwk"), skew: skew,
		// codearts
		ticketID: get("ticket_id"), secret: get("secret"), challenge: get("challenge"),
		loopbackPort: atoi("loopback_port"),
		// trae
		machineID: get("machine_id"), deviceID: get("device_id"),
	}
}
