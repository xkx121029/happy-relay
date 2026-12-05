package util

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
)

// HMACSHA256 返回 HMAC-SHA256 原始字节。
func HMACSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

// HMACSHA256Hex 返回 HMAC-SHA256 的小写 hex。
func HMACSHA256Hex(key, data []byte) string {
	return hex.EncodeToString(HMACSHA256(key, data))
}

// Base64URLNoPad 标准 Base64URL 去填充（PKCE / machinetoken 使用）。
func Base64URLNoPad(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

// AES_CBC_Encrypt_Base64 对齐 Java 的 AES/CBC/PKCS5Padding + Base64(NO_WRAP)。
// key 与 iv 相同（源码里就是这样用的）。
func AES_CBC_Encrypt_Base64(plain, key []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	bs := block.BlockSize()
	pad := bs - len(plain)%bs
	buf := make([]byte, len(plain)+pad)
	copy(buf, plain)
	for i := len(plain); i < len(buf); i++ {
		buf[i] = byte(pad)
	}
	out := make([]byte, len(buf))
	cipher.NewCBCEncrypter(block, key[:bs]).CryptBlocks(out, buf)
	return base64.StdEncoding.EncodeToString(out), nil
}

// RSA_PKCS1_Encrypt_Base64 用 X509 公钥（Base64 DER）做 RSA/ECB/PKCS1Padding。
func RSA_PKCS1_Encrypt_Base64(plain []byte, pubKeyB64 string) (string, error) {
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pubKeyB64))
	if err != nil {
		return "", err
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		// 兼容 PEM 形式
		if blk, _ := pem.Decode([]byte(pubKeyB64)); blk != nil {
			pub, err = x509.ParsePKIXPublicKey(blk.Bytes)
		}
		if err != nil {
			return "", err
		}
	}
	rsaPub, ok := pub.(*rsa.PublicKey)
	if !ok {
		return "", errors.New("not an RSA public key")
	}
	out, err := rsa.EncryptPKCS1v15(rand.Reader, rsaPub, plain)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(out), nil
}

// 与源码硬编码的公钥一致（qwen_office 的 z9.m2459 与 qoder 的 C2144.m6220 同一条）。
const CosyRSAPublicKey = "MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17XcW+ML9FoCI6AOvOzwIDAQAB"

// CosyWrapInfo 复刻 COSY 的 meta/cosy-key 双层封装：
//
//	aesKey 为 16 字节随机会话密钥；
//	infoEnc = Base64(AES-CBC(info JSON, aesKey))；
//	keyEnc  = Base64(RSA-PKCS1(aesKey))。
func CosyWrapInfo(info string, aesKey []byte) (infoEnc, keyEnc string, err error) {
	infoEnc, err = AES_CBC_Encrypt_Base64([]byte(info), aesKey)
	if err != nil {
		return "", "", err
	}
	keyEnc, err = RSA_PKCS1_Encrypt_Base64(aesKey, CosyRSAPublicKey)
	if err != nil {
		return "", "", err
	}
	return infoEnc, keyEnc, nil
}

// CosyBodyEncode 复刻 C2144.m6231（qoder 的体编码）：
// 标准 Base64 -> 三段重排（末段 + 中段 + 首段）-> 自定义字母表替换 -> '=' 换 '$'。
func CosyBodyEncode(b []byte) string {
	const alphabet = "_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!"
	std := base64.StdEncoding.EncodeToString(b)
	n := len(std) / 3
	s := std[len(std)-n:] + std[n:len(std)-n] + std[:n]
	var sb strings.Builder
	sb.Grow(len(s))
	for _, c := range s {
		i := strings.IndexRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/", c)
		switch {
		case i >= 0:
			sb.WriteByte(alphabet[i])
		case c == '=':
			sb.WriteByte('$')
		default:
			sb.WriteRune(c)
		}
	}
	return sb.String()
}

// QwenBodyEncode 复刻 fc.java 的 6bit 编码（不是标准 Base64）：
// 每 3 字节直接切 6bit 查表，结尾补 '$' 到 4 的倍数，再三段重排。
func QwenBodyEncode(b []byte) string {
	const alphabet = "_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!"
	var sb strings.Builder
	sb.Grow(len(b)*2 + 8)
	var acc uint32
	bits := 0
	for _, c := range b {
		acc = ((acc << 8) | uint32(c)) & 0xFFFFFF
		bits += 8
		for bits >= 6 {
			bits -= 6
			sb.WriteByte(alphabet[(acc>>uint(bits))&63])
		}
	}
	if bits > 0 {
		sb.WriteByte(alphabet[(acc<<uint(6-bits))&63])
	}
	for sb.Len()%4 != 0 {
		sb.WriteByte('$')
	}
	s := sb.String()
	n := len(s) / 3
	if n != 0 {
		s = s[len(s)-n:] + s[n:len(s)-n] + s[:n]
	}
	return s
}

// DPoPJWT 用 JWK（EC P-256 私钥）签出 DPoP 头，签名采用 P1363（r||s 各 32 字节）。
// codearts 与 officeace 的 STS 换票都用它。
func DPoPJWT(jwkJSON, method, url string) (string, error) {
	var jwk struct {
		Kty string `json:"kty"`
		Crv string `json:"crv"`
		X   string `json:"x"`
		Y   string `json:"y"`
		D   string `json:"d"`
	}
	if err := json.Unmarshal([]byte(jwkJSON), &jwk); err != nil {
		return "", err
	}
	db, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(jwk.D, "="))
	if err != nil {
		return "", err
	}
	xb, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(jwk.X, "="))
	if err != nil {
		return "", err
	}
	yb, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(jwk.Y, "="))
	if err != nil {
		return "", err
	}
	priv := &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(xb), Y: new(big.Int).SetBytes(yb)},
		D:         new(big.Int).SetBytes(db),
	}
	header := OrderedJSON(KV{"alg", "ES256"}, KV{"typ", "dpop+jwt"}, KV{"jwk", map[string]string{
		"kty": "EC", "crv": "P-256", "x": jwk.X, "y": jwk.Y,
	}})
	payload := OrderedJSON(
		KV{"htm", strings.ToUpper(method)},
		KV{"htu", url},
		KV{"iat", NowSec()},
		KV{"jti", RandHex(16)},
	)
	signingInput := Base64URLNoPad([]byte(header)) + "." + Base64URLNoPad([]byte(payload))
	digest := sha256.Sum256([]byte(signingInput))
	r, ss, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	ss.FillBytes(sig[32:])
	return signingInput + "." + Base64URLNoPad(sig), nil
}

// PKCESHA256Hex 生成 code_verifier 与 SHA256-hex 形式的 challenge（codearts 用）。
func PKCESHA256Hex() (verifier, challenge string) {
	verifier = RandHex(32)
	challenge = SHA256HexStr(verifier)
	return
}

// PKCES256 生成 64 字节 verifier 与 Base64URL(SHA256) challenge（officeace/qoder 用）。
func PKCES256() (verifier, challenge string) {
	b := make([]byte, 64)
	_, _ = rand.Read(b)
	verifier = Base64URLNoPad(b)
	sum := sha256.Sum256([]byte(verifier))
	challenge = Base64URLNoPad(sum[:])
	return
}
