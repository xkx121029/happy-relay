package api

// wbgrowth.go — 「成长计划」任务奖励自动领取（新手任务/领小猫）。
//
// 触发点：
//  1. 新账号凭据导入成功后异步跑一次（wbcred.go 钩子）——核心场景；
//  2. 每 6 小时兜底扫一轮（任务随账号使用陆续完成，领取幂等，多跑无害）；
//  3. 面板手动按钮（POST /api/workbuddy/accounts/{id}/growth）。
//
// 首领任务「领取一只 Buddy」领奖即保底送小猫——新账号导入后自动到手。

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/notify"
	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbGrowthOnboard 单账号：收全部可领任务奖励 + 查小猫 + 落 Meta + 流水/播报。
func (s *Server) wbGrowthOnboard(p store.Provider) error {
	if p.Meta[relay.MetaGrowthOff] == "1" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	acc, err := relay.WBEnsureToken(ctx, s.st, p, false)
	if err != nil {
		if wbShouldLog(p) {
			log.Printf("WARN: [workbuddy] 渠道「%s」成长计划令牌不可用：%v", p.Name, err)
		}
		_ = s.wbPatchMeta(p, func(m map[string]string) {
			m[relay.MetaGrowthLastAt] = time.Now().Format(time.RFC3339)
			m[relay.MetaGrowthLastMsg] = relay.TruncateText("令牌不可用："+err.Error(), 120)
		})
		return err
	}
	claimed, totalCredit, pending, err := relay.WBGrowthClaimAll(ctx, acc)
	// 上游 401：令牌被服务端作废/轮换（JWT exp 仍有效）→ 强制刷新一次重试。
	if err != nil && relay.WBIsUnauthorized(err) && acc.RefreshToken != "" {
		if fresh, ferr := relay.WBEnsureToken(ctx, s.st, p, true); ferr == nil && fresh.AccessToken != acc.AccessToken {
			acc = fresh
			claimed, totalCredit, pending, err = relay.WBGrowthClaimAll(ctx, acc)
		} else if ferr != nil {
			err = ferr
		}
	}
	if err != nil {
		if strings.Contains(err.Error(), "404") {
			s.wbMarkGrowthOff(p, err.Error())
			return err
		}
		log.Printf("WARN: [workbuddy] 渠道「%s」成长计划任务领取失败：%v", p.Name, err)
		_ = s.wbPatchMeta(p, func(m map[string]string) {
			m[relay.MetaGrowthLastAt] = time.Now().Format(time.RFC3339)
			m[relay.MetaGrowthLastMsg] = relay.TruncateText("领取失败："+err.Error(), 120)
		})
		return err
	}

	// 查小猫（新领的首领任务奖励里可能刚发的）。
	buddyName, buddyRarity, _ := relay.WBGrowthBuddy(ctx, acc)

	s.wbPatchMeta(p, func(m map[string]string) {
		if buddyName != "" {
			m[relay.MetaGrowthBuddyName] = buddyName
			m[relay.MetaGrowthBuddyRarity] = buddyRarity
		}
		if len(claimed) > 0 {
			total, _ := strconv.Atoi(m[relay.MetaGrowthClaimed])
			m[relay.MetaGrowthClaimed] = strconv.Itoa(total + len(claimed))
		}
		m[relay.MetaGrowthLastAt] = time.Now().Format(time.RFC3339)
		switch {
		case len(claimed) > 0:
			m[relay.MetaGrowthLastMsg] = fmt.Sprintf("领取 %d 个任务奖励，共 %.0f 积分", len(claimed), totalCredit)
		case pending > 0:
			// 实测：这些任务的奖励领取被服务端以「task not completed」拒绝——
			// WB 只认客户端内的真实操作（接受任务→做动作→领奖励），API 流量不计数。
			m[relay.MetaGrowthLastMsg] = fmt.Sprintf("%d 个任务需在 WorkBuddy 客户端完成并领取（服务端不认 API 流量）", pending)
		default:
			m[relay.MetaGrowthLastMsg] = "任务奖励都已领过"
		}
	})

	if len(claimed) == 0 {
		return nil // 没新进的账，不打扰
	}

	// 流水 + 播报（v2 卡片：瓦片带任务数/积分，有猫带猫名）。
	detail := fmt.Sprintf("领取 %d 个成长任务奖励，共 %.0f 积分", len(claimed), totalCredit)
	lines := []string{detail}
	for _, t := range claimed {
		lines = append(lines, fmt.Sprintf("· %s — +%.0f 积分", t.Title, t.RewardCredit))
	}
	if buddyName != "" {
		lines = append(lines, fmt.Sprintf("🐱 当前小猫：%s（%s）", buddyName, buddyRarity))
	}
	s.wbLogActivity(p, store.WBActGrowth, true, "", detail, "", 0, "")
	s.pushLevelInfo("ok", "【Happy Relay】🧧 成长任务奖励到账", lines, []notify.Stat{
		{Name: "领取任务", Value: fmt.Sprintf("%d 个", len(claimed))},
		{Name: "到账积分", Value: fmt.Sprintf("%.0f", totalCredit)},
	}, nil)
	log.Printf("[workbuddy] 渠道「%s」%s", p.Name, detail)
	return nil
}

// wbGrowthLoop 每 6 小时兜底扫一轮：任务随账号使用陆续完成（对话次数、
// 模板数量这类渐进任务），领取幂等，多跑无害。
func (s *Server) wbGrowthLoop(ctx context.Context) {
	select {
	case <-time.After(2 * time.Minute):
	case <-ctx.Done():
		return
	}
	for {
		s.wbGrowthSweepAll()
		select {
		case <-time.After(6 * time.Hour):
		case <-ctx.Done():
			return
		}
	}
}

// wbGrowthSweepAll 全账号扫一轮成长任务（有令牌、未标记关闭的都跑）。
func (s *Server) wbGrowthSweepAll() {
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	for _, p := range list {
		if p.Kind != store.KindWorkBuddy || !p.Enabled || p.Meta["access_token"] == "" {
			continue
		}
		if p.Meta[relay.MetaGrowthOff] == "1" || relay.WBIsRestricted(p) {
			continue
		}
		_ = s.wbGrowthOnboard(p)
	}
}

// wbMarkGrowthOff 把「该账号上游没有成长计划」落到 Meta，之后自动扫直接跳过。
func (s *Server) wbMarkGrowthOff(p store.Provider, why string) {
	if p.Meta[relay.MetaGrowthOff] == "1" {
		return
	}
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[relay.MetaGrowthOff] = "1"
		m[relay.MetaGrowthOffWhy] = relay.TruncateText(why, 200)
	})
	log.Printf("[workbuddy] 渠道「%s」上游没有成长计划（%s），已停止任务领取", p.Name, why)
}

// handleWBGrowth 手动触发（面板按钮）：POST /api/workbuddy/accounts/{id}/growth
func (s *Server) handleWBGrowth(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持成长计划")
		return
	}
	if p.Meta["access_token"] == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "该渠道还未完成网页 CLI 授权")
		return
	}
	// 手动触发给一次翻身机会：清掉「无活动」标记重试。
	if p.Meta[relay.MetaGrowthOff] == "1" {
		_ = s.wbPatchMeta(p, func(m map[string]string) {
			delete(m, relay.MetaGrowthOff)
			delete(m, relay.MetaGrowthOffWhy)
		})
	}
	if err := s.wbGrowthOnboard(p); err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	fresh, err := s.st.GetProvider(p.ID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"buddy_name":   fresh.Meta[relay.MetaGrowthBuddyName],
		"buddy_rarity": fresh.Meta[relay.MetaGrowthBuddyRarity],
		"claimed":      fresh.Meta[relay.MetaGrowthClaimed],
		"last_msg":     fresh.Meta[relay.MetaGrowthLastMsg],
	})
}
