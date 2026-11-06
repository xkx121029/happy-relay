package api

import (
	"context"
	"fmt"
	"log"
	"math/rand"
	"os"
	"strconv"
	"strings"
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
	// wbTokenRenewDefaultHours 是默认续期间隔。官方 access token 寿命通常按天计，
	// 12 小时主动换发一次足够保住 refresh token 活性，又不至于刷得太勤给上游送风控信号。
	wbTokenRenewDefaultHours = 12
	wbTokenRenewTimeout      = 30 * time.Second
	wbTokenRenewStaggerMin   = 8 * time.Second
	wbTokenRenewStaggerRand  = 33 // 8~40 秒随机错峰
)

// wbTokenRenewInterval 支持用环境变量 WB_TOKEN_RENEW_HOURS 调整（1~168 小时）。
func wbTokenRenewInterval() time.Duration {
	h := wbTokenRenewDefaultHours
	if v := strings.TrimSpace(os.Getenv("WB_TOKEN_RENEW_HOURS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 168 {
			h = n
		}
	}
	return time.Duration(h) * time.Hour
}

// wbTokenRenewLoop 启动后稍等再跑第一轮，别和启动自检 / 首轮签到抢跑。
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

// wbRenewTokens 串行、错峰地给每个健康的 workbuddy 渠道主动换发一次令牌。
// 换发本身会经 WBEnsureToken 落库（含轮换后的新 refresh token）。
func (s *Server) wbRenewTokens(ctx context.Context) {
	list, err := s.st.ListProviders()
	if err != nil {
		log.Printf("WARN: [workbuddy] 令牌自动续期读取渠道失败：%v", err)
		return
	}
	first := true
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
		renewCtx, cancel := context.WithTimeout(ctx, wbTokenRenewTimeout)
		_, err := relay.WBEnsureToken(renewCtx, s.st, p, true)
		cancel()
		switch {
		case err == nil:
			s.wbMarkTokenHealthy(p)
			log.Printf("[workbuddy] 渠道「%s」令牌已自动续期", p.Name)
		case relay.WBIsRefreshRevoked(err):
			// 确定性作废：标记熔断 + 只在这一刻推一次告警。
			s.wbMarkTokenInvalid(p, err)
		default:
			// 网络抖动 / 5xx：不标记，下轮自动重试。
			log.Printf("WARN: [workbuddy] 渠道「%s」令牌自动续期失败（下轮重试）：%v", p.Name, err)
		}
	}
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
	if p.Meta[relay.MetaWBAuthInvalid] == "1" {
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
