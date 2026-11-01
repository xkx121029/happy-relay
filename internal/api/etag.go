package api

// ---------- 读接口的 ETag / 条件请求 ----------
//
// 为什么需要：面板每次导航都要打一串 /api/* 接口，其中 /api/meta 有 20KB+
// （模型预设、枚举、运行参数），内容几乎不变。挂 Cloudflare Tunnel 时，
// 每个字节都要走隧道回源——本地 1ms 的接口，公网 RTT 一放大就是真金白银的秒数。
//
// 做法：给「只读且可缓存」的 GET 接口算内容哈希做 ETag，客户端带
// If-None-Match 回来时直接 304 空响应。
//
// 边界（这几条比代码本身重要）：
//   - 只给 GET 加，绝不给写接口加。写操作必须每次都打到服务端。
//   - 不给含密钥的响应加。304 虽然不回 body，但 ETag 本身会暴露
//     「内容没变」的信息，且一旦将来有人改成带 hash 的强 ETag，
//     等于把密钥的哈希摆到 CDN 上。含密钥的接口一律走 no-store。
//   - 管理接口（/api/*）默认不加，避免代理缓存了管理面数据。
//     只对显式白名单里的接口开。

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// cacheableAPIPaths 是允许加 ETag 的只读接口白名单。
//
// 挑选标准：读多写少、内容与鉴权无关（拿到 Token 就能拿到的东西，
// 缓存到边缘不会越权）、且响应稳定（不是每次调用都在变的实时数据）。
//
// 故意排除的：
//   - /api/logs、/api/usage、/api/stats* 等实时/时间窗数据：
//     变了必须立刻看到，缓存会让用户以为「没新请求」。
//   - /api/keys、/api/providers：含密钥明文或需按鉴权态区分。
//   - /api/admin/*：管理面，绝不能进任何中间缓存。
var cacheableAPIPaths = map[string]time.Duration{
	"/api/meta":           5 * time.Minute, // 模型预设/枚举，很少变
	"/api/schema":         30 * time.Minute,
	"/api/meta/presets":   time.Hour,
	"/api/builtin/models": time.Hour,
}

// apiETagMiddleware 给白名单内的 GET 接口加 ETag 与条件请求支持。
//
// 中间件只做「算哈希 + 比对」，真正的 JSON 序列化仍由原 handler 完成——
// 这里用 captureWriter 把 handler 写出的字节先收下来，算完 ETag 再决定
// 是回 304 还是把内容吐出去。
func (s *Server) apiETagMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		maxAge, ok := cacheableAPIPaths[strings.TrimRight(r.URL.Path, "?")]
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		// 客户端明确要求不复用时不走缓存语义。
		if cc := r.Header.Get("Cache-Control"); strings.Contains(cc, "no-cache") || strings.Contains(cc, "no-store") {
			next.ServeHTTP(w, r)
			return
		}

		cw := newCaptureWriter()
		next.ServeHTTP(cw, r)
		if cw.status >= 400 {
			// 错误响应不缓存，否则隧道抖动导致的 502 会被边缘钉住很久。
			cw.flushTo(w)
			return
		}

		sum := sha256.Sum256(cw.body.Bytes())
		etag := `"` + hex.EncodeToString(sum[:16]) + `"`
		w.Header().Set("ETag", etag)
		// must-revalidate：数据变了必须回源校验，不允许边缘拿旧的顶着。
		w.Header().Set("Cache-Control", "private, max-age="+strconv.Itoa(int(maxAge.Seconds()))+", must-revalidate")
		w.Header().Set("Vary", "Accept-Encoding")

		if match := r.Header.Get("If-None-Match"); match != "" && etagMatches(match, etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		cw.flushTo(w)
	})
}

// etagMatches 判断 If-None-Match 是否命中。
// 客户端可能回 "aaa", "bbb" 形式的多值列表，也可能是 W/"xxx" 弱校验。
func etagMatches(header, etag string) bool {
	header = strings.TrimSpace(header)
	if header == "*" {
		return true
	}
	if strings.HasPrefix(header, "W/") {
		header = strings.TrimSpace(header[2:])
	}
	for _, cand := range strings.Split(header, ",") {
		cand = strings.TrimSpace(cand)
		if strings.HasPrefix(cand, "W/") {
			cand = strings.TrimSpace(cand[2:])
		}
		if cand == etag {
			return true
		}
	}
	return false
}

// newCaptureWriter 造一个内存 ResponseWriter，用来在算 ETag 前先接住 handler 输出。
// captureWriter 本体定义在 openapi_handlers.go（那边已有同款，这里只加构造器）。
func newCaptureWriter() *captureWriter {
	return &captureWriter{header: make(http.Header), status: http.StatusOK}
}

// flushTo 把缓存的响应写给真实客户端（带上原 handler 设的头）。
func (c *captureWriter) flushTo(w http.ResponseWriter) {
	for k, vs := range c.header {
		for i, v := range vs {
			if i == 0 {
				w.Header().Set(k, v)
			} else {
				w.Header().Add(k, v)
			}
		}
	}
	// 304 由调用方自己 WriteHeader，这里不能重复写。
	if c.status == http.StatusNotModified {
		w.WriteHeader(c.status)
		return
	}
	w.WriteHeader(c.status)
	_, _ = w.Write(c.body.Bytes())
}
