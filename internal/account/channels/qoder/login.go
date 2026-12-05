package qoder

// 站内一键登录：设备码扫码（阿里云风格，nonce + verifier 轮询）。
// 端点：授权页 qoder.cn/device/selectAccounts + /api/v1/deviceToken/poll 轮询。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/util"
)

const loginClientID = "e883ade2-e6e3-4d6d-adf7-f92ceff5fdcb"

func init() { channel.RegisterLoginFlow(LoginFlow{}) }

// LoginFlow Qoder 设备码扫码登录。
type LoginFlow struct{}

func (LoginFlow) Spec() channel.LoginSpec {
	return channel.LoginSpec{
		Channel: "qoder", Name: "Qoder", Mode: channel.LoginModeDevice,
		Hint: "打开授权链接，在 Qoder 页面确认登录",
	}
}

// Start 生成授权链接。会话 State：verifier / nonce。
func (LoginFlow) Start(ctx context.Context, _, _ string) (*channel.LoginStart, *channel.LoginSession, error) {
	verifier, err := randomURLSafe(64)
	if err != nil {
		return nil, nil, err
	}
	challenge := util.Base64URLNoPad(sha256Sum([]byte(verifier)))
	nonce := util.UUID()
	// machine_id 用一个稳定随机值即可；轮询只校验 nonce+verifier。
	machineID := util.UUIDNoDash()
	q := url.Values{
		"challenge":        {challenge},
		"challenge_method": {"S256"},
		"nonce":            {nonce},
		"client_id":        {loginClientID},
		"machine_id":       {machineID},
	}
	authURL := "https://qoder.cn/device/selectAccounts?" + q.Encode()
	return &channel.LoginStart{
			Mode:    channel.LoginModeDevice,
			Hint:    "请打开授权链接，在 Qoder 页面确认登录后点「完成」",
			AuthURL: authURL, Interval: 5, Expires: 600,
		}, &channel.LoginSession{
			Channel: "qoder", ExpiresAt: time.Now().Add(10 * time.Minute),
			State: map[string]string{"verifier": verifier, "nonce": nonce},
		}, nil
}

// Poll 轮询扫码结果；未确认返回 channel.ErrPending。
func (LoginFlow) Poll(ctx context.Context, sess *channel.LoginSession, _ string) (*channel.LoginResult, error) {
	q := url.Values{
		"nonce":            {sess.State["nonce"]},
		"verifier":         {sess.State["verifier"]},
		"challenge_method": {"S256"},
	}
	reqURL := defaultAuthHost + "/api/v1/deviceToken/poll?" + q.Encode()
	headers := map[string]string{
		"Accept": "application/json", "User-Agent": "Go-http-client/2.0",
	}
	resp, data, err := httpx.Do(ctx, http.MethodGet, reqURL, headers, nil)
	if err != nil {
		return nil, fmt.Errorf("轮询授权失败：%w", err)
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNotFound {
		return nil, channel.ErrPending
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Qoder 轮询 HTTP %d：%s", resp.StatusCode, truncate(string(data), 200))
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	d := root
	if inner := jx.Map(root["data"]); inner != nil {
		d = inner
	}
	tok := firstNonEmpty(jx.Str(d, "token"), jx.Str(d, "device_token"), jx.Str(d, "access_token"))
	if tok == "" {
		return nil, channel.ErrPending
	}
	res := &channel.LoginResult{
		AccessToken:  tok,
		RefreshToken: firstNonEmpty(jx.Str(d, "refresh_token"), jx.Str(d, "refreshToken")),
		UserID:       firstNonEmpty(jx.Str(d, "user_id"), jx.Str(d, "userId")),
		UserName:     firstNonEmpty(jx.Str(d, "user_name"), jx.Str(d, "userName"), "Qoder"),
	}
	if exp := firstNonEmpty(jx.Str(d, "expires_at"), jx.Str(d, "expiresAt")); exp != "" {
		res.ExpiresAt = exp
	}
	return res, nil
}

// ---------- 本文件私有小工具 ----------

func sha256Sum(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

func randomURLSafe(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return util.Base64URLNoPad(buf), nil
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
