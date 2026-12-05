// Package util 提供各渠道反代共用的哈希、随机数、时间与 JSON 工具。
// 所有实现对齐 jadx 反编译源码里的 Java 写法（MD5/SHA-256 取小写 hex 等）。
package util

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MD5Hex 返回 32 位小写 hex。
func MD5Hex(b []byte) string {
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:])
}

// MD5HexStr 等价于 Java 里 MD5(str.getBytes(UTF_8)) 后转 hex。
func MD5HexStr(s string) string {
	return MD5Hex([]byte(s))
}

// SHA256Hex 返回 64 位小写 hex。
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SHA256HexStr 字符串版本。
func SHA256HexStr(s string) string {
	return SHA256Hex([]byte(s))
}

// SHA512Base64URL 用于 qoder 的 machinetoken 派生（Base64 URL 无填充）。
func SHA512Base64URL(s string) string {
	sum := sha512.Sum512([]byte(s))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// HexLower 字节转小写 hex。
func HexLower(b []byte) string { return hex.EncodeToString(b) }

// Itoa 整数转字符串。
func Itoa(n int64) string { return strconv.FormatInt(n, 10) }

// FormatFloat 浮点数转最短字符串。
func FormatFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// UUID 返回标准 36 位 UUID 字符串。
func UUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]))
}

// UUIDNoDash 返回去掉连字符的 32 位 hex 随机串。
func UUIDNoDash() string {
	return strings.ReplaceAll(UUID(), "-", "")
}

// RandHex 返回 n 字节随机数的 hex（长度 2n）。
func RandHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NowSec 返回秒级 Unix 时间戳（Java 里 System.currentTimeMillis()/1000）。
func NowSec() int64 { return time.Now().Unix() }

// NowMillis 返回毫秒时间戳。
func NowMillis() int64 { return time.Now().UnixMilli() }

// UTCDate 返回华为云 X-Sdk-Date 格式（yyyyMMdd'T'HHmmss'Z'）。
func UTCDate() string { return time.Now().UTC().Format("20060102T150405Z") }

// UUIDSplit 把 32 位 hex 按 8-4-4-4-12 拼成 UUID 形式（trae / qwen 的伪 ID 派生）。
func UUIDSplit(h string) string {
	if len(h) != 32 {
		return h
	}
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// Truncate 截断字符串到 n 个字符（Java 的 substring(0, n)）。
func Truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// Cut 返回 s 中 sep 之前的内容。
func Cut(s, sep string) string {
	if i := strings.Index(s, sep); i >= 0 {
		return s[:i]
	}
	return s
}

// NonEmpty 返回第一个非空字符串。
func NonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// MarshalNoEscape 序列化 JSON 且不转义 HTML 字符（对齐 Java JSONObject.toString）。
func MarshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// KV 用于按插入顺序拼装 JSON 对象（qwen 的 info / meta 依赖字段顺序）。
type KV struct {
	K string
	V any
}

// OrderedJSON 按给定顺序生成紧凑 JSON 字符串。
func OrderedJSON(pairs ...KV) string {
	var sb strings.Builder
	sb.WriteByte('{')
	for i, p := range pairs {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(quote(p.K))
		sb.WriteByte(':')
		switch v := p.V.(type) {
		case string:
			sb.WriteString(quote(v))
		case nil:
			sb.WriteString(`""`)
		default:
			b, err := MarshalNoEscape(v)
			if err != nil {
				sb.WriteString("null")
			} else {
				sb.Write(b)
			}
		}
	}
	sb.WriteByte('}')
	return sb.String()
}

// SortedJSON 按键名排序生成紧凑 JSON（qoder 的 m6226 会先排序再 AES 加密）。
func SortedJSON(m map[string]any) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(quote(k))
		sb.WriteByte(':')
		switch v := m[k].(type) {
		case nil:
			sb.WriteString(`""`)
		case string:
			sb.WriteString(quote(v))
		case bool:
			if v {
				sb.WriteString("true")
			} else {
				sb.WriteString("false")
			}
		case float64:
			b, _ := MarshalNoEscape(v)
			sb.Write(b)
		default:
			b, err := MarshalNoEscape(v)
			if err != nil {
				sb.WriteString(`""`)
			} else {
				sb.Write(b)
			}
		}
	}
	sb.WriteByte('}')
	return sb.String()
}

func quote(s string) string {
	b, _ := MarshalNoEscape(s)
	return string(b)
}
