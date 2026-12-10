package api

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/relay"
)

// 账号渠道「网页内授权」实现。
//
// 解包源码证实 dumate / raccoon / xfyun / meoo / qwen_office 这 5 家只在官方
// WebView 里登录，App 靠 JS hook / CookieManager 读 Cookie 再换凭据，服务端
// 拿不到发码端点。要实现「网页内授权账号登录」，做法与 App 一致：
//
//   1. 中转站开一个同源反向代理 /api/account/browser/p/{token}/{path}
//      把官方登录页（baidu / xiaohuanxiong / xfyun / meoo / qwenwork）整站代理；
//   2. 代理在 ModifyResponse 里累积上游 Set-Cookie，并在后续请求里回注入，
//      让浏览器与上游之间的登录会话完整走通；
//   3. 剥掉上游的 CSP frame-ancestors / X-Frame-Options，使登录页能 iframe 内嵌；
//   4. 前端轮询 /poll：Cookie 抓到后调现有 channel.Refresh 换 token 并写库。
//
// session token 是 32 位随机串（同 OAuth state），既当 SSRF 白名单凭据，
// 又避免把 provider id 暴露给代理路径。会话只对白名单 host 生效，
// 不能拿去代理任意网址（防 SSRF）。

// 各平台的起始页 / host 白名单 / CookieOnly 由平台模块自注册
// （channels/<name>/login.go 的 init() → channel.RegisterLoginSpec），
// 这里统一从注册表取，api 层不硬编码任何平台信息。

// browserLoginSession 是一次网页内授权会话。
type browserLoginSession struct {
	mu            sync.Mutex // 保护 Cookies / CapturedToken（多请求并发）
	Token         string
	ProviderID    int64
	Channel       string
	Cookies       map[string]scopedCookie // domain|name -> cookie（累积，按域隔离）
	CapturedToken string                  // JS hook 抓到的 JWT（登录态在 localStorage/Authorization 头里，不走 Cookie）
	ExpiresAt     time.Time
	Done          bool
}

// setCapturedToken 记录页面 JS 上报的登录 JWT。只接受形似 JWT 的值，
// 避免页面里无关的字符串把凭据覆盖掉。
func (sess *browserLoginSession) setCapturedToken(v string) {
	v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "Bearer "))
	if !jwtLike(v) {
		return
	}
	sess.mu.Lock()
	sess.CapturedToken = v
	sess.mu.Unlock()
}

// capturedToken 返回当前抓到的 JWT（可能为空）。
func (sess *browserLoginSession) capturedToken() string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.CapturedToken
}

// jwtLike 粗判是否 JWT（三段 base64url，首段解出 JSON）。仅用于抓取过滤，
// 真正的合法性由上游校验。
func jwtLike(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 || len(parts[0]) < 8 || len(parts[1]) < 8 || len(parts[2]) < 2 {
		return false
	}
	for _, p := range parts[:2] {
		for _, c := range p {
			if !(c >= 'A' && c <= 'Z') && !(c >= 'a' && c <= 'z') &&
				!(c >= '0' && c <= '9') && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}

// jwtPayload 解 JWT 的 payload（只用于取 uid/exp，不校验签名）。
func jwtPayload(tok string) map[string]any {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return nil
	}
	seg := parts[1]
	for len(seg)%4 != 0 {
		seg += "="
	}
	raw, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		raw, err = base64.URLEncoding.DecodeString(seg)
	}
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func jwtUserID(tok string) string {
	m := jwtPayload(tok)
	if m == nil {
		return ""
	}
	for _, k := range []string{"user_id", "uid", "sub"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func jwtExpiry(tok string) int64 {
	m := jwtPayload(tok)
	if m == nil {
		return 0
	}
	switch v := m["exp"].(type) {
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

// scopedCookie 是一条带域属性的 Cookie。登录链路常跨多个官方域名
//（如秒悟先登 account.aliyun.com 再回 meoo.com），各域的 Cookie 必须隔离，
// 否则把阿里云的 Cookie 发给秒悟会被上游风控/解析拒绝。
type scopedCookie struct {
	Name   string
	Value  string
	Domain string // 空 = 仅响应来源 host 可用
}

// matchHost 报告该 Cookie 是否应发送给 host。
func (c scopedCookie) matchHost(host string) bool {
	h := strings.ToLower(host)
	if c.Domain == "" {
		return true
	}
	d := strings.ToLower(c.Domain)
	return h == d || strings.HasSuffix(h, "."+d)
}

// BrowserLoginStore 保存进行中的网页授权会话。
type BrowserLoginStore struct {
	mu       sync.Mutex
	sessions map[string]*browserLoginSession
}

func NewBrowserLoginStore() *BrowserLoginStore {
	return &BrowserLoginStore{sessions: map[string]*browserLoginSession{}}
}

func newBrowserToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func (s *BrowserLoginStore) create(id int64, channel string) (*browserLoginSession, error) {
	tok, err := newBrowserToken()
	if err != nil {
		return nil, err
	}
	sess := &browserLoginSession{
		Token: tok, ProviderID: id, Channel: channel,
		Cookies: map[string]scopedCookie{}, ExpiresAt: time.Now().Add(15 * time.Minute),
	}
	s.mu.Lock()
	s.sessions[tok] = sess
	s.mu.Unlock()
	return sess, nil
}

func (s *BrowserLoginStore) get(tok string) (*browserLoginSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[tok]
	if !ok || time.Now().After(sess.ExpiresAt) {
		delete(s.sessions, tok)
		return nil, false
	}
	return sess, true
}

func (s *BrowserLoginStore) drop(tok string) {
	s.mu.Lock()
	delete(s.sessions, tok)
	s.mu.Unlock()
}

// addCookies 解析并累积 Set-Cookie，按 Domain/host 归档隔离。
func (sess *browserLoginSession) addCookies(headers []string, host string) {
	for _, h := range headers {
		// Set-Cookie: name=value; Path=/; Domain=.aliyun.com; HttpOnly ...
		parts := strings.Split(h, ";")
		kv := strings.SplitN(strings.TrimSpace(parts[0]), "=", 2)
		if len(kv) != 2 || kv[0] == "" {
			continue
		}
		name := strings.TrimSpace(kv[0])
		val := strings.TrimSpace(kv[1])
		domain := ""
		for _, attr := range parts[1:] {
			a := strings.SplitN(strings.TrimSpace(attr), "=", 2)
			if len(a) == 2 && strings.EqualFold(strings.TrimSpace(a[0]), "Domain") {
				domain = strings.Trim(strings.TrimSpace(a[1]), ".")
			}
		}
		if domain == "" {
			domain = host
		}
		key := strings.ToLower(domain) + "|" + name
		sess.mu.Lock()
		if val == "" || strings.EqualFold(val, "deleted") || strings.HasPrefix(val, "Expires=") {
			delete(sess.Cookies, key)
		} else {
			sess.Cookies[key] = scopedCookie{Name: name, Value: val, Domain: domain}
		}
		sess.mu.Unlock()
	}
}

// cookieHeader 把应当发给 host 的 Cookie 拼成请求头值（按域过滤）。
func (sess *browserLoginSession) cookieHeader(host string) string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	matched := make([]scopedCookie, 0, len(sess.Cookies))
	for _, c := range sess.Cookies {
		if c.matchHost(host) {
			matched = append(matched, c)
		}
	}
	// 排序保证稳定，便于调试
	for i := 0; i < len(matched); i++ {
		for j := i + 1; j < len(matched); j++ {
			if matched[j].Name < matched[i].Name {
				matched[i], matched[j] = matched[j], matched[i]
			}
		}
	}
	parts := make([]string, 0, len(matched))
	for _, c := range matched {
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

// browserStartResult 返回给前端的启动信息。
type browserStartResult struct {
	Token    string `json:"token"`
	Channel  string `json:"channel"`
	Name     string `json:"name"`
	ProxyURL string `json:"proxy_url"`
	StartURL string `json:"start_url"`
	Hint     string `json:"hint"`
	Interval int    `json:"interval"`
}

// handleAccountBrowserStart 发起网页内授权。
//
//	POST /api/providers/{id}/account/browser/start
func (s *Server) handleAccountBrowserStart(w http.ResponseWriter, r *http.Request) {
	p, ok := s.accountProvider(w, r)
	if !ok {
		return
	}
	ch := strings.TrimSpace(p.Meta[relay.AccountMetaChannel])
	spec, ok := channel.LookupLogin(ch)
	if !ok || spec.Mode != channel.LoginModeBrowser {
		writeErr(w, http.StatusBadRequest, "invalid_request_error",
			ch+" 不支持网页内授权，请用其它方式登录")
		return
	}
	sess, err := s.browserLogin.create(p.ID, ch)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	base := s.publicBaseURL(r) + "/api/account/browser/p/" + sess.Token
	writeJSON(w, http.StatusOK, browserStartResult{
		Token: sess.Token, Channel: ch, Name: spec.Name,
		ProxyURL: base + "/",
		StartURL: spec.StartURL,
		Hint:     spec.Hint,
		Interval: 3,
	})
}

// handleAccountBrowserProxy 代理官方登录页，捕获 Set-Cookie。
//
//	GET|POST /api/account/browser/p/{token}/{path...}
//
// 代理路径免管理员密码（iframe 带不了头），靠 token 鉴权 + host 白名单防滥用。
func (s *Server) handleAccountBrowserProxy(w http.ResponseWriter, r *http.Request) {
	// 单条通配路由 /api/account/browser/p/，自己拆 token（后一段）。
	const prefix = "/api/account/browser/p/"
	restPath := strings.TrimPrefix(r.URL.Path, prefix)
	seg := strings.SplitN(restPath, "/", 2)
	tok := seg[0]
	sess, ok := s.browserLogin.get(tok)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "授权会话已过期，请重新发起")
		return
	}
	spec, _ := channel.LookupLogin(sess.Channel)

	// 解析请求里要访问的绝对 URL：
	//   /api/account/browser/p/{token}/https://host/path  -> 原样 URL
	//   /api/account/browser/p/{token}/?url=https://host/path -> query
	rest := ""
	if len(seg) > 1 {
		rest = seg[1]
	}
	rawURL := ""
	if strings.HasPrefix(rest, "https://") || strings.HasPrefix(rest, "http://") {
		rawURL = rest
	} else {
		rawURL = r.URL.Query().Get("url")
	}
	// 首屏（rest 为空）：从 start URL 开始
	if rawURL == "" {
		rawURL = spec.StartURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "目标 URL 无效")
		return
	}
	// SSRF 白名单：只允许该渠道官方域名及其子域，且必须 http(s)。
	// 注意必须与下方 hostAllowed 同一判定（子域宽松）：小浣熊等站点的
	// CSS/JS 挂在官方域的 CDN 子域（sta-volc.xiaohuanxiong.com），HTML 改写
	// 会把这类资源改写进代理 URL——主入口若精确匹配就会 403（2026-12-05）。
	allowed := func(host string) bool {
		h := strings.ToLower(strings.TrimSuffix(host, "."))
		if h == "" {
			return false
		}
		for _, wh := range spec.Hosts {
			w := strings.ToLower(strings.TrimSuffix(wh, "."))
			if h == w || strings.HasSuffix(h, "."+w) {
				return true
			}
		}
		return false
	}
	if !allowed(u.Host) || (u.Scheme != "https" && u.Scheme != "http") {
		writeErr(w, http.StatusForbidden, "forbidden", "目标地址不在该渠道官方域名白名单内")
		return
	}

	// 去掉代理用的 url 参数
	q := r.URL.Query()
	q.Del("url")

	// 该渠道官方域名白名单（含子域），供跨域跳转/资源改写判断。
	hostAllowed := allowed

	rp := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			u2 := *u
			u2.RawQuery = q.Encode()
			req.URL = &u2
			req.Host = u.Host
			req.RequestURI = ""
			// 把浏览器这一侧积攒的 Cookie 注入到上游请求（维持登录会话）。
			// 按请求域过滤：登录链路常跨多个官方域（秒悟 account.aliyun.com ↔
			// meoo.com），跨域 Cookie 串发会被上游风控拒绝。
			if ck := sess.cookieHeader(u.Host); ck != "" {
				req.Header.Set("Cookie", ck)
			}
			// Origin/Referer 伪装成上游站点（不是剥掉）：登录 POST 等写操作
			// 上游普遍校验 Origin 防 CSRF，剥掉会报「登录会话未能验证，请检查
			// 浏览器 Cookie 设置」；而中转站域名透传过去同样会被拒。
			req.Header.Set("Origin", u.Scheme+"://"+u.Host)
			req.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
			// 剥掉反代链注入的 Forwarded 系头：上游（如秒悟）会用
			// X-Forwarded-Host 拼 OAuth redirect_uri，带上中转站域名
			// 会导致阿里云判定 redirect_uri 不匹配直接拒绝授权。
			for _, h := range []string{"X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port", "X-Forwarded-For", "X-Forwarded-Server", "X-Forwarded-Scheme", "Forwarded"} {
				req.Header.Del(h)
			}
			// 明文拿响应：剥掉浏览器自带的 Accept-Encoding（gzip/br），上游会回
			// 未压缩体。transport 是 DisableCompression=true，Go 不会代理解压，
			// 若留着 AE，上游回 gzip 体而旧逻辑又删了 Content-Encoding 头 →
			// 浏览器拿到无编码头的 gzip 二进制 → 内嵌页乱码（2026-12-05 小浣熊）。
			req.Header.Del("Accept-Encoding")
			// 用浏览器 UA，官方登录页对 curl UA 不友好
			if ua := r.Header.Get("User-Agent"); ua != "" {
				req.Header.Set("User-Agent", ua)
			} else {
				req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
			}
			req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		},
		ModifyResponse: func(resp *http.Response) error {
			// 捕获上游 Set-Cookie（带上游 host 供按域隔离）
			upHost := ""
			if resp.Request != nil && resp.Request.URL != nil {
				upHost = resp.Request.URL.Host
			}
			sess.addCookies(resp.Header.Values("Set-Cookie"), upHost)
			// 重写 Set-Cookie 的 Domain 属性：上游发的 Domain=.xiaohuanxiong.com
			// 浏览器在 model.iepose.cn 页面里会直接丢弃（跨站 Cookie）→ 页面 JS
			// 读 document.cookie 拿不到会话标识 →「请检查浏览器 Cookie 设置」。
			// 剥掉 Domain 让 Cookie 落在中转站 host 下；服务端侧的会话副本
			// （addCookies，带官方域归属）已在上面捕获，上游请求由它回注入。
			if scs := resp.Header.Values("Set-Cookie"); len(scs) > 0 {
				rewritten := make([]string, 0, len(scs))
				for _, sc := range scs {
					rewritten = append(rewritten, stripCookieDomainAttr(sc))
				}
				resp.Header["Set-Cookie"] = rewritten
			}
			// 剥掉阻止 iframe 内嵌的头
			resp.Header.Del("Content-Security-Policy")
			resp.Header.Del("Content-Security-Policy-Report-Only")
			resp.Header.Del("X-Frame-Options")
			// 剥掉编码头只在「确实要改写 HTML 明文」时做——见 rewriteProxyHTML：
			// 非压缩/已解压才删，br 等不支持的压缩保持头原样透传给浏览器自解。
			resp.Header.Del("Content-Length")
			// 3xx Location 改写。登录链路常跨多个官方域（如秒悟：
			// meoo.com 302 -> account.aliyun.com，登录后 302 回 meoo.com/aliyunLogin），
			// 根相对与白名单内的跨域绝对地址都必须改写回代理 URL，否则浏览器
			// 跳出 iframe 直奔真域，Cookie 落在真域上代理抓不到，登录完成也没反应。
			if loc := resp.Header.Get("Location"); loc != "" &&
				!strings.HasPrefix(loc, "/api/account/browser/p/") &&
				resp.Request != nil && resp.Request.URL != nil {
				target := ""
				switch {
				case strings.HasPrefix(loc, "/"):
					// 根相对：相对当前上游站点
					target = resp.Request.URL.Scheme + "://" + resp.Request.URL.Host + loc
				case strings.HasPrefix(loc, "https://") || strings.HasPrefix(loc, "http://"):
					if lu, err := url.Parse(loc); err == nil && lu.Host != "" && hostAllowed(lu.Host) {
						target = loc
					}
				}
				if target != "" {
					resp.Header.Set("Location", "/api/account/browser/p/"+tok+"/"+target)
				}
			}
			// HTML 里的资源改写。
			if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
				rewriteProxyHTML(resp, u, tok, hostAllowed)
			}
			return nil
		},
		Transport:     browserProxyTransport,
		FlushInterval: -1,
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, e error) {
			writeErr(rw, http.StatusBadGateway, "bad_gateway", "代理登录页失败："+e.Error())
		},
	}
	rp.ServeHTTP(w, r)
}

// handleAccountBrowserCapture 接收代理页面 JS hook 上报的登录 JWT。
//
//	POST /api/account/browser/capture/{token}
//
// 免管理员密码（iframe 里的页面带不了头），靠 32 位随机 token 鉴权；
// 只接受形似 JWT 的 body，防止被当作任意数据注入。
func (s *Server) handleAccountBrowserCapture(w http.ResponseWriter, r *http.Request) {
	const prefix = "/api/account/browser/capture/"
	tok := strings.TrimPrefix(r.URL.Path, prefix)
	sess, ok := s.browserLogin.get(tok)
	if !ok || tok == "" || strings.Contains(tok, "/") {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "授权会话已过期，请重新发起")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8192))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "读取上报失败")
		return
	}
	sess.setCapturedToken(string(body))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// cookieHeaderForHosts 返回能匹配 hosts 中任一域的 Cookie 并集（按名去重）。
func (sess *browserLoginSession) cookieHeaderForHosts(hosts []string) string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	byName := map[string]string{}
	names := []string{}
	for _, c := range sess.Cookies {
		for _, h := range hosts {
			if c.matchHost(h) {
				if _, seen := byName[c.Name]; !seen {
					names = append(names, c.Name)
				}
				byName[c.Name] = c.Value
				break
			}
		}
	}
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, n+"="+byName[n])
	}
	return strings.Join(parts, "; ")
}

// handleAccountBrowserPoll 检查网页授权是否完成。
//
//	POST /api/providers/{id}/account/browser/poll
//
// 返回 {"pending":true,"cookies":N} 表示还没抓到足够 Cookie；
// 抓到后调现有 channel.Refresh 换 token 写库，成功返回 AccountState。
func (s *Server) handleAccountBrowserPoll(w http.ResponseWriter, r *http.Request) {
	p, ok := s.accountProvider(w, r)
	if !ok {
		return
	}
	ch := strings.TrimSpace(p.Meta[relay.AccountMetaChannel])
	spec, ok := channel.LookupLogin(ch)
	if !ok || spec.Mode != channel.LoginModeBrowser {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", ch+" 不支持网页内授权")
		return
	}

	// 找该 provider 最新的会话（start 时按 token 索引，poll 按 providerID 找）
	sess := s.browserLogin.latestFor(p.ID)
	if sess == nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "没有进行中的授权会话，请重新发起")
		return
	}
	captured := sess.capturedToken()
	if len(sess.Cookies) == 0 && captured == "" {
		writeJSON(w, http.StatusOK, map[string]any{"pending": true, "cookies": 0, "hint": spec.Hint})
		return
	}

	// 把 Cookie 写进 Meta，再走现有 Refresh 换 token。
	// 落库时取渠道白名单各域 Cookie 的并集（同名后者覆盖），适配器只对
	// 自己的上游域发请求，带上跨域多余 Cookie 无害且登录中间态可能有用。
	ck := sess.cookieHeaderForHosts(spec.Hosts)
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		if ck != "" {
			m[relay.MetaACCookie] = ck
		}
		// JS hook 抓到的 JWT 直接落 access_token：千问办公这类渠道登录态
		// 只在 localStorage/Authorization 头里，Cookie 只有 CDN 安全 Cookie，
		// 靠 Refresh(/user/info) 换不到 token，必须把 hook 抓到的写进去。
		delete(m, relay.MetaACExpiresAt) // 旧值清掉，下面按新凭据重设
		if captured != "" {
			m[relay.MetaACAccessToken] = captured
			if uid := jwtUserID(captured); uid != "" {
				m[relay.MetaACUserID] = uid
			}
			if exp := jwtExpiry(captured); exp > 0 {
				m[relay.MetaACExpiresAt] = time.Unix(exp, 0).UTC().Format(time.RFC3339)
			}
		}
	}); err != nil {
		writeStoreErr(w, err)
		return
	}
	fresh, err := s.st.GetProvider(p.ID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	// 若 JS hook 已抓到 JWT，登录态齐了——跳过 Refresh（千问办公的
	// /user/info 续期只用 Cookie，CDN Cookie 换不到，反而报假失败）。
	if captured == "" {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := relay.AccountRefresh(ctx, s.st, fresh); err != nil {
			// xfyun / meoo 这类 CookieOnly 渠道没有 Refresher，但适配器直接用
			// Cookie 调上游（见各渠道包的 Models/Chat），Cookie 落库即登录完成。
			if !spec.CookieOnly {
				// 其它渠道换票失败：Cookie 已落库，前端可重试或继续等
				writeJSON(w, http.StatusOK, map[string]any{
					"pending": true, "cookies": len(sess.Cookies),
					"hint": "已抓到登录态，正在换取凭据：" + err.Error(),
				})
				return
			}
		}
	}
	s.browserLogin.drop(sess.Token)
	final, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, relay.AccountStateOf(final))
}

// latestFor 找某 provider 最近的会话。
func (s *BrowserLoginStore) latestFor(id int64) *browserLoginSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best *browserLoginSession
	for _, sess := range s.sessions {
		if sess.ProviderID == id && time.Now().Before(sess.ExpiresAt) {
			if best == nil || sess.ExpiresAt.After(best.ExpiresAt) {
				best = sess
			}
		}
	}
	return best
}

// rewriteProxyHTML 把 HTML 里的资源路径改写成经代理的绝对 URL。
// 根相对（/app/assets/xxx.js）在 iframe 里会被浏览器请求到中转站自己而 404；
// 白名单内的跨域绝对地址（如秒悟页里指向 account.aliyun.com 的链接）不重写
// 会跳出 iframe，登录态 Cookie 落在真域上代理抓不到。协议相对 //host 与
// 白名单外的完整 URL 保持原样（第三方 CDN 直连正确）。
func rewriteProxyHTML(resp *http.Response, upstream *url.URL, tok string, hostAllowed func(string) bool) {
	if resp.Body == nil {
		return
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return
	}
	data := raw
	enc := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	switch enc {
	case "", "identity":
		// 明文，直接用。
	case "gzip":
		// 上游无视 Accept-Encoding 仍回 gzip：解压后再改写。个别站点声明了
		// 压缩但实际发明文，解压失败就按明文兜底。
		if zr, zerr := gzip.NewReader(bytes.NewReader(raw)); zerr == nil {
			if d, derr := io.ReadAll(zr); derr == nil {
				data = d
			}
		}
	case "deflate":
		if d, derr := io.ReadAll(flate.NewReader(bytes.NewReader(raw))); derr == nil {
			data = d
		}
	default:
		// br 等未支持的压缩：不动体、不删编码头，让浏览器自己解；
		// 放弃 HTML 改写（页面可能跳出代理，但好过输出二进制乱码）。
		return
	}
	html := string(data)
	proxyBase := "/api/account/browser/p/" + tok + "/"
	site := upstream.Scheme + "://" + upstream.Host

	proxied := func(u string) string { return proxyBase + u }

	// (src|href|action)="/root/path" -> 代理 URL
	// 跳过两类不该动的：协议相对 "//host/..."（CDN 资源直连正确），
	// 与完整 URL；否则会把 //g.alicdn.com 误拼成 meoo.com/g.alicdn.com。
	pat := regexp.MustCompile(`(?i)\b(src|href|action)\s*=\s*"/([^"]*)"`)
	html = pat.ReplaceAllStringFunc(html, func(m string) string {
		groups := pat.FindStringSubmatch(m)
		if len(groups) != 3 {
			return m
		}
		path := groups[2]
		if path == "" || strings.HasPrefix(path, "/") {
			return m // 协议相对 //host 或已重写的代理路径，保持原样
		}
		if strings.HasPrefix(path, "api/account/browser/p/") {
			return m
		}
		return groups[1] + `="` + proxied(site+"/"+path) + `"`
	})
	// (src|href|action)="https://host/..."：白名单内的跨域绝对地址改写走代理
	absPat := regexp.MustCompile(`(?i)\b(src|href|action)\s*=\s*"(https?://[^"]*)"`)
	html = absPat.ReplaceAllStringFunc(html, func(m string) string {
		g := absPat.FindStringSubmatch(m)
		if len(g) != 3 {
			return m
		}
		lu, err := url.Parse(g[2])
		if err != nil || lu.Host == "" || !hostAllowed(lu.Host) {
			return m
		}
		return g[1] + `="` + proxied(g[2]) + `"`
	})
	// JS 跳转：location.href/replace/assign 指向白名单内绝对地址时改写，
	// 登录成功后上游常用 JS 跳回业务域，不走这条会静默跳出代理。
	jsPat := regexp.MustCompile(`(?i)(location\s*(?:\.\s*(?:href|replace|assign)\s*\(?=?\s*|\.href\s*=\s*))["'](https?://[^"']*)["']`)
	html = jsPat.ReplaceAllStringFunc(html, func(m string) string {
		g := jsPat.FindStringSubmatch(m)
		if len(g) != 3 {
			return m
		}
		lu, err := url.Parse(g[2])
		if err != nil || lu.Host == "" || !hostAllowed(lu.Host) {
			return m
		}
		return g[1] + "'" + proxied(g[2]) + "'"
	})
	// <base href="/..."> 同样改写（有些页面靠 base 解析相对资源）；
	// 协议相对 //host 保持原样。
	basePat := regexp.MustCompile(`(?i)<base\s+href\s*=\s*"/([^"]*)"`)
	html = basePat.ReplaceAllStringFunc(html, func(m string) string {
		g := basePat.FindStringSubmatch(m)
		if len(g) != 2 || g[1] == "" || strings.HasPrefix(g[1], "/") {
			return m
		}
		return `<base href="` + proxied(site+"/"+g[1]) + `"`
	})

	// 注入 JS hook：抓页面 JS 里的登录 JWT 并回传给中转站；顺带运行时改写
	// 动态 iframe / window.open（SPA 用 JS 建二级 iframe，静态正则改写不到：
	// 相对路径会请求到中转站自己而 404，绝对地址直连上游被 X-Frame-Options 拦掉
	// ——千问办公/小浣熊的「二次内嵌不能加载」即此因）。
	// 千问办公等渠道登录态只在 localStorage / Authorization 头里，不走 Cookie；
	// 同源代理下页面 localStorage 就落在中转站域，hook XHR/fetch + 定期扫描
	// 即可拿到（复刻 App WebLoginActivity 的 __dshHook 思路）。
	html = injectTokenHook(html, tok, site)

	resp.Body = io.NopCloser(strings.NewReader(html))
	resp.ContentLength = int64(len(html))
	// 明文体已到手，编码头必删（解压场景或 identity 都不再成立）。
	resp.Header.Del("Content-Encoding")
	// 字符集优先沿用上游声明（GBK 等老站点强写 utf-8 会乱码）；
	// 没声明才兜底 utf-8。
	if ct := resp.Header.Get("Content-Type"); ct == "" || !strings.Contains(strings.ToLower(ct), "charset") {
		resp.Header.Set("Content-Type", "text/html; charset=utf-8")
	}
}

// injectTokenHook 在 HTML 头部注入一次性 JS，抓取登录 JWT 回传 capture 端点。
// 用 window.__relayCap 保证幂等（SPA 多次导航/多个 iframe 不重复挂钩）；
// 只上报形似 JWT 的字符串，避免污染 session。
func injectTokenHook(html, tok, site string) string {
	if tok == "" || strings.Contains(html, "__relayCap") {
		return html
	}
	script := `<script>(function(){
if(window.__relayCap)return;window.__relayCap=1;
var EP='/api/account/browser/capture/` + tok + `';
var PB='/api/account/browser/p/` + tok + `/';
var SITE='` + site + `';
var RE=/^[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{2,}$/;
var sent='';
function send(v){
 try{v=String(v||'').trim();if(v.toLowerCase().indexOf('bearer ')===0)v=v.slice(7).trim();
 if(!RE.test(v)||v===sent)return;sent=v;
 fetch(EP,{method:'POST',headers:{'Content-Type':'text/plain'},body:v,keepalive:true}).catch(function(){});}catch(e){}
}
function scanText(t){
 try{t=String(t||'');var m=t.match(/"(?:access_token|accessToken|token|security_oauth_token)"\s*:\s*"(eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{2,})"/g);
 if(m){for(var i=0;i<m.length;i++){var q=m[i].match(/:\s*"/);send(m[i].slice(q.index+2,-1));}}}catch(e){}
}
// 1) 请求头里的 Authorization: Bearer <JWT>（登录后页面必发带 token 的请求）
try{var SH=XMLHttpRequest.prototype.setRequestHeader;
XMLHttpRequest.prototype.setRequestHeader=function(k,v){try{if(String(k).toLowerCase()==='authorization'&&String(v).length>24)send(v);}catch(e){}return SH.apply(this,arguments);};}catch(e){}
// 2) fetch 的 headers 里的 Authorization
try{var OF=window.fetch;
if(OF){window.fetch=function(input,init){try{var h=(init&&init.headers)||(input&&input.headers);
if(h){if(typeof h.get==='function'){var av=h.get('authorization')||h.get('Authorization');if(av)send(av);}
else{for(var kk in h){if(String(kk).toLowerCase()==='authorization'&&h[kk])send(h[kk]);}}}}catch(e){}
return OF.apply(this,arguments);};}}catch(e){}
// 3) 响应体里带 access_token 的 JSON（登录接口返回值）
try{var OS=XMLHttpRequest.prototype.send;
XMLHttpRequest.prototype.send=function(){var self=this;
this.addEventListener('load',function(){try{scanText(self.responseText);}catch(e){}});return OS.apply(this,arguments);};}catch(e){}
// 4) 定时扫描 localStorage/sessionStorage/document.cookie（token 落 JS 存储时兜底）
function scanStore(){try{
 var stores=[window.localStorage,window.sessionStorage];
 for(var s=0;s<stores.length;s++){var st=stores[s];
 for(var i=0;i<st.length;i++){var v=st.getItem(st.key(i));if(v&&v.indexOf('eyJ')>=0){scanText(v);send(v);}}}
 send(document.cookie);}catch(e){}}
setInterval(scanStore,1200);setTimeout(scanStore,300);
// 5) 二次内嵌修复：SPA 用 JS 动态建 iframe/frame/embed，静态 HTML 改写不到。
// 相对路径会请求到中转站自己（404），绝对地址直连上游被 X-Frame-Options 拦。
// MutationObserver 捕获动态节点的 src/href 改写成代理 URL；window.open 同理。
function fixURL(u){
 try{u=String(u||'');if(!u)return u;
 if(u.charAt(0)==='#'||u.indexOf('data:')===0||u.indexOf('blob:')===0||u.indexOf('about:')===0||u.indexOf('javascript:')===0)return u;
 if(u.indexOf(PB)===0)return u;
 if(u.charAt(0)==='/'&&u.charAt(1)!=='/')return PB+SITE+u;
 if(/^https?:\/\//i.test(u)){
  var a=new URL(u,location.href);
  var sh=new URL(SITE).hostname;
  var h=a.hostname;
  if(h===sh||h.slice(-('.'+sh).length)==='.'+sh)return PB+a.origin+a.pathname+a.search+a.hash;
 }}catch(e){}
 return u;
}
function fixAttrs(el){
 try{if(!el||!el.getAttribute)return;
 var tag=(el.tagName||'').toUpperCase();
 if(tag!=='IFRAME'&&tag!=='FRAME'&&tag!=='EMBED')return;
 var s=el.getAttribute('src');
 if(s){var f=fixURL(s);if(f!==s)el.setAttribute('src',f);}
 }catch(e){}
}
try{
 var mo=new MutationObserver(function(ms){
  for(var i=0;i<ms.length;i++){var m=ms[i];
   if(m.type==='attributes'){fixAttrs(m.target);}
   else if(m.type==='childList'){var n=m.addedNodes;
    for(var j=0;j<n.length;j++){fixAttrs(n[j]);
     if(n[j]&&n[j].querySelectorAll){var q=n[j].querySelectorAll('iframe,frame,embed');
      for(var k=0;k<q.length;k++)fixAttrs(q[k]);}}}
  }});
 mo.observe(document,{childList:true,subtree:true,attributes:true,attributeFilter:['src','href']});
 var init=document.querySelectorAll('iframe,frame,embed');
 for(var i0=0;i0<init.length;i0++)fixAttrs(init[i0]);
}catch(e){}
try{var OO=window.open;window.open=function(u,n,f){return OO.call(this,fixURL(u),n,f);};}catch(e){}
// 顶层文档时显示代理说明条：新标签打开代理 URL 的用户会疑惑「为什么还是中转站域名」。
// iframe 内不显示（面板里已有引导文案）。
try{if(window.self===window.top){
 var b=document.createElement('div');
 b.style.cssText='position:fixed;left:0;right:0;top:0;z-index:2147483647;background:#1f2937;color:#e5e7eb;font:13px/1.6 -apple-system,Segoe UI,Microsoft YaHei,sans-serif;padding:8px 14px;text-align:center;box-shadow:0 2px 8px rgba(0,0,0,.25)';
 b.innerHTML='本页是官方登录页（经中转站代理以自动捕获登录态），地址栏显示代理域名属正常。登录成功后回到面板即可自动继续。';
 var x=document.createElement('span');
 x.style.cssText='position:absolute;right:12px;top:6px;cursor:pointer;font-size:15px;opacity:.7';
 x.textContent='✕';x.onclick=function(){b.remove()};
 b.appendChild(x);
 var mount=function(){if(document.body)document.body.appendChild(b);else setTimeout(mount,120)};
 mount();
}}catch(e){}
})();</script>`
	lower := strings.ToLower(html)
	if i := strings.Index(lower, "<head"); i >= 0 {
		if j := strings.Index(html[i:], ">"); j >= 0 {
			pos := i + j + 1
			return html[:pos] + script + html[pos:]
		}
	}
	return script + html
}

// stripCookieDomainAttr 剥掉 Set-Cookie 里的 Domain 属性（其余属性原样保留），
// 使 Cookie 落在代理 host（中转站）下，浏览器才存得住。
func stripCookieDomainAttr(sc string) string {
	parts := strings.Split(sc, ";")
	out := make([]string, 0, len(parts))
	out = append(out, parts[0])
	for _, a := range parts[1:] {
		kv := strings.SplitN(strings.TrimSpace(a), "=", 2)
		if len(kv) > 0 && strings.EqualFold(strings.TrimSpace(kv[0]), "Domain") {
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, ";")
}

// browserProxyTransport 是代理登录页用的连接池：跟随重定向由 ReverseProxy 处理，
// 这里只禁用压缩（便于捕获明文 Set-Cookie；登录 JSON 通常很小）。
var browserProxyTransport http.RoundTripper = func() *http.Transport {
	t := relay.PooledTransport().Clone()
	t.DisableCompression = true
	return t
}()
