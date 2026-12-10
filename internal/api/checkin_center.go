package api

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// checkin_center.go —— 签到中心：三套签到体系的统一视图与统一开关。
//
// 背景：签到分三套独立实现——
//   - WorkBuddy（workbuddy.go 的 wbCheckin*）
//   - TRAE（trae.go 的 traeCheckin*）
//   - 账号类渠道（account_checkin.go 的 Checkiner 注册表）
//
// 三套各自调度、各自落 Meta，状态散在三个页面里，「今天到底哪些号没签上」
// 没人说得清。这里只做两件事：
//   - GET  /api/checkin/overview  聚合读取三套状态（只读，不改任何执行逻辑）
//   - POST /api/checkin/auto      设置自动签到开关（单账号 / 全局总闸）
//
// 手动签到仍然走各家的单签端点（/wb-checkin、/trae-checkin、
// /account/checkin）——那三处的副作用（清 off 标记、写流水）已经写好了，
// 没必要在聚合层复制一遍。前端按 kind 分流并发调用即可。

const (
	// SettingCheckinAutoOff 是自动签到总闸：为 "1" 时三套 loop 全部暂停。
	// 停在 Setting 而不是 Meta，是因为它要一次关掉所有账号，逐个写太慢。
	SettingCheckinAutoOff = "checkin_auto_off"
	// MetaCheckinAutoOff 是单账号的自动签到开关：为 "1" 时该号退出自动签到，
	// 手动签不受影响。与「上游没有签到活动」的 checkin_off 是两回事：
	// 后者是事实判定（永久跳过），前者是用户意愿（随时可恢复）。
	MetaCheckinAutoOff = "checkin_auto_off"
)

// checkinItem 是签到中心列表里的一行，三类账号共用同一形状。
type checkinItem struct {
	ProviderID int64   `json:"provider_id"`
	Kind       string  `json:"kind"`     // workbuddy | trae | account | autoclaw
	Platform   string  `json:"platform"` // 平台 ID：workbuddy / trae / channel（loomy、minimax…）
	Name       string  `json:"name"`
	Account    string  `json:"account,omitempty"` // 上游账号名 / 昵称 / 手机号
	Enabled    bool    `json:"enabled"`
	LoggedIn   bool    `json:"logged_in"`
	Supported  bool    `json:"supported"` // 该平台有签到实现
	Today      bool    `json:"today"`     // 今天（北京时区）已签
	Last       string  `json:"last,omitempty"`
	OKCount    int     `json:"ok_count"`          // 累计签到成功次数
	Points     float64 `json:"points,omitempty"`  // 账号渠道累计签到积分
	Credits    int64   `json:"credits,omitempty"` // TRAE 当前积分余额
	Off        bool    `json:"off"`               // 上游没有签到活动（永久跳过）
	OffWhy     string  `json:"off_why,omitempty"`
	Detail     string  `json:"detail,omitempty"` // 最近一次签到说明
	AutoOff    bool    `json:"auto_off"`         // 自动签到已关

	// Status 是给前端直接渲染的状态码：pending / done / off / unlogged /
	// disabled / unsupported。Blocked 是非 pending/done 时的一句话原因。
	Status  string `json:"status"`
	Blocked string `json:"blocked,omitempty"`
}

// finalize 按优先级算出 Status。顺序有讲究：先判「根本签不了」的客观事实
// （无实现 / 无活动 / 未登录 / 停用），最后才轮到今天签没签。
func (it *checkinItem) finalize() {
	switch {
	case !it.Supported:
		it.Status, it.Blocked = "unsupported", "该平台没有签到功能"
	case it.Off:
		it.Status, it.Blocked = "off", it.OffWhy
		if it.Blocked == "" {
			it.Blocked = "上游没有签到活动"
		}
	case !it.LoggedIn:
		it.Status, it.Blocked = "unlogged", "未登录，先完成授权"
	case !it.Enabled:
		it.Status, it.Blocked = "disabled", "渠道已停用"
	case it.Today:
		it.Status = "done"
	default:
		it.Status = "pending"
	}
}

// checkinStatusRank 控制列表排序：最该处理的排最前。
func checkinStatusRank(s string) int {
	switch s {
	case "pending":
		return 0
	case "unlogged":
		return 1
	case "done":
		return 2
	case "off":
		return 3
	default: // disabled / unsupported 垫底
		return 4
	}
}

// checkinAutoPaused 判断自动签到是否被关掉（单账号开关或全局总闸）。
// 三个 loop 共用，别在各自文件里重复实现。
func (s *Server) checkinAutoPaused(p store.Provider) bool {
	if strings.TrimSpace(p.Meta[MetaCheckinAutoOff]) == "1" {
		return true
	}
	return strings.TrimSpace(s.st.GetSetting(SettingCheckinAutoOff, "")) == "1"
}

// handleCheckinOverview 聚合三套签到的今日状态。
//
//	GET /api/checkin/overview
func (s *Server) handleCheckinOverview(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListProviders()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	today := relay.WBToday()
	items := make([]checkinItem, 0, len(list))

	for _, p := range list {
		var it checkinItem
		switch p.Kind {
		case store.KindWorkBuddy:
			ok, _ := strconv.Atoi(strings.TrimSpace(p.Meta[relay.MetaCheckinOK]))
			invalid := strings.TrimSpace(p.Meta[relay.MetaWBAuthInvalid]) == "1"
			it = checkinItem{
				ProviderID: p.ID,
				Kind:       p.Kind,
				Platform:   "workbuddy",
				Name:       p.Name,
				Account:    p.Meta["nickname"],
				Enabled:    p.Enabled,
				LoggedIn:   strings.TrimSpace(p.Meta["access_token"]) != "" && !invalid,
				Supported:  true,
				Today:      p.Meta["last_checkin"] == today,
				Last:       p.Meta["last_checkin"],
				OKCount:    ok,
				Off:        p.Meta[relay.MetaCheckinOff] == "1",
				OffWhy:     p.Meta[relay.MetaCheckinOffWhy],
				Detail:     p.Meta[relay.MetaCheckinDetail],
				AutoOff:    p.Meta[MetaCheckinAutoOff] == "1",
			}
		case store.KindTrae:
			ok, _ := strconv.Atoi(strings.TrimSpace(p.Meta[MetaTraeCheckinOK]))
			credits, _ := strconv.ParseInt(strings.TrimSpace(p.Meta[MetaTraeCredits]), 10, 64)
			it = checkinItem{
				ProviderID: p.ID,
				Kind:       p.Kind,
				Platform:   "trae",
				Name:       p.Name,
				Account:    p.Meta[MetaTraeAccountName],
				Enabled:    p.Enabled,
				LoggedIn:   strings.TrimSpace(p.Meta[MetaTraeToken]) != "",
				Supported:  true,
				Today:      p.Meta["last_checkin"] == today,
				Last:       p.Meta["last_checkin"],
				OKCount:    ok,
				Credits:    credits,
				Off:        p.Meta[MetaTraeCheckinOff] == "1",
				OffWhy:     p.Meta[MetaTraeCheckinWhy],
				AutoOff:    p.Meta[MetaCheckinAutoOff] == "1",
			}
		case store.KindAccount, store.KindAutoClaw:
			ch := strings.TrimSpace(p.Meta[relay.AccountMetaChannel])
			if p.Kind == store.KindAutoClaw {
				ch = "autoclaw"
			}
			_, hasImpl := channel.LookupCheckiner(ch)
			st := relay.AccountStateOf(p)
			it = checkinItem{
				ProviderID: p.ID,
				Kind:       p.Kind,
				Platform:   ch,
				Name:       p.Name,
				Account:    firstNonEmpty(st.UserName, st.UserID),
				Enabled:    p.Enabled,
				LoggedIn:   st.LoggedIn,
				Supported:  hasImpl,
				Today:      st.CheckinToday,
				Last:       st.LastCheckin,
				OKCount:    st.CheckinOK,
				Points:     st.CheckinPoints,
				Off:        st.CheckinOff,
				OffWhy:     st.CheckinOffWhy,
				Detail:     st.CheckinDetail,
				AutoOff:    p.Meta[MetaCheckinAutoOff] == "1",
			}
		default:
			continue // 非账号型渠道不参与签到
		}
		it.finalize()
		items = append(items, it)
	}

	sort.SliceStable(items, func(i, j int) bool {
		ri, rj := checkinStatusRank(items[i].Status), checkinStatusRank(items[j].Status)
		if ri != rj {
			return ri < rj
		}
		return items[i].Name < items[j].Name
	})

	summary := map[string]int{"total": len(items)}
	for _, it := range items {
		summary[it.Status]++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"today":    today,
		"auto_off": strings.TrimSpace(s.st.GetSetting(SettingCheckinAutoOff, "")) == "1",
		"items":    items,
		"summary":  summary,
	})
}

// handleCheckinAuto 设置自动签到开关。
//
//	POST /api/checkin/auto {"provider_id": 12, "on": false}
//	POST /api/checkin/auto {"provider_id": 0,  "on": false}   // 0 = 全局总闸
//
// 只改「要不要自动签」，不碰 checkin_off（那是上游事实判定）。
func (s *Server) handleCheckinAuto(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProviderID int64 `json:"provider_id"`
		On         bool  `json:"on"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数不是合法 JSON")
		return
	}

	// 全局总闸
	if body.ProviderID == 0 {
		v := ""
		if !body.On {
			v = "1"
		}
		if err := s.st.SetSetting(SettingCheckinAutoOff, v); err != nil {
			writeStoreErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"scope": "all", "auto_off": !body.On})
		return
	}

	p, err := s.st.GetProvider(body.ProviderID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	switch p.Kind {
	case store.KindWorkBuddy, store.KindTrae, store.KindAccount, store.KindAutoClaw:
	default:
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "该渠道不是账号型渠道")
		return
	}
	if err := s.wbPatchMeta(p, func(m map[string]string) {
		if body.On {
			delete(m, MetaCheckinAutoOff)
		} else {
			m[MetaCheckinAutoOff] = "1"
		}
	}); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scope": "provider", "auto_off": !body.On})
}
