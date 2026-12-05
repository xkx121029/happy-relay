package api

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbtrial.go — workbuddy 账号的「观察期 → 上线探测 → 入池/标记受限」闭环。
//
// 导入凭据时账号不直接进生产路由，而是：
//
//	导入 → 观察期（默认 3 天，照常每日签到，但不参与路由）
//	     → 期满做一次温和探测（1 次真实请求，用它模型库里确实存在的模型）
//	     → 通过：入池（enabled 保持 true，路由开始调度）
//	     → 返回 11140：标记账号受限并继续隔离，等人工换号
//	     → 其它错误：保持观察期，次日再探（网络抖动不该判死刑）
//
// 探测只打 1 次、每天最多 1 次，成本可忽略；相比「把没验证过的号直接塞进
// 49 个模型的路由里，每次调用先撞一次 403」，这个成本是划算的。

// wbTrialLoop 每 30 分钟扫一遍观察期已满的渠道并探测。
// 启动后先等 2 分钟：让签到循环和启动自检先跑完，别抢上游连接。
func (s *Server) wbTrialLoop(ctx context.Context) {
	select {
	case <-time.After(2 * time.Minute):
	case <-ctx.Done():
		return
	}
	for {
		s.wbTrialRound(ctx)
		select {
		case <-time.After(30 * time.Minute):
		case <-ctx.Done():
			return
		}
	}
}

// wbTrialRound 处理一轮观察期到期评估。
func (s *Server) wbTrialRound(ctx context.Context) {
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	today := relay.WBToday()
	for _, p := range list {
		if p.Kind != store.KindWorkBuddy || !p.Enabled {
			continue
		}
		if relay.WBIsRestricted(p) || !relay.WBTrialExpired(p) {
			continue
		}
		if p.Meta[relay.MetaLastProbe] == today {
			continue // 今天已经探过，别反复打
		}
		model := s.wbPickProbeModel(p)
		if model == "" {
			// 刚导入还没拉模型库时可能出现；下一轮会好。
			log.Printf("[trial] 渠道「%s」观察期已满但模型库为空，跳过（下轮重试）", p.Name)
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		err := s.wbProbeFor(probeCtx, p, model)
		cancel()

		switch {
		case err == nil:
			if e := s.wbPatchMeta(p, func(m map[string]string) {
				delete(m, relay.MetaTrialUntil)
				m[relay.MetaVerifiedAt] = time.Now().Format(time.RFC3339)
				m[relay.MetaLastProbe] = today
				delete(m, relay.MetaRestrictedAt)
				delete(m, relay.MetaRestrictedReason)
			}); e != nil {
				log.Printf("WARN: [trial] 渠道「%s」入池落库失败：%v", p.Name, e)
				continue
			}
			s.wbLogActivity(p, store.WBActTrial, true, model, "观察期满探测", "通过，已入池", 0, "")
			log.Printf("[trial] 渠道「%s」探测通过（%s），已入池参与路由", p.Name, model)

		case relay.WBAccountRestricted(err):
			readable := relay.WBErrReadable(err)
			if readable == "" {
				readable = err.Error()
			}
			if e := s.wbPatchMeta(p, func(m map[string]string) {
				delete(m, relay.MetaTrialUntil)
				m[relay.MetaRestrictedAt] = time.Now().Format(time.RFC3339)
				m[relay.MetaRestrictedReason] = readable
				m[relay.MetaLastProbe] = today
			}); e != nil {
				log.Printf("WARN: [trial] 渠道「%s」受限状态落库失败：%v", p.Name, e)
				continue
			}
			s.wbLogActivity(p, store.WBActTrial, false, model, "观察期满探测", "", 0, "账号受限："+readable)
			log.Printf("[trial] 渠道「%s」被上游判定账号受限，已摘出路由：%s", p.Name, readable)

		default:
			// 网络抖动 / 该模型不存在 / 401 之类：不判死刑，保持观察期，次日再探。
			_ = s.wbPatchMeta(p, func(m map[string]string) {
				m[relay.MetaLastProbe] = today
			})
			s.wbLogActivity(p, store.WBActTrial, false, model, "观察期满探测", "", 0, wbErrorText(err))
			log.Printf("[trial] 渠道「%s」探测未通过（保持观察期，次日重试）：%v", p.Name, err)
		}
	}
}

// wbPickProbeModel 从该渠道的模型库里挑一个用来探测的模型。
// 优先带 flash / mini / lite 的便宜型号，减少探测的额度消耗；
// 都没有就取第一个启用的。取不到返回空串。
func (s *Server) wbPickProbeModel(p store.Provider) string {
	list, err := s.st.ListCatalogModels(p.ID, "chat")
	if err != nil || len(list) == 0 {
		return ""
	}
	cheap := []string{"flash", "mini", "lite", "turbo", "air"}
	for _, kw := range cheap {
		for _, c := range list {
			if c.Enabled && c.ModelID != "" && strings.Contains(strings.ToLower(c.ModelID), kw) {
				return c.ModelID
			}
		}
	}
	for _, c := range list {
		if c.Enabled && c.ModelID != "" {
			return c.ModelID
		}
	}
	return ""
}

// wbProbe 对外暴露的探测入口：单测可注入假实现，生产走真实上游。
func (s *Server) wbProbeFor(ctx context.Context, p store.Provider, model string) error {
	if s.wbProbe != nil {
		return s.wbProbe(ctx, p, model)
	}
	return s.wbProbeProvider(ctx, p, model)
}

// wbProbeProvider 对一个渠道做一次真实的最小请求，用于判断账号是否还活着。
// 直接走适配器，不经过 Engine——观察期内的渠道本来就被路由跳过。
func (s *Server) wbProbeProvider(ctx context.Context, p store.Provider, model string) error {
	acc, err := relay.WBEnsureToken(ctx, s.st, p, false)
	if err != nil {
		return err
	}
	// 复制一份 Meta 再改令牌：p.Meta 与渠道缓存共用同一个 map，直接改会污染缓存。
	meta := make(map[string]string, len(p.Meta)+1)
	for k, v := range p.Meta {
		meta[k] = v
	}
	meta["access_token"] = acc.AccessToken
	up := relay.Upstream{
		BaseURL: relay.WBBase(acc.Realm),
		Provider: store.Provider{
			ID:   p.ID,
			Name: p.Name,
			Kind: store.KindWorkBuddy,
			Meta: meta,
		},
	}
	ad := &relay.WorkBuddyAdapter{}
	_, err = ad.Chat(ctx, up,
		store.Model{Name: model, UpstreamName: model},
		&relay.ChatInput{Messages: []relay.ChatMessage{{Role: "user", Content: "只回一个字：好"}}},
		nil)
	return err
}

// wbPatchMeta 对渠道 Meta 做一次读改写并落库（bumpGen 会刷新渠道缓存）。
func (s *Server) wbPatchMeta(p store.Provider, fn func(m map[string]string)) error {
	fresh, err := s.st.GetProvider(p.ID)
	if err != nil {
		return err
	}
	meta := fresh.Meta
	if meta == nil {
		meta = map[string]string{}
	}
	fn(meta)
	fresh.Meta = meta
	_, err = s.st.SaveProvider(fresh)
	return err
}

// ---------- HTTP ----------

// handleWBTrial 管理单个 workbuddy 渠道的观察期状态。
//
//	POST /api/providers/{id}/wb-trial  {"action":"start","days":3}
//	POST /api/providers/{id}/wb-trial  {"action":"verify"}     立即探测
//	POST /api/providers/{id}/wb-trial  {"action":"clear"}      清除观察期/受限，直接入池
func (s *Server) handleWBTrial(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持观察期管理")
		return
	}
	var req struct {
		Action string `json:"action"`
		Days   int    `json:"days"`
	}
	_ = decodeBody(r, &req)

	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "start":
		days := req.Days
		if days <= 0 {
			days = relay.WBTrialDaysDefault
		}
		if days > 90 {
			days = 90
		}
		until := time.Now().AddDate(0, 0, days)
		if err := s.wbPatchMeta(p, func(m map[string]string) {
			m[relay.MetaTrialUntil] = until.Format(time.RFC3339)
			m[relay.MetaTrialDays] = strconv.Itoa(days)
			delete(m, relay.MetaRestrictedAt)
			delete(m, relay.MetaRestrictedReason)
			delete(m, relay.MetaLastProbe)
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":      "in_trial",
			"trial_until": until.Format(time.RFC3339),
			"days":        days,
		})

	case "verify":
		model := s.wbPickProbeModel(p)
		if model == "" {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "该渠道还没有模型库记录，请先导入或刷新模型列表")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		defer cancel()
		perr := s.wbProbeFor(ctx, p, model)
		today := relay.WBToday()
		switch {
		case perr == nil:
			_ = s.wbPatchMeta(p, func(m map[string]string) {
				delete(m, relay.MetaTrialUntil)
				m[relay.MetaVerifiedAt] = time.Now().Format(time.RFC3339)
				m[relay.MetaLastProbe] = today
			})
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "model": model, "status": "verified"})
		case relay.WBAccountRestricted(perr):
			readable := relay.WBErrReadable(perr)
			if readable == "" {
				readable = perr.Error()
			}
			_ = s.wbPatchMeta(p, func(m map[string]string) {
				delete(m, relay.MetaTrialUntil)
				m[relay.MetaRestrictedAt] = time.Now().Format(time.RFC3339)
				m[relay.MetaRestrictedReason] = readable
				m[relay.MetaLastProbe] = today
			})
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "model": model, "status": "restricted", "reason": readable,
			})
		default:
			// 手动验证失败也要记当天已探：否则后台循环会在同一轮里再打一次，
			// 对本来就异常的上游属于重复骚扰。
			_ = s.wbPatchMeta(p, func(m map[string]string) {
				m[relay.MetaLastProbe] = today
			})
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "model": model, "status": "failed", "reason": perr.Error(),
			})
		}

	case "clear":
		if err := s.wbPatchMeta(p, func(m map[string]string) {
			delete(m, relay.MetaTrialUntil)
			delete(m, relay.MetaRestrictedAt)
			delete(m, relay.MetaRestrictedReason)
			delete(m, relay.MetaLastProbe)
			// 清除受限顺带解除 4028 自动锁定：用户手动判定可以提前入池。
			delete(m, relay.MetaAutoLockUntil)
			delete(m, relay.MetaAutoLockReason)
		}); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "cleared"})

	default:
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "action 只支持 start / verify / clear")
	}
}
