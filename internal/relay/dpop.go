package relay

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"time"
)

// DPoP / JWK 实现，复刻安卓 App 的本地密钥生成与 ES256 签名。
//
// 解包证据：
//   - codearts：C0763.java:1991-2009（KeyPairGenerator EC secp256r1），m4248（:1327-1378）签名
//   - officeace：l0.java:781-802（JWK 生成），m1285（:2477-2618）签名，含服务器时钟校正
//
// 关键点：
//   1. x/y/d 都是定长 32 字节大端，base64url 无 padding；
//   2. DPoP JWT 用 SHA256withECDSA，DER 签名转 P1363（r||s 裸 64 字节）；
//   3. 低 S 归一化：若 s > N/2 则 s = N - s（P-256 标准 N）。

// p256N 是 secp256r1 的曲线阶。
var p256N, _ = new(big.Int).SetString("FFFFFFFF00000000FFFFFFFFFFFFFFFFBCE6FAADA7179E84F3B9CAC2FC632551", 16)

// DPoPKey 是一对本地生成的 P-256 密钥及其 JWK 表示。
type DPoPKey struct {
	priv *ecdsa.PrivateKey
	// JWKJSON 是放到凭据 blob 里的完整私钥 JWK（含 d）。
	JWKJSON string
	// JWTPublic 是 DPoP JWT header 里的公钥 JWK（不含 d）。
	JWTPublic map[string]any
}

// NewDPoPKey 本地生成一对 secp256r1 密钥，等价 C0763/l0 的 KeyPairGenerator。
func NewDPoPKey() (*DPoPKey, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	x := fixed32(priv.PublicKey.X)
	y := fixed32(priv.PublicKey.Y)
	d := fixed32(priv.D)
	pub := map[string]any{
		"kty": "EC", "crv": "P-256",
		"x": b64url(x), "y": b64url(y),
	}
	full := map[string]any{
		"kty": "EC", "crv": "P-256",
		"x": b64url(x), "y": b64url(y), "d": b64url(d),
	}
	fullJSON, _ := json.Marshal(full)
	return &DPoPKey{priv: priv, JWKJSON: string(fullJSON), JWTPublic: pub}, nil
}

// DPoPKeyFromJWK 从已保存的私钥 JWK 恢复密钥（续期时复用同一把钥匙）。
func DPoPKeyFromJWK(jwkJSON string) (*DPoPKey, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(jwkJSON), &m); err != nil {
		return nil, err
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(jxStr(m, "x"))
	if err != nil {
		return nil, err
	}
	yBytes, err := base64.RawURLEncoding.DecodeString(jxStr(m, "y"))
	if err != nil {
		return nil, err
	}
	dBytes, err := base64.RawURLEncoding.DecodeString(jxStr(m, "d"))
	if err != nil {
		return nil, err
	}
	priv := &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(xBytes), Y: new(big.Int).SetBytes(yBytes)},
		D:         new(big.Int).SetBytes(dBytes),
	}
	return &DPoPKey{
		priv: priv, JWKJSON: jwkJSON,
		JWTPublic: map[string]any{"kty": "EC", "crv": "P-256", "x": jxStr(m, "x"), "y": jxStr(m, "y")},
	}, nil
}

// SignDPoP 签发一枚 DPoP JWT。
//   method: HTTP 方法（大写），targetURL: 完整请求 URL，iatSec: 秒级时间戳（officeace 需按服务器校正）
func (k *DPoPKey) SignDPoP(method, targetURL string, iatSec int64) (string, error) {
	jti, err := randomURLSafe(16)
	if err != nil {
		return "", err
	}
	header := map[string]any{"alg": "ES256", "typ": "dpop+jwt", "jwk": k.JWTPublic}
	payload := map[string]any{"htm": method, "htu": targetURL, "iat": iatSec, "jti": jti}
	hb, _ := json.Marshal(header)
	pb, _ := json.Marshal(payload)
	signingInput := b64url(hb) + "." + b64url(pb)

	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, k.priv, digest[:])
	if err != nil {
		return "", err
	}
	// 低 S 归一化（与安卓一致）。
	half := new(big.Int).Rsh(p256N, 1)
	if s.Cmp(half) > 0 {
		s = new(big.Int).Sub(p256N, s)
	}
	sig := append(fixed32(r), fixed32(s)...)
	return signingInput + "." + b64url(sig), nil
}

// fixed32 把大整数转成定长 32 字节大端（等价 m4257 / m1272）。
func fixed32(n *big.Int) []byte {
	out := make([]byte, 32)
	b := n.Bytes()
	if len(b) > 32 {
		b = b[len(b)-32:]
	}
	copy(out[32-len(b):], b)
	return out
}

// jxStr 是 jx.Str 的本地小封装（避免 dpop.go 依赖 jx 包的 map 类型细节）。
func jxStr(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

// nowIAT 返回秒级时间戳；skew 是「本机 - 服务器」的秒偏差（officeace 用）。
func nowIAT(skew int64) int64 {
	return time.Now().Unix() - skew
}

var _ = fmt.Sprintf // 保留 fmt 依赖（错误信息在调用方拼）
