package api

import (
	"log"
	"net/http"
	"strconv"
	"strings"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbactivity.go — 账号活动的记录与读取。
//
// 所有「对上游做了什么」的动作都在这里打下一条流水：心跳（含提问与回复）、
// 签到、改名、观察期探测、代理变更。写入是旁路：失败只记日志，绝不影响主流程
// ——心跳该发还是要发，不能因为记账失败就让账号少一次活跃痕迹。

// wbLogActivity 追加一条活动流水（尽力而为）。
func (s *Server) wbLogActivity(p store.Provider, kind string, ok bool, model, prompt, reply string, latencyMS int64, errMsg string) {
	a := store.WBActivity{
		ProviderID: p.ID,
		Kind:       kind,
		OK:         ok,
		Model:      model,
		Prompt:     prompt,
		Reply:      reply,
		LatencyMS:  latencyMS,
		Error:      errMsg,
	}
	if err := s.st.AddWBActivity(a); err != nil {
		log.Printf("WARN: [wb-activity] 渠道「%s」活动流水写入失败：%v", p.Name, err)
	}
}

// wbErrorText 把上游错误压成一句人话，存进流水里。
func wbErrorText(err error) string {
	if err == nil {
		return ""
	}
	if readable := relay.WBErrReadable(err); readable != "" {
		return relay.TruncateText(readable, 300)
	}
	return relay.TruncateText(err.Error(), 300)
}

// ---------- HTTP ----------

// handleWBActivity 返回某账号的活动流水。
//
//	GET /api/workbuddy/accounts/{id}/activity?limit=100&kind=heartbeat
func (s *Server) handleWBActivity(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	if _, err := s.st.GetProvider(id); err != nil {
		writeStoreErr(w, err)
		return
	}
	limit := 100
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		if n, e := strconv.Atoi(v); e == nil {
			limit = n
		}
	}
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))

	list, err := s.st.ListWBActivity(id, kind, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if list == nil {
		list = []store.WBActivity{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"activities": list,
		"count":      len(list),
	})
}

// wbLogCheckin 记录一次签到结果。
//
// 失败要限流：某些账号（比如国际版）本来就没有签到活动，每 30 分钟重试一次
// 会往流水里灌 48 条一模一样的失败，把真正有用的心跳记录淹掉。
// 所以按「每天最多记一条失败」处理——成功则每次都记（一天也就一条）。
func (s *Server) wbLogCheckin(p store.Provider, ok bool, errMsg string) {
	today := relay.WBToday()
	if !ok {
		// 同一个失败原因每天只记一次。
		if p.Meta["checkin_fail_logged"] == today {
			return
		}
		_ = s.wbPatchMeta(p, func(m map[string]string) { m["checkin_fail_logged"] = today })
	}
	detail := "签到成功"
	if !ok {
		detail = ""
	}
	s.wbLogActivity(p, store.WBActCheckin, ok, "", detail, "", 0, errMsg)
}
