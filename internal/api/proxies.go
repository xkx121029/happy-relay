package api

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/store"
)

// ---------- 内存缓存：转发时按 slug/host 查代理条目，避免每次请求打库 ----------
//
// 代理条目极少（个位数），全部缓存即可；save/delete/reset-key 时失效重建。
// 用 sync.RWMutex 保护，失效只置 loaded=false，下次读取惰性重建（单飞交给调用方）。
var proxyCache struct {
	mu      sync.RWMutex
	entries []store.ForwardProxy
	loaded  bool
}

func (s *Server) proxyEntries() []store.ForwardProxy {
	proxyCache.mu.RLock()
	if proxyCache.loaded {
		e := proxyCache.entries
		proxyCache.mu.RUnlock()
		return e
	}
	proxyCache.mu.RUnlock()

	proxyCache.mu.Lock()
	defer proxyCache.mu.Unlock()
	if proxyCache.loaded {
		return proxyCache.entries
	}
	list, _ := s.st.ListRelayProxies()
	proxyCache.entries = list
	proxyCache.loaded = true
	return list
}

func (s *Server) proxyCacheInvalidate() {
	proxyCache.mu.Lock()
	proxyCache.loaded = false
	proxyCache.entries = nil
	proxyCache.mu.Unlock()
}

// ---------- /p/ 前向代理 ----------

// forwardTransport 是转发专用的 Transport：与普通上游调用共用连接池调优，
// 但 DialContext 走 ssrfSafeDial，把目标锁死在公开地址（拦截内网/保留网段与 DNS 重绑定）。
var forwardTransport = &http.Transport{
	DialContext:           ssrfSafeDial,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          64,
	MaxIdleConnsPerHost:   16,
	IdleConnTimeout:       120 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 0,
	Proxy:                 http.ProxyFromEnvironment,
	TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
}

// isPrivateIP 判断一个 IP 是否属于内网/环回/链路本地/保留段，是 SSRF 防护的核心。
func isPrivateIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		priv := []net.IPNet{
			{IP: net.ParseIP("10.0.0.0"), Mask: net.CIDRMask(8, 32)},
			{IP: net.ParseIP("172.16.0.0"), Mask: net.CIDRMask(12, 32)},
			{IP: net.ParseIP("192.168.0.0"), Mask: net.CIDRMask(16, 32)},
			{IP: net.ParseIP("100.64.0.0"), Mask: net.CIDRMask(10, 32)}, // CGNAT
			{IP: net.ParseIP("169.254.0.0"), Mask: net.CIDRMask(16, 32)}, // 链路本地 / 云元数据 169.254.169.254
			{IP: net.ParseIP("127.0.0.0"), Mask: net.CIDRMask(8, 32)},
		}
		for _, n := range priv {
			if n.Contains(v4) {
				return true
			}
		}
		return false
	}
	// IPv6：唯一本地 / 链路本地 / 环回等一律视为内网。
	if ip.IsPrivate() {
		return true
	}
	return false
}

// ssrfSafeDial 在拨号前先解析并校验目标地址全为公开 IP，再连到已校验的 IP
// （保留原始 Host 供 TLS SNI），杜绝把请求打到内网或借 DNS 重绑定逃逸。
func ssrfSafeDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		host = address
		port = "443"
	}
	// IP 字面量直接判。
	if ip := net.ParseIP(host); ip != nil {
		if isPrivateIP(ip) {
			return nil, fmt.Errorf("SSRF 防护：拒绝连接内网/保留地址 %s", host)
		}
		d := net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		return d.DialContext(ctx, network, address)
	}
	// 主机名：先解析，任一解析结果为内网即拒绝。
	first, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("SSRF 防护：无法解析 %s（%v）", host, err)
	}
	if len(first) == 0 {
		return nil, fmt.Errorf("SSRF 防护：%s 解析为空", host)
	}
	for _, ipa := range first {
		if isPrivateIP(ipa.IP) {
			return nil, fmt.Errorf("SSRF 防护：%s 解析到内网地址 %s", host, ipa.IP)
		}
	}
	// 二次解析取「仍在白名单内」的 IP 实际拨号，关闭 DNS 重绑定 TOCTOU 窗口。
	chosen := first[0].IP
	if fresh, ferr := net.DefaultResolver.LookupIPAddr(ctx, host); ferr == nil && len(fresh) > 0 {
		for _, f := range fresh {
			if isPrivateIP(f.IP) {
				continue
			}
			matched := false
			for _, w := range first {
				if w.IP.Equal(f.IP) {
					matched = true
					break
				}
			}
			if matched {
				chosen = f.IP
				break
			}
		}
	}
	d := net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	return d.DialContext(ctx, network, net.JoinHostPort(chosen.String(), port))
}

// handleForwardProxy 是中继自托管前向代理的入口：
//
//	/p/<slug>/<rest...>            → 查 slug 对应条目，转发到 target_base + /<rest>
//	/p/https://host/path?...       → 原样转发；host 必须命中某条已启用代理（SSRF 白名单），且访问密钥一致
//
// 访问密钥两种携带方式（二选一）：
//   - 请求头 X-Proxy-Key（推荐：可作为渠道 Headers 头透传，避免被 URL 拼接破坏）
//   - 查询参数 ?k=（便于手动 curl 测试；但渠道 base_url 里不能带它，引擎会破坏 query）
//
// 可选注入：代理条目配了 api_key 时，转发前用 Bearer 覆盖 Authorization；
// 没配则保留客户端带来的 Authorization（即渠道自己的上游密钥透传）。
func (s *Server) handleForwardProxy(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/p/")
	if rest == "" {
		writeErr(w, http.StatusBadRequest, "bad_request",
			"前向代理缺少目标路径，形如 /p/<slug>/<path> 或 /p/https://host/path")
		return
	}
	key := r.URL.Query().Get("k")
	if key == "" {
		key = r.Header.Get("X-Proxy-Key")
	}
	if key == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized",
			"前向代理需要访问密钥：渠道集成请用 X-Proxy-Key 请求头，手动测试可用 ?k=<access_key>")
		return
	}

	entries := s.proxyEntries()

	var target string
	var injectKey string
	if strings.HasPrefix(rest, "http://") || strings.HasPrefix(rest, "https://") {
		// 原样转发形态：目标主机必须命中某条已启用代理（SSRF 白名单）。
		u, err := url.Parse(rest)
		if err != nil || u.Host == "" {
			writeErr(w, http.StatusBadRequest, "bad_request", "目标 URL 无法解析："+rest)
			return
		}
		hit, ok := s.st.FindProxyForHost(u.Host, key)
		if !ok {
			writeErr(w, http.StatusForbidden, "forbidden",
				"目标主机不在代理白名单或访问密钥错误（SSRF 防护：仅允许转发到已登记代理条目的上游）")
			return
		}
		target = rest
		injectKey = hit.APIKey
	} else {
		// slug 形态：第一段是 slug，其余是转发到上游的路径。
		seg := strings.SplitN(rest, "/", 2)
		slug := seg[0]
		var hit *store.ForwardProxy
		for i := range entries {
			e := &entries[i]
			if e.Enabled && e.Slug == slug && e.AccessKey == key {
				hit = e
				break
			}
		}
		if hit == nil {
			writeErr(w, http.StatusNotFound, "not_found", "代理不存在或访问密钥错误")
			return
		}
		base := strings.TrimRight(hit.TargetBase, "/")
		restPath := ""
		if len(seg) > 1 && seg[1] != "" {
			restPath = "/" + seg[1]
		}
		target = base + restPath
		injectKey = hit.APIKey
	}

	if blocked := s.forwardSelfLoop(target, r); blocked != "" {
		writeErr(w, http.StatusBadRequest, "bad_request", blocked)
		return
	}

	// 原始 query 去掉 k 后随转发带过去（k 只是代理鉴权用，不该传给上游）。
	origQuery := r.URL.Query()
	origQuery.Del("k")

	rp := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			tu, err := url.Parse(target)
			if err != nil {
				return
			}
			q := tu.Query()
			for k, vs := range origQuery {
				for _, v := range vs {
					q.Add(k, v)
				}
			}
			tu.RawQuery = q.Encode()
			req.URL = tu
			req.Host = tu.Host
			req.RequestURI = ""
			req.Header.Del("X-Proxy-Key")
			// 注入代理条目自带的密钥；为空则保留客户端带来的 Authorization（上游密钥透传）。
			if injectKey != "" {
				req.Header.Set("Authorization", "Bearer "+injectKey)
			}
		},
		Transport:     forwardTransport,
		FlushInterval: -1, // 对每个写立即 flush，保证 SSE 流式响应实时透传
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, e error) {
			writeErr(rw, http.StatusBadGateway, "bad_gateway", "代理转发失败："+e.Error())
		},
	}
	rp.ServeHTTP(w, r)
}

// forwardSelfLoop 拦截把 /p/ 又指回本服务自身接口（/v1、/api、/open）的明显自递归配置。
func (s *Server) forwardSelfLoop(target string, r *http.Request) string {
	tu, err := url.Parse(target)
	if err != nil || tu.Host == "" {
		return ""
	}
	pub := strings.ToLower(strings.TrimSpace(s.options().PublicURL))
	pubHost := ""
	if pub != "" {
		if pu, e := url.Parse(pub); e == nil {
			pubHost = strings.ToLower(pu.Host)
		}
	}
	host := strings.ToLower(tu.Host)
	if pubHost != "" && host != pubHost {
		return "" // 目标不是本服务，放行
	}
	// 目标是本服务自身：禁止转发到会自递归的接口。
	p := strings.ToLower(tu.Path)
	for _, pre := range []string{"/v1/", "/api/", "/open/"} {
		if strings.HasPrefix(p, pre) {
			return "前向代理目标指向本服务自身接口，已拦截以避免自递归"
		}
	}
	return ""
}

// ---------- 面板 CRUD ----------

func (s *Server) handleProxyList(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListRelayProxies()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// proxySaveBody 用指针区分「没传」（保持原值）与「传空串」（清空）。
type proxySaveBody struct {
	store.ForwardProxy
	APIKey    *string `json:"api_key"`
	AccessKey *string `json:"access_key"`
}

func (s *Server) handleProxySave(w http.ResponseWriter, r *http.Request) {
	var body proxySaveBody
	if err := decodeBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	p := body.ForwardProxy
	if id := pathID(r); id > 0 {
		p.ID = id
	}
	apiKey := ""
	accessKey := ""
	if body.APIKey != nil {
		apiKey = *body.APIKey
	}
	if body.AccessKey != nil {
		accessKey = *body.AccessKey
	}
	if p.ID > 0 {
		if ex, err := s.st.GetRelayProxy(p.ID); err == nil {
			if body.APIKey == nil {
				apiKey = ex.APIKey
			}
			if body.AccessKey == nil {
				accessKey = ex.AccessKey
			}
		}
	}
	p.APIKey = apiKey
	p.AccessKey = accessKey
	saved, err := s.st.SaveProxy(p)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	s.proxyCacheInvalidate()

	// 新建时把完整 access_key 与可直接复制的代理 URL 回显一次，方便集成；
	// 编辑时不回显明文（安全）。
	out := map[string]any{
		"id":               saved.ID,
		"name":             saved.Name,
		"slug":             saved.Slug,
		"target_base":      saved.TargetBase,
		"enabled":          saved.Enabled,
		"remark":           saved.Remark,
		"created_at":       saved.CreatedAt,
		"updated_at":       saved.UpdatedAt,
		"api_key_mask":     saved.APIKeyMask,
		"access_key_mask":  saved.AccessKeyMask,
	}
	if p.ID == 0 {
		out["access_key"] = saved.AccessKey
		out["proxy_url"] = s.proxyForwardURL(saved.Slug)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleProxyDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteRelayProxy(pathID(r)); err != nil {
		writeStoreErr(w, err)
		return
	}
	s.proxyCacheInvalidate()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleProxyResetKey 重新生成该代理的 access_key（旧密钥立即失效）。
func (s *Server) handleProxyResetKey(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetRelayProxy(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	p.AccessKey = randHex(32)
	if _, err := s.st.SaveProxy(p); err != nil {
		writeStoreErr(w, err)
		return
	}
	s.proxyCacheInvalidate()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"access_key":      p.AccessKey,
		"access_key_mask": p.AccessKeyMask,
		"proxy_url":       s.proxyForwardURL(p.Slug),
	})
}

// proxyForwardURL 拼出可直接作为渠道 base_url 的代理地址（含访问密钥）。
// 用 https 假定公网部署；密钥走 ?k= 仅为展示/手动测试，渠道集成应改用 X-Proxy-Key 头。
func (s *Server) proxyForwardURL(slug string) string {
	host := s.publicHost()
	if host == "" {
		return "https://<你的中继域名>/p/" + slug
	}
	return "https://" + host + "/p/" + slug
}

// publicHost 尽量拿到中继对外域名：优先已配置 PublicURL，否则退用请求 Host。
func (s *Server) publicHost() string {
	pub := strings.TrimSpace(s.options().PublicURL)
	if pub != "" {
		if u, err := url.Parse(pub); err == nil && u.Host != "" {
			return u.Host
		}
	}
	return ""
}
