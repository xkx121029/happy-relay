package api

import (
	"context"
	"log"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// AutoGLM 令牌自动续期。
//
// 官方 refresh token 是轮换式的：每次换发都会作废旧 token，长期不用又可能被回收。
// 渠道闲置时如果不主动换，refresh token 会悄悄失效，等真要调用时只能重新收验证码。
// 这里每天主动换发一次，让凭据一直活着、一直轮换。
const (
	autoClawRenewInterval = 12 * time.Hour
	autoClawRenewTimeout  = 30 * time.Second
)

// autoClawRenewLoop 启动后稍等再跑，避开启动自检。
func (s *Server) autoClawRenewLoop(ctx context.Context) {
	select {
	case <-time.After(4 * time.Minute):
	case <-ctx.Done():
		return
	}
	for {
		s.autoClawRenewAll(ctx)
		select {
		case <-time.After(autoClawRenewInterval):
		case <-ctx.Done():
			return
		}
	}
}

// autoClawRenewAll 串行给每个已登录的 AutoGLM 渠道换发一次令牌。
func (s *Server) autoClawRenewAll(ctx context.Context) {
	list, err := s.st.ListProviders()
	if err != nil {
		log.Printf("WARN: [autoclaw] 续期读取渠道失败：%v", err)
		return
	}
	for _, p := range list {
		if ctx.Err() != nil {
			return
		}
		if p.Kind != store.KindAutoClaw || !p.Enabled {
			continue
		}
		refresh := strings.TrimSpace(p.Meta[relay.MetaACRefreshToken])
		if refresh == "" {
			continue
		}
		// 错峰：每个渠道之间停几秒，避免同一出口连续打上游。
		select {
		case <-time.After(3 * time.Second):
		case <-ctx.Done():
			return
		}
		reqCtx, cancel := context.WithTimeout(ctx, autoClawRenewTimeout)
		tk, err := relay.AutoClawRefresh(reqCtx, refresh, p.Meta[relay.MetaACDeviceID])
		cancel()
		if err != nil {
			log.Printf("WARN: [autoclaw] 渠道「%s」令牌续期失败：%v", p.Name, err)
			continue
		}
		if tk.AccessToken == "" {
			continue
		}
		if err := s.wbPatchMeta(p, func(m map[string]string) {
			m[relay.MetaACAccessToken] = tk.AccessToken
			if tk.RefreshToken != "" {
				m[relay.MetaACRefreshToken] = tk.RefreshToken
			}
			if !tk.ExpiresAt.IsZero() {
				m[relay.MetaACExpiresAt] = tk.ExpiresAt.Format(time.RFC3339)
			}
		}); err != nil {
			log.Printf("WARN: [autoclaw] 渠道「%s」令牌落库失败：%v", p.Name, err)
			continue
		}
		log.Printf("[autoclaw] 渠道「%s」令牌已自动续期", p.Name)
	}
}
