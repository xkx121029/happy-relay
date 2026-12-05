package api

// 意图路由的面板/API 配置入口。配置本体存在 settings 表的
// intent_router_config 键里，由 relay 包负责校验与读取，避免两套解析逻辑漂移。

import (
	"encoding/json"
	"net/http"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// handleIntentGet 返回当前配置 + 可供选择的模型清单。
func (s *Server) handleIntentGet(w http.ResponseWriter, r *http.Request) {
	cfg := relay.LoadIntentConfig(s.st)
	models, err := s.st.ListModels()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	items := make([]map[string]any, 0, len(models)+2)
	items = append(items, map[string]any{
		"name": relay.AutoModelName, "tier": "", "capability": store.CapChat, "builtin": true,
	})
	for _, m := range models {
		if m.Capability != store.CapChat {
			continue
		}
		items = append(items, map[string]any{
			"name": m.Name, "tier": m.EffectiveTier(), "capability": m.Capability,
			"builtin": false, "enabled": m.Enabled,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config": cfg,
		"models": items,
		"tiers":  []string{store.TierLight, store.TierStandard, store.TierPro},
	})
}

// handleIntentSave 保存配置。校验失败返回 400，不写入半份配置。
func (s *Server) handleIntentSave(w http.ResponseWriter, r *http.Request) {
	var cfg relay.IntentConfig
	if err := decodeBody(r, &cfg); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请求体不是合法 JSON："+err.Error())
		return
	}
	if err := relay.SaveIntentConfig(s.st, cfg); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, relay.LoadIntentConfig(s.st))
}

// handleIntentResolve 只做判定、不执行目标模型，用于面板/API 调试路由规则。
func (s *Server) handleIntentResolve(w http.ResponseWriter, r *http.Request) {
	raw, err := decodeMap(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请求体不是合法 JSON："+err.Error())
		return
	}
	in := relay.ParseChatInput(raw)
	decision, err := s.eng.ResolveIntent(r.Context(), in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	b, _ := json.Marshal(decision)
	writeJSON(w, http.StatusOK, map[string]any{
		"requested_model": in.Model,
		"decision":        json.RawMessage(b),
	})
}
