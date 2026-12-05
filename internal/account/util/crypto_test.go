package util

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
)

// TestAESRoundTrip 验证 COSY 的 AES-CBC 封装可被标准实现解开。
func TestAESRoundTrip(t *testing.T) {
	key := []byte("0123456789abcdef")
	plain := `{"uid":"u1","security_oauth_token":"jwt"}`
	enc, err := AES_CBC_Encrypt_Base64([]byte(plain), key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := aes.NewCipher(key)
	if len(raw)%block.BlockSize() != 0 {
		t.Fatalf("密文长度不是块大小整数倍: %d", len(raw))
	}
	out := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, key[:block.BlockSize()]).CryptBlocks(out, raw)
	pad := int(out[len(out)-1])
	if string(out[:len(out)-pad]) != plain {
		t.Fatalf("解密结果不一致: %q", out[:len(out)-pad])
	}
}

// TestCosyWrapInfo 验证 RSA 封装可用源码硬编码公钥完成（1024 位 => 128 字节）。
func TestCosyWrapInfo(t *testing.T) {
	infoEnc, keyEnc, err := CosyWrapInfo(`{"a":1}`, []byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(keyEnc)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 128 {
		t.Fatalf("RSA 密文长度 = %d, want 128", len(raw))
	}
	if infoEnc == "" {
		t.Fatal("infoEnc 为空")
	}
}

// TestDPoP 验证 DPoP JWT 的 ES256 签名可被对应公钥验签。
func TestDPoP(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	enc := func(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
	x := priv.PublicKey.X.FillBytes(make([]byte, 32))
	y := priv.PublicKey.Y.FillBytes(make([]byte, 32))
	d := priv.D.FillBytes(make([]byte, 32))
	jwk, _ := json.Marshal(map[string]string{
		"kty": "EC", "crv": "P-256", "x": enc(x), "y": enc(y), "d": enc(d),
	})

	jwt, err := DPoPJWT(string(jwk), "POST", "https://sts.example.com/v1/oauth2/tokens")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT 段数 = %d", len(parts))
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("签名长度异常: %d, %v", len(sig), err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	ss := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(&priv.PublicKey, digest[:], r, ss) {
		t.Fatal("DPoP 签名验签失败")
	}
}

// TestBodyEncoders 校验两种私有编码的长度与填充约定。
func TestBodyEncoders(t *testing.T) {
	if got := QwenBodyEncode(nil); got != "" {
		t.Fatalf("QwenBodyEncode(nil) = %q", got)
	}
	in := []byte(`{"model":"m","stream":true}`)
	q := QwenBodyEncode(in)
	if len(q)%4 != 0 {
		t.Fatalf("qwen 编码长度 %d 不是 4 的倍数", len(q))
	}
	c := CosyBodyEncode(in)
	if len(c) != len(base64.StdEncoding.EncodeToString(in)) {
		t.Fatalf("cosy 编码长度不一致: %d", len(c))
	}
	if strings.ContainsAny(c, "+/=") {
		t.Fatalf("cosy 编码仍含标准 Base64 字符: %q", c)
	}
}
