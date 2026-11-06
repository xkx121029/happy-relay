package api

import (
	"context"
	"log"
	"math/rand"
	"net/http"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// WorkBuddy 模型库自动更新。
//
// 官方目录会不定期上新模型，而原来只有「渠道授权成功」或手动点「拉取模型」
// 才会写 catalog_models —— 聚合建模弹窗里就永远选不到新条目。
// 这里定时逐渠道重拉官方目录并 upsert 进模型库（只增/更新，不删手工登记的条目，
// 也绝不自动建对外模型），另外提供一个「立即刷新」入口给面板按钮用。
//
// 逐渠道而不是「拉一次同步给所有号」：不同账号可见的官方模型确实有差异
// （线上 space-bunny 只有 6/7 个渠道有），统一同步会给账号挂上它不能调的模型。

const (
	wbCatalogRefreshTimeout = 45 * time.Second
	wbCatalogStaggerMin     = 10 * time.Second
	wbCatalogStaggerRand    = 31 // 10~40 秒随机错峰
)

// wbCatalogRefreshLoop 每轮重读设置：面板改了开关/间隔无需重启即可生效。
func (s *Server) wbCatalogRefreshLoop(ctx context.Context) {
	// 启动后稍等，别和自检、首轮签到、令牌续期抢跑。
	select {
	case <-time.After(5 * time.Minute):
	case <-ctx.Done():
		return
	}
	for {
		o := s.options()
		if o.WBCatalogAuto {
			ok, failed, changed := s.wbRefreshAllCatalogs(ctx, true)
			log.Printf("[workbuddy] 模型库自动更新完成：成功 %d 个渠道、失败 %d 个，新增/更新 %d 条",
				ok, failed, changed)
		}
		interval := time.Duration(o.WBCatalogIntervalH) * time.Hour
		if interval < time.Hour {
			interval = time.Hour
		}
		select {
		case <-time.After(interval):
		case <-ctx.Done():
			return
		}
	}
}

// wbCatalogTargets 挑出要刷新的渠道：启用、已授权、且未被判定为凭据作废的 WB 渠道。
// 作废渠道继续拉只会撞 401 刷屏（令牌自动续期里已有同一套熔断标记）。
func wbCatalogTargets(provs []store.Provider) []store.Provider {
	out := make([]store.Provider, 0, len(provs))
	for _, p := range provs {
		if p.Kind != store.KindWorkBuddy || !p.Enabled {
			continue
		}
		if p.Meta["access_token"] == "" || p.Meta[relay.MetaWBAuthInvalid] == "1" {
			continue
		}
		out = append(out, p)
	}
	return out
}

// wbRefreshAllCatalogs 逐渠道刷新模型库，返回 (成功渠道数, 失败渠道数, 新增/更新条数)。
// stagger=true 用于后台定时（账号之间错峰，避免一批号同一秒打上游）；
// 面板「立即刷新」传 false，让用户不用等几分钟。
// 单个渠道失败不影响其它渠道，下一轮自动重试。
func (s *Server) wbRefreshAllCatalogs(ctx context.Context, stagger bool) (int, int, int) {
	provs, err := s.st.ListProviders()
	if err != nil {
		log.Printf("WARN: [workbuddy] 模型库自动更新读取渠道失败：%v", err)
		return 0, 0, 0
	}
	targets := wbCatalogTargets(provs)
	ok, failed, changed := 0, 0, 0
	first := true
	for _, p := range targets {
		if ctx.Err() != nil {
			return ok, failed, changed
		}
		if stagger && !first {
			d := wbCatalogStaggerMin + time.Duration(rand.Intn(wbCatalogStaggerRand))*time.Second
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return ok, failed, changed
			}
		}
		first = false

		// 拉目录要用有效令牌：顺手走一次临期续期（会落库轮换后的新令牌），
		// 再拿最新 access_token 去请求，避免目录接口因令牌临期而整轮失败。
		if acc, e := relay.WBEnsureToken(ctx, s.st, p, false); e == nil {
			if p.Meta == nil {
				p.Meta = map[string]string{}
			}
			p.Meta["access_token"] = acc.AccessToken
		}
		realm := relay.WBResolveRealm(p.Meta["realm"], p.Meta["domain"])
		oneCtx, cancel := context.WithTimeout(ctx, wbCatalogRefreshTimeout)
		n, e := s.wbImportModelsCtx(oneCtx, p, realm)
		cancel()
		if e != nil {
			failed++
			log.Printf("WARN: [workbuddy] 渠道「%s」模型库自动更新失败：%v", p.Name, e)
			continue
		}
		ok++
		changed += n
	}
	return ok, failed, changed
}

// handleWBCatalogRefresh 面板「刷新模型库」按钮：立即重拉全部 WorkBuddy 渠道目录。
func (s *Server) handleWBCatalogRefresh(w http.ResponseWriter, r *http.Request) {
	ok, failed, changed := s.wbRefreshAllCatalogs(r.Context(), false)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "providers": ok, "failed": failed, "changed": changed,
	})
}
