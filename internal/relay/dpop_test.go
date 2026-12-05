package relay

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
)

// 验证 DPoP 密钥生成 → JWK 导出 → 恢复 → 签名 → 公钥验签 的完整闭环。
// 这是 OAuth 换票的核心，签名若错（如 AutoGLM 的 HmacSHA1 用错算法）线上全挂。
func TestDPoPKeyRoundTripAndSign(t *testing.T) {
	key, err := NewDPoPKey()
	if err != nil {
		t.Fatalf("生成密钥失败：%v", err)
	}
	// 1. JWK 必须含 x/y/d 且都是 32 字节（base64url 44 字符）。
	var full map[string]any
	if err := json.Unmarshal([]byte(key.JWKJSON), &full); err != nil {
		t.Fatalf("JWK 不是合法 JSON：%v", err)
	}
	for _, k := range []string{"kty", "crv", "x", "y", "d"} {
		if full[k] == nil || full[k] == "" {
			t.Fatalf("JWK 缺字段 %s", k)
		}
	}
	if full["crv"] != "P-256" || full["kty"] != "EC" {
		t.Fatalf("JWK 曲线/类型错误：%v", full)
	}

	// 2. 从 JWK 恢复密钥后，公钥坐标必须一致。
	restored, err := DPoPKeyFromJWK(key.JWKJSON)
	if err != nil {
		t.Fatalf("从 JWK 恢复失败：%v", err)
	}
	if restored.priv.PublicKey.X.Cmp(key.priv.PublicKey.X) != 0 || restored.priv.PublicKey.Y.Cmp(key.priv.PublicKey.Y) != 0 {
		t.Fatal("恢复的公钥坐标与原密钥不一致")
	}
	if restored.priv.D.Cmp(key.priv.D) != 0 {
		t.Fatal("恢复的私钥 d 与原密钥不一致")
	}

	// 3. 签名 → 拆三段 → 用 header 里的公钥验签。
	tokenURL := "https://sts.cn-north-4.myhuaweicloud.com/v1/oauth2/tokens"
	jwt, err := key.SignDPoP("POST", tokenURL, 1700000000)
	if err != nil {
		t.Fatalf("签名失败：%v", err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("DPoP JWT 应该是三段，实际 %d 段：%s", len(parts), jwt)
	}
	// header 校验
	var header map[string]any
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("header base64 解码失败：%v", err)
	}
	_ = json.Unmarshal(hb, &header)
	if header["alg"] != "ES256" || header["typ"] != "dpop+jwt" {
		t.Fatalf("DPoP header 错误：%v", header)
	}
	// payload 校验
	pb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var payload map[string]any
	_ = json.Unmarshal(pb, &payload)
	if payload["htm"] != "POST" || payload["htu"] != tokenURL {
		t.Fatalf("DPoP payload 错误：%v", payload)
	}
	// 签名是 r||s 裸 64 字节，且 s 已低 S 归一化。
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("签名应为 64 字节，实际 %d：%v", len(sig), err)
	}
	s := new(big.Int).SetBytes(sig[32:])
	if s.Cmp(new(big.Int).Rsh(p256N, 1)) > 0 {
		t.Fatal("签名 s 未做低 S 归一化")
	}
	// 验签
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	if !ecdsa.Verify(&key.priv.PublicKey, digest[:], r, s) {
		t.Fatal("DPoP 签名无法用公钥验证")
	}
}

// 验证 isHex32：officeace 的 state 必须是 32 位十六进制。
func TestIsHex32(t *testing.T) {
	cases := map[string]bool{
		"0123456789abcdef0123456789abcdef": true,
		"ABCDEF0123456789ABCDEF0123456789": true,
		"0123456789abcdef":                 false, // 太短
		strings.Repeat("g", 32):             false, // 非 hex
		"":                                  false,
	}
	for in, want := range cases {
		if got := isHex32(in); got != want {
			t.Errorf("isHex32(%q) = %v, want %v", in, got, want)
		}
	}
}

// 验证固定32字节大端编码（x/y/d 的长度约束）。
func TestFixed32(t *testing.T) {
	if got := fixed32(big.NewInt(1)); len(got) != 32 || got[31] != 1 {
		t.Fatalf("fixed32(1) 错误：%x", got)
	}
	bigVal := new(big.Int).Lsh(big.NewInt(1), 300)
	if got := fixed32(bigVal); len(got) != 32 {
		t.Fatalf("fixed32 超长输入应截断到 32 字节，实际 %d", len(got))
	}
	_ = elliptic.P256 // 保持 import（曲线参数在 NewDPoPKey 里用）
}
