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

// wbpool.go — 出口代理池：自动分配、健康巡检、故障切换。
//
// 要解决的问题：手工给每个账号填代理，会漏填、会重复（几个号挤同一个出口更显眼）、
// 代理挂了也不知道。这里把代理集中成一个池子，账号只保留「指向池里哪一条」的指针：
//
//   - 导入新账号时自动挑一个「健康且占用最少」的代理给它，无需人工干预；
//   - 后台定期探测池内代理，失败的进指数退避隔离，到期自动重试；
//   - 账号请求因为代理不通而失败时，立刻隔离该代理并把这个号迁到别的出口，
//     同时写一条流水——事后能查「这个号什么时候换过出口、为什么换」。
//
// 安全边界：池子为空时全部账号保持直连，绝不为了让「有代理」而去用来路不明的
// 公共代理（那等于把账号令牌送给第三方）。没有可用代理是明确状态，不是错误。

const (
	// wbProxyPoolInterval 是巡检周期。代理通常按小时计费，5 分钟一次足够及时，
	// 又不至于把探测请求打成对上游的骚扰。
	wbProxyPoolInterval = 5 * time.Minute
	// wbProxyReassignMax 是单轮巡检最多迁移多少个账号，避免一次迁移风暴。
	wbProxyReassignMax = 20
)

// splitProxySpecs 把「一行一个」的粘贴内容拆成地址列表，
// 兼容 Windows/Unix 换行、# 注释与首尾空白。
func splitProxySpecs(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	out := []string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// ---------- 读取 ----------

// handleWBProxyPool 代理池的增删查。
//
//	GET    /api/workbuddy/proxies                 列出池子（含探测状态与占用）
//	POST   /api/workbuddy/proxies  {"specs":"..."} 批量添加（一行一个，支持 # 注释）
//	DELETE /api/workbuddy/proxies?id=3             删除
func (s *Server) handleWBProxyPool(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list, err := s.st.ListProxies()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if list == nil {
			list = []store.WBProxyEntry{}
		}
		// 口令不原样出网：地址留着（面板要显示 host:port），user:pass 换成 ****。
		for i := range list {
			list[i].Spec = relay.MaskProxyForLog(list[i].Spec)
		}
		// 顺带告诉前端「池子是否可用」，省得它自己判断可用集合是否为空。
		avail, _ := s.st.AvailableProxies()
		writeJSON(w, http.StatusOK, map[string]any{
			"proxies":   list,
			"available": len(avail),
		})

	case http.MethodPost:
		var req struct {
			Specs string `json:"specs"` // 一行一个代理，兼容粘贴一整段
			Spec  string `json:"spec"`  // 单个添加
			Label string `json:"label"`
		}
		if err := decodeBody(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
			return
		}
		lines := append(splitProxySpecs(req.Specs), req.Spec)
		added, dup, bad := 0, 0, []string{}
		for _, line := range lines {
			spec := strings.TrimSpace(line)
			if spec == "" {
				continue
			}
			if err := relay.ValidateProxySpec(spec); err != nil {
				bad = append(bad, spec+"（"+err.Error()+"）")
				continue
			}
			_, created, err := s.st.AddProxy(relay.ProxySpec(spec), req.Label)
			if err != nil {
				bad = append(bad, spec+"（"+err.Error()+"）")
				continue
			}
			if created {
				added++
			} else {
				dup++
			}
		}
		if added == 0 && dup == 0 && len(bad) > 0 {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "没有可用的代理地址："+strings.Join(bad, "；"))
			return
		}
		// 这里刻意不自动探活：批量粘贴几十条时，逐个同步探测会让请求挂住十几秒，
		// 而健康状态 5 分钟内的巡检循环自然会补上（面板也有「探活」按钮可立刻看）。
		writeJSON(w, http.StatusOK, map[string]any{
			"added":      added,
			"duplicated": dup,
			"rejected":   bad,
		})

	case http.MethodDelete:
		id, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("id")), 10, 64)
		if err != nil || id <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid_request_error", "缺少合法的 id")
			return
		}
		if err := s.st.DeleteProxy(id); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "invalid_request_error", "只支持 GET/POST/DELETE")
	}
}

// handleWBProxyPoolProbe 手动探测池内代理（面板按钮）。
//
//	POST /api/workbuddy/proxies/probe  {"id":3}   id 为空表示全部
func (s *Server) handleWBProxyPoolProbe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID int64 `json:"id"`
	}
	_ = decodeBody(r, &req)
	results := s.probeProxies(req.ID)
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// handleWBProxyPoolToggle 启停池内代理。
//
//	POST /api/workbuddy/proxies/toggle  {"id":3,"on":false}
func (s *Server) handleWBProxyPoolToggle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID int64 `json:"id"`
		On bool  `json:"on"`
	}
	if err := decodeBody(r, &req); err != nil || req.ID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "需要合法的 id 与 on")
		return
	}
	if err := s.st.SetProxyEnabled(req.ID, req.On); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "on": req.On})
}

// ---------- 探测 ----------

// wbProxyProbeResult 是一条探测结果（面板列表里显示延迟与错误）。
type wbProxyProbeResult struct {
	ID        int64  `json:"id"`
	Spec      string `json:"spec"`
	Label     string `json:"label"`
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// probeProxies 探测指定代理（id<=0 表示全部），返回逐条结果并落库健康状态。
//
// 两个刻意的设计：
//   - 停用的代理不探（除了被 id 点名）：探它没有意义，还会把「已停用」
//     覆盖成「隔离中」，让人以为系统在反复重试一个关掉的线路；
//   - 并发探测：每个代理最坏要等满超时（12 秒），串行探 50 条就是 10 分钟，
//     巡检会永远追着尾巴跑。限流到 8 路并发，总耗时取决于最慢的那几个。
func (s *Server) probeProxies(id int64) []wbProxyProbeResult {
	list, err := s.st.ListProxies()
	if err != nil {
		return nil
	}
	targets := make([]store.WBProxyEntry, 0, len(list))
	for _, e := range list {
		if id > 0 {
			if e.ID != id {
				continue
			}
		} else if !e.Enabled {
			continue // 整池巡检时跳过停用的线路
		}
		targets = append(targets, e)
	}

	type job struct {
		entry store.WBProxyEntry
		probe relay.EgressProbe
	}
	jobs := make(chan store.WBProxyEntry, len(targets))
	results := make(chan job, len(targets))
	workers := 8
	if len(targets) < workers {
		workers = len(targets)
	}
	for i := 0; i < workers; i++ {
		go func() {
			for e := range jobs {
				results <- job{entry: e, probe: relay.ProbeProxy(context.Background(), e.Spec)}
			}
		}()
	}
	for _, e := range targets {
		jobs <- e
	}
	close(jobs)

	out := make([]wbProxyProbeResult, 0, len(targets))
	for i := 0; i < len(targets); i++ {
		j := <-results
		// 探测失败会把代理推进隔离期；手动探测失败同理——状态必须落到库里，
		// 否则面板显示「不通」而自动分配还在用它。
		_ = s.st.MarkProxyResult(j.entry.ID, j.probe.OK, time.Now())
		out = append(out, wbProxyProbeResult{
			ID:        j.entry.ID,
			Spec:      relay.MaskProxyForLog(j.entry.Spec),
			Label:     j.entry.Label,
			OK:        j.probe.OK,
			LatencyMS: j.probe.LatencyMS,
			Error:     j.probe.Error,
		})
	}
	return out
}

// probeAllProxies 探活整个池子（后台用）。
func (s *Server) probeAllProxies() {
	for _, res := range s.probeProxies(0) {
		if !res.OK {
			log.Printf("WARN: [proxy-pool] 代理 %s 探测失败：%s", relay.MaskProxyForLog(res.Spec), res.Error)
		}
	}
}

// ---------- 自动分配 ----------

// wbPickProxy 从池子里挑一个「健康且占用最少」的代理，只挑不写。
//
// 导入新账号时要用：先把出口定下来，后面的「拉模型目录 / 查积分」才走得通，
// 等渠道落库后再把选择写进 Meta（见 importWBCredential）。
func (s *Server) wbPickProxy() (store.WBProxyEntry, bool) {
	avail, err := s.st.AvailableProxies()
	if err != nil || len(avail) == 0 {
		return store.WBProxyEntry{}, false
	}
	return s.wbFirstUnderCap(avail)
}

// wbFirstUnderCap 从候选代理里挑第一个还没超过「单代理账号上限」的。
//
// cap <= 0 表示不限（与旧行为一致）；否则跳过 Assigned >= cap 的代理，
// 让分配在达到上限后流向别的出口，而不是把号继续堆在同一台盒子上。
// 若所有候选都已满，返回 ok=false，调用方据此保持现状或留直连。
func (s *Server) wbFirstUnderCap(avail []store.WBProxyEntry) (store.WBProxyEntry, bool) {
	cap := s.wbProxyMaxAccounts
	for _, e := range avail {
		if cap > 0 && e.Assigned >= cap {
			continue
		}
		return e, true
	}
	return store.WBProxyEntry{}, false
}

// wbAssignProxy 给账号分配一个池内代理，返回代理地址与池条目 ID。
//
// 只在账号「没有代理」或「代理已不可用」时调用；已配了可用代理的账号不会被
// 强行换出口（频繁换出口本身就是异常特征）。
func (s *Server) wbAssignProxy(p store.Provider) (spec string, poolID int64, ok bool) {
	// 强制直连的渠道不分配代理（用户显式选择，系统不擅自改）。
	if strings.TrimSpace(p.Meta["proxy_mode"]) == "direct" {
		return "", 0, false
	}
	cur := strings.TrimSpace(p.Meta["proxy"])
	if cur != "" && s.wbProxyUsable(cur) {
		return "", 0, false // 已有可用代理，不折腾
	}
	avail, err := s.st.AvailableProxies()
	if err != nil || len(avail) == 0 {
		return "", 0, false // 池子空/全灭：保持现状（直连或旧代理）
	}
	pick, ok := s.wbFirstUnderCap(avail) // 跳过已达上限的出口，避免重新堆成小同源群
	if !ok {
		return "", 0, false // 池子空/全灭/全满：保持现状（直连或旧代理）
	}
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		m["proxy"] = pick.Spec
		if pick.ID > 0 {
			m["proxy_pool_id"] = strconv.FormatInt(pick.ID, 10)
		}
	}); err != nil {
		log.Printf("WARN: [proxy-pool] 渠道「%s」写入代理失败：%v", p.Name, err)
		return "", 0, false
	}
	_ = s.st.BumpProxyAssigned(pick.ID, 1)
	return pick.Spec, pick.ID, true
}

// wbProxyUsable 判断代理串当前是否可用：必须在池里、启用、探测通、未隔离。
func (s *Server) wbProxyUsable(spec string) bool {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return false
	}
	list, err := s.st.ListProxies()
	if err != nil {
		return false
	}
	for _, e := range list {
		if e.Spec == spec {
			return e.Available()
		}
	}
	// 不在池里：手工填的代理，不拦着用（用户显式填的，尊重他的选择）。
	return true
}

// wbReleaseProxy 解除账号对池内代理的占用（删除账号、改用直连时调用）。
func (s *Server) wbReleaseProxy(p store.Provider) {
	raw := strings.TrimSpace(p.Meta["proxy_pool_id"])
	if raw == "" {
		return
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return
	}
	_ = s.st.BumpProxyAssigned(id, -1)
}

// handleWBAssignProxy 手动触发一次重新分配（面板「换一个出口」按钮）。
//
//	POST /api/providers/{id}/wb-proxy-assign
func (s *Server) handleWBAssignProxy(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持代理分配")
		return
	}
	// 先释放旧占用，再挑新的：否则「换出口」会让旧代理的计数一直虚高。
	s.wbReleaseProxy(p)
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		delete(m, "proxy")
		delete(m, "proxy_pool_id")
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	spec, _, ok := s.wbAssignProxy(p)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "direct",
			"message": "代理池里没有可用代理，该账号保持直连",
		})
		return
	}
	s.wbLogActivity(p, store.WBActProxy, true, "", "",
		"出口代理改为 "+relay.MaskProxyForLog(spec)+"（代理池自动分配）", 0, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"proxy":  relay.MaskProxyForLog(spec),
		"host":   relay.ProxyHost(spec),
	})
}

// ---------- 后台巡检 ----------

// wbProxyPoolLoop 定期探活 + 迁移。
//
// 间隔 5 分钟。两件事分开做：
//  1. 探活：把隔离期已到的代理再试一次（失败则继续退避）；
//  2. 迁移：账号当前用的代理已经不可用（被隔离 / 停用 / 被删）时，给它换一个。
func (s *Server) wbProxyPoolLoop(ctx context.Context) {
	// 启动后先等一会儿，别和开服自检抢带宽。
	select {
	case <-time.After(2 * time.Minute):
	case <-ctx.Done():
		return
	}
	for {
		s.probeAllProxies()
		s.wbProxyReconcile()
		select {
		case <-time.After(wbProxyPoolInterval):
		case <-ctx.Done():
			return
		}
	}
}

// wbProxyReconcile 把「代理已不可用」的账号迁到健康代理。
//
// 只迁系统分配过的账号（Meta 里有 proxy_pool_id）：用户手工填的代理由他自己负责，
// 系统不擅自改——这是「自动」与「替人做主」之间的界线。
func (s *Server) wbProxyReconcile() {
	avail, err := s.st.AvailableProxies()
	if err != nil {
		return
	}
	poolByID := map[int64]store.WBProxyEntry{}
	poolBySpec := map[string]store.WBProxyEntry{}
	all, _ := s.st.ListProxies()
	for _, e := range all {
		poolByID[e.ID] = e
		poolBySpec[e.Spec] = e
	}

	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	moved := 0
	for _, p := range list {
		if p.Kind != store.KindWorkBuddy || moved >= wbProxyReassignMax {
			continue
		}
		cur := strings.TrimSpace(p.Meta["proxy"])
		poolID, _ := strconv.ParseInt(strings.TrimSpace(p.Meta["proxy_pool_id"]), 10, 64)

		needMove := false
		switch {
		case cur == "" && poolID == 0:
			// 没有代理也没分配过：池子非空就发一个（新导入的号走这条）。
			// 但用户明确要求强制直连的渠道，绝不自动分配。
			if strings.TrimSpace(p.Meta["proxy_mode"]) == "direct" {
				continue
			}
			if len(avail) > 0 {
				if spec, _, ok := s.wbAssignProxy(p); ok {
					s.wbLogActivity(p, store.WBActProxy, true, "", "",
						"出口代理自动分配 "+relay.MaskProxyForLog(spec), 0, "")
					moved++
				}
			}
			continue
		case cur == "":
			// 分配过但现在没有代理地址：条目被改坏了，补一个。
			needMove = true
		default:
			// 有代理：只有当它是「池内分配且已不可用」时才动。
			if poolID == 0 {
				continue // 手工填的，不碰
			}
			if e, ok := poolByID[poolID]; ok {
				needMove = !e.Available()
			} else if e, ok := poolBySpec[cur]; ok {
				needMove = !e.Available()
			} else {
				needMove = true // 代理已从池中删除
			}
		}
		if !needMove {
			continue
		}
		if len(avail) == 0 {
			continue // 没有备胎，先留着旧的（总比裸奔好）
		}
		old := cur
		// 换出口：先释放旧占用，再挑占用最少的健康代理。
		s.wbReleaseProxy(p)
		_ = s.wbPatchMeta(p, func(m map[string]string) {
			delete(m, "proxy")
			delete(m, "proxy_pool_id")
		})
		spec, _, ok := s.wbAssignProxy(p)
		if !ok {
			continue
		}
		moved++
		why := "代理不可用"
		if old != "" {
			why = "原出口 " + relay.MaskProxyForLog(old) + " 不可用"
		}
		s.wbLogActivity(p, store.WBActProxy, true, "", "",
			why+"，已切换到 "+relay.MaskProxyForLog(spec), 0, "")
	}
}

// wbNoteProxyFailure 供心跳等路径调用：这次失败是代理问题时，隔离该代理并迁移账号。
//
// 判据是错误里带代理握手失败的痕迹（proxyconnect / socks connect）。
// 普通 401/403 不走这里——那是账号或令牌的问题，换代理没用。
func (s *Server) wbNoteProxyFailure(p store.Provider, err error) {
	if !relay.IsProxyError(err) {
		return
	}
	cur := strings.TrimSpace(p.Meta["proxy"])
	if cur == "" {
		return
	}
	poolID, _ := strconv.ParseInt(strings.TrimSpace(p.Meta["proxy_pool_id"]), 10, 64)
	if poolID > 0 {
		// 立即隔离，避免下一轮又把流量送去这个死代理。
		_ = s.st.MarkProxyResult(poolID, false, time.Now())
	}
	s.wbLogActivity(p, store.WBActProxy, false, "", "",
		"出口 "+relay.MaskProxyForLog(cur)+" 连接失败："+wbErrorText(err), 0, "")
	log.Printf("WARN: [proxy-pool] 渠道「%s」出口 %s 连接失败，已隔离并准备迁移",
		p.Name, relay.MaskProxyForLog(cur))
	// 马上换一个，别等下一个巡检周期。
	s.wbProxyReconcile()
}
