package api

// 设备码登录的「后台完成器」。
//
// 背景：前端弹窗里的轮询只活在弹窗开着的时候——用户关弹窗、切页面、
// 浏览器刷新，授权就没人收了（2026-12-05 minimax「读不到授权」事故）。
// start 成功后这里起一个 goroutine 按平台 interval 继续轮询上游，
// 直到换到凭据（写 Meta）或设备码过期。前端 poll 与它并发是安全的：
// AccountLoginStore 内部已做并发兜底（completed 补收）。

import (
	"context"
	"log"
	"time"

	"happy-relay/internal/relay"
)

// startLoginCompleter 启动后台完成器（device 模式专用，SMS 需要用户输码不适用）。
func (s *Server) startLoginCompleter(providerID int64, intervalSec int) {
	if intervalSec <= 0 || intervalSec > 15 {
		intervalSec = 3
	}
	deadline := s.accountLogin.ExpiresAt(providerID)
	if deadline.IsZero() {
		deadline = time.Now().Add(10 * time.Minute)
	}
	sleep := time.Duration(intervalSec) * time.Second
	go func() {
		time.Sleep(sleep)
		for {
			if time.Now().After(deadline.Add(30 * time.Second)) {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			res, err := s.accountLogin.AccountLoginPoll(ctx, providerID, "")
			cancel()
			if err == nil {
				if p, gerr := s.st.GetProvider(providerID); gerr == nil {
					if ferr := s.finishAccountLogin(p, res); ferr != nil {
						log.Printf("[account] 后台登录完成但写库失败 provider=%d：%v", providerID, ferr)
						return
					}
					log.Printf("[account] 后台完成登录 provider=%d（前端可能已关闭）", providerID)
				}
				return
			}
			if relay.IsPending(err) {
				time.Sleep(sleep)
				continue
			}
			// 会话过期 / 永久错误：结束（重新 start 会再起新完成器）。
			return
		}
	}()
}
