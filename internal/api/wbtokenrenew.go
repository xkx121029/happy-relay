package api

import (
	"context"
	"fmt"
	"log"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// WorkBuddy 令牌自动续期。
//
// 官方 refresh token 是轮换（rotate）式的：每次换发会作废旧 token，而且长期
// 不使用的凭据可能被服务端回收。原来的逻辑只在「请求临期 5 分钟」或「已经
// 撞了 401」时才刷新——渠道一旦闲置，refresh token 就可能悄悄作废，等下次
// 真要用时已经救不回来，只能人工重新走网页 CLI 授权。
//
// 这里改为定期主动换发，让凭据一直活着、一直轮换；再把「确定性作废」的渠道
// 熔断标记出来（只提示一次），避免每个后台任务每轮都拿废令牌撞 401 刷屏。
// 用户在面板重新授权成功后标记会自动清除，续期随即恢复。

const (
	// wbTokenRenewDefaultHours 是「检查」间隔（不是「刷新」间隔）：每轮只挑出真正
	// 需要续期的渠道去刷，绝大多数轮次一个请求都不发。access token 实测寿命 28 天
	// （JWT exp-iat），6 小时检查一次足够在提前量窗口内命中。
	wbTokenRenewDefaultHours = 6
	// wbTokenRenewLeadDays 是主动续期的提前量：剩余寿命不足这么多天才刷。
	// 上游刷新是轮换式的，每刷一次就把同一账号在别处（官方桌面端 / 手机 / 别的
	// 工具）持有的 refresh token 顶掉，双方互踢会触发上游的 reuse 撤销、整条链报废。
	// 所以宁可晚刷：28 天的令牌在第 23 天刷，把 rotate 频率压到「一月一次」，
	// 而不是原来的「一天两次」。refresh token 自身寿命 30 天，7 天余量足够重试。
	wbTokenRenewLeadDays    = 5
	wbTokenRenewTimeout     = 30 * time.Second
	wbTokenRenewStaggerMin  = 8 * time.Second
	wbTokenRenewStaggerRand = 33 // 8~40 秒随机错峰
	// wbTokenRenewRetryDelays 是单轮内的短退避档位（不含首次尝试）。
	// 一次失败多半是上游抖动 / 出口代理掉线，等下一轮（6 小时）代价太大：
	// 若上游其实已经 rotate、只是响应丢了，下一轮拿旧值去刷必然 invalid_grant。
	wbTokenRenewRetryTimes = 2
)

// wbTokenRenewInterval 支持用环境变量 WB_TOKEN_RENEW_HOURS 调整检查间隔（1~168 小时）。
func wbTokenRenewInterval() time.Duration {
	h := wbTokenRenewDefaultHours
	if v := strings.TrimSpace(os.Getenv("WB_TOKEN_RENEW_HOURS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 168 {
			h = n
		}
	}
	return time.Duration(h) * time.Hour
}

// wbTokenRenewLead 是续期提前量，支持 WB_TOKEN_RENEW_LEAD_DAYS（1~90 天）覆盖。
func wbTokenRenewLead() time.Duration {
	days := wbTokenRenewLeadDays
	if v := strings.TrimSpace(os.Getenv("WB_TOKEN_RENEW_LEAD_DAYS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 90 {
			days = n
		}
	}
	return time.Duration(days) * 24 * time.Hour
}

// wbTokenRenewDue 判断这一轮要不要给该渠道续期：
//   - 没有 expires_at（老数据 / 上游没下发）：刷一次把寿命补上；
//   - 剩余寿命 ≤ 提前量：刷；
//   - 其余一律跳过——重启进程不再等于「把全部号强刷一遍」。
func wbTokenRenewDue(p store.Provider, lead time.Duration) bool {
	raw := strings.TrimSpace(p.Meta["expires_at"])
	if raw == "" {
		return true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return true
	}
	return time.Until(time.Unix(n, 0)) <= lead
}

// wbTokenRemainDays 仅用于日志：令牌还剩几天。
func wbTokenRemainDays(p store.Provider) int {
	n, err := strconv.ParseInt(strings.TrimSpace(p.Meta["expires_at"]), 10, 64)
	if err != nil || n <= 0 {
		return -1
	}
	return int(time.Until(time.Unix(n, 0)).Hours() / 24)
}

// wbTokenRenewLoop 启动后稍等再跑第一轮，别和启动自检 / 首轮签到抢跑。
// 第一轮同样只刷「真正临期」的渠道：频繁部署重启不该变成频繁 rotate。
func (s *Server) wbTokenRenewLoop(ctx context.Context) {
	select {
	case <-time.After(3 * time.Minute):
	case <-ctx.Done():
		return
	}
	for {
		s.wbRenewTokens(ctx)
		select {
		case <-time.After(wbTokenRenewInterval()):
		case <-ctx.Done():
			return
		}
	}
}

// wbRenewTokens 串行、错峰地给「需要续期」的 workbuddy 渠道换发一次令牌。
// 换发本身会经 WBEnsureToken 落库（含轮换后的新 refresh token）。
func (s *Server) wbRenewTokens(ctx context.Context) {
	list, err := s.st.ListProviders()
	if err != nil {
		log.Printf("WARN: [workbuddy] 令牌自动续期读取渠道失败：%v", err)
		return
	}
	lead := wbTokenRenewLead()
	first := true
	done := 0
	for _, p := range list {
		if ctx.Err() != nil {
			return
		}
		if p.Kind != store.KindWorkBuddy || !p.Enabled || p.Meta["access_token"] == "" {
			continue
		}
		// 已作废的等用户重新授权，不再重复撞墙。
		if p.Meta[relay.MetaWBAuthInvalid] == "1" {
			continue
		}
		// 关键：不临期就完全不碰。以前这里是无条件 force 刷新，等于每 12 小时
		// 把所有号的 refresh token 轮换一遍，还把每次重启变成一个额外的轮次。
		if !wbTokenRenewDue(p, lead) {
			continue
		}
		// 一批账号踩同一秒发刷新请求是最典型的机器特征，随机错峰摊开。
		if !first {
			d := wbTokenRenewStaggerMin + time.Duration(rand.Intn(wbTokenRenewStaggerRand))*time.Second
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return
			}
		}
		first = false
		remain := wbTokenRemainDays(p)
		err := s.wbRenewOne(ctx, p)
		switch {
		case err == nil:
			s.wbMarkTokenHealthy(p)
			done++
			log.Printf("[workbuddy] 渠道「%s」令牌已续期（续期前剩余 %d 天）", p.Name, remain)
		case relay.WBIsRefreshRevoked(err):
			// 确定性作废：标记熔断 + 只在这一刻推一次告警。
			s.wbMarkTokenInvalid(p, err)
		default:
			// 网络抖动 / 5xx：不标记，下轮自动重试。
			log.Printf("WARN: [workbuddy] 渠道「%s」令牌续期失败（下轮重试）：%v", p.Name, err)
		}
	}
	if done > 0 {
		log.Printf("[workbuddy] 本轮自动续期完成：%d 个渠道换发成功", done)
	}
}

// wbRenewOne 刷新单个渠道，失败按短退避重试；每次重试前重读渠道拿最新快照
// （别的路径可能已经刷好了，别拿旧 refresh token 做二次轮换）。
func (s *Server) wbRenewOne(ctx context.Context, p store.Provider) error {
	var last error
	for attempt := 0; attempt <= wbTokenRenewRetryTimes; attempt++ {
		if attempt > 0 {
			d := time.Duration(attempt) * 30 * time.Second // 30s、60s
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return ctx.Err()
			}
			if fresh, err := s.st.GetProvider(p.ID); err == nil {
				p = fresh
			}
		}
		renewCtx, cancel := context.WithTimeout(ctx, wbTokenRenewTimeout)
		_, err := relay.WBEnsureToken(renewCtx, s.st, p, true)
		cancel()
		if err == nil {
			return nil
		}
		last = err
		// 确定性作废不做无谓重试。
		if relay.WBIsRefreshRevoked(err) {
			return err
		}
	}
	return last
}

// wbSetTokenMeta 基于「最新读出的渠道」改 Meta 再整体回写，避免拿旧快照覆盖
// 期间别人刚写的令牌 / 配置。SaveProvider 的 Meta 语义是整体替换，必须重读。
func (s *Server) wbSetTokenMeta(p store.Provider, patch map[string]string, remove ...string) {
	cur, err := s.st.GetProvider(p.ID)
	if err != nil {
		return
	}
	if cur.Meta == nil {
		cur.Meta = map[string]string{}
	}
	for k, v := range patch {
		cur.Meta[k] = v
	}
	for _, k := range remove {
		delete(cur.Meta, k)
	}
	if _, err := s.st.SaveProvider(cur); err != nil {
		log.Printf("WARN: [workbuddy] 渠道「%s」保存令牌状态失败：%v", p.Name, err)
	}
}

// wbMarkTokenInvalid 打作废标记并推送一次性告警。重复的作废不再播报。
func (s *Server) wbMarkTokenInvalid(p store.Provider, err error) {
	// 用最新读出的渠道判断（调用方手里可能是几秒前的快照），避免并发路径
	// 把同一次作废播报两遍。
	if cur, gerr := s.st.GetProvider(p.ID); gerr == nil && cur.Meta[relay.MetaWBAuthInvalid] == "1" {
		return
	}
	why := err.Error()
	s.wbSetTokenMeta(p, map[string]string{
		relay.MetaWBAuthInvalid:    "1",
		relay.MetaWBAuthInvalidAt:  time.Now().Format(time.RFC3339),
		relay.MetaWBAuthInvalidWhy: why,
	})
	log.Printf("WARN: [workbuddy] 渠道「%s」refresh token 已作废，停止自动续期，需在面板重新完成网页 CLI 授权：%s", p.Name, why)
	s.sendDirectAlert("WorkBuddy 渠道授权失效",
		fmt.Sprintf("渠道「%s」的 refresh token 已被服务端作废，已停止自动续期以免继续撞 401。"+
			"请在渠道面板重新完成网页 CLI 授权；授权成功后自动续期会自动恢复。原因：%s", p.Name, why))
}

// wbMarkTokenHealthy 重新授权成功后清标记（wbAuthPoll 也会清，这里是兜底）。
// 正常续期成功不额外写盘——WBEnsureToken 内部已经落过库了。
func (s *Server) wbMarkTokenHealthy(p store.Provider) {
	if p.Meta[relay.MetaWBAuthInvalid] != "1" {
		return
	}
	s.wbSetTokenMeta(p, nil,
		relay.MetaWBAuthInvalid, relay.MetaWBAuthInvalidAt, relay.MetaWBAuthInvalidWhy)
	log.Printf("[workbuddy] 渠道「%s」授权已恢复，自动续期重新启用", p.Name)
}

// wbInvalidLogEvery 是失效渠道重复告警的节流窗口。
const wbInvalidLogEvery = time.Hour

var (
	wbInvalidLogMu sync.Mutex
	wbInvalidLogAt = map[int64]time.Time{}
)

// wbShouldLog 给「已判定授权失效」渠道的重复告警做节流：这类渠道在用户重新
// 授权前，签到 / 积分 / 心跳 / 旅行每一轮都会失败一次，4 个号 × 每 10 分钟
// 能把日志刷满，真正有用的信息全被埋掉。正常渠道一律放行。
func wbShouldLog(p store.Provider) bool {
	if p.Meta[relay.MetaWBAuthInvalid] != "1" {
		return true
	}
	wbInvalidLogMu.Lock()
	defer wbInvalidLogMu.Unlock()
	now := time.Now()
	if last, ok := wbInvalidLogAt[p.ID]; ok && now.Sub(last) < wbInvalidLogEvery {
		return false
	}
	wbInvalidLogAt[p.ID] = now
	return true
}
