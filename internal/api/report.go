package api

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"happy-relay/internal/notify"
)

// StartReport 启动日报循环；由 StartBackground 调用。
func (s *Server) StartReport(ctx context.Context) {
	go s.reportLoop(ctx)
}

// reportLoop 每天在配置的时刻（本地时间）推送一次用量日报。
// 用「日期戳」而不是「距离上次多久」来判定，避免进程重启导致当天重复推送，
// 也避免重启后错过当天的推送。
func (s *Server) reportLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(60 * time.Second):
		}
		o := s.options()
		if !o.ReportEnabled {
			continue
		}
		now := time.Now()
		if now.Hour() != o.ReportHour {
			continue
		}
		// 推送星期过滤：留空=每天；0-6=周日..周六（如 1=每周一）。
		if wd := strings.TrimSpace(s.st.GetSetting(SettingReportWeekday, "")); wd != "" {
			if wd != fmt.Sprint(int(now.Weekday())) {
				continue
			}
		}
		day := now.Format("2006-01-02")
		if s.st.GetSetting(SettingReportLastDay, "") == day {
			continue // 今天已经推过了
		}
		// 通道没配就别占位：空转一分钟毫无意义，还会把「没配通道」误标成「已推送」。
		n := s.notifier()
		if n.Empty() {
			continue
		}
		// 先占位再推送：推送可能耗时数秒，期间下一轮循环不该重复触发。
		if err := s.st.SetSetting(SettingReportLastDay, day); err != nil {
			log.Printf("[report] 记录推送日期失败: %v", err)
			continue
		}
		if sent := s.sendDailyReport(n); sent == 0 {
			// 所有通道都没送成（如飞书配置错、网络断）：清掉占位戳，
			// 本小时内下一轮（60 秒后）自动重试，不再像以前那样静默丢掉一整天的日报。
			_ = s.st.SetSetting(SettingReportLastDay, "")
			log.Printf("[report] 日报推送失败（所有通道均未成功），稍后自动重试")
		}
	}
}

// sendDailyReport 汇总最近 24 小时的数据并推送，返回成功送出的通道数。
// n 由调用方传入（reportLoop 已确认非空）。
func (s *Server) sendDailyReport(n *notify.Notifier) int {
	o := s.options()
	models, err := s.st.ModelStats(1)
	if err != nil {
		log.Printf("[report] 读取模型统计失败: %v", err)
		return 0
	}
	providers, err := s.st.ProviderStats(1)
	if err != nil {
		log.Printf("[report] 读取渠道统计失败: %v", err)
		return 0
	}

	var total, failed int64
	for _, m := range models {
		total += m.Calls
		failed += m.Failed
	}
	stats := []notify.Stat{
		{Name: "调用总数", Value: fmt.Sprintf("%d", total), Color: "blue"},
		{Name: "失败率", Value: fmt.Sprintf("%s（%d 次）", rateText(failed, total), failed), Color: failColor(failed, total)},
		{Name: "统计窗口", Value: time.Now().AddDate(0, 0, -1).Format("01-02") + " ~ " + time.Now().Format("01-02")},
	}
	var lines []string

	// 近 7 天：趋势序列（v2 卡片渲染为图表组件，v1/其他通道退化为迷你柱状图）。
	var trend *notify.Trend
	if days, err := s.st.DailyUsage(7); err == nil && len(days) > 0 {
		trend = &notify.Trend{Title: "近 7 天调用量"}
		var sum, today int64
		for _, d := range days {
			trend.Points = append(trend.Points, notify.TrendPoint{Name: d.Day, Value: d.Calls})
			sum += d.Calls
		}
		today = days[len(days)-1].Calls
		lines = append(lines, "", "▎近 7 天",
			fmt.Sprintf("日均 %d 次 · 今日（进行中）已 %d 次", sum/int64(len(days)), today))
	}

	// Top 模型（最多 5 个），失败非零的标注出来。
	if len(models) > 0 {
		lines = append(lines, "", "▎模型用量 Top")
		for i, m := range models {
			if i >= 5 {
				break
			}
			seg := fmt.Sprintf("%d. %s — %d 次", i+1, m.Model, m.Calls)
			if m.Failed > 0 {
				seg += fmt.Sprintf("，失败 %d 次", m.Failed)
			}
			if m.AvgLatency > 0 {
				seg += fmt.Sprintf("，平均 %.0fms", m.AvgLatency)
			}
			lines = append(lines, seg)
		}
	}

	// 渠道表现：把可用率低于阈值的渠道单列，这是「该换渠道了」的信号。
	if len(providers) > 0 {
		lines = append(lines, "", "▎渠道表现")
		bad := make([]string, 0, 4)
		for i, p := range providers {
			if i >= 5 {
				break
			}
			seg := fmt.Sprintf("· %s — %d 次", p.Provider, p.Calls)
			if p.Failed > 0 {
				seg += fmt.Sprintf("，失败 %d 次（%s）", p.Failed, rateText(p.Failed, p.Calls))
			}
			lines = append(lines, seg)
			if o.ReportFailRate > 0 && p.Calls >= 20 {
				if pct := float64(p.Failed) / float64(p.Calls) * 100; pct >= float64(o.ReportFailRate) {
					bad = append(bad, fmt.Sprintf("· %s 失败率 %s", p.Provider, rateText(p.Failed, p.Calls)))
				}
			}
		}
		if len(bad) > 0 {
			lines = append(lines, "", "⚠️ 异常渠道（超过预警线 "+fmt.Sprintf("%d%%", o.ReportFailRate)+"）")
			lines = append(lines, bad...)
		}
	}

	// 巡检可用率：把「真实调用成功但平台端已经半死」的渠道也带出来。
	if up, err := s.st.ProviderUptime(24); err == nil && len(up) > 0 {
		byID := map[int64]string{}
		if ps, err := s.st.ListProviders(); err == nil {
			for _, p := range ps {
				byID[p.ID] = p.Name
			}
		}
		var segs []string
		for _, u := range up {
			name := byID[u.ProviderID]
			if name == "" || u.Total == 0 {
				continue
			}
			segs = append(segs, fmt.Sprintf("· %s 可用率 %s（%d 次探测）", name, pct(u.Uptime), u.Total))
		}
		if len(segs) > 0 {
			lines = append(lines, "", "▎巡检可用率（近 24 小时）")
			lines = append(lines, segs...)
		}
	}

	// 秘钥到期提醒。
	if o.ReportKeyDays > 0 {
		if expiring, err := s.st.ExpiringAPIKeys(o.ReportKeyDays); err == nil && len(expiring) > 0 {
			lines = append(lines, "", "⚠️ 即将到期的秘钥")
			for _, k := range expiring {
				lines = append(lines, fmt.Sprintf("· %s — 到期 %s", k.Name, k.ExpiresAt))
			}
		}
	}

	// WB 积分快照：今日已用 + 总余量 + 低于两成的账号单列（该充值/换号的信号）。
	// 日报生成时强刷一次而不是用 5 分钟缓存，保证「今日已用」是发报时刻的真实值。
	if credits := s.wbFetchCredits(); len(credits) > 0 {
		var total, usedTotal int64
		var low []string
		nOK := 0
		for _, e := range credits {
			if !e.OK || e.Size <= 0 {
				continue
			}
			nOK++
			total += e.Remain
			usedTotal += e.Used
			if pct := e.Remain * 100 / e.Size; pct < 20 {
				name := e.Name
				if e.Nickname != "" {
					name += "（" + e.Nickname + "）"
				}
				low = append(low, fmt.Sprintf("· %s 余 %d/%d（%d%%），今日已用 %d", name, e.Remain, e.Size, pct, e.Used))
			}
		}
		if nOK > 0 {
			lines = append(lines, "", fmt.Sprintf("▎WB 积分（%d 个账号：余 %d，今日已用 %d）", nOK, total, usedTotal))
			lines = append(lines, low...)
		}
	}

	// 模型级熔断：当前被屏蔽的坏上游（正常时这一节不出现，出现即说明有模型被拉黑）。
	if blocked := s.eng.ModelHealth(); len(blocked) > 0 {
		lines = append(lines, "", fmt.Sprintf("▎熔断屏蔽中的模型（%d 个）", len(blocked)))
		names := map[int64]string{}
		if ps, err := s.st.ListProviders(); err == nil {
			for _, p := range ps {
				names[p.ID] = p.Name
			}
		}
		for i, b := range blocked {
			if i >= 5 {
				lines = append(lines, fmt.Sprintf("…等 %d 个", len(blocked)))
				break
			}
			lines = append(lines, fmt.Sprintf("· %s / %s（剩 %d 分钟）",
				names[b.ProviderID], b.Upstream, (b.RemainSec+59)/60))
		}
	}

	if len(lines) == 0 && len(stats) == 0 {
		return 0
	}
	return n.Send(notify.Message{
		Title: "【Happy Relay】昨日用量日报",
		Lines: lines,
		Stats: stats,
		Trend: trend,
		URL:   s.panelURL(),
	})
}

// rateText 把失败次数折算成百分比文本；分母为 0 时显示「--」。
func rateText(failed, total int64) string {
	if total <= 0 {
		return "--"
	}
	return fmt.Sprintf("%.1f%%", float64(failed)/float64(total)*100)
}

// failColor 给失败率瓦片定语义底色：全绿→零失败，灰→正常，橙→>1%，红→>5%。
func failColor(failed, total int64) string {
	if total <= 0 {
		return "grey"
	}
	if failed == 0 {
		return "green"
	}
	switch rate := float64(failed) / float64(total); {
	case rate > 0.05:
		return "red"
	case rate > 0.01:
		return "orange"
	}
	return "grey"
}

// sparkline 迷你柱状图：逻辑在 notify 包（v1 卡片与文本通道共用），这里留个薄封装。
func sparkline(vals []int64) string { return notify.Sparkline(vals) }
