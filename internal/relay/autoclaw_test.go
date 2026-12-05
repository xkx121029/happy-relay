package relay

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"
)

// 签名必须与客户端一致：hex(SHA256("appid&timestamp&secret"))。
// 上游按这个值校验，差一位就是 401。
func TestAutoClawAuthHeadersSign(t *testing.T) {
	h := AutoClawAuthHeaders()
	if h["X-Auth-Appid"] != autoClawAppID {
		t.Fatalf("appid 不符：%q", h["X-Auth-Appid"])
	}
	ts := h["X-Auth-TimeStamp"]
	if ts == "" {
		t.Fatal("缺少时间戳")
	}
	want := sha256.Sum256([]byte(autoClawAppID + "&" + ts + "&" + autoClawAppSecret))
	if got := h["X-Auth-Sign"]; got != hex.EncodeToString(want[:]) {
		t.Fatalf("签名不符：got %q", got)
	}
	// 客户端标识头缺失会被上游判定为非官方客户端。
	for _, k := range []string{"X-Product", "X-Client-Type", "X-Channel", "User-Agent"} {
		if h[k] == "" {
			t.Fatalf("缺少客户端标识头 %s", k)
		}
	}
}

func TestAutoClawTokenParse(t *testing.T) {
	// 秒级 expires_at
	tk := autoClawTokenFrom(map[string]any{
		"access_token":  "at-1",
		"refresh_token": "rt-1",
		"expires_at":    float64(1_800_000_000),
		"user_name":     "小明",
	}, "")
	if tk.AccessToken != "at-1" || tk.RefreshToken != "rt-1" {
		t.Fatalf("令牌解析错误：%+v", tk)
	}
	if tk.ExpiresAt.Unix() != 1_800_000_000 {
		t.Fatalf("秒级时间戳应按秒解析，得到 %v", tk.ExpiresAt)
	}

	// 毫秒级 expires_at 与 token 别名
	tk = autoClawTokenFrom(map[string]any{
		"token":      "at-2",
		"expires_at": float64(1_800_000_000_000),
	}, "13800000000")
	if tk.AccessToken != "at-2" {
		t.Fatalf("应兼容 token 别名，得到 %q", tk.AccessToken)
	}
	if tk.ExpiresAt.Unix() != 1_800_000_000 {
		t.Fatalf("毫秒时间戳应按毫秒解析，得到 %v", tk.ExpiresAt)
	}
	// 缺 user_name 时回退到手机号，面板才有东西可显示。
	if tk.UserName != "13800000000" {
		t.Fatalf("用户名应回退到手机号，得到 %q", tk.UserName)
	}

	// expires_in（相对秒数）
	tk = autoClawTokenFrom(map[string]any{"access_token": "at-3", "expires_in": float64(3600)}, "")
	if d := time.Until(tk.ExpiresAt); d < 59*time.Minute || d > 61*time.Minute {
		t.Fatalf("expires_in 应换算成约 1 小时，得到 %v", d)
	}
}

func TestAutoClawExpiry(t *testing.T) {
	if got := AutoClawExpiry(map[string]string{}); !got.IsZero() {
		t.Fatalf("没有到期时间应返回零值，得到 %v", got)
	}
	raw := "2026-12-01T10:00:00+08:00"
	meta := map[string]string{MetaACExpiresAt: raw}
	got := AutoClawExpiry(meta)
	if got.Format(time.RFC3339) != raw {
		t.Fatalf("到期时间解析错误：%v", got)
	}
}

func TestAutoClawMapModel(t *testing.T) {
	cases := map[string]string{
		"":                     "zai_auto",
		"auto":                 "zai_auto",
		"main-auto":            "zai_auto",
		"glm-5.3":              "zaicoding_glm-5.3",
		"glm-5.3-flash":        "zai_glm-5.3-flash",
		"glm-5.3-flashx-legal": "zai_glm-5.3-flashx-legal",
		"glm-x-preview":        "zai_glm-x-preview",
		"auto-fast":            "zai_auto-fast",
		"zai_glm-5.3":          "zai_glm-5.3",
		"zaicoding_glm-5.3":    "zaicoding_glm-5.3",
		"完全不认识的名字":             "zai_auto",
	}
	for in, want := range cases {
		if got := AutoClawMapModel(in); got != want {
			t.Fatalf("映射 %q 期望 %q，实际 %q", in, want, got)
		}
	}
}

func TestAutoClawPickList(t *testing.T) {
	// 各版本响应形态都要能取到数组。
	mk := func(v any) any { return v }
	items := []any{map[string]any{"id": "a"}}
	cases := []any{
		map[string]any{"models": items},
		map[string]any{"list": items},
		map[string]any{"data": items},
		map[string]any{"data": map[string]any{"models": items}},
		map[string]any{"data": map[string]any{"model_list": items}},
	}
	for i, c := range cases {
		got := autoClawPickList(mk(c))
		if len(got) != 1 {
			t.Fatalf("第 %d 种响应形态解析失败：%v", i, got)
		}
	}
}

// 换票接口用 MD5，常规接口用 SHA-256：搞混了上游只回「请求签名有问题」。
func TestAutoClawSignedHeadersAlgorithms(t *testing.T) {
	sha := autoClawSignedHeaders("sha256")
	raw := autoClawAppID + "&" + sha["X-Auth-TimeStamp"] + "&" + autoClawAppSecret
	wantSHA := sha256.Sum256([]byte(raw))
	if sha["X-Auth-Sign"] != hex.EncodeToString(wantSHA[:]) {
		t.Fatalf("SHA-256 签名不符")
	}
	// MD5 是 32 位 hex，SHA-256 是 64 位：长度就能区分。
	if len(sha["X-Auth-Sign"]) != 64 {
		t.Fatalf("SHA-256 签名应为 64 位 hex，实际 %d", len(sha["X-Auth-Sign"]))
	}
	md5h := autoClawSignedHeaders("md5")
	rawM := autoClawAppID + "&" + md5h["X-Auth-TimeStamp"] + "&" + autoClawAppSecret
	wantMD5 := md5.Sum([]byte(rawM))
	if md5h["X-Auth-Sign"] != hex.EncodeToString(wantMD5[:]) {
		t.Fatalf("MD5 签名不符：%q", md5h["X-Auth-Sign"])
	}
	if len(md5h["X-Auth-Sign"]) != 32 {
		t.Fatalf("MD5 签名应为 32 位 hex，实际 %d", len(md5h["X-Auth-Sign"]))
	}
}
