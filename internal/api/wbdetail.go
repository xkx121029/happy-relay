package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbdetail.go — WorkBuddy 账号详情页的服务端支撑。
//
// 一个账号在面板上要回答的问题是：它是怎么进来的、走的哪个上游、现在算不算
// 能用、有没有被判管控、出口 IP 在哪、保活消息发不发、发过什么回了什么。
// 这些状态散在 providers 表、Meta 字典和 wb_activity 流水里，这里收成一个响应，
// 前端就不必发五个请求再自己拼。

// wbAccountDetail 是详情接口的响应体。
type wbAccountDetail struct {
	// Account 与列表页同一个结构，保证两处口径一致。
	Account wbAccountStage `json:"account"`

	// Upstream 是该账号「往上打到哪里」的全部事实。
	Upstream struct {
		Kind         string   `json:"kind"`
		Name         string   `json:"name"`
		Remark       string   `json:"remark"`
		BaseURLs     []string `json:"base_urls"`
		ChatURL      string   `json:"chat_url"`
		Origin       string   `json:"origin"`
		Realm        string   `json:"realm"`
		Domain       string   `json:"domain"`
		UID          string   `json:"uid"`
		EnterpriseID string   `json:"enterprise_id"`
		Authorized   bool     `json:"authorized"`
		// AddMethod 说明这个账号怎么加进来的：credential（凭据文件）/ auth（网页授权）/ manual
		AddMethod     string `json:"add_method"`
		TokenExpireAt int64  `json:"token_expire_at"`
		HasRefresh    bool   `json:"has_refresh"`
	} `json:"upstream"`

	// Proxy 是出口代理的完整状态（地址已打码口令）。
	Proxy struct {
		On     bool   `json:"on"`
		Masked string `json:"masked"`
		Host   string `json:"host"`
		Scheme string `json:"scheme"`
		// Mode 是出口策略："" / "auto"（默认，空代理会被池子自动分配）或
		// "direct"（用户明确要求强制直连，系统绝不自动分配代理）。
		Mode string `json:"mode"`
	} `json:"proxy"`

	// Heartbeat 是保活消息的开关与统计。
	Heartbeat struct {
		On          bool   `json:"on"`
		Next        string `json:"next,omitempty"`
		Last        string `json:"last,omitempty"`
		LastReply   string `json:"last_reply,omitempty"`
		OK          int    `json:"ok"`
		Fail        int    `json:"fail"`
		IntervalMin int    `json:"interval_min"`
	} `json:"heartbeat"`

	// Rename 是改名状态。
	Rename struct {
		Current   string `json:"current,omitempty"`
		Prev      string `json:"prev,omitempty"`
		Auto      bool   `json:"auto"`
		RenamedAt string `json:"renamed_at,omitempty"`
		Next      string `json:"next,omitempty"`
		On        bool   `json:"on"`
		Off       bool   `json:"off"`
		Err       string `json:"err,omitempty"`
	} `json:"rename"`

	// Models 是这条渠道导入的模型目录（面板里可直接启停）。
	Models []wbDetailModel `json:"models"`

	// Credits 是官方余额快照（来自 5 分钟缓存，可能为空）。
	Credits *wbCreditEntry `json:"credits,omitempty"`

	// Stats 是今日的用量与活动。
	Stats struct {
		CallsToday    int `json:"calls_today"`
		ActivityToday int `json:"activity_today"`
		HeartbeatOK   int `json:"heartbeat_ok"`
		HeartbeatFail int `json:"heartbeat_fail"`
	} `json:"stats"`

	// Activity 是最近的活动流水（保活消息的提问与回复都在这里）。
	Activity []store.WBActivity `json:"activity"`
}

// wbDetailModel 是详情页里的单条模型（比 catalog 原始结构少无关字段）。
type wbDetailModel struct {
	ID            int64  `json:"id"`
	ModelID       string `json:"model_id"`
	Capability    string `json:"capability"`
	Enabled       bool   `json:"enabled"`
	Source        string `json:"source"`
	ContextLength int    `json:"context_length"`
	Remark        string `json:"remark"`
}

// handleWBAccountDetail 返回单个账号的完整档案。
//
//	GET /api/workbuddy/accounts/{id}
func (s *Server) handleWBAccountDetail(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持此接口")
		return
	}

	credits, _ := s.wbCreditsSnapshot()
	callsToday, _ := s.st.ProviderCallsSince(todayStartRFC3339())
	a, cred, acts := s.wbStageOf(p, credits, callsToday, relay.WBToday())
	a.ActivityToday = acts

	var out wbAccountDetail
	out.Account = a

	// ---- 上游 ----
	realm := p.Meta["realm"]
	if realm == "" {
		realm = "cn"
	}
	out.Upstream.Kind = p.Kind
	out.Upstream.Name = p.Name
	out.Upstream.Remark = p.Remark
	out.Upstream.BaseURLs = p.BaseURLs
	out.Upstream.ChatURL = relay.WBBase(realm) + "/v2/chat/completions"
	out.Upstream.Origin = relay.WBOrigin(realm)
	out.Upstream.Realm = wbRealmLabel(realm)
	out.Upstream.Domain = p.Meta["domain"]
	out.Upstream.UID = p.Meta["uid"]
	out.Upstream.EnterpriseID = p.Meta["enterprise_id"]
	out.Upstream.Authorized = p.Meta["access_token"] != ""
	out.Upstream.AddMethod = wbAddMethodLabel(p)
	out.Upstream.HasRefresh = p.Meta["refresh_token"] != ""
	if n, e := parseInt64(p.Meta["expires_at"]); e == nil {
		out.Upstream.TokenExpireAt = n
	}

	// ---- 代理 ----
	raw := strings.TrimSpace(p.Meta["proxy"])
	mode := strings.TrimSpace(p.Meta["proxy_mode"])
	out.Proxy.Mode = mode
	// 强制直连（proxy_mode=direct）时即便没有代理，也不算「开着代理」；
	// 但要在 UI 上和「自动管理（空代理会被池子分配）」区分开。
	out.Proxy.On = raw != "" && mode != "direct"
	if p.WBAuth != nil {
		out.Proxy.Masked = p.WBAuth.Proxy
	}
	out.Proxy.Host = relay.ProxyHost(raw)
	out.Proxy.Scheme = relay.ProxySchemeLabel(raw)

	// ---- 保活 ----
	out.Heartbeat.On = p.Meta[relay.MetaHeartbeatOff] != "1" && p.Meta[relay.MetaHeartbeatNext] != ""
	out.Heartbeat.Next = p.Meta[relay.MetaHeartbeatNext]
	out.Heartbeat.Last = p.Meta[relay.MetaHeartbeatLast]
	out.Heartbeat.LastReply = p.Meta[relay.MetaHeartbeatReply]
	out.Heartbeat.OK = a.HeartbeatOK
	out.Heartbeat.Fail = a.HeartbeatFail
	out.Heartbeat.IntervalMin = 24 * 60 // 名义周期；实际是 20~28 小时随机

	// ---- 改名 ----
	out.Rename.Current = p.Meta["nickname"]
	out.Rename.Prev = p.Meta[relay.MetaNicknamePrev]
	out.Rename.Auto = p.Meta[relay.MetaNicknameIsAuto] == "1"
	out.Rename.RenamedAt = p.Meta[relay.MetaRenamedAt]
	out.Rename.Next = p.Meta[relay.MetaRenameNext]
	out.Rename.On = !out.Rename.Off && out.Rename.Next != ""
	out.Rename.Off = p.Meta[relay.MetaRenameOff] == "1"
	out.Rename.Err = p.Meta[relay.MetaRenameErr]

	// ---- 模型 ----
	list, _ := s.st.ListCatalogModels(p.ID, "")
	out.Models = make([]wbDetailModel, 0, len(list))
	for _, m := range list {
		out.Models = append(out.Models, wbDetailModel{
			ID:            m.ID,
			ModelID:       m.ModelID,
			Capability:    m.Capability,
			Enabled:       m.Enabled,
			Source:        m.Source,
			ContextLength: m.ContextLength,
			Remark:        m.Remark,
		})
	}

	// ---- 积分 ----
	if cred.ProviderID != 0 {
		c := cred
		out.Credits = &c
	}

	// ---- 统计 + 流水 ----
	out.Stats.CallsToday = a.CallsToday
	out.Stats.ActivityToday = acts
	out.Stats.HeartbeatOK = a.HeartbeatOK
	out.Stats.HeartbeatFail = a.HeartbeatFail

	act, _ := s.st.ListWBActivity(p.ID, "", 60)
	if act == nil {
		act = []store.WBActivity{}
	}
	out.Activity = act

	writeJSON(w, http.StatusOK, out)
}

// wbAddMethodLabel 读「这个账号是怎么加进来的」。
// 老数据没有这个标记，按有没有令牌兜底判断。
func wbAddMethodLabel(p store.Provider) string {
	switch p.Meta[relay.MetaAddMethod] {
	case "credential":
		return "凭据文件"
	case "auth":
		return "网页授权"
	case "manual":
		return "手动添加"
	}
	if p.Meta["access_token"] != "" {
		return "已授权（来源未记录）"
	}
	return "未授权"
}

// parseInt64 是 strconv 的薄包装，只为在这里表达「解析失败就当 0」。
func parseInt64(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("空")
	}
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("非数字")
		}
		n = n*10 + int64(c-'0')
	}
	return n, nil
}

// ---------- 代理设置与连通性测试 ----------

// handleWBProxy 设置或清除出口代理。
//
//	POST /api/providers/{id}/wb-proxy  {"proxy":"socks5://user:pass@host:1080"}
//	POST /api/providers/{id}/wb-proxy  {"clear":true}
//
// 只动 Meta["proxy"]，不碰令牌等其它键（历史上有过「保存渠道把令牌写成 ****」
// 的事故，所以这里绝不整体替换 Meta）。
func (s *Server) handleWBProxy(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持出口代理设置")
		return
	}
	var req struct {
		Proxy string `json:"proxy"`
		Clear bool   `json:"clear"`
		// Mode 是出口策略切换，与 proxy/clear 互斥：
		//   "direct" → 强制直连（清掉代理与池指针，系统永不自动分配）
		//   "auto"   → 交回系统自动管理（删掉 proxy_mode，空代理会被池子分配）
		Mode string `json:"mode"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}

	mode := strings.TrimSpace(req.Mode)

	// 模式切换优先于 proxy/clear：这是「强制直连 / 交回自动」的显式表态。
	if mode != "" {
		if mode != "direct" && mode != "auto" {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "mode 只能是 direct 或 auto")
			return
		}
		old := strings.TrimSpace(p.Meta["proxy_mode"])
		if err := s.wbPatchMeta(p, func(m map[string]string) {
			if mode == "direct" {
				m["proxy_mode"] = "direct"
				delete(m, "proxy")
				delete(m, "proxy_pool_id")
			} else { // auto：不动 proxy，交由巡检按池子状态自动管理
				delete(m, "proxy_mode")
			}
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if old != mode {
			msg := "交回系统自动管理出口代理"
			if mode == "direct" {
				msg = "改为强制直连（不走出口代理）"
			}
			s.wbLogActivity(p, store.WBActProxy, true, "", "", msg, 0, "")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok",
			"mode":   mode,
			"on":     mode == "direct",
		})
		return
	}

	// 空 body 既没给 proxy 也没说 clear，绝不能当成「清空」——那会让一次误调用
	// 悄悄抹掉线上出口配置。要求调用方显式表态。
	if !req.Clear && strings.TrimSpace(req.Proxy) == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error",
			"要么给 proxy（如 socks5://host:1080），要么给 clear:true 表示改为直连")
		return
	}

	raw := strings.TrimSpace(req.Proxy)
	if req.Clear {
		raw = ""
	}
	if raw != "" {
		if err := relay.ValidateProxySpec(raw); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
	}

	old := strings.TrimSpace(p.Meta["proxy"])
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		if raw == "" {
			delete(m, "proxy")
			delete(m, "proxy_pool_id")
			return
		}
		m["proxy"] = raw
		delete(m, "proxy_pool_id") // 手工指定代理不再挂池指针，避免被池子状态覆盖
		delete(m, "proxy_mode")    // 手工代理不算强制直连
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}

	// 变更本身记一条流水：日后排查「这个号什么时候换的出口」全靠它。
	if old != raw {
		if raw == "" {
			s.wbLogActivity(p, store.WBActProxy, true, "", "", "改为直连（无代理）", 0, "")
		} else {
			s.wbLogActivity(p, store.WBActProxy, true, "", "", "出口代理改为 "+relay.MaskProxyForLog(raw), 0, "")
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"on":     raw != "",
		"masked": relay.MaskProxyForLog(raw),
	})
}

// handleWBProxyProbe 用该账号当前的出口（代理或直连）打一次上游，报告可达性。
//
//	POST /api/providers/{id}/wb-proxy-probe
//
// 为什么不只做 TCP 拨号：能连上代理端口不代表代理能通上游（认证失败、
// 目标被墙、CONNECT 被拒都会在拨号之后才暴露）。这里直接打上游的
// account 端点——不带令牌会返回 401，看到 401 就说明整条链路是通的。
func (s *Server) handleWBProxyProbe(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持出口探测")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	res := relay.ProbeEgress(ctx, p)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         res.OK,
		"status":     res.Status,
		"latency_ms": res.LatencyMS,
		"via":        res.Via,
		"egress_ip":  res.EgressIP,
		"error":      res.Error,
	})
}
