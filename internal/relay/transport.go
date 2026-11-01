package relay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	xproxy "golang.org/x/net/proxy"

	"happy-relay/internal/store"
)

var (
	pooledTransportOnce sync.Once
	pooledTransport    *http.Transport
)

// PooledTransport 返回进程内唯一的共享 Transport，供所有上游调用复用同一连接池。
//
// 此前热路径（聊天/透传/探测）每个请求都 new 一个 http.Client，底层 Transport
// 也随之新建：keep-alive 连接完全无法复用，每次请求都要重新 TCP 建连 + TLS 握手，
// 对国内到海外上游这类高 RTT 链路首字延迟影响明显。收敛为共享 Transport 后，
// 连接按 (host, TLS配置) 复用，MaxIdleConnsPerHost 放大到 32（默认 2），
// 避免多密钥并发打同一上游时互相挤掉空闲连接。
//
// 本函数返回单例，所有调用方共用同一连接池，避免重复建池、连接互相挤占。
//
// 关键延迟调优：
//   - ExpectContinueTimeout = 0：聊天请求体通常 >2KB，Go 客户端默认会先发
//     "Expect: 100-continue" 并等待上游回 "100 Continue" 才发 body；绝大多数 LLM 服务器
//     不发 100-continue，客户端会干等满 1 秒。设为 0 即 body 立即发送，每条请求首字延迟减 ~1s。
//   - ForceAttemptHTTP2 = true：自动协商 HTTP/2，单连接多路复用，进一步省握手。
//   - IdleConnTimeout = 120s：高 RTT 链路上让空闲连接多活一会，避免频繁重握手。
//
// 注意：共享 Transport 不能再依赖 http.Client.Timeout（它会绑定整个客户端），
// 单次超时改由调用方通过 request context 控制。
func PooledTransport() *http.Transport {
	pooledTransportOnce.Do(func() {
		pooledTransport = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   15 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          256,
			MaxIdleConnsPerHost:   32,
			IdleConnTimeout:       120 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 0,
		}
	})
	return pooledTransport
}

// ---------- 按渠道代理出站 ----------
//
// 用途：一个中转站里挂多个上游账号时，这些账号本来全从本机同一个公网 IP 出去。
// 对上游风控来说「同一 IP、同一 UA、短时间登录多个账号」是最直白的批量特征，
// 所以允许给单个渠道配独立出口代理（providers.meta["proxy"]），
// 让每个账号看起来来自不同网络位置。

var (
	proxyMu    sync.RWMutex
	proxyTrans = map[string]*http.Transport{} // 代理地址 → Transport（同代理共用一个池）
	proxyCli   = map[string]*http.Client{}
)

// ProxySpec 归一化代理地址：支持 http / https / socks5 / socks5h。
// 空串表示直连（复用全局池）。也接受 "host:port" 简写，默认按 http 处理。
func ProxySpec(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		return "http://" + s
	}
	return s
}

// TransportForProxy 返回指定代理的 Transport；proxy 为空时复用全局共享池。
// 同一代理地址的所有渠道共用一个连接池（省握手），不同代理之间完全隔离。
func TransportForProxy(proxy string) *http.Transport {
	spec := ProxySpec(proxy)
	if spec == "" {
		return PooledTransport()
	}
	proxyMu.RLock()
	if t, ok := proxyTrans[spec]; ok {
		proxyMu.RUnlock()
		return t
	}
	proxyMu.RUnlock()

	proxyMu.Lock()
	defer proxyMu.Unlock()
	if t, ok := proxyTrans[spec]; ok {
		return t
	}
	t := newProxyTransport(spec)
	proxyTrans[spec] = t
	return t
}

// newProxyTransport 按代理协议构造 Transport。解析失败时退回全局池并记日志，
// 避免一个填错的代理把整个渠道打成不可用（可在面板看到告警）。
func newProxyTransport(spec string) *http.Transport {
	u, err := url.Parse(spec)
	if err != nil || u.Host == "" {
		log.Printf("WARN: [proxy] 代理地址无法解析，已退回直连：%q（%v）", spec, err)
		return PooledTransport()
	}
	base := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       120 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 0,
	}
	switch strings.ToLower(u.Scheme) {
	case "socks5", "socks5h", "socks":
		var auth *xproxy.Auth
		if u.User != nil {
			pw, _ := u.User.Password()
			auth = &xproxy.Auth{User: u.User.Username(), Password: pw}
		}
		addr := u.Host
		if u.Port() == "" {
			addr = net.JoinHostPort(u.Hostname(), "1080")
		}
		d, derr := xproxy.SOCKS5("tcp", addr, auth, &net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		})
		if derr != nil {
			log.Printf("WARN: [proxy] SOCKS5 代理初始化失败，已退回直连：%q（%v）", spec, derr)
			return PooledTransport()
		}
		base.Proxy = nil
		base.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			// SOCKS5 走它自己的握手，HTTPS 的 TLS 由 Transport 在隧道上完成。
			// 失败必须包上 errProxyDial：否则调用方看到的是「dial tcp ... refused」，
			// 与「直连时目标不通」无法区分，也就不知道该不该隔离这个代理。
			if cd, ok := d.(xproxy.ContextDialer); ok {
				c, err := cd.DialContext(ctx, network, address)
				if err != nil {
					return nil, fmt.Errorf("%w: %v", errProxyDial, err)
				}
				return c, nil
			}
			c, err := d.Dial(network, address)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", errProxyDial, err)
			}
			return c, nil
		}
		// SOCKS5 隧道内不开 HTTP/2 也没问题，但保留协商更省连接。
	default: // http / https
		base.Proxy = http.ProxyURL(u)
	}
	return base
}

// ClientForProxy 返回固定代理的 http.Client（缓存复用，不每次新建）。
func ClientForProxy(proxy string) *http.Client {
	spec := ProxySpec(proxy)
	proxyMu.RLock()
	if c, ok := proxyCli[spec]; ok {
		proxyMu.RUnlock()
		return c
	}
	proxyMu.RUnlock()
	c := &http.Client{Transport: TransportForProxy(spec)}
	proxyMu.Lock()
	proxyCli[spec] = c
	proxyMu.Unlock()
	return c
}

// ProviderProxy 读渠道配置的出口代理。
func ProviderProxy(p store.Provider) string {
	if p.Meta == nil {
		return ""
	}
	return strings.TrimSpace(p.Meta["proxy"])
}

// ---------- 代理的展示 / 校验 / 探活 ----------

// ProxyHost 从代理串里取出「主机:端口」，用于面板紧凑展示。
//
//	socks5://user:pass@1.2.3.4:1080  →  1.2.3.4:1080
//	10.0.0.2:8080                    →  10.0.0.2:8080
func ProxyHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if at := strings.LastIndex(s, "@"); at >= 0 {
		s = s[at+1:]
	}
	return strings.TrimRight(s, "/")
}

// ProxySchemeLabel 返回协议名；没配代理时返回 direct。
func ProxySchemeLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "direct"
	}
	i := strings.Index(s, "://")
	if i <= 0 {
		return "http" // 裸 host:port 按 HTTP 代理处理（与 ProxySpec 一致）
	}
	sc := strings.ToLower(s[:i])
	if sc == "socks5h" {
		return "socks5" // 对使用者而言是同一个东西
	}
	return sc
}

// MaskProxyForLog 把代理串里的口令换成 ****，其余原样——用于写日志与流水。
func MaskProxyForLog(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	rest := s
	scheme := ""
	if i := strings.Index(s, "://"); i >= 0 {
		scheme = s[:i+3]
		rest = s[i+3:]
	}
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return s
	}
	cred := rest[:at]
	if c := strings.Index(cred, ":"); c >= 0 {
		cred = cred[:c] + ":****"
	} else {
		cred += ":****"
	}
	return scheme + cred + rest[at:]
}

// ValidateProxySpec 校验代理地址是否可用，返回可直接展示给用户的中文错误。
//
// 只做「能不能被程序正确使用」的静态检查，不做连通性测试——
// 连通性由 ProbeEgress 单独负责（写入时不该因为网络抖动被拦下）。
func ValidateProxySpec(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	spec := ProxySpec(s)
	u, err := url.Parse(spec)
	if err != nil {
		return fmt.Errorf("代理地址无法解析：%v", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h", "socks":
	default:
		return fmt.Errorf("不支持的代理协议 %q（只支持 http / https / socks5）", u.Scheme)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("代理地址缺少主机名")
	}
	if u.Port() == "" && !strings.HasPrefix(strings.ToLower(u.Scheme), "socks") {
		return fmt.Errorf("代理地址缺少端口（应形如 http://1.2.3.4:8080）")
	}
	if p := u.Port(); p != "" {
		if n, e := strconv.Atoi(p); e != nil || n <= 0 || n > 65535 {
			return fmt.Errorf("代理端口 %q 不合法", p)
		}
	}
	return nil
}

// EgressProbe 是一次出口探测的结果。
type EgressProbe struct {
	OK        bool   `json:"ok"`
	Status    int    `json:"status"`
	LatencyMS int64  `json:"latency_ms"`
	Via       string `json:"via"` // direct / socks5 / http
	EgressIP  string `json:"egress_ip,omitempty"`
	Error     string `json:"error,omitempty"`
}

// errProxyDial 是代理握手段失败的哨兵。
//
// HTTP 代理（CONNECT）走的是 Go Transport 内部逻辑，错误文案里自带 "proxyconnect"；
// SOCKS5 的握手在 newProxyTransport 的 DialContext 里，可以自己包一层哨兵。
// 两者合起来才是完整的「这次失败是代理的问题，不是上游的问题」判据。
var errProxyDial = errors.New("代理连接失败")

// IsProxyError 判断一次请求失败是否由代理引起。
//
// 用途：心跳/调用失败时，只有代理问题才值得「隔离代理 + 换出口」；
// 401/403/超限是账号或令牌的问题，换代理只会白折腾，还把好代理的计数搞乱。
func IsProxyError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errProxyDial) {
		return true
	}
	msg := err.Error()
	if strings.Contains(msg, "proxyconnect") || strings.Contains(msg, "proxy URL") {
		return true
	}
	// x/net/proxy 的握手失败文案：socks connect tcp / socks5: ...
	if strings.Contains(msg, "socks connect") || strings.Contains(msg, "socks5") {
		return true
	}
	return false
}

// ProbeProxy 只探测一个代理本身通不通（不带任何账号上下文）。
//
// 判据与 ProbeEgress 一致：打上游 account 端点，拿到 401/2xx 就算通。
// 池内代理定期巡检、手动「测试连通」都走这里——它回答的是
// 「这个出口还能不能用」，与「某个账号有没有被限」无关。
func ProbeProxy(ctx context.Context, proxy string) EgressProbe {
	spec := ProxySpec(proxy)
	out := EgressProbe{Via: ProxySchemeLabel(spec)}
	if spec == "" {
		out.OK = true
		return out
	}
	origin := WBOrigin("cn")
	url := origin + wbAccountPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	req.Header.Set("User-Agent", WBWebUserAgent)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Transport: TransportForProxy(spec), Timeout: 12 * time.Second}
	start := time.Now()
	resp, err := client.Do(req)
	out.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		out.Error = "连不上：" + err.Error()
		return out
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	out.Status = resp.StatusCode
	out.OK = resp.StatusCode == http.StatusUnauthorized ||
		(resp.StatusCode >= 200 && resp.StatusCode < 400)
	if !out.OK {
		out.Error = fmt.Sprintf("上游返回 %d，链路可能被中间设备拦截", resp.StatusCode)
	}
	return out
}

// ProbeEgress 用渠道自己的出口（有代理走代理，没有就直连）打一次上游。
//
// 判据刻意选「上游 account 端点返回 401」：不带令牌必然是 401，
// 能拿到 401 就证明 DNS / 代理认证 / TCP / TLS / HTTP 整条链路都通了，
// 比单纯 TCP 拨代理端口有说服力得多。
func ProbeEgress(ctx context.Context, p store.Provider) EgressProbe {
	proxy := ProviderProxy(p)
	out := EgressProbe{Via: ProxySchemeLabel(proxy)}

	origin := WBOrigin(wbResolveRealm(p.Meta["realm"], p.Meta["domain"]))
	if p.Meta["realm"] == "global" || strings.Contains(p.Meta["domain"], "workbuddy.ai") {
		origin = WBOrigin("global")
	}
	url := origin + wbAccountPath

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	// 故意不带令牌：目的就是拿 401。
	req.Header.Set("User-Agent", WBWebUserAgent)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Transport: TransportForProxy(proxy), Timeout: 15 * time.Second}
	start := time.Now()
	resp, err := client.Do(req)
	out.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		out.Error = "连不上：" + err.Error()
		return out
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	out.Status = resp.StatusCode

	// 401 = 链路通但未认证（正是我们要的结果）；2xx 也算通（某些网关不校验）。
	out.OK = resp.StatusCode == http.StatusUnauthorized ||
		(resp.StatusCode >= 200 && resp.StatusCode < 400)
	if !out.OK {
		out.Error = fmt.Sprintf("上游返回 %d，链路可能被中间设备拦截", resp.StatusCode)
	}
	return out
}

// ---------- WB 活动专用快速拨号 ----------
//
// 背景：workbuddy/codebuddy 的 CDN（腾讯 EdgeOne）DNS 轮询返回多个边缘节点，
// 其中部分节点会对个别宽带出口丢 SYN。net.Dialer 的 Timeout 覆盖整个拨号过程
//（含逐 IP 串行尝试）——第一个挂起的坏 IP 就能把 15s 预算烧光，好 IP 永远轮不到，
// 而 curl 因为逐地址快速回退反而一直能通（2026-10-31 实测：容器内 Go 全超时、
// 宿主机 curl 200）。
//
// wbFastTransport 对 DNS 返回的每个 IP 独立限时 5s 拨号：坏节点快速跳过、
// 好节点接力，最坏情况 = 5s × IP 数，而不是整轮一起死。

var (
	wbFastTransportOnce sync.Once
	wbFastTransport      *http.Transport
)

// WBFastTransport 返回 WB 活动请求（签到/旅行/成长计划）专用的直连 Transport。
// 仅在账号无出口代理时使用；有代理的账号沿用 TransportForProxy 的代理池。
func WBFastTransport() *http.Transport {
	wbFastTransportOnce.Do(func() {
		wbFastTransport = &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil || network != "tcp" {
					// 形态怪异的地址交给默认拨号器。
					return (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
				}
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil || len(ips) == 0 {
					return (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
				}
				var lastErr error
				for _, ip := range ips {
					d := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
					conn, derr := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.IP.String(), port))
					if derr == nil {
						return conn, nil
					}
					lastErr = derr
				}
				return nil, lastErr
			},
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       120 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 0,
		}
	})
	return wbFastTransport
}
