package loomy

// 站内一键登录：短信验证码。
// 解包来源：AbstractC1869（登录分发）+ AbstractC1921.m5901（签名）。
// 端点：/login/phone/sendMsgCode 发码 + /login/phone/checkCode 校验。

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/util"
)

const (
	defaultAuthHost = "https://account.xfinfr.com"
	loginAppID      = "GM3LOOMY"
	loginAccountKey = "2thryby66wxi53sk"
	loginHmacSecret = "zsak6eadrbawz683wf5r3m2snrwj868r"
)

func init() { channel.RegisterLoginFlow(LoginFlow{}) }

// LoginFlow 讯飞统一账号短信登录。
type LoginFlow struct{}

func (LoginFlow) Spec() channel.LoginSpec {
	return channel.LoginSpec{
		Channel: "loomy", Name: "讯飞 Loomy", Mode: channel.LoginModeSMS,
		Hint: "输入手机号接收短信验证码",
	}
}

// signedPost 复刻 AbstractC1921.m5901 的签名。
// 待签串：METHOD\nPATH\n\nContent-MD5\nContent-Type\nDate\nNonce\n\n
func signedPost(ctx context.Context, path string, param map[string]any) ([]byte, error) {
	bodyMap := map[string]any{
		"base": map[string]any{
			"appid": loginAppID, "modelid": "Web", "version": "1.0.0",
			"devid": "web", "ua": "Loomy|Desktop|Electron|macOS",
			"traceid": strings.ReplaceAll(util.UUID(), "-", ""),
		},
		"param": param,
	}
	body, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}
	md5sum := md5.Sum(body)
	contentMD5 := base64.StdEncoding.EncodeToString(md5sum[:])
	date := time.Now().UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
	nonce := util.UUID()
	signStr := strings.Join([]string{
		"POST", path, "", contentMD5, "application/json", date, nonce, "", "",
	}, "\n")
	mac := hmac.New(sha1.New, []byte(loginHmacSecret))
	_, _ = mac.Write([]byte(signStr))
	signature := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	headers := map[string]string{
		"Authorization": "account " + loginAccountKey + ":" + signature,
		"Date":          date,
		"Nonce":         nonce,
		"Content-Type":  "application/json",
		"Content-MD5":   contentMD5,
		"Accept":        "application/json",
	}
	resp, data, err := httpx.Do(ctx, "POST", defaultAuthHost+path, headers, body)
	if err != nil {
		return nil, fmt.Errorf("请求讯飞账号服务失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("讯飞账号服务 HTTP %d：%s", resp.StatusCode, truncate(string(data), 200))
	}
	return data, nil
}

// Start 发送短信验证码。会话 State：phone / msgid。
func (LoginFlow) Start(ctx context.Context, phone, _ string) (*channel.LoginStart, *channel.LoginSession, error) {
	phone = strings.TrimSpace(phone)
	if len(phone) < 11 {
		return nil, nil, fmt.Errorf("请填写 11 位手机号")
	}
	data, err := signedPost(ctx, "/login/phone/sendMsgCode", map[string]any{
		"ccode": "86", "phone": phone, "expire": 300,
	})
	if err != nil {
		return nil, nil, err
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	code, msg := jx.Str(root, "code"), jx.Str(root, "desc")
	if code != "" && code != "000000" {
		return nil, nil, fmt.Errorf("发送验证码失败：%s", firstNonEmpty(msg, code))
	}
	msgID := jx.Str(jx.Map(root["data"]), "msgid")
	if msgID == "" {
		return nil, nil, fmt.Errorf("发送验证码失败：响应缺少 msgid（%s）", truncate(string(data), 160))
	}
	return &channel.LoginStart{
			Mode:    channel.LoginModeSMS,
			Hint:    "验证码已发送到 " + maskPhone(phone),
			Expires: 600,
		}, &channel.LoginSession{
			Channel: "loomy", ExpiresAt: time.Now().Add(10 * time.Minute),
			State: map[string]string{"phone": phone, "msgid": msgID},
		}, nil
}

// Poll 提交验证码换 session。
func (LoginFlow) Poll(ctx context.Context, sess *channel.LoginSession, code string) (*channel.LoginResult, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, fmt.Errorf("请填写验证码")
	}
	data, err := signedPost(ctx, "/login/phone/checkCode", map[string]any{
		"ccode": "86", "phone": sess.State["phone"], "mcode": code,
		"msgid": sess.State["msgid"], "expire": 1209600,
	})
	if err != nil {
		return nil, err
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	respCode, msg := jx.Str(root, "code"), jx.Str(root, "desc")
	if respCode != "" && respCode != "000000" {
		return nil, fmt.Errorf("登录失败：%s", firstNonEmpty(msg, respCode))
	}
	dataObj := jx.Map(root["data"])
	session := jx.Str(dataObj, "session")
	if session == "" {
		return nil, fmt.Errorf("登录失败：响应缺少 session")
	}
	uid := jx.Str(dataObj, "userid")
	if uid == "" {
		uid = sess.State["phone"]
	}
	return &channel.LoginResult{
		AccessToken: session, UserID: uid,
		ExpiresAt: time.Now().Add(14 * 24 * time.Hour).Format(time.RFC3339),
	}, nil
}

// ---------- 本文件私有小工具 ----------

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

func maskPhone(phone string) string {
	if len(phone) < 7 {
		return phone
	}
	return phone[:3] + "****" + phone[len(phone)-4:]
}
