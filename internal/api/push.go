package api

// push.go — 飞书推送增强：模型级熔断播报、WB 积分预警、签到汇总播报、
// 勿扰时段、新错误类型播报。
//
// 设计要点：
//   - 信息类推送（熔断播报/签到汇总/新错误）走 pushInfo，受勿扰时段约束；
//     失败告警与积分预警走 sendDirectAlert/notifyAlert（alert.go），不受勿扰约束——
//     半夜坏渠道比半夜的日报重要。
//   - 状态全部放内存（Server.pushMu 保护）：重启后熔断快照重建会补发一条「已屏蔽」，
//     无伤大雅；错误签名集合清空也只是重启后可能多一条新错误播报。
//   - 一切推送仅在通知通道已配置时生效，没通道时静默返回，绝不影响主流程。

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/notify"
	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// ---------- 勿扰时段 ----------

// notifyQuietNow 判断当前是否处于勿扰时段（notify_quiet_start / notify_quiet_end，
// 格式 HH:MM）。留空不启用；start > end 视为跨零点窗口（如 23:00 → 07:30）。
// 解析失败视为未启用，宁可多推一条也不静默吞掉告警。
func (s *Server) notifyQuietNow() bool {
	return quietNow(
		s.st.GetSetting(SettingNotifyQuietStart, ""),
		s.st.GetSetting(SettingNotifyQuietEnd, ""),
		time.Now(),
	)
}

// quietNow 是 notifyQuietNow 的纯函数实现，便于单测。
func quietNow(start, end string, now time.Time) bool {
	start, end = strings.TrimSpace(start), strings.TrimSpace(end)
	if start == "" || end == "" {
		return false
	}
	sm, ok1 := parseHM(start)
	em, ok2 := parseHM(end)
	if !ok1 || !ok2 {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if sm <= em {
		return cur >= sm && cur < em
	}
	return cur >= sm || cur < em // 跨零点
}

// parseHM 解析 "HH:MM" 为当日分钟数；非法格式返回 ok=false。
func parseHM(s string) (int, bool) {
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// pushInfo 推送一条信息类通知（非告警）：受勿扰时段约束，走默认会话。
// 通知未启用、通道为空或处于勿扰时段时静默返回。
func (s *Server) pushInfo(title string, lines []string, actions []notifyAction) {
	s.pushLevelInfo("", title, lines, nil, actions)
}

// pushLevelInfo / pushLevelAlert 是带语义级别的推送变体（Level 决定卡片头颜色）。
func (s *Server) pushLevelInfo(level, title string, lines []string, stats []notify.Stat, actions []notifyAction) {
	if !s.alertEnabled() || s.notifyQuietNow() {
		return
	}
	n := s.notifier()
	if n.Empty() {
		return
	}
	n.Send(notify.Message{Title: title, Lines: lines, Stats: stats, Actions: toNotifyActions(actions), URL: s.panelURL(), Level: level})
}

// sendLevelAlert 与 sendDirectAlert 相同，但带语义级别。
func (s *Server) sendLevelAlert(level, title, detail string) {
	if !s.alertEnabled() {
		return
	}
	n := s.alertNotifier()
	if n.Empty() {
		return
	}
	n.Send(notify.Message{
		Title:   title,
		Lines:   splitLines(detail),
		URL:     s.panelURL(),
		Actions: s.alertActions(),
		Level:   level,
	})
}

// notifyAction 是 push 层的按钮描述（解耦 notify 包，方便单测）。
type notifyAction struct{ Text, URL string }

func toNotifyActions(as []notifyAction) []notify.Action {
	out := make([]notify.Action, 0, len(as))
	for _, a := range as {
		out = append(out, notify.Action{Text: a.Text, URL: a.URL})
	}
	return out
}

// ---------- 新错误类型播报 ----------

// errSeenMax 是错误签名集合的容量上限；超过后淘汰最早记录的签名，
// 防止长期运行内存无界增长（签名通常是「渠道+错误首行」，量级有限）。
const errSeenMax = 512

// noteNewError 判断该错误是否是第一次出现（签名 = scope + 错误详情首行）。
// 返回 true 表示是新签名（调用方应立刻播报），并把签名登记进集合。
func (s *Server) noteNewError(scope, detail string) bool {
	first := detail
	if i := strings.IndexAny(first, "\n\r"); i >= 0 {
		first = first[:i]
	}
	first = strings.TrimSpace(first)
	if first == "" {
		return false
	}
	sig := scope + "|" + first
	if len(sig) > 200 {
		sig = sig[:200]
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	if s.errSeen == nil {
		s.errSeen = map[string]struct{}{}
	}
	if _, ok := s.errSeen[sig]; ok {
		return false
	}
	s.errSeen[sig] = struct{}{}
	s.errSeenKeys = append(s.errSeenKeys, sig)
	if len(s.errSeenKeys) > errSeenMax {
		oldest := s.errSeenKeys[0]
		s.errSeenKeys = s.errSeenKeys[1:]
		delete(s.errSeen, oldest)
	}
	return true
}

// ---------- 模型级熔断播报 ----------

// notifyModelBreakLoop 每分钟对比一次引擎的模型级熔断快照，
// 新增 → 推「模型已自动屏蔽」（告警会话，不受勿扰约束）；消失 → 推「熔断恢复」（信息类，受勿扰约束）。
func (s *Server) notifyModelBreakLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.notifyModelBreakDiff()
		}
	}
}

// notifyModelBreakDiff 执行一次快照差分并推送变化。
func (s *Server) notifyModelBreakDiff() {
	cur := s.eng.ModelHealth()
	if len(cur) == 0 && len(s.mbKnown) == 0 {
		return // 常态：两边都空，直接返回，不碰锁
	}
	names := map[int64]string{}
	if ps, err := s.st.ListProviders(); err == nil {
		for _, p := range ps {
			names[p.ID] = p.Name
		}
	}
	now := map[string]relay.ModelBlockView{}
	for _, v := range cur {
		now[modelBreakKey(v.ProviderID, v.Upstream)] = v
	}

	s.pushMu.Lock()
	prev := s.mbKnown
	s.mbKnown = now
	s.pushMu.Unlock()

	// 新增：模型被自动屏蔽 → 立刻知道（告警会话）。
	for k, v := range now {
		if _, ok := prev[k]; ok {
			continue
		}
		prov := names[v.ProviderID]
		if prov == "" {
			prov = fmt.Sprintf("渠道#%d", v.ProviderID)
		}
		s.sendLevelAlert("error", "【Happy Relay】⛔ 模型已自动屏蔽",
			fmt.Sprintf("渠道「%s」的上游模型 %s 连续报错，已在冷却期（约 %d 分钟）内跳过。\n最后错误：%s",
				prov, v.Upstream, (v.RemainSec+59)/60, oneLine(v.LastError)))
	}
	// 消失：冷却到期恢复 → 信息类推送（受勿扰约束）。
	for k, v := range prev {
		if _, ok := now[k]; ok {
			continue
		}
		prov := names[v.ProviderID]
		if prov == "" {
			prov = fmt.Sprintf("渠道#%d", v.ProviderID)
		}
		s.pushLevelInfo("ok", "【Happy Relay】✅ 模型熔断恢复",
			[]string{fmt.Sprintf("渠道「%s」的上游模型 %s 冷却结束，重新参与调度。", prov, v.Upstream)}, nil, nil)
	}
}

func modelBreakKey(pid int64, upstream string) string {
	return strconv.FormatInt(pid, 10) + "\x00" + upstream
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\n\r"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}

// ---------- WB 积分预警 ----------

// wbCreditAlertCheck 在积分快照刷新后检查各账号余量，跌破 20%/10%/5% 时各推一次预警。
// 档位状态放内存：积分回升到 20% 以上自动归零，回落后再次跌破会重新提醒（充值提醒语义）。
func (s *Server) wbCreditAlertCheck(entries map[int64]wbCreditEntry) {
	// 先在锁外算出要推的内容，锁内只做状态比对与更新。
	type hit struct {
		name string
		text string
		tier int
		id   int64
	}
	var hits []hit
	for _, e := range entries {
		if !e.OK || e.Size <= 0 {
			continue
		}
		pct := e.Remain * 100 / e.Size
		tier := 0
		switch {
		case pct < 5:
			tier = 3
		case pct < 10:
			tier = 2
		case pct < 20:
			tier = 1
		}
		name := e.Name
		if e.Nickname != "" {
			name += "（" + e.Nickname + "）"
		}
		s.pushMu.Lock()
		last := s.creditTier[e.ProviderID]
		if s.creditTier == nil {
			s.creditTier = map[int64]int{}
		}
		s.creditTier[e.ProviderID] = tier
		s.pushMu.Unlock()
		if tier == 0 {
			continue // 回升归零，静默重置状态
		}
		if tier > last {
			hits = append(hits, hit{id: e.ProviderID, name: name, tier: tier,
				text: fmt.Sprintf("· %s 余量 %d/%d（%d%%）", name, e.Remain, e.Size, pct)})
		}
	}
	if len(hits) == 0 {
		return
	}
	var lines []string
	for _, h := range hits {
		switch h.tier {
		case 3:
			lines = append(lines, "🔴 即将耗尽 "+h.text)
		case 2:
			lines = append(lines, "🟠 低于一成 "+h.text)
		default:
			lines = append(lines, "🟡 低于两成 "+h.text)
		}
	}
	s.sendLevelAlert("warn", "【Happy Relay】💰 WB 积分预警",
		strings.Join(lines, "\n")+"\n\n积分耗尽的账号会被余额感知选路沉底，请及时充值或换号。")
}

// ---------- 签到结果每日汇总 ----------

// checkinSummaryHour 是签到汇总的推送时刻（本地时间，整点后第 35 分触发一次）。
// 放上午 9:35：签到循环凌晨就跑完了，这个点所有账号都已有终态（签上/失败/跳过）。
const checkinSummaryHour = 9

// notifyCheckinSummaryLoop 每天上午推一次签到汇总（WB + TRAE 全账号状态）。
func (s *Server) notifyCheckinSummaryLoop(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now()
			if now.Hour() != checkinSummaryHour || now.Minute() < 35 {
				continue
			}
			day := now.Format("2006-01-02")
			if s.st.GetSetting(SettingCheckinSummaryLastDay, "") == day {
				continue
			}
			if err := s.st.SetSetting(SettingCheckinSummaryLastDay, day); err != nil {
				log.Printf("[checkin-report] 记录推送日期失败: %v", err)
				continue
			}
			s.pushCheckinSummary(day)
		}
	}
}

// SettingCheckinSummaryLastDay 签到汇总的日期去重戳。
const SettingCheckinSummaryLastDay = "checkin_summary_last_day"

// pushCheckinSummary 汇总两类签到账号的今日状态并推送。
func (s *Server) pushCheckinSummary(day string) {
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	today := relay.WBToday()
	var wbLines, traeLines []string
	wbOK, wbBad := 0, 0
	traeOK, traeBad := 0, 0
	for _, p := range list {
		switch p.Kind {
		case store.KindWorkBuddy:
			if !p.Enabled || p.Meta["access_token"] == "" {
				continue
			}
			status := "❌ 未签"
			switch {
			case p.Meta["last_checkin"] == today:
				status = "✅ 已签"
				wbOK++
			case relay.WBIsRestricted(p):
				status = "⛔ 账号受限"
				wbBad++
			case p.Meta[relay.MetaCheckinOff] == "1":
				status = "⏸ 无签到活动"
			default:
				wbBad++
			}
			wbLines = append(wbLines, fmt.Sprintf("· %s — %s", p.Name, status))
		case store.KindTrae:
			if !p.Enabled || strings.TrimSpace(p.Meta[MetaTraeToken]) == "" {
				continue
			}
			status := "❌ 未签"
			switch {
			case p.Meta["last_checkin"] == today:
				status = "✅ 已签"
				traeOK++
			case strings.TrimSpace(p.Meta[MetaTraeTokenDeadAt]) != "":
				status = "🔑 token 失效"
				traeBad++
			case p.Meta[MetaTraeCheckinOff] == "1":
				status = "⏸ 无签到活动"
			default:
				// 限流退避中的账号标注出来，别让人以为它死了。
				if rl := strings.TrimSpace(p.Meta[MetaTraeRateLimitedAt]); rl != "" {
					if t, err := time.Parse(time.RFC3339, rl); err == nil && time.Since(t) < 24*time.Hour {
						status = "⏳ 限流退避中"
						break
					}
				}
				traeBad++
			}
			traeLines = append(traeLines, fmt.Sprintf("· %s — %s", p.Name, status))
		}
	}
	if len(wbLines) == 0 && len(traeLines) == 0 {
		return // 一个签到账号都没有，别天天推空报告
	}
	var stats []notify.Stat
	if len(wbLines) > 0 {
		c := "green"
		if wbBad > 0 {
			c = "orange"
		}
		stats = append(stats, notify.Stat{Name: "WB 签到", Value: fmt.Sprintf("✅ %d / ❌ %d", wbOK, wbBad), Color: c})
	}
	if len(traeLines) > 0 {
		c := "green"
		if traeBad > 0 {
			c = "orange"
		}
		stats = append(stats, notify.Stat{Name: "TRAE 签到", Value: fmt.Sprintf("✅ %d / ❌ %d", traeOK, traeBad), Color: c})
	}
	var lines []string
	if len(wbLines) > 0 {
		lines = append(lines, "▎WorkBuddy")
		lines = append(lines, wbLines...)
	}
	if len(traeLines) > 0 {
		lines = append(lines, "", "▎TRAE")
		lines = append(lines, traeLines...)
	}
	if wbBad+traeBad == 0 {
		lines = append(lines, "", "全部签上，美滋滋。")
	} else {
		lines = append(lines, "", "未签的账号会在下个签到轮（30 分钟间隔）自动补签。")
	}
	level := "ok"
	if wbBad+traeBad > 0 {
		level = "warn"
	}
	s.pushLevelInfo(level, fmt.Sprintf("【Happy Relay】📋 签到汇总（%s）", day), lines, stats, nil)
}
