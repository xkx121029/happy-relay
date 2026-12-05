package api

// reqid.go —— 请求标识系统。
//
// 动机：客户端（TRAE、Cherry Studio、自写脚本）把上游错误原样弹给用户时，
// 用户手上只有一坨 code=-102 之类的字符串，既没法判断是自己配错了还是渠道抖了，
// 也没法让维护者定位是哪一次调用。中继给每个进来的请求分配一个 request_id，
// 同时写进三处：
//
//	1. 响应头 X-Request-Id（成功和失败都有）
//	2. 错误 body 的 error.request_id（writeErr 自动回填，调用方零改动）
//	3. 访问日志（`req_xxx POST /v1/chat/completions 502 1.2s`）
//
// 三处用同一个 ID，用户把界面上的 ID 贴过来就能在日志里 grep 到唯一那行。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
)

// headerRequestID 是对外暴露的请求 ID 头，也是客户端可以自带的头：
// 网关/负载均衡已经生成过 ID 时沿用它，链路才对得上。
const headerRequestID = "X-Request-Id"

type requestIDCtxKey struct{}

// idWriter 把 request_id 挂在 ResponseWriter 上。
//
// 为什么不用 context 传进 writeErr：writeErr 的调用点有两百多处，签名里没有
// *http.Request；把 ID 挂在最内层的 writer 上，writeErr 做一次类型断言即可回填，
// 所有既有调用点都不用动。
type idWriter struct {
	http.ResponseWriter
	id string
}

// Unwrap 让外层中间件（或 requestIDOf 的递归查找）能穿透到底层 writer。
func (w *idWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush 必须转发：SSE 靠 w.(http.Flusher) 逐帧推送，包一层后断掉就会变成
// 攒满缓冲才吐，流式体验直接退化。
func (w *idWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// withRequestID 给请求分配 ID 并设置响应头。挂在 mux 最外层（idWriter 必须是最内
// 层 writer，handler 拿到的才是它）。
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := inboundRequestID(r)
		if id == "" {
			id = newRequestID()
		}
		w.Header().Set(headerRequestID, id)
		ctx := context.WithValue(r.Context(), requestIDCtxKey{}, id)
		next.ServeHTTP(&idWriter{ResponseWriter: w, id: id}, r.WithContext(ctx))
	})
}

// newRequestID 生成 `req_` + 24 位十六进制（96 bit 随机），够唯一且不刺眼。
func newRequestID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 随机源不可用时也不能让请求失败：退化成固定前缀，日志照样能按时间对。
		return "req_000000000000000000000000"
	}
	return "req_" + hex.EncodeToString(b[:])
}

// inboundRequestID 复用调用方/网关传来的 ID，但要做白名单清洗：
// 它会进日志和响应体，不能容忍换行、超长串或奇怪字符。
func inboundRequestID(r *http.Request) string {
	v := strings.TrimSpace(r.Header.Get(headerRequestID))
	if v == "" {
		// 有些网关用全大写，Go 的头解析是大小写不敏感的，这里只是兜底。
		v = strings.TrimSpace(r.Header.Get("X-Request-ID"))
	}
	if v == "" || len(v) > 64 {
		return ""
	}
	for _, c := range v {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.', c == ':':
		default:
			return ""
		}
	}
	return v
}

// requestIDOf 从 writer 链上取回 ID；取不到返回空串（错误体里就不带这个字段）。
func requestIDOf(w http.ResponseWriter) string {
	for i := 0; i < 8 && w != nil; i++ { // 最多穿透 8 层，防死循环
		if iw, ok := w.(*idWriter); ok {
			return iw.id
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return ""
		}
		w = u.Unwrap()
	}
	return ""
}

// requestIDFrom 从 context 取 ID（日志用，避免依赖 writer 类型）。
func requestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDCtxKey{}).(string)
	return id
}

// mergeExtra 把可选的附加字段并进错误对象；nil 值直接跳过，避免响应里出现
// "upstream": null 这种噪音。
func mergeExtra(dst map[string]any, extra []map[string]any) {
	for _, m := range extra {
		for k, v := range m {
			if v == nil {
				continue
			}
			if sub, ok := v.(map[string]any); ok && len(sub) == 0 {
				continue
			}
			dst[k] = v
		}
	}
}
