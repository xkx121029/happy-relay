package api

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// TRAE 官网反向代理：把 www.trae.cn 以我们自己的源提供给面板内嵌的 iframe，
// 这样官网「升级权益」窗口里的支付二维码能在面板里直接显示，并且绕开第三方
// cookie 限制——登录态由本服务端 cookie jar 持有，浏览器只用 trae_proxy_sid
// 区分会话。仅锁定 www.trae.cn 与 lf-cdn.trae.com.cn 两个主机，避免成为通用 SSRF 代理。
//
// 因为面板管理接口整体被 withAdminGate 锁（只认 X-Admin-Password 头，iframe 带不了），
// 这两个路由在 adminPublicPath 里被显式放行；代价是任何能访问面板的人都能用它当
// trae.cn 代理——对个人自托管中继可接受（上游主机已写死，无法打其它内网）。
const (
	traeProxySiteHost   = "https://www.trae.cn"
	traeProxyCdnHost    = "https://lf-cdn.trae.com.cn"
	traeProxySitePrefix = "/api/trae/proxy"
	traeProxyCdnPrefix  = "/api/trae/cdn"
	// 同源身份代理（专用端口）：CDN 资源统一挂在这个路径前缀下，其余路径与
	// trae 官网完全一致。路径一致是关键——trae 前端（react-router single-fetch、
	// ttwid SDK 等）大量用 location.origin 拼绝对 URL，<base> 标签救不了这类拼接，
	// 只有「代理源 == 页面源」才能让这些 URL 天然落到代理上，整类逃逸问题消失。
	traeProxyCDNPathPrefix = "/_cdn"
)

type traeProxySession struct {
	client *http.Client
	seen   time.Time
}

var (
	traeProxyMu       sync.Mutex
	traeProxySessions = map[string]*traeProxySession{}
)

func init() {
	// 周期清理空闲会话，避免内存与 cookie 无限堆积。
	go func() {
		for {
			time.Sleep(10 * time.Minute)
			traeProxyMu.Lock()
			for k, s := range traeProxySessions {
				if time.Since(s.seen) > 2*time.Hour {
					delete(traeProxySessions, k)
				}
			}
			traeProxyMu.Unlock()
		}
	}()
}

func traeProxyGetSession(sid string) *traeProxySession {
	traeProxyMu.Lock()
	defer traeProxyMu.Unlock()
	if s, ok := traeProxySessions[sid]; ok {
		s.seen = time.Now()
		return s
	}
	jar, _ := cookiejar.New(nil)
	s := &traeProxySession{
		client: &http.Client{Jar: jar, Timeout: 30 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return nil // 让上游 3xx 正常跟随，cookie 由 jar 维护
		}},
		seen: time.Now(),
	}
	traeProxySessions[sid] = s
	return s
}

func (s *Server) handleTraeProxy(w http.ResponseWriter, r *http.Request) {
	s.traeProxyDo(w, r, traeProxySiteHost, traeProxySitePrefix, false)
}

func (s *Server) handleTraeProxyCDN(w http.ResponseWriter, r *http.Request) {
	s.traeProxyDo(w, r, traeProxyCdnHost, traeProxyCdnPrefix, false)
}

// handleTraeIdentity 是同源身份代理的入口：挂在专用端口的根路径上，
// 除 /_cdn/* 走 CDN 外，其余路径原样反代 www.trae.cn（路径保持一致）。
func (s *Server) handleTraeIdentity(w http.ResponseWriter, r *http.Request) {
	host, prefix := traeProxySiteHost, ""
	if r.URL.Path == traeProxyCDNPathPrefix || strings.HasPrefix(r.URL.Path, traeProxyCDNPathPrefix+"/") {
		host, prefix = traeProxyCdnHost, traeProxyCDNPathPrefix
	}
	s.traeProxyDo(w, r, host, prefix, true)
}

// TraeIdentityHandler 返回同源身份代理的完整 handler（含 gzip 与访问日志），
// 由 cmd/relay 在 TRAE_PROXY_ADDR 指定的专用端口上启动第二个监听。
func (s *Server) TraeIdentityHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleTraeIdentity)
	return gzipMiddleware(traeIdentityLog(mux))
}

func traeIdentityLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if r.URL.Path == "/favicon.ico" {
			return
		}
		log.Printf("[trae-embed] %s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
	})
}

// 预编译：把 trae 两个主机改写成我们的代理前缀（保留原路径）。
// 注意：Go 的 regexp 是 RE2，不支持前瞻 (?!...)，所以这里只用普通字符类。
// 根相对路径（href/src/action、JS 里 fetch('/api/...')、CSS 内 url(/x)）一律交给
// 注入的 <base href="/api/trae/proxy/"> 在浏览器端解析，不在服务端逐个正则改写，
// 既避免 RE2 前瞻不可用、又天然覆盖运行时动态 URL。
var (
	reTraeSite = regexp.MustCompile(`https?://www\.trae\.cn(/[^"'<>\s)]*)?`)
	reTraeCDN  = regexp.MustCompile(`https?://lf-cdn\.trae\.com\.cn(/[^"'<>\s)]*)?`)
)

// traeProxyDo 反代核心。identity=false：面板源前缀模式（/api/trae/proxy...）；
// identity=true：同源身份代理模式（路径与 trae 一致，不注入 <base>，绝对 URL 改写成本站路径）。
func (s *Server) traeProxyDo(w http.ResponseWriter, r *http.Request, baseHost, prefix string, identity bool) {
	p := strings.TrimPrefix(r.URL.Path, prefix)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}

	// 会话：用浏览器持有的 sid cookie 区分（每标签页独立 trae 登录态）。
	// 身份代理模式下 cookie Path=/ （整站都是代理路径）。
	sid := ""
	if c, err := r.Cookie("trae_proxy_sid"); err == nil {
		sid = c.Value
	}
	if sid == "" {
		sid = randHex(16)
		cookiePath := prefix
		if identity {
			cookiePath = "/"
		}
		http.SetCookie(w, &http.Cookie{
			Name: "trae_proxy_sid", Value: sid, Path: cookiePath,
			HttpOnly: true, MaxAge: 60 * 60 * 24 * 7,
		})
	}
	sess := traeProxyGetSession(sid)

	tu, _ := url.Parse(baseHost)
	tu.Path = p
	tu.RawQuery = r.URL.RawQuery

	var body io.Reader
	if r.Body != nil {
		if b, err := io.ReadAll(r.Body); err == nil {
			body = bytes.NewReader(b)
		}
	}

	req, err := http.NewRequestWithContext(r.Context(), r.Method, tu.String(), body)
	if err != nil {
		http.Error(w, "bad upstream url", 502)
		return
	}
	// 透传必要请求头，去掉跳变头与我们的管理密码（绝不透传给 trae）。
	// 关键：不要透传浏览器的 Accept-Encoding。否则上游会返回 gzip/brotli 压缩体，
	// 而我们（Go net/http）在显式带 Accept-Encoding 时不会自动解压，就会把压缩字节
	// 连同 Content-Encoding 头一起转发给浏览器，导致 iframe 里全是乱码。
	// 不透传时，transport 会自行加 Accept-Encoding: gzip 并透明解压，我们始终转发
	// 明文，且响应里不带矛盾的 Content-Encoding。
	for k, vv := range r.Header {
		switch textproto.CanonicalMIMEHeaderKey(k) {
		case "Host", "Authorization", "X-Admin-Password", "Content-Length", "Transfer-Encoding", "Connection", "Cookie", "Accept-Encoding":
			continue
		}
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124 Safari/537.36")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	// 只接受 gzip/deflate，绝不请求 br（brotli）：Go 标准库无法解码 brotli，
	// 一旦拿到 br 压缩体就会在下面解压步骤里失败。我们显式解压，不依赖 transport 的
	// 自动解压（transport 仅在自己加的 Accept-Encoding 下才自动解 gzip，行为不稳定）。
	req.Header.Set("Accept-Encoding", "gzip, deflate")

	resp, err := sess.client.Do(req)
	if err != nil {
		http.Error(w, "upstream error: "+err.Error(), 502)
		return
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)

	// 关键：上游可能返回 gzip/deflate 压缩体。必须在服务端解压成明文后，
	// 才能做字符串改写并转发；否则把压缩字节当字符串改写会破坏流，浏览器也会乱码。
	data = decodeTraeBody(data, resp.Header.Get("Content-Encoding"))
	resp.Header.Del("Content-Encoding")

	ct := resp.Header.Get("Content-Type")
	if isTraeTextual(ct) {
		data = rewriteTraeContent(data, ct, prefix, identity)
	}

	// 转发响应头，但去掉会阻止内嵌 / 暴露下游 cookie 的头（登录态已在服务端 jar）。
	for k, vv := range resp.Header {
		key := textproto.CanonicalMIMEHeaderKey(k)
		switch key {
		case "X-Frame-Options", "Content-Security-Policy",
			"Content-Security-Policy-Report-Only", "Set-Cookie",
			"Strict-Transport-Security", "Content-Length",
			"Transfer-Encoding", "Connection", "Content-Encoding":
			continue
		}
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	w.Write(data)
}

func rewriteTraeContent(data []byte, ct, basePrefix string, identity bool) []byte {
	s := string(data)
	// 绝对 URL 改写：面板模式改成代理前缀路径；身份模式改成同源路径（官网→/，CDN→/_cdn/）。
	siteRepl, cdnRepl := traeProxySitePrefix, traeProxyCdnPrefix
	if identity {
		siteRepl, cdnRepl = "", traeProxyCDNPathPrefix
	}
	s = reTraeSite.ReplaceAllString(s, siteRepl+"$1")
	s = reTraeCDN.ReplaceAllString(s, cdnRepl+"$1")
	if strings.Contains(ct, "text/html") {
		// 面板前缀模式：注入 <base href="/api/trae/proxy/">，让页面内一切相对 URL
		// （含 JS 运行时 fetch('/api/...')、location.href='/x'、动态 import）都落到
		// 代理前缀下，否则根相对路径会解析到面板自身源而 404。已有 <base> 则替换之。
		// 身份模式：路径本来就和 trae 一致，无需 <base>。
		if !identity {
			baseTag := `<base href="` + basePrefix + `/">`
			if i := strings.Index(s, "<base"); i >= 0 {
				if j := strings.Index(s[i:], ">"); j >= 0 {
					s = s[:i] + baseTag + s[i+j+1:]
				}
			} else if h := strings.Index(s, "<head>"); h >= 0 {
				s = s[:h+len("<head>")] + baseTag + s[h+len("<head>"):]
			} else {
				s = baseTag + s
			}
		}
		// 中和 frame-busting：让 top/parent 指向自身，并替换常见跳转判定。
		s = strings.ReplaceAll(s, "top.location", "self.location")
		s = strings.ReplaceAll(s, "parent.location", "self.location")
		s = strings.ReplaceAll(s, "window.top", "window.self")
		s = strings.ReplaceAll(s, "window.parent", "window.self")
		s = strings.ReplaceAll(s, "top!==self", "false")
		s = strings.ReplaceAll(s, "top!==window", "false")
		s = strings.ReplaceAll(s, "parent!==window", "false")
		s = strings.ReplaceAll(s, "top!==parent", "false")
		inject := `<script>try{Object.defineProperty(window,"top",{configurable:true,get(){return window}});Object.defineProperty(window,"parent",{configurable:true,get(){return window}});}catch(e){}</script>`
		s = strings.Replace(s, "<head>", "<head>"+inject, 1)
	}
	return []byte(s)
}

func isTraeTextual(ct string) bool {
	for _, p := range []string{"text/html", "text/css", "javascript"} {
		if strings.Contains(ct, p) {
			return true
		}
	}
	return false
}

// decodeTraeBody 解压上游的 gzip/deflate 响应体为明文。br（brotli）无标准库解码器，
// 调用方必须不请求 br（见 traeProxyDo 里写死的 Accept-Encoding），故正常情况下不会收到。
// 解压失败时原样返回，避免把错误放大成全站乱码。
func decodeTraeBody(data []byte, ce string) []byte {
	ce = strings.ToLower(strings.TrimSpace(ce))
	switch ce {
	case "gzip":
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return data
		}
		defer gr.Close()
		dec, err := io.ReadAll(gr)
		if err != nil {
			return data
		}
		return dec
	case "deflate":
		fr := flate.NewReader(bytes.NewReader(data))
		defer fr.Close()
		dec, err := io.ReadAll(fr)
		if err != nil {
			return data
		}
		return dec
	default:
		return data
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
