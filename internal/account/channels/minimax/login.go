package minimax

// 站内一键登录：标准 OAuth 设备码（PKCE）。
// 端点：/oauth2/device/code 发起 + /oauth2/token 轮询。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/util"
)

const loginClientID = "mcode-public"

func init() { channel.RegisterLoginFlow(LoginFlow{}) }

// LoginFlow MiniMax 设备码登录。
type LoginFlow struct{}

func (LoginFlow) Spec() channel.LoginSpec {
	return channel.LoginSpec{
		Channel: "minimax", Name: "MiniMax", Mode: channel.LoginModeDevice,
		Hint: "打开授权链接，输入授权码完成登录",
	}
}

// Start 生成设备码。会话 State：verifier / device_code。
func (LoginFlow) Start(ctx context.Context, _, _ string) (*channel.LoginStart, *channel.LoginSession, error) {
	verifier, err := randomURLSafe(32)
	if err != nil {
		return nil, nil, err
	}
	challenge := util.Base64URLNoPad(sha256Bytes([]byte(verifier)))
	form := url.Values{
		"client_id":             {loginClientID},
		"scope":                 {"agent.default"},
		"audience":              {"agent-backend"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	headers := map[string]string{
		"Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded",
	}
	resp, data, err := httpx.Do(ctx, "POST", defaultAuthHost+"/oauth2/device/code", headers, []byte(form.Encode()))
	if err != nil {
		return nil, nil, fmt.Errorf("请求 MiniMax 授权失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, fmt.Errorf("MiniMax 授权 HTTP %d：%s", resp.StatusCode, truncate(string(data), 200))
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	deviceCode := jx.Str(root, "device_code")
	if deviceCode == "" {
		return nil, nil, fmt.Errorf("MiniMax 响应缺少 device_code：%s", truncate(string(data), 160))
	}
	userCode := jx.Str(root, "user_code")
	authURL := firstNonEmpty(jx.Str(root, "verification_uri_complete"), jx.Str(root, "verification_uri"), jx.Str(root, "verification_url"))
	interval := int(jx.Int64(root, "interval"))
	if interval <= 0 {
		interval = 5
	}
	expires := int(jx.Int64(root, "expires_in"))
	if expires <= 0 {
		expires = 600
	}
	hint := "请打开授权链接，输入授权码完成登录后点「完成」"
	if authURL == "" {
		hint = "请在 MiniMax 客户端完成设备授权后点「完成」"
	}
	return &channel.LoginStart{
			Mode: channel.LoginModeDevice, Hint: hint,
			AuthURL: authURL, UserCode: userCode, Interval: interval, Expires: expires,
		}, &channel.LoginSession{
			Channel: "minimax", ExpiresAt: time.Now().Add(time.Duration(expires) * time.Second),
			State: map[string]string{"verifier": verifier, "device_code": deviceCode},
		}, nil
}

// Poll 轮询授权结果；未授权返回 channel.ErrPending。
func (LoginFlow) Poll(ctx context.Context, sess *channel.LoginSession, _ string) (*channel.LoginResult, error) {
	form := url.Values{
		"grant_type":    {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code":   {sess.State["device_code"]},
		"client_id":     {loginClientID},
		"code_verifier": {sess.State["verifier"]},
	}
	headers := map[string]string{
		"Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded",
	}
	resp, data, err := httpx.Do(ctx, "POST", defaultAuthHost+"/oauth2/token", headers, []byte(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("轮询授权失败：%w", err)
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	status, errName := jx.Str(root, "status"), jx.Str(root, "error")
	switch {
	case status == "pending" || errName == "authorization_pending":
		return nil, channel.ErrPending
	case status == "slow_down" || errName == "slow_down":
		return nil, channel.ErrSlowDown
	case status == "denied" || status == "access_denied", errName == "access_denied":
		return nil, fmt.Errorf("已取消授权")
	case status == "expired" || status == "expired_token", errName == "expired_token":
		return nil, fmt.Errorf("设备码已过期，请重新开始")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("MiniMax 换票 HTTP %d：%s", resp.StatusCode, truncate(string(data), 200))
	}
	tok := jx.Str(root, "access_token")
	if tok == "" {
		return nil, fmt.Errorf("响应缺少 access_token：%s", truncate(string(data), 160))
	}
	rt := jx.Str(root, "refresh_token")
	if rt == "" {
		return nil, fmt.Errorf("响应缺少 refresh_token")
	}
	uid := firstNonEmpty(jx.Str(root, "account_id"), jx.Str(root, "user_id"), jx.Str(root, "uid"))
	res := &channel.LoginResult{
		AccessToken: tok, RefreshToken: rt, UserID: uid, UserName: "MiniMax",
	}
	if sec := jx.Int64(root, "expires_in"); sec > 0 {
		res.ExpiresAt = time.Now().Add(time.Duration(sec) * time.Second).Format(time.RFC3339)
	}
	return res, nil
}

// ---------- 本文件私有小工具 ----------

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

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
