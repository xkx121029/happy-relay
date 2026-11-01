package api

// traeauth.go — TRAE 官方授权登录与 token 自动续期。
//
// 手动贴 token 的两个痛点（不好找、14 天就过期）由官方授权流解决：
//
//	1. 面板生成授权页链接（设备与 ECDSA 密钥现场生成），用户浏览器里登录允许；
//	2. 授权页把凭证写在回调 URL 上（http://127.0.0.1:<port>/authorize?userJwt=...），
//	   用户把地址栏那串链接复制回面板；
//	3. 服务端拿回调里的 token + refresh token 做一次设备绑定换发，建号。
//	   CN 的设备绑定续期不消耗 refresh token——授权一次，长期有效。
//
// 续期策略：JWT 约 14 天有效，巡检轮里对「不足 10 分钟过期」的账号自动续。
// 副作用（必须让用户知道）：续期会把这个账号的其他客户端（IDE）登录踢掉，
// 这是官方单设备令牌策略，开源实现也一样；14 天里最多踢一次。
//
// 为什么回调要用户复制而不是服务端直接收：授权页只认 127.0.0.1 回调，
// 中转站跑在 NAS 上，用户的浏览器够不到它。协议本身与官方客户端、
// 开源实现（opencode-trae-auth）完全一致。

import (
	"context"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// TRAE 授权账号特有的 Meta 字段（token / device_id 等在 trae.go）。
const (
	MetaTraeRefresh     = "trae_refresh"      // refresh token：自动续期的凭据
	MetaTraeMachineID   = "trae_machine_id"   // 授权时生成的 machine_id
	MetaTraePubKey      = "trae_device_pub"   // 设备公钥（SPKI PEM）
	MetaTraePrivKey     = "trae_device_priv"  // 设备私钥（PKCS#8 PEM），敏感，永不外泄
	MetaTraeExpireAt    = "trae_expire_at"    // RFC3339，token 过期时间
	MetaTraeClientID    = "trae_client_id"    // 授权页认定的 client
	MetaTraeAuthHost    = "trae_auth_host"    // 续期 host（回调指定过才记，已过滤）
	MetaTraeRealm       = "trae_realm"        // cn / global
	MetaTraeUID         = "trae_uid"          // TRAE 账号 UID
	MetaTraeAccountName = "trae_account_name" // 授权回传的账号昵称
	MetaTraeRenewOK     = "trae_renew_ok"     // 累计续期成功次数
)

// traePendingTTL 授权会话存活时间。用户要去浏览器登录+允许+复制链接，
// 30 分钟足够；超时作废，重新点「打开授权页」即可（设备会重新生成）。
const traePendingTTL = 30 * time.Minute

// traePendingAuth 是一次进行中的授权。设备与密钥在「打开授权页」时现场生成，
// 「完成授权」时用同一套设备把回调里的 token 换成设备绑定的 token——
// 设备信息只在服务端内存里过一遍，不经过前端。
type traePendingAuth struct {
	realm     string
	solo      bool
	deviceID  string
	machineID string
	pubPEM    string
	privPEM   string
	createdAt time.Time
}

var (
	traePendingMu    sync.Mutex
	traePendingAuths = map[string]*traePendingAuth{}
)

func traePendingPut(p *traePendingAuth) string {
	state := shortID() + shortID() // 24 hex，撞不上
	traePendingMu.Lock()
	defer traePendingMu.Unlock()
	now := time.Now()
	for k, v := range traePendingAuths {
		if now.Sub(v.createdAt) > traePendingTTL {
			delete(traePendingAuths, k) // 顺手清过期会话
		}
	}
	traePendingAuths[state] = p
	return state
}

// traePendingPeek 取会话但不销毁——换 token 失败时用户能直接重试本步，
// 不用再去浏览器里登一遍。
func traePendingPeek(state string) (*traePendingAuth, bool) {
	traePendingMu.Lock()
	defer traePendingMu.Unlock()
	p, ok := traePendingAuths[state]
	if !ok || time.Since(p.createdAt) > traePendingTTL {
		return nil, false
	}
	return p, true
}

func traePendingDrop(state string) {
	traePendingMu.Lock()
	defer traePendingMu.Unlock()
	delete(traePendingAuths, state)
}

// traeExchangeCred 是换 token 的网络层。包级 var 而不是 Server 字段：
// 授权完成与自动续期两条路都走它，单测统一注入假实现，避免真打上游。
var traeExchangeCred = relay.TraeExchange

// ---------- HTTP：授权两步 ----------

// handleTraeAuthorizeStart 官方授权第一步：生成设备与密钥，返回授权页链接。
//
//	POST /api/trae/authorize/start  {"realm":"cn","req_source":1,"remark":"..."}
//
// 前端把返回的 url 用 window.open 打开；用户在 TRAE 页面登录并允许后，
// 浏览器会被带到 http://127.0.0.1:<port>/authorize?...（用户本机并没服务，
// 页面打不开是预期的），地址栏里那串链接就是凭证，复制回来走 finish。
func (s *Server) handleTraeAuthorizeStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Realm     string `json:"realm"`
		ReqSource int    `json:"req_source"`
		Remark    string `json:"remark"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	site := relay.TraeAuthSiteFor(req.Realm)
	if site.Realm != relay.TraeRealmCN {
		// 国际版的签到端点没适配（签到只认 api.trae.cn），授权了也签不了，
		// 不如一开始就说清楚，别建一个天天失败的号。
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "暂只支持 TRAE 国内版（trae.cn）的授权登录")
		return
	}
	solo := req.ReqSource == relay.TraeReqSourceSolo
	deviceID := relay.TraeNewDeviceID(site.Realm)
	machineID := relay.TraeNewMachineID()
	pubPEM, privPEM, err := relay.TraeNewDeviceKey()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	// 回调端口随机取高位段：用户本机并不会有服务，随机只是为了
	// 「万一真有个服务在监听某个固定端口」的概率更小。
	port := 40000 + rand.Intn(20000)
	authURL := relay.TraeAuthorizeURL(site, deviceID, machineID, port)
	state := traePendingPut(&traePendingAuth{
		realm: site.Realm, solo: solo,
		deviceID: deviceID, machineID: machineID,
		pubPEM: pubPEM, privPEM: privPEM,
		createdAt: time.Now(),
	})
	log.Printf("[trae] 已生成官方授权链接（realm=%s solo=%v state=%s）", site.Realm, solo, state)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "state": state, "url": authURL,
		"callback_url": fmt.Sprintf("http://127.0.0.1:%d/authorize", port),
		"port":         port, "realm": site.Realm,
		"remark": strings.TrimSpace(req.Remark),
	})
}

// handleTraeAuthorizeFinish 官方授权第二步：粘回回调链接，换 token、建账号。
//
//	POST /api/trae/authorize/finish
//	{"state":"...","callback_url":"http://127.0.0.1:54321/authorize?userJwt=...","remark":"..."}
//
// 换 token 失败（网络抖动）时保留授权会话：用户可以直接重试本步，不用再去
// 浏览器里登一遍；只有成功或被拒才销毁会话。
func (s *Server) handleTraeAuthorizeFinish(w http.ResponseWriter, r *http.Request) {
	var req struct {
		State       string `json:"state"`
		CallbackURL string `json:"callback_url"`
		Remark      string `json:"remark"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	pend, ok := traePendingPeek(strings.TrimSpace(req.State))
	if !ok {
		writeErr(w, http.StatusBadRequest, "auth_session_expired",
			"授权会话不存在或已过期（30 分钟），请重新打开授权页再来一次")
		return
	}
	cb, err := relay.TraeParseCallback(req.CallbackURL)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	site := relay.TraeAuthSiteFor(pend.realm)
	cred := relay.TraeAuthCred{
		Token:     cb.Token,
		Refresh:   cb.Refresh,
		ClientID:  cb.ClientID,
		DeviceID:  pend.deviceID,
		MachineID: pend.machineID,
		PubPEM:    pend.pubPEM,
		PrivPEM:   pend.privPEM,
		Solo:      pend.solo,
	}
	if cred.ClientID == "" {
		cred.ClientID = site.ClientID
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	res, err := traeExchangeCred(ctx, site, cred)
	if err != nil {
		// 被拒 = refresh 本身死了，重试没意义；抖动则留着会话让用户重试本步。
		if relay.TraeAuthRejected(err) {
			traePendingDrop(strings.TrimSpace(req.State))
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "reason": err.Error(),
			"auth_rejected": relay.TraeAuthRejected(err),
		})
		return
	}
	traePendingDrop(strings.TrimSpace(req.State))

	// 回调与换发响应两份信息合并：换发没有的字段用回调补。
	token := res.Token
	if token == "" {
		token = cb.Token
	}
	refresh := res.Refresh
	if refresh == "" {
		refresh = cb.Refresh
	}
	uid := res.UID
	if uid == "" {
		uid = cb.UID
	}
	accName := res.Name
	if accName == "" {
		accName = cb.Name
	}
	clientID := res.ClientID
	if clientID == "" {
		clientID = cred.ClientID
	}
	authHost := res.AuthHost
	if authHost == "" {
		authHost = cb.AuthHost
	}
	expires := res.Expires
	if expires.IsZero() {
		expires = time.Now().Add(13 * 24 * time.Hour)
	}
	src := relay.TraeReqSourceNormal
	if pend.solo {
		src = relay.TraeReqSourceSolo
	}

	// 渠道名带上账号昵称，一眼认得出是谁；重名加序号。
	list, _ := s.st.ListProviders()
	taken := map[string]bool{}
	for _, p := range list {
		taken[p.Name] = true
	}
	base := "trae-" + shortID()
	if accName != "" {
		base = "trae-" + traeSanitizeName(accName)
	}
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}

	p, derr := s.st.SaveProvider(store.Provider{
		Name: name, Kind: store.KindTrae,
		BaseURLs: []string{relay.TraeBaseURL}, NoVersionPath: true,
		Enabled: true, Remark: strings.TrimSpace(req.Remark),
		Meta: map[string]string{
			MetaTraeToken:       token,
			MetaTraeDeviceID:    pend.deviceID,
			MetaTraeReqSource:   strconv.Itoa(src),
			MetaTraeRefresh:     refresh,
			MetaTraeMachineID:   pend.machineID,
			MetaTraePubKey:      pend.pubPEM,
			MetaTraePrivKey:     pend.privPEM,
			MetaTraeExpireAt:    expires.Format(time.RFC3339),
			MetaTraeClientID:    clientID,
			MetaTraeRealm:       site.Realm,
			MetaTraeUID:         uid,
			MetaTraeAccountName: accName,
			MetaTraeAuthHost:    authHost,
		},
	})
	if derr != nil {
		writeErr(w, http.StatusInternalServerError, "internal_error", derr.Error())
		return
	}
	log.Printf("[trae] 官方授权完成，已添加签到账号「%s」（uid=%s 自动续期=%v 过期=%s）",
		p.Name, uid, refresh != "", expires.Format("2006-01-02 15:04"))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "id": p.ID, "name": p.Name,
		"account_name": accName, "uid": uid,
		"expires": expires.Format(time.RFC3339),
		"renew":   refresh != "",
	})
}

// handleTraeRenew 手动续期（面板按钮）：不等临期，马上换一个新 token。
//
//	POST /api/providers/{id}/trae-renew
func (s *Server) handleTraeRenew(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindTrae {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 TRAE 账号支持续期")
		return
	}
	if strings.TrimSpace(p.Meta[MetaTraeRefresh]) == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     false,
			"reason": "该账号是手动粘贴 token 添加的，没有 refresh token，续不了；请改用官方授权登录",
		})
		return
	}
	// 手动按钮给一次翻身机会：清掉「授权失效」标记再试。
	if p.Meta[MetaTraeTokenDeadAt] != "" {
		_ = s.wbPatchMeta(p, func(m map[string]string) { delete(m, MetaTraeTokenDeadAt) })
		fresh, _ := s.st.GetProvider(p.ID)
		p = fresh
	}
	exp, rerr := s.traeRenewProvider(p)
	if rerr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "reason": rerr.Error(),
			"auth_rejected": relay.TraeAuthRejected(rerr),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "expires": exp.Format(time.RFC3339),
	})
}

// ---------- 续期 ----------

// traeRenewProvider 给单个账号续期，返回新过期时间。
//
// 成功：新 token / 过期时间落库，清「授权失效」标记，累计续期次数。
// 失败分两种：refresh 被拒（trae auth rejected）→ 标记 + 当天暂停，用户要
// 重新授权；网络抖动 → 不标记，下轮再来（token 还没过期的话签到照跑）。
func (s *Server) traeRenewProvider(p store.Provider) (time.Time, error) {
	if strings.TrimSpace(p.Meta[MetaTraeRefresh]) == "" {
		return time.Time{}, fmt.Errorf("该账号没有 refresh token，无法自动续期（手动号请更新 token，或改用官方授权）")
	}
	site := relay.TraeAuthSiteFor(p.Meta[MetaTraeRealm])
	cred := relay.TraeAuthCred{
		Token:     strings.TrimSpace(p.Meta[MetaTraeToken]),
		Refresh:   strings.TrimSpace(p.Meta[MetaTraeRefresh]),
		ClientID:  strings.TrimSpace(p.Meta[MetaTraeClientID]),
		DeviceID:  strings.TrimSpace(p.Meta[MetaTraeDeviceID]),
		MachineID: strings.TrimSpace(p.Meta[MetaTraeMachineID]),
		PubPEM:    strings.TrimSpace(p.Meta[MetaTraePubKey]),
		PrivPEM:   strings.TrimSpace(p.Meta[MetaTraePrivKey]),
		Solo:      strings.TrimSpace(p.Meta[MetaTraeReqSource]) == strconv.Itoa(relay.TraeReqSourceSolo),
		Proxy:     strings.TrimSpace(p.Meta["proxy"]),
	}
	if cred.ClientID == "" {
		cred.ClientID = site.ClientID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := traeExchangeCred(ctx, site, cred)
	if err != nil {
		if relay.TraeAuthRejected(err) {
			s.traeMarkTokenDead(p, err)
		}
		log.Printf("WARN: [trae] 渠道「%s」token 续期失败：%v", p.Name, err)
		return time.Time{}, err
	}
	var count int
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[MetaTraeToken] = res.Token
		if res.Refresh != "" {
			m[MetaTraeRefresh] = res.Refresh
		}
		if res.ClientID != "" {
			m[MetaTraeClientID] = res.ClientID
		}
		if !res.Expires.IsZero() {
			m[MetaTraeExpireAt] = res.Expires.Format(time.RFC3339)
		}
		delete(m, MetaTraeTokenDeadAt)
		count, _ = strconv.Atoi(m[MetaTraeRenewOK])
		m[MetaTraeRenewOK] = strconv.Itoa(count + 1)
	})
	log.Printf("[trae] 渠道「%s」token 已续期（第 %d 次），新过期时间 %s",
		p.Name, count+1, res.Expires.Format("2006-01-02 15:04"))
	return res.Expires, nil
}

// traeRenewIfNeeded 临期（不足 10 分钟）才续。续期会把该账号的 IDE 登录
// 踢掉，所以只在快过期时动——14 天里最多踢一次。
// 返回 true 表示续过：调用方手里的 p 是旧的，要重新读库拿新 token。
func (s *Server) traeRenewIfNeeded(p store.Provider) bool {
	if strings.TrimSpace(p.Meta[MetaTraeRefresh]) == "" {
		return false // 手动号没有 refresh，不续
	}
	exp, err := time.Parse(time.RFC3339, strings.TrimSpace(p.Meta[MetaTraeExpireAt]))
	if err != nil {
		// 不知道啥时候过期：不敢乱续（乱续=白踢一次 IDE），等 1001 再说。
		return false
	}
	if time.Until(exp) > 10*time.Minute {
		return false
	}
	if _, rerr := s.traeRenewProvider(p); rerr != nil {
		return false
	}
	return true
}

// traeRenewAll 每轮巡检开头跑：把临期的授权账号续上。
// 必须独立于签到——今天已签过的账号不会进 traeCheckinProvider，但它的 token
// 照样在走向过期；漏续的结局是十几天后某天打卡突然 1001，还得用户手动救。
func (s *Server) traeRenewAll() {
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	budget := 2 * time.Minute
	first := true
	for _, p := range list {
		if p.Kind != store.KindTrae || !p.Enabled {
			continue
		}
		if strings.TrimSpace(p.Meta[MetaTraeRefresh]) == "" {
			continue
		}
		exp, perr := time.Parse(time.RFC3339, strings.TrimSpace(p.Meta[MetaTraeExpireAt]))
		if perr != nil || time.Until(exp) > 10*time.Minute {
			continue
		}
		if !first {
			d := time.Duration(10+rand.Intn(31)) * time.Second
			if d > budget {
				log.Printf("[trae] 本轮续期错峰预算用完，剩余账号下一轮再续")
				return
			}
			budget -= d
			if !wbStaggerSleep(context.Background(), d) {
				return
			}
		}
		first = false
		if _, rerr := s.traeRenewProvider(p); rerr != nil {
			continue // 失败原因 traeRenewProvider 里已记
		}
	}
}

// traeSanitizeName 把账号昵称收拾成能当渠道名用的串：去控制字符、限长。
func traeSanitizeName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return shortID()
	}
	r := []rune(s)
	if len(r) > 24 {
		r = r[:24]
	}
	return strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f {
			return -1
		}
		return c
	}, string(r))
}
