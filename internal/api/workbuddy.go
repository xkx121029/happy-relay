package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// workbuddy.go — WorkBuddy（CodeBuddy）官方渠道的网页 CLI 授权与模型导入。
//
// 流程（对齐 workbuddy2api 的 cmd/login 设备授权）：
//  1. wb-auth-start  POST /v2/plugin/auth/state?platform=CLI → state + authUrl，
//     存进渠道 Meta（login_state 标记等待轮询），把 authUrl 返给前端；
//  2. 用户在浏览器打开 authUrl 完成官方登录；
//  3. wb-auth-poll   GET /v2/plugin/auth/token?state=（未完成时业务 code≠0）
//     → accessToken/refreshToken/expiresIn/domain，
//     再 GET /v2/plugin/login/account?state=（Bearer）拿 uid/nickname，
//     令牌落 Meta、官方 base 写入 BaseURLs，并自动拉取模型导入；
//  4. wb-auth-import 手动重拉模型目录（含注释 descriptionZh 与倍率 credits）；
//  5. wb-auth-logout 清空授权与等待中的登录 state。
//
// 令牌属于敏感信息：只存渠道 Meta（json:"-" 不出网），前端只看派生的 wb_auth 摘要。

const (
	// wbLoginUA 登录流程的客户端 UA（对齐官方 CLI 登录器，与 chat UA 不同）。
	wbLoginUA = "CLI/2.63.2 CodeBuddy/2.63.2"
)

// wbLoginHeaders 登录态接口（state/token/account）的请求头。
// 与 chat 的三段式 UA 不同：官方登录器是 CLI 双段 UA。
func wbLoginHeaders(realm string) map[string]string {
	origin := relay.WBOrigin(realm)
	return map[string]string{
		"Content-Type":     "application/json",
		"Accept":           "application/json, text/plain, */*",
		"X-Requested-With": "XMLHttpRequest",
		"Origin":           origin,
		"Referer":          origin + "/",
		"User-Agent":       wbLoginUA,
	}
}

// wbAuthRequest 是 start 的入参：realm 选 cn（国内版）或 global（国际版）。
type wbAuthRequest struct {
	Realm string `json:"realm"`
}

// handleWBAuthStart 获取授权链接：POST auth/state → state + authUrl。
func (s *Server) handleWBAuthStart(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持网页 CLI 授权")
		return
	}
	var req wbAuthRequest
	_ = decodeBody(r, &req)
	// 核心逻辑在 wbAuthStart：HTTP 面板与 agent 工具共用同一份实现。
	st, err := s.wbAuthStart(r.Context(), p, req.Realm)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_url": st.AuthURL, "state": st.State, "realm": st.Realm,
	})
}

// handleWBAuthPoll 轮询登录结果：token 端点未完成时业务 code≠0（"login ing"）。
// 完成后顺带拉账号信息、落令牌、写官方 BaseURLs 并自动导入模型。
func (s *Server) handleWBAuthPoll(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	// 核心逻辑在 wbAuthPoll：HTTP 面板与 agent 工具共用同一份实现。
	res, err := s.wbAuthPoll(r.Context(), p)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if res.Pending {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "detail": res.Detail})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"account":  map[string]any{"nickname": res.Account},
		"imported": res.Imported,
	})
}

// handleWBAuthImport 手动重拉模型目录并导入（更新注释与倍率）。
func (s *Server) handleWBAuthImport(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Meta["access_token"] == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "该渠道还未完成网页 CLI 授权")
		return
	}
	realm := relay.WBResolveRealm(p.Meta["realm"], p.Meta["domain"])
	imported, err := s.wbImportModels(p, realm, r)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", "拉取模型失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"imported": imported})
}

// handleWBAuthLogout 清空授权（令牌 + 账号 + 等待中的登录 state）。
// 显式替换整个 Meta（非 nil 空 map 触发 SaveProvider 的整体替换语义）。
func (s *Server) handleWBAuthLogout(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	p.Meta = map[string]string{}
	if _, err := s.st.SaveProvider(p); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 每日自动签到 ----------

// wbCheckinProvider 给单个 workbuddy 渠道执行签到：先确保令牌可用（临期自动刷新），
// 再调官方签到端点，成功（含幂等的「今天已签到」）后把日期记进 Meta。
// 返回 status：ok（本次签上）/ already（今天已签过）。
func (s *Server) wbCheckinProvider(p store.Provider) (status string, err error) {
	if s.wbCheckin != nil {
		// 单测注入：不真的打上游。流水照记、日期照落——和 wbHeartbeat
		// 一个原则：活动记录是主流程的一部分，不该因为「是假的」就跳过。
		status, err = s.wbCheckin(p)
		if err != nil {
			if relay.WBCheckinUnavailable(err) {
				s.wbMarkCheckinOff(p, wbErrorText(err))
			}
			s.wbLogCheckin(p, false, wbErrorText(err))
			return "", err
		}
		s.wbCheckinMarkToday(p)
		s.wbLogCheckin(p, true, "")
		return status, nil
	}
	if p.Meta["access_token"] == "" {
		return "", fmt.Errorf("该渠道还未完成网页 CLI 授权")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	acc, err := relay.WBEnsureToken(ctx, s.st, p, false)
	if err != nil {
		return "", err
	}
	already, err := relay.WBCheckin(ctx, acc)
	if err != nil {
		// 上游 401：令牌被服务端作废/轮换（JWT exp 仍显示有效）→ 强制刷新一次重试，
		// 否则渠道会因一行过期令牌缓存持续签到失败。刷新后令牌没变（刷新失败或上游回原值）
		// 则不再重试，直接走下面的失败处理。
		var ue *relay.UpstreamError
		if errors.As(err, &ue) && ue.StatusCode == http.StatusUnauthorized && acc.RefreshToken != "" {
			if fresh, ferr := relay.WBEnsureToken(ctx, s.st, p, true); ferr == nil && fresh.AccessToken != acc.AccessToken {
				acc = fresh
				already, err = relay.WBCheckin(ctx, acc)
			} else if ferr != nil {
				err = ferr
			}
		}
	}
	if err != nil {
		// 「活动未开启/已过期」是地区差异（国际版没有这个活动），不是故障。
		// 认一次就永久跳过，否则每 30 分钟撞一次墙、永远失败。
		if relay.WBCheckinUnavailable(err) {
			s.wbMarkCheckinOff(p, wbErrorText(err))
		}
		s.wbLogCheckin(p, false, wbErrorText(err))
		return "", err
	}
	// 成功才落 last_checkin：失败留给下一轮重试，避免「当天实际没签上却显示已签」。
	s.wbCheckinMarkToday(p)
	if already {
		s.wbLogCheckin(p, true, "")
		return "already", nil
	}
	s.wbLogCheckin(p, true, "")
	return "ok", nil
}

// wbCheckinMarkToday 把今天的签到日期写进 Meta。读改写而不是直接改传入的
// p.Meta——后者与渠道缓存共用同一个 map，直接改会污染缓存。
func (s *Server) wbCheckinMarkToday(p store.Provider) {
	fresh, err := s.st.GetProvider(p.ID)
	if err != nil {
		return // 签已成功，展示态拿不到就不强求
	}
	if fresh.Meta == nil {
		fresh.Meta = map[string]string{}
	}
	fresh.Meta["last_checkin"] = relay.WBToday()
	if _, err := s.st.SaveProvider(fresh); err != nil {
		log.Printf("WARN: [workbuddy] 渠道「%s」签到日期落库失败：%v", p.Name, err)
	}
}

// wbMarkCheckinOff 把「该账号上游没有签到活动」这个结论落到 Meta，
// 之后自动签到直接跳过；面板可以显示原因，手动签到则会清掉标记重试。
func (s *Server) wbMarkCheckinOff(p store.Provider, why string) {
	if p.Meta[relay.MetaCheckinOff] == "1" {
		return
	}
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[relay.MetaCheckinOff] = "1"
		m[relay.MetaCheckinOffAt] = time.Now().Format(time.RFC3339)
		m[relay.MetaCheckinOffWhy] = relay.TruncateText(why, 200)
	})
	log.Printf("[workbuddy] 渠道「%s」上游没有签到活动（%s），已停止自动签到", p.Name, why)
}

// handleWBCheckin 手动触发单个渠道的签到（面板按钮）。
func (s *Server) handleWBCheckin(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持签到")
		return
	}
	// 手动触发要给它一次翻身的机会：万一是活动后来上线了，
	// 或者上次的判定是上游临时抽风，这里清掉标记重新试一次。
	if p.Meta[relay.MetaCheckinOff] == "1" {
		_ = s.wbPatchMeta(p, func(m map[string]string) {
			delete(m, relay.MetaCheckinOff)
			delete(m, relay.MetaCheckinOffAt)
			delete(m, relay.MetaCheckinOffWhy)
			delete(m, "checkin_fail_logged")
		})
	}
	status, err := s.wbCheckinProvider(p)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", "签到失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": status,
		"date":   relay.WBToday(),
	})
}

// wbCheckinLoop 每日自动签到：每 30 分钟扫一遍已授权的 workbuddy 渠道，
// 把「今天（北京时区）还没签」的补上。启动后先等 90 秒（等服务就绪、
// 别和启动自检抢跑），签到失败不留痕、下轮自动重试。
func (s *Server) wbCheckinLoop(ctx context.Context) {
	select {
	case <-time.After(90 * time.Second):
	case <-ctx.Done():
		return
	}
	for {
		s.wbCheckinAll()
		select {
		case <-time.After(30 * time.Minute):
		case <-ctx.Done():
			return
		}
	}
}

// wbCheckinStaggerBudget 是一轮签到错峰的总预算。账号之间隔 15~75 秒再签，
// 把签到动作散布到 30 分钟的扫描窗口里；超预算的账号留下轮（当天任何
// 一轮签上即可，幂等语义保证不会重复发奖）。抽成变量供单测验证分支。
var wbCheckinStaggerBudget = 4 * time.Minute

// wbCheckinAll 扫全表执行当轮签到，逐渠道串行（签到是低频轻请求，无需并发），
// 且账号之间带随机错峰。N 个号在同一分钟里依次签到是最典型的机器特征——
// 服务重启后 90 秒内集中补签尤其明显——错峰的成本只是每个账号多等几十秒。
func (s *Server) wbCheckinAll() {
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	today := relay.WBToday()
	budget := wbCheckinStaggerBudget
	first := true
	for _, p := range list {
		if p.Kind != store.KindWorkBuddy || !p.Enabled || p.Meta["access_token"] == "" {
			continue
		}
		if p.Meta["last_checkin"] == today {
			continue // 今天已签
		}
		// 用户在签到中心关了这个号的自动签到（或全局总闸）：后台不再补签，
		// 手动签走 handleWBCheckin，不经过这里。
		if s.checkinAutoPaused(p) {
			continue
		}
		// 上次已认定该上游没有签到活动，别再撞墙。
		if p.Meta[relay.MetaCheckinOff] == "1" {
			continue
		}
		// 已被上游封禁的账号不用再签到：签到一样会 403，白白多一次风控信号。
		// 观察期内的账号则照常签到（签到拿额度，与是否入池无关）。
		if relay.WBIsRestricted(p) {
			log.Printf("[workbuddy] 渠道「%s」已被上游限制，跳过签到", p.Name)
			continue
		}
		if !first {
			d := time.Duration(15+rand.Intn(61)) * time.Second
			if d > budget {
				log.Printf("[workbuddy] 本轮签到错峰预算用完，剩余账号下一轮再签")
				return
			}
			budget -= d
			if !wbStaggerSleep(context.Background(), d) {
				return
			}
		}
		first = false
		status, err := s.wbCheckinProvider(p)
		switch {
		case err != nil:
			// 已判定「上游没有签到活动」的渠道不会再重试，别在日志里写「下轮重试」，
			// 否则排查时会被这句自相矛盾的话误导。
			if relay.WBCheckinUnavailable(err) {
				continue
			}
			if wbShouldLog(p) {
				log.Printf("WARN: [workbuddy] 渠道「%s」每日签到失败（下轮重试）：%v", p.Name, err)
			}
		case status == "already":
			log.Printf("[workbuddy] 渠道「%s」今日已签到", p.Name)
		default:
			log.Printf("[workbuddy] 渠道「%s」每日签到成功", p.Name)
		}
	}
}

// ---------- 积分余额 ----------

// wbCreditEntry 是单个 workbuddy 渠道的积分快照。
type wbCreditEntry struct {
	ProviderID int64  `json:"provider_id"`
	Name       string `json:"name"`
	Nickname   string `json:"nickname,omitempty"`
	Realm      string `json:"realm"` // cn | global
	Remain     int64  `json:"remain"`
	Used       int64  `json:"used"`
	Size       int64  `json:"size"`
	Packages   int    `json:"packages"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	CheckedAt  string `json:"checked_at"`
}

// wbCreditsCache 面板与引擎选路共用的积分缓存：TTL 5 分钟，避免面板刷新打上游。
type wbCreditsCache struct {
	mu   sync.Mutex
	at   time.Time
	byID map[int64]wbCreditEntry
}

const wbCreditsTTL = 5 * time.Minute

// wbCreditsSnapshot 返回未过期的积分缓存快照；过期或未建立时 ok=false。
func (s *Server) wbCreditsSnapshot() (map[int64]wbCreditEntry, bool) {
	s.wbCred.mu.Lock()
	defer s.wbCred.mu.Unlock()
	if s.wbCred.byID == nil || time.Since(s.wbCred.at) > wbCreditsTTL {
		return nil, false
	}
	return s.wbCred.byID, true
}

// wbFetchCredits 逐个已授权 workbuddy 渠道查官方余额（顺带临期刷令牌），
// 更新缓存并把「渠道 ID → 剩余积分」注入引擎，供纯 workbuddy 模型的
// 余额感知选号使用。全部串行：渠道数量少、请求轻，无需并发。
func (s *Server) wbFetchCredits() map[int64]wbCreditEntry {
	list, err := s.st.ListProviders()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out := map[int64]wbCreditEntry{}
	for _, p := range list {
		if p.Kind != store.KindWorkBuddy || !p.Enabled || p.Meta["access_token"] == "" {
			continue
		}
		entry := wbCreditEntry{
			ProviderID: p.ID, Name: p.Name, Nickname: p.Meta["nickname"],
			CheckedAt: store.NowString(),
		}
		acc, err := relay.WBEnsureToken(ctx, s.st, p, false)
		if err == nil {
			entry.Realm = acc.Realm
			entry.Remain, entry.Used, entry.Size, entry.Packages, err = relay.WBResource(ctx, acc)
		}
		// 上游 401：令牌被服务端作废/轮换（JWT exp 仍有效）→ 强制刷新一次重试。
		if err != nil && relay.WBIsUnauthorized(err) && acc.RefreshToken != "" {
			if fresh, ferr := relay.WBEnsureToken(ctx, s.st, p, true); ferr == nil && fresh.AccessToken != acc.AccessToken {
				acc = fresh
				entry.Realm = acc.Realm
				entry.Remain, entry.Used, entry.Size, entry.Packages, err = relay.WBResource(ctx, acc)
			} else if ferr != nil {
				err = ferr
			}
		}
		if err != nil {
			if entry.Realm == "" {
				entry.Realm = relay.WBResolveRealm(p.Meta["realm"], p.Meta["domain"])
			}
			entry.Error = err.Error()
			if wbShouldLog(p) {
				log.Printf("WARN: [workbuddy] 渠道「%s」查询积分失败：%v", p.Name, err)
			}
		} else {
			entry.OK = true
		}
		out[p.ID] = entry
	}
	s.wbCred.mu.Lock()
	s.wbCred.byID = out
	s.wbCred.at = time.Now()
	s.wbCred.mu.Unlock()
	// 注入引擎：余额高的账号优先接流量（仅对纯 workbuddy 模型生效）。
	credits := map[int64]int64{}
	for id, e := range out {
		if e.OK {
			credits[id] = e.Remain
		}
	}
	s.eng.SetWorkBuddyCredits(credits)
	return out
}

// handleWBCredits 返回 workbuddy 积分汇总：按 realm 分组的两个总统计
//（国内版 / 国际版）+ 各账号明细。?refresh=1 强制重查（忽略 5 分钟缓存）。
func (s *Server) handleWBCredits(w http.ResponseWriter, r *http.Request) {
	var byID map[int64]wbCreditEntry
	if r.URL.Query().Get("refresh") != "1" {
		if snap, ok := s.wbCreditsSnapshot(); ok {
			byID = snap
		}
	}
	if byID == nil {
		byID = s.wbFetchCredits()
	}
	type realmTotal struct {
		Remain   int64 `json:"remain"`
		Used     int64 `json:"used"`
		Size     int64 `json:"size"`
		Accounts int   `json:"accounts"`
		OK       int   `json:"ok"`
	}
	agg := map[string]*realmTotal{"cn": {}, "global": {}}
	entries := make([]wbCreditEntry, 0, len(byID))
	var checkedAt string
	for _, e := range byID {
		entries = append(entries, e)
		if e.CheckedAt > checkedAt {
			checkedAt = e.CheckedAt
		}
		t := agg[e.Realm]
		if t == nil {
			t = &realmTotal{}
			agg[e.Realm] = t
		}
		t.Accounts++
		if e.OK {
			t.OK++
			t.Remain += e.Remain
			t.Used += e.Used
			t.Size += e.Size
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Realm != entries[j].Realm {
			return entries[i].Realm < entries[j].Realm
		}
		return entries[i].Remain > entries[j].Remain
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"realms":     agg,
		"accounts":   entries,
		"checked_at": checkedAt,
	})
}

// wbCreditsLoop 周期刷新积分快照并注入引擎（10 分钟一次，命中 5 分钟 TTL 时跳过）。
// 纯 workbuddy 模型的余额感知选号依赖这里保持数据新鲜。
func (s *Server) wbCreditsLoop(ctx context.Context) {
	select {
	case <-time.After(30 * time.Second): // 重启后积分缓存（内存）已清，尽快回填

	case <-ctx.Done():
		return
	}
	for {
		if _, ok := s.wbCreditsSnapshot(); !ok {
			s.wbFetchCredits()
		}
		select {
		case <-time.After(10 * time.Minute):
		case <-ctx.Done():
			return
		}
	}
}

// wbEnvelopeCall 发一次官方 API 请求并解析 {code,msg,data} 信封。
// 返回 data 原文；业务 code≠0 时返回错误（含 code/msg），便于调用方区分 pending。
// 只依赖 ctx（不依赖 *http.Request）：凭据文件的命令行导入没有请求对象，
// 但走的是同一套上游调用。
func wbEnvelopeCall(ctx context.Context, method, url string, headers map[string]string, body io.Reader, proxy string) (json.RawMessage, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// 带账号 Bearer 的请求必须走该账号自己的出口：以前这里固定用 probeClient
	// （全局直连池），等于「聊天走代理、拉目录走本机 IP」，一个账号两个出口，
	// 比完全不走代理更显眼。
	client := probeClient
	if spec := strings.TrimSpace(proxy); spec != "" {
		client = relay.ClientForProxy(spec)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, fmt.Errorf("%s", relay.TruncateText(string(raw), 200))
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("响应不是合法 JSON：%s", relay.TruncateText(string(raw), 200))
	}
	if env.Code != 0 {
		return nil, resp.StatusCode, fmt.Errorf("code=%d msg=%s", env.Code, env.Msg)
	}
	return env.Data, resp.StatusCode, nil
}

// ---------- 模型目录 ----------

// wbDynModel 是官方模型目录的单条模型（CN /console 与 global /v2、/v3/config 同构）。
// credits 就是官方给的倍率原文（如 "x0.05"），descriptionZh 是中文注释——
// 官方直接下发，无需自建静态倍率表。
type wbDynModel struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Description       string   `json:"descriptionZh"`
	Credits           string   `json:"credits"`
	Tags              []string `json:"tags"`
	Vendor            string   `json:"vendor"`
	IsDefault         bool     `json:"isDefault"`
	MaxInputTokens    int64    `json:"maxInputTokens"`
	MaxOutputTokens   int64    `json:"maxOutputTokens"`
	Disabled          bool     `json:"disabled"`
	SupportsImages    bool     `json:"supportsImages"`
	SupportsReasoning bool     `json:"supportsReasoning"`
	SupportsToolCall  bool     `json:"supportsToolCall"`
}

// wbNonChatModel 判定非对话模型（官方 harness 同款规则）：
// nes-/completion-/codewise- 前缀是补全/嵌入/代码专用模型，选了报 code=11102；
// maxOutputTokens≤256 的 tiny 输出与 text-to-image 图片模型同样剔掉。
func wbNonChatModel(id string, maxOutputTokens int64, tags []string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, p := range [...]string{"nes-", "completion-", "codewise-"} {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	if maxOutputTokens > 0 && maxOutputTokens <= 256 {
		return true
	}
	for _, t := range tags {
		if t == "text-to-image" {
			return true
		}
	}
	return false
}

// wbModelHeaders 拉模型目录的请求头：chat 的 CommonHeaders（三段式 UA 才能过
// /v3/config 的 UA 门禁）+ Bearer。
func wbModelHeaders(realm, uid, accessToken string) map[string]string {
	h := relay.WBCommonHeaders(realm, uid)
	h["Authorization"] = "Bearer " + accessToken
	return h
}

// wbFetchModels 拉官方模型目录：企业端点（CN /console/enterprises/personal/models，
// global /v2/enterprises/personal/models）为主，/v3/config 补缺，按 id 去重合并。
func wbFetchModels(ctx context.Context, realm, uid, accessToken, proxy string) ([]wbDynModel, error) {
	base := relay.WBBase(realm)
	headers := wbModelHeaders(realm, uid, accessToken)
	modelsPath := "/console/enterprises/personal/models"
	if realm == "global" {
		modelsPath = "/v2/enterprises/personal/models"
	}

	// 主路：企业端点。data.models[] 是全量条目，data.agents[cli].models 是 CLI 面名单。
	enterprise := []wbDynModel{}
	data, status, err := wbEnvelopeCall(ctx, http.MethodGet, base+modelsPath, headers, nil, proxy)
	if err != nil {
		return nil, fmt.Errorf("模型目录请求失败（HTTP %d）：%s", status, err.Error())
	}
	var env struct {
		Models []wbDynModel `json:"models"`
		Agents []struct {
			Name   string   `json:"name"`
			Models []string `json:"models"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("模型目录解析失败：%w", err)
	}
	byID := map[string]wbDynModel{}
	for _, m := range env.Models {
		if wbNonChatModel(m.ID, m.MaxOutputTokens, m.Tags) {
			continue
		}
		byID[m.ID] = m
	}
	// 按 agents[cli].models 过滤出 CLI 可用的模型；名单缺失时退回全量非对话模型。
	var cliIDs []string
	for _, ag := range env.Agents {
		if ag.Name == "cli" {
			cliIDs = ag.Models
			break
		}
	}
	if len(cliIDs) > 0 {
		for _, id := range cliIDs {
			if m, ok := byID[id]; ok && !m.Disabled {
				enterprise = append(enterprise, m)
			}
		}
	} else {
		for _, m := range byID {
			if !m.Disabled {
				enterprise = append(enterprise, m)
			}
		}
	}

	// 补缺路：/v3/config（v3 系客户端权威目录，全量 models）。失败降级不影响主路。
	if v3Data, _, v3Err := wbEnvelopeCall(ctx, http.MethodGet, base+"/v3/config", headers, nil, proxy); v3Err == nil {
		var v3 struct {
			Models []wbDynModel `json:"models"`
		}
		if json.Unmarshal(v3Data, &v3) == nil {
			seen := map[string]bool{}
			for _, m := range enterprise {
				seen[m.ID] = true
			}
			for _, m := range v3.Models {
				if m.ID == "" || seen[m.ID] || m.Disabled ||
					wbNonChatModel(m.ID, m.MaxOutputTokens, m.Tags) {
					continue
				}
				seen[m.ID] = true
				enterprise = append(enterprise, m)
			}
		}
	} else {
		log.Printf("WARN: [workbuddy] /v3/config 拉取失败（降级为企业端点）：%v", v3Err)
	}

	if len(enterprise) == 0 {
		return nil, fmt.Errorf("模型目录为空")
	}
	sort.Slice(enterprise, func(i, j int) bool { return enterprise[i].ID < enterprise[j].ID })
	return enterprise, nil
}

// wbImportModels 把官方模型目录导入「模型库」（catalog_models）：
// 备注 = 中文注释 + 官方倍率（如「中文描述（倍率 x0.05）」），并带上官方下发的
// 上下文窗口与模态。
//
// 注意：这里刻意**不建对外模型**。以前授权成功就顺手把每个官方模型都建成对外
// 模型，结果一次授权往「模型」页里倒十几二十个同名模型，用户还得逐个判断留哪个；
// 现在改成「只进候选清单」，要暴露成对外模型由用户在「模型」页手动/一键建模，
// 建什么、聚合哪些上游，都由用户看着定。
func (s *Server) wbImportModels(p store.Provider, realm string, r *http.Request) (int, error) {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	return s.wbImportModelsCtx(ctx, p, realm)
}

// wbImportModelsCtx 按上下文导入官方模型目录。
// agent 工具没有 http.Request，用这个版本。
func (s *Server) wbImportModelsCtx(ctx context.Context, p store.Provider, realm string) (int, error) {
	infos, err := wbFetchModels(ctx, realm, p.Meta["uid"], p.Meta["access_token"], strings.TrimSpace(p.Meta["proxy"]))
	if err != nil {
		return 0, err
	}
	return s.wbApplyModels(p, infos)
}

// wbApplyModels 把已拉到的目录写进「模型库」。
// 单独拆出来是为了「先验证令牌、再写渠道」的导入顺序：
// 凭据文件导入时先 wbFetchModels 验真，验过了才建渠道并调这里。
//
// 返回值是写入候选清单的模型数（新增 + 更新），不再代表「创建了多少对外模型」。
func (s *Server) wbApplyModels(p store.Provider, infos []wbDynModel) (int, error) {
	items := make([]store.CatalogModel, 0, len(infos))
	for _, info := range infos {
		inputs := []string{store.ModalityText}
		if info.SupportsImages {
			inputs = append(inputs, store.ModalityImage)
		}
		items = append(items, store.CatalogModel{
			ModelID:          info.ID,
			Capability:       store.CapChat,
			Source:           "probe",
			Enabled:          true,
			Remark:           wbModelRemark(info),
			ContextLength:    int(info.MaxInputTokens),
			InputModalities:  inputs,
			OutputModalities: []string{store.ModalityText},
		})
	}
	if len(items) == 0 {
		return 0, fmt.Errorf("官方目录里没有可导入的模型")
	}
	created, updated, err := s.st.ImportCatalogModels(p.ID, items)
	if err != nil {
		return 0, err
	}
	log.Printf("workbuddy 渠道「%s」模型库：新增 %d 个、更新 %d 个（未自动创建对外模型）", p.Name, created, updated)
	return created + updated, nil
}

// wbModelRemark 组装模型备注：中文注释 + 官方倍率，形如「中文描述（倍率 x0.05）」。
func wbModelRemark(info wbDynModel) string {
	var b strings.Builder
	hasDesc := false
	if d := strings.TrimSpace(info.Description); d != "" {
		b.WriteString(d)
		hasDesc = true
	}
	if c := strings.TrimSpace(info.Credits); c != "" {
		if hasDesc {
			b.WriteString("（")
		}
		b.WriteString("倍率 ")
		b.WriteString(c)
		if hasDesc {
			b.WriteString("）")
		}
	}
	return strings.TrimSpace(b.String())
}
