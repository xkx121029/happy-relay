package api

// wbtravel.go — 「派猫猫旅行」自动化调度。
//
// 玩法与状态机见 relay/wbtravel.go 顶部注释。调度要点：
//   - 每 30 分钟巡检一轮：旅行随机 1~4 小时，30 分钟粒度意味着归来后最多 30 分钟
//     就能领到奖励、领完立刻派出下一趟，一天能跑满每日上限；
//   - 幂等由服务端状态保证（arrived→领、traveling→跳过、idle→派），轮询重复执行无害；
//   - 端点 404（账号域没有该活动）→ 标记 travel_off 永久跳过，不每天撞墙；
//   - 领到积分 → 活动流水 + 飞书播报（信息类，受勿扰时段约束）。

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbTravelLoop 每 30 分钟巡检一轮猫猫旅行。启动后先等 4 分钟，
// 错开自检、签到、心跳的启动高峰。
func (s *Server) wbTravelLoop(ctx context.Context) {
	select {
	case <-time.After(90 * time.Second):
	case <-ctx.Done():
		return
	}
	for {
		s.wbTravelAll()
		select {
		case <-time.After(30 * time.Minute):
		case <-ctx.Done():
			return
		}
	}
}

// wbTravelAll 扫全表执行一轮旅行巡检，账号间带短错峰（3~10 秒即可：
// 旅行是低频轻请求，但同一秒齐刷刷查状态也是不必要的机器特征）。
func (s *Server) wbTravelAll() {
	list, err := s.st.ListProviders()
	if err != nil {
		return
	}
	first := true
	for _, p := range list {
		if p.Kind != store.KindWorkBuddy || !p.Enabled || p.Meta["access_token"] == "" {
			continue
		}
		// 上游没有该活动 / 账号被封 → 跳过（与签到同款守卫）。
		if p.Meta[relay.MetaTravelOff] == "1" {
			continue
		}
		if relay.WBIsRestricted(p) {
			continue
		}
		if !first {
			if !wbStaggerSleep(context.Background(), time.Duration(3+rand.Intn(8))*time.Second) {
				return
			}
		}
		first = false
		s.wbTravelRound(p)
	}
}

// wbTravelRound 单渠道一轮：确保令牌 → 状态机 → 落 Meta → 流水/播报。
func (s *Server) wbTravelRound(p store.Provider) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	acc, err := relay.WBEnsureToken(ctx, s.st, p, false)
	if err != nil {
		if wbShouldLog(p) {
			log.Printf("WARN: [workbuddy] 渠道「%s」猫猫旅行令牌不可用：%v", p.Name, err)
		}
		s.wbTravelMarkState(p, "error", err.Error())
		return
	}
	action, credit, st, err := relay.WBTravelRound(ctx, acc)
	// 上游 401：令牌被服务端作废/轮换（JWT exp 仍有效）→ 强制刷新一次重试。
	if err != nil && relay.WBIsUnauthorized(err) && acc.RefreshToken != "" {
		if fresh, ferr := relay.WBEnsureToken(ctx, s.st, p, true); ferr == nil && fresh.AccessToken != acc.AccessToken {
			acc = fresh
			action, credit, st, err = relay.WBTravelRound(ctx, acc)
		} else if ferr != nil {
			err = ferr
		}
	}
	if err != nil {
		// 404 / 空数据 = 该账号域没有这个活动（国际版常见），认一次就永久跳过。
		if strings.Contains(err.Error(), "404") || errors.Is(err, relay.ErrTravelUnavailable) {
			s.wbMarkTravelOff(p, err.Error())
			return
		}
		// 403 no active buddy = 还没领小猫（新账号没做新手任务）：
		// 先自动跑一遍成长任务领取（first_buddy 完成后即到手），有猫就立刻派出。
		if strings.Contains(err.Error(), "no active buddy") {
			log.Printf("[workbuddy] 渠道「%s」还没有小猫，自动先领成长任务", p.Name)
			_ = s.wbGrowthOnboard(p)
			if name, _, berr := relay.WBGrowthBuddy(ctx, acc); berr == nil && name != "" {
				log.Printf("[workbuddy] 渠道「%s」已获得小猫「%s」，重试派出", p.Name, name)
				action, credit, st, err = relay.WBTravelRound(ctx, acc)
			} else {
				// 小猫还没到手（新手任务「新建任务并对话」需真实使用后才算完成）：
				// 挂待领猫状态，账号真实使用后会由成长计划自动补领。
				s.wbTravelMarkState(p, "no_buddy", "还没领小猫——完成新手任务（新建任务并发起对话）后自动获得")
				return
			}
		}
		if err != nil {
			log.Printf("WARN: [workbuddy] 渠道「%s」猫猫旅行巡检失败：%v", p.Name, err)
			s.wbTravelMarkState(p, "error", err.Error())
			return
		}
	}
	switch {
	case action == "claim":
		s.wbPatchMeta(p, func(m map[string]string) {
			total, _ := strconv.Atoi(m[relay.MetaTravelTotal])
			m[relay.MetaTravelTotal] = strconv.Itoa(total + 1)
			m[relay.MetaTravelCredit] = strconv.FormatFloat(credit, 'f', -1, 64)
			m[relay.MetaTravelState] = "claimed"
			m[relay.MetaTravelLastAt] = time.Now().Format(time.RFC3339)
			m[relay.MetaTravelLastMsg] = fmt.Sprintf("领取 %.0f 积分", credit)
			wbTravelMetaArrive(m, st)
		})
		detail := "猫猫旅行归来"
		if credit > 0 {
			detail = fmt.Sprintf("猫猫旅行归来，领取 %.0f 积分", credit)
		}
		s.wbLogActivity(p, store.WBActTravel, true, "", detail, "", 0, "")
		s.pushLevelInfo("ok", "【Happy Relay】🐱 猫猫旅行归来",
			[]string{fmt.Sprintf("· %s — %s", p.Name, detail)}, nil, nil)
		log.Printf("[workbuddy] 渠道「%s」猫猫旅行归来（领取 %.0f 积分）", p.Name, credit)
	case strings.HasPrefix(action, "depart"):
		msg := strings.TrimPrefix(action, "depart")
		if msg != "" {
			msg = strings.TrimPrefix(msg, ":") + " 出发"
		} else {
			msg = "已派出"
		}
		s.wbTravelMarkTraveling(p, st, msg)
		s.wbLogActivity(p, store.WBActTravel, true, "", "猫猫已派出"+msg, "", 0, "")
		log.Printf("[workbuddy] 渠道「%s」猫猫已派出（%s）", p.Name, msg)
	case action == "traveling":
		s.wbTravelMarkTraveling(p, st, "在途")
	case action == "limit":
		s.wbTravelMarkState(p, "limit", "今日已领满")
	default:
		s.wbTravelMarkState(p, action, "")
	}
}

// wbTravelMetaArrive 把到达时间/地点写进 meta（在途时面板算剩余时间用）。
func wbTravelMetaArrive(m map[string]string, st relay.WBTravelStatus) {
	if st.ArriveAt > 0 {
		m[relay.MetaTravelArriveAt] = strconv.FormatInt(st.ArriveAt, 10)
	}
	if st.LocationName != "" {
		m[relay.MetaTravelLocation] = st.LocationName
	}
}

// wbTravelMarkTraveling 记录在途状态 + 到达时间/地点。
func (s *Server) wbTravelMarkTraveling(p store.Provider, st relay.WBTravelStatus, msg string) {
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[relay.MetaTravelState] = "traveling"
		m[relay.MetaTravelLastAt] = time.Now().Format(time.RFC3339)
		if msg != "" {
			m[relay.MetaTravelLastMsg] = relay.TruncateText(msg, 120)
		}
		wbTravelMetaArrive(m, st)
	})
}

// wbTravelMarkState 记录最近一次巡检状态（读改写，避免污染渠道缓存）。
func (s *Server) wbTravelMarkState(p store.Provider, state, msg string) {
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[relay.MetaTravelState] = state
		m[relay.MetaTravelLastAt] = time.Now().Format(time.RFC3339)
		if msg != "" {
			m[relay.MetaTravelLastMsg] = relay.TruncateText(msg, 120)
		}
	})
}

// wbMarkTravelOff 把「该账号上游没有旅行活动」落到 Meta，之后自动巡检直接跳过。
func (s *Server) wbMarkTravelOff(p store.Provider, why string) {
	if p.Meta[relay.MetaTravelOff] == "1" {
		return
	}
	_ = s.wbPatchMeta(p, func(m map[string]string) {
		m[relay.MetaTravelOff] = "1"
		m[relay.MetaTravelOffWhy] = relay.TruncateText(why, 200)
	})
	log.Printf("[workbuddy] 渠道「%s」上游没有旅行活动（%s），已停止猫猫旅行巡检", p.Name, why)
}

// handleWBTravel 手动触发猫猫旅行（面板按钮）：
//
//	POST /api/workbuddy/accounts/{id}/travel   body {"action":"depart"|"claim"|"round"}
//
// depart = 立即派出（到达先顺手领奖）；claim = 只领取；round = 跑一轮标准状态机。
// 手动触发给 travel_off 一次翻身机会（活动可能后来才上线），成功后标记自动清除。
func (s *Server) handleWBTravel(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.GetProvider(pathID(r))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if p.Kind != store.KindWorkBuddy {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "仅 workbuddy 渠道支持猫猫旅行")
		return
	}
	if p.Meta["access_token"] == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "该渠道还未完成网页 CLI 授权")
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	_ = decodeBody(r, &body)
	action := body.Action
	if action == "" {
		action = "round"
	}
	// 手动触发 = 给一次翻身机会：清掉「无活动」标记重试。
	if p.Meta[relay.MetaTravelOff] == "1" {
		_ = s.wbPatchMeta(p, func(m map[string]string) {
			delete(m, relay.MetaTravelOff)
			delete(m, relay.MetaTravelOffWhy)
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	acc, err := relay.WBEnsureToken(ctx, s.st, p, false)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", "令牌不可用："+err.Error())
		return
	}

	var credit float64
	var st relay.WBTravelStatus
	switch action {
	case "depart":
		credit, st, err = relay.WBTravelManualDepart(ctx, acc)
	case "claim":
		st, err = relay.WBTravelGetStatus(ctx, acc)
		if err == nil {
			if st.State != "arrived" {
				writeErr(w, http.StatusBadRequest, "invalid_request_error",
					"猫猫还没回来（当前状态："+st.State+"），到点后自动巡检会领取")
				return
			}
			credit, err = relay.WBTravelClaim(ctx, acc)
			if err == nil {
				if st2, e := relay.WBTravelGetStatus(ctx, acc); e == nil {
					st = st2
				}
			}
		}
	default: // round
		var act string
		act, credit, st, err = relay.WBTravelRound(ctx, acc)
		action = act
	}
	if err != nil {
		if strings.Contains(err.Error(), "404") || errors.Is(err, relay.ErrTravelUnavailable) {
			s.wbMarkTravelOff(p, err.Error())
			writeErr(w, http.StatusBadGateway, "upstream_error", "该账号上游没有旅行活动（已标记跳过）")
			return
		}
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}

	// 落 Meta：状态、到达时间、地点、领取入账。
	now := time.Now().Format(time.RFC3339)
	switch action {
	case "claim":
		s.wbPatchMeta(p, func(m map[string]string) {
			total, _ := strconv.Atoi(m[relay.MetaTravelTotal])
			m[relay.MetaTravelTotal] = strconv.Itoa(total + 1)
			m[relay.MetaTravelCredit] = strconv.FormatFloat(credit, 'f', -1, 64)
			m[relay.MetaTravelState] = "claimed"
			m[relay.MetaTravelLastAt] = now
			m[relay.MetaTravelLastMsg] = fmt.Sprintf("领取 %.0f 积分", credit)
			wbTravelMetaArrive(m, st)
		})
		detail := "猫猫旅行归来"
		if credit > 0 {
			detail = fmt.Sprintf("猫猫旅行归来，领取 %.0f 积分", credit)
		}
		s.wbLogActivity(p, store.WBActTravel, true, "", detail, "", 0, "")
		s.pushLevelInfo("ok", "【Happy Relay】🐱 猫猫旅行归来",
			[]string{fmt.Sprintf("· %s — %s", p.Name, detail)}, nil, nil)
	case "depart":
		fallthrough
	default:
		if st.State == "traveling" || st.State == "" {
			s.wbTravelMarkTraveling(p, st, "手动派出")
		} else {
			s.wbTravelMarkState(p, st.State, "手动巡检")
		}
		s.wbLogActivity(p, store.WBActTravel, true, "", "手动操作："+"派出", "", 0, "")
	}
	resp := map[string]any{
		"ok":     true,
		"action": action,
		"state":  st.State,
	}
	if credit > 0 {
		resp["credit"] = credit
	}
	if st.ArriveAt > 0 {
		resp["arrive_at"] = st.ArriveAt
		resp["remain_sec"] = st.ArriveAt - time.Now().Unix()
	}
	if st.LocationName != "" {
		resp["location"] = st.LocationName
	}
	writeJSON(w, http.StatusOK, resp)
}
