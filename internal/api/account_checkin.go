package api

import (
	"context"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// 账号类 11 家平台的每日自动签到（统一调度）。
//
// 设计：
//   - 每家平台在 internal/account/channels/<name>/checkin.go 里注册一个 Checkiner，
//     调度层只认注册表，新增平台无需改动本文件（可插拔）。
//   - 一个 loop 每 30 分钟扫一次 kind=account/autoclaw 的渠道，北京时区按天幂等
//     （Meta["checkin_last"]），同一天只签一次；账号之间随机错峰避免机器特征。
//   - 签到状态写回 Meta（不下发明文凭据），并落一条 wb_activity kind=checkin 流水。
//   - TRAE / WorkBuddy 各有独立签到体系（traeCheckinLoop / wbCheckinLoop），不在这里。

const (
	metaCheckinLast   = relay.MetaCheckinLast
	metaCheckinOK     = relay.MetaCheckinOK
	metaCheckinOff    = relay.MetaCheckinOff
	metaCheckinOffWhy = relay.MetaCheckinOffWhy
	metaCheckinPoints = relay.MetaCheckinPoints
	metaCheckinDetail = relay.MetaCheckinDetail
)

func (s *Server) accountCheckinLoop(ctx context.Context) {
	// 启动后先等 3 分钟，避开启动高峰与其它 loop 抢资源。
	select {
	case <-time.After(3 * time.Minute):
	case <-ctx.Done():
		return
	}
	for {
		s.accountCheckinAll(ctx)
		select {
		case <-time.After(30 * time.Minute):
		case <-ctx.Done():
			return
		}
	}
}

// accountCheckinAll 扫全部账号渠道执行当日签到（错峰、幂等）。
func (s *Server) accountCheckinAll(ctx context.Context) {
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	first := true
	for _, p := range list {
		if p.Kind != store.KindAccount && p.Kind != store.KindAutoClaw {
			continue
		}
		if !p.Enabled {
			continue
		}
		ch := strings.TrimSpace(p.Meta[relay.AccountMetaChannel])
		if p.Kind == store.KindAutoClaw {
			ch = "autoclaw"
		}
		if ch == "" {
			continue
		}
		if _, ok := channel.LookupCheckiner(ch); !ok {
			continue // 该平台无签到实现（如千问办公）
		}
		// 用户关了这个号的自动签到（或全局总闸），后台不再碰它。
		// 手动签走 handleAccountCheckin，不经过这里，所以不受影响。
		if s.checkinAutoPaused(p) {
			continue
		}
		if strings.TrimSpace(p.Meta[metaCheckinOff]) == "1" {
			continue
		}
		if strings.TrimSpace(p.Meta[metaCheckinLast]) == relay.WBToday() {
			continue
		}
		// 未登录直接跳过（不记失败，等用户重新授权）。
		if !relay.AccountStateOf(p).LoggedIn {
			continue
		}
		if !first {
			d := time.Duration(5+rand.Intn(26)) * time.Second
			select {
			case <-ctx.Done():
				return
			case <-time.After(d):
			}
		}
		first = false
		status, detail, err := s.accountCheckinOne(ctx, p)
		switch {
		case err != nil:
			log.Printf("WARN: [account-checkin] 渠道「%s」(%s) 签到失败，下轮重试：%v", p.Name, ch, err)
			s.addAccountCheckinActivity(p, false, err.Error())
		case status == "already":
			log.Printf("[account-checkin] 渠道「%s」(%s) 今日已签", p.Name, ch)
		default:
			log.Printf("[account-checkin] 渠道「%s」(%s) 签到成功：%s", p.Name, ch, detail)
		}
	}
}

// accountCheckinOne 对单个渠道执行一次签到并落库，返回 (status, detail, err)。
// status: ok | already | noactivity | nocred。
func (s *Server) accountCheckinOne(ctx context.Context, p store.Provider) (string, string, error) {
	ch := strings.TrimSpace(p.Meta[relay.AccountMetaChannel])
	if p.Kind == store.KindAutoClaw {
		ch = "autoclaw"
	}
	impl, ok := channel.LookupCheckiner(ch)
	if !ok {
		return "", "", fmt.Errorf("%s 没有签到实现", ch)
	}
	// token 临期/过期先换票并落库（与聊天路径同一 prepare 逻辑）。轮换式
	// refresh token（minimax/qoder）必须落库，否则旧票立刻作废；换取失败
	// 不阻断——有的渠道凭据（Cookie）本身就能直接签到。
	relay.AccountPrepare(ctx, s.st, &p)
	if fresh, err := s.st.GetProvider(p.ID); err == nil {
		p = fresh
	}
	acc := relay.AccountFromProvider(p)
	checkCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	res, err := impl.Checkin(checkCtx, acc)
	if err != nil {
		return "", "", err
	}
	detail := res.Detail
	switch res.Status {
	case channel.CheckinNoCred:
		return "nocred", "未登录或凭据缺失", nil
	case channel.CheckinNoActivity:
		// 永久跳过：记 off 标记，后续 loop 不再尝试。
		_ = s.wbPatchMeta(p, func(m map[string]string) {
			m[metaCheckinOff] = "1"
			m[metaCheckinOffWhy] = detail
			m[metaCheckinDetail] = detail
		})
		return "noactivity", detail, nil
	case channel.CheckinAlready:
		_ = s.markAccountCheckin(p, true, 0, detail)
		return "already", detail, nil
	default:
		_ = s.markAccountCheckin(p, false, res.Points, detail)
		s.addAccountCheckinActivity(p, true, "")
		return "ok", detail, nil
	}
}

// markAccountCheckin 落签到日期、累计次数、到账积分与说明。
func (s *Server) markAccountCheckin(p store.Provider, already bool, points float64, detail string) error {
	return s.wbPatchMeta(p, func(m map[string]string) {
		m[metaCheckinLast] = relay.WBToday()
		if !already {
			n, _ := strconv.Atoi(strings.TrimSpace(m[metaCheckinOK]))
			m[metaCheckinOK] = strconv.Itoa(n + 1)
			if points > 0 {
				total, _ := strconv.ParseFloat(strings.TrimSpace(m[metaCheckinPoints]), 64)
				m[metaCheckinPoints] = strconv.FormatFloat(total+points, 'f', 0, 64)
			}
		}
		if detail != "" {
			m[metaCheckinDetail] = detail
		}
		delete(m, metaCheckinOff)
		delete(m, metaCheckinOffWhy)
	})
}

func (s *Server) addAccountCheckinActivity(p store.Provider, ok bool, errText string) {
	if s.st == nil {
		return
	}
	_ = s.st.AddWBActivity(store.WBActivity{
		ProviderID: p.ID,
		Kind:       store.WBActCheckin,
		OK:         ok,
		Reply:      errText,
		At:         time.Now().Format(time.RFC3339),
	})
}

// handleAccountCheckin 手动触发单个渠道签到。
//
//	POST /api/providers/{id}/account/checkin
func (s *Server) handleAccountCheckin(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindAccount && p.Kind != store.KindAutoClaw {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "该渠道不是账号型渠道")
		return
	}
	ch := strings.TrimSpace(p.Meta[relay.AccountMetaChannel])
	if p.Kind == store.KindAutoClaw {
		ch = "autoclaw"
	}
	impl, ok := channel.LookupCheckiner(ch)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", ch+" 没有签到功能（该平台无签到活动）")
		return
	}
	_ = impl
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	status, detail, err := s.accountCheckinOne(ctx, p)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	fresh, _ := s.st.GetProvider(p.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": status,
		"detail": detail,
		"state":  relay.AccountStateOf(fresh),
	})
}
