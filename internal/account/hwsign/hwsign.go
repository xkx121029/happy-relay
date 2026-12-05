// Package hwsign 复刻华为云 APIC 的两种请求签名：
//   - SDK-HMAC-SHA256（codearts 全部业务接口、officeace 权限校验）
//   - V11-HMAC-SHA256（officeace 的订阅/签到/倍率接口）
//
// 以及 chat/models 用到的规范路径/查询串编码。
package hwsign

import (
	"net/url"
	"sort"
	"strings"

	"happy-relay/internal/account/util"
)

// URIPath 按华为云规则编码路径：逐段保留 A-Za-z0-9-._~，末尾补 "/"。
func URIPath(rawPath string) string {
	if rawPath == "" {
		rawPath = "/"
	}
	segs := strings.Split(rawPath, "/")
	for i, s := range segs {
		segs[i] = uriEncode(s, true)
	}
	p := strings.Join(segs, "/")
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// Query 把原始查询串重排：key/value 分别编码后按 key（再 value）排序。
func Query(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	type kv struct{ k, v string }
	pairs := make([]kv, 0, 8)
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		dk, err := url.QueryUnescape(k)
		if err != nil {
			dk = k
		}
		dv, err := url.QueryUnescape(v)
		if err != nil {
			dv = v
		}
		pairs = append(pairs, kv{uriEncode(dk, true), uriEncode(dv, true)})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k == pairs[j].k {
			return pairs[i].v < pairs[j].v
		}
		return pairs[i].k < pairs[j].k
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

func uriEncode(s string, encodeSlash bool) string {
	const upperHex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&0x0f])
		}
	}
	return b.String()
}

// split 拆出 host / path / query。
func split(rawURL string) (host, path, query string) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "/", ""
	}
	return u.Host, u.EscapedPath(), u.RawQuery
}

// Options 控制 SDK 签名的“变体重试”行为（对齐 codearts 的 B() 四种组合）。
type Options struct {
	DropST   bool
	DropHost bool
	// NoContentSHA 不把 X-Sdk-Content-Sha256 放进签名头。
	// 果办 client-subscription 这类 CLAW 写端点按官方客户端形态验签，
	// 多带这个头会报 APIGW.0301 body hash mismatch（实测）。
	NoContentSHA bool
}

// SDK 生成华为云 SDK-HMAC-SHA256 签名头。
// 传入的 extra headers 会与 Host/X-Sdk-Date/X-Security-Token/X-Sdk-Content-Sha256 一起参与签名。
func SDK(method, rawURL string, extra map[string]string, body []byte, ak, sk, st string, opt Options) map[string]string {
	host, path, rawQuery := split(rawURL)
	date := util.UTCDate()
	bodyHash := util.SHA256Hex(body)

	h := map[string]string{}
	for k, v := range extra {
		h[k] = v
	}
	if !opt.DropHost {
		h["Host"] = host
	}
	h["X-Sdk-Date"] = date
	if st != "" && !opt.DropST {
		h["X-Security-Token"] = st
	}
	if !opt.NoContentSHA {
		h["X-Sdk-Content-Sha256"] = bodyHash
	}

	names := make([]string, 0, len(h))
	lower := make(map[string]string, len(h))
	for k, v := range h {
		lk := strings.ToLower(k)
		lv := strings.NewReplacer("\r", "", "\n", "").Replace(v)
		names = append(names, lk)
		lower[lk] = lv
	}
	sort.Strings(names)
	var canonicalHeaders strings.Builder
	for _, n := range names {
		canonicalHeaders.WriteString(n)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(lower[n])
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(names, ";")

	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method),
		URIPath(path),
		Query(rawQuery),
		canonicalHeaders.String(),
		signedHeaders,
		bodyHash,
	}, "\n")
	stringToSign := "SDK-HMAC-SHA256\n" + date + "\n" + util.SHA256HexStr(canonicalRequest)
	sig := util.HMACSHA256Hex([]byte(sk), []byte(stringToSign))

	delete(h, "Host")
	h["X-Sdk-Date"] = date
	if st != "" && !opt.DropST {
		h["X-Security-Token"] = st
	}
	if !opt.NoContentSHA {
		h["X-Sdk-Content-Sha256"] = bodyHash
	}
	h["Authorization"] = "SDK-HMAC-SHA256 Access=" + ak + ", SignedHeaders=" + signedHeaders + ", Signature=" + sig
	return h
}

// V11 生成华为云 V11-HMAC-SHA256 签名头（officeace 辅助端点）。
func V11(method, rawURL string, extra map[string]string, body []byte, ak, sk, st, pid, contentType string) map[string]string {
	_, path, rawQuery := split(rawURL)
	host, _, _ := split(rawURL)
	date := util.UTCDate()
	if contentType == "" {
		contentType = "application/json;charset=utf8"
	}

	signed := map[string]string{}
	for k, v := range extra {
		signed[k] = v
	}
	signed["Content-Type"] = contentType
	signed["X-Sdk-Date"] = date
	if st != "" {
		signed["X-Security-Token"] = st
	}
	signed["host"] = host
	if pid != "" {
		signed["X-Project-ID"] = pid
	}

	names := make([]string, 0, len(signed))
	lower := make(map[string]string, len(signed))
	for k, v := range signed {
		lk := strings.ToLower(k)
		lv := strings.NewReplacer("\r", "", "\n", "").Replace(v)
		names = append(names, lk)
		lower[lk] = lv
	}
	sort.Strings(names)
	namesJoined := strings.Join(names, ";")
	var canonicalHeaders strings.Builder
	for _, n := range names {
		canonicalHeaders.WriteString(n)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(lower[n])
		canonicalHeaders.WriteByte('\n')
	}

	// l0.java m4180（Z）：canonical 与 SDK 相同，canonicalHeaders 在前、
	// SignedHeaders 在后（此前写反会导致网关 401 签名错误）。
	canonical := strings.Join([]string{
		strings.ToUpper(method),
		URIPath(path),
		Query(rawQuery),
		canonicalHeaders.String(),
		namesJoined,
		util.SHA256Hex(body),
	}, "\n")

	scope := date[:8] + "/cn-southwest-2/apic"
	stringToSign := "V11-HMAC-SHA256\n" + date + "\n" + scope + "\n" + util.SHA256HexStr(canonical)

	// signingKey = HMAC(HMAC(ak, sk), scope + "\u0001")，再 HMAC(hex(signingKey), stringToSign)
	k1 := util.HMACSHA256([]byte(ak), []byte(sk))
	k2 := util.HMACSHA256(k1, []byte(scope+"\x01"))
	sig := util.HMACSHA256Hex([]byte(util.HexLower(k2)), []byte(stringToSign))

	delete(signed, "host")
	signed["Authorization"] = "V11-HMAC-SHA256 Credential=" + ak + "/" + scope +
		", SignedHeaders=" + namesJoined + ", Signature=" + sig
	return signed
}
