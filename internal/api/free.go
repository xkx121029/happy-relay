package api

// ---------- 免费模型自动识别 ----------
//
// 上游里存在「每日限量免费」的模型（典型如 OpenRouter 以 :free 后缀标记、
// 每天 200 次免费请求）。本文件提供一个只读接口，实时探测上游 /v1/models，
// 自动把它们挑出来，省去人工翻文档确认哪些能白嫖。
//
// 判定规则见 detectFreeModel（admin.go）：模型名 :free 后缀或 pricing 为 0。

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/store"
)

// freeModelView 是一个被识别为「每日限量免费」的上游模型，附带判定依据。
type freeModelView struct {
	ProviderID    int64  `json:"provider_id"`
	ProviderName  string `json:"provider_name"`
	ProviderKind  string `json:"provider_kind"`
	ModelID       string `json:"model_id"`
	Capability    string `json:"capability"`
	ContextLength int    `json:"context_length,omitempty"`
	// DailyLimit 是每日免费请求上限；0 表示不限或上游未披露。
	DailyLimit int `json:"daily_limit,omitempty"`
	// FreeReason 说明为什么判为免费（":free 后缀" / "pricing=0"）。
	FreeReason string `json:"free_reason"`
}

type freeProviderMeta struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type freeProviderResult struct {
	Provider freeProviderMeta `json:"provider"`
	OK       bool             `json:"ok"`
	Error    string           `json:"error,omitempty"`
	Models   []freeModelView  `json:"models"`
}

// handleFreeModels 自动识别上游每日限量免费模型。
//
// 入参（query）：
//   - provider_id=N  只扫描该渠道（实时探测其上游 /v1/models）
//   - all=1          扫描全部已配置渠道（并发探测，共享 25s 超时）
//
// 两者都不给则返回 400。返回结构：
//
//	{ "scanned": N, "free_count": M, "providers": [...], "free_models": [...] }
func (s *Server) handleFreeModels(w http.ResponseWriter, r *http.Request) {
	providerID := int64(0)
	if v := r.URL.Query().Get("provider_id"); v != "" {
		fmt.Sscanf(v, "%d", &providerID)
	}
	all := r.URL.Query().Get("all") == "1"

	var providers []store.Provider
	switch {
	case providerID > 0:
		p, err := s.st.GetProvider(providerID)
		if err != nil {
			writeStoreErr(w, err)
			return
		}
		providers = []store.Provider{p}
	case all:
		list, err := s.st.ListProviders()
		if err != nil {
			writeStoreErr(w, err)
			return
		}
		providers = list
	default:
		writeErr(w, http.StatusBadRequest, "invalid_request_error",
			"请提供 provider_id=<渠道ID> 单渠道扫描，或 all=1 扫描全部渠道")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	results := make([]freeProviderResult, len(providers))
	var wg sync.WaitGroup
	for i := range providers {
		wg.Add(1)
		go func(i int, p store.Provider) {
			defer wg.Done()
			results[i] = s.detectFreeForProvider(ctx, p)
		}(i, providers[i])
	}
	wg.Wait()

	total := 0
	flat := make([]freeModelView, 0)
	for _, res := range results {
		total += len(res.Models)
		flat = append(flat, res.Models...)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"scanned":     len(providers),
		"free_count":  total,
		"providers":   results,
		"free_models": flat,
	})
}

// detectFreeForProvider 探测单个渠道的上游模型列表，挑出免费模型。
func (s *Server) detectFreeForProvider(ctx context.Context, p store.Provider) freeProviderResult {
	res := freeProviderResult{Provider: freeProviderMeta{ID: p.ID, Name: p.Name, Kind: p.Kind}}
	targets, err := s.probeTargets(probeRequest{ID: p.ID})
	if err != nil {
		res.Error = err.Error()
		return res
	}
	for _, t := range targets {
		pr := probeUpstream(ctx, probeClient, t.Kind, t.URL, t.Key, t.NoVersionPath)
		if !pr.OK {
			if res.Error == "" {
				res.Error = fmt.Sprintf("%s: %s", pr.URL, pr.Detail)
			}
			continue
		}
		res.OK = true
		for _, m := range pr.Models {
			if !m.Free {
				continue
			}
			res.Models = append(res.Models, freeModelView{
				ProviderID:    p.ID,
				ProviderName:  p.Name,
				ProviderKind:  p.Kind,
				ModelID:       m.ID,
				Capability:    m.Capability,
				ContextLength: m.ContextLength,
				DailyLimit:    m.DailyLimit,
				FreeReason:    m.FreeReason,
			})
		}
	}
	return res
}

// handleFreeImport 实时识别并导入上游最新免费模型。
//
// 与预设不同：这里不查任何内置目录，而是实时探测上游 /v1/models，
// 按 detectFreeModel 规则（:free 后缀 / pricing=0）挑出当前全部免费模型，
// 逐个创建为对外模型并绑定到该渠道——上游上新免费模型后，点一次就能跟上。
//
// 入参（JSON）：
//   - provider_id  指定渠道；不传则按名称/入口地址自动匹配 OpenRouter 渠道。
//
// 返回：{ provider, free_count, created_count, existed_count, created, existed, failed }
func (s *Server) handleFreeImport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProviderID int64 `json:"provider_id"`
	}
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}

	var p store.Provider
	if req.ProviderID > 0 {
		got, err := s.st.GetProvider(req.ProviderID)
		if err != nil {
			writeStoreErr(w, err)
			return
		}
		p = got
	} else {
		// 自动匹配：渠道名或入口地址包含 openrouter。
		list, err := s.st.ListProviders()
		if err != nil {
			writeStoreErr(w, err)
			return
		}
		for _, cand := range list {
			if strings.Contains(strings.ToLower(cand.Name), "openrouter") {
				p = cand
				break
			}
			for _, u := range cand.BaseURLs {
				if strings.Contains(strings.ToLower(u), "openrouter.ai") {
					p = cand
					break
				}
			}
			if p.ID > 0 {
				break
			}
		}
		if p.ID == 0 {
			writeErr(w, http.StatusBadRequest, "invalid_request_error",
				"没有找到 OpenRouter 渠道：请先在「渠道」页创建一个入口为 https://openrouter.ai/api/v1 的渠道，或在请求里显式传 provider_id")
			return
		}
	}

	// 实时探测上游模型列表并挑免费模型。
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	res := s.detectFreeForProvider(ctx, p)
	if !res.OK {
		writeErr(w, http.StatusBadGateway, "upstream_error",
			"探测上游失败："+res.Error)
		return
	}
	if len(res.Models) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"provider": map[string]any{"id": p.ID, "name": p.Name},
			"free_count": 0, "created_count": 0, "existed_count": 0,
			"created": []string{}, "existed": []string{}, "failed": []string{},
		})
		return
	}

	// 逐个入库：对外名与上游名都用上游原始 ID（如 deepseek/deepseek-r1:free），
	// 用户直接拿这个名字调 /v1/chat/completions 即可。已存在则跳过。
	created := make([]string, 0, len(res.Models))
	existed := make([]string, 0)
	failed := make([]string, 0)
	for _, m := range res.Models {
		if _, err := s.st.GetModelByName(m.ModelID); err == nil {
			existed = append(existed, m.ModelID)
			continue
		}
		cap := m.Capability
		if cap == "" {
			cap = "chat"
		}
		model := store.Model{
			Name:         m.ModelID,
			UpstreamName: m.ModelID,
			Capability:   cap,
			Inputs: []store.ModelInput{{
				ProviderID:   p.ID,
				UpstreamName: m.ModelID,
			}},
			Config: store.ModelConfig{ContextLength: m.ContextLength},
			Remark: fmt.Sprintf("免费模型（自动识别）：%s", m.FreeReason),
		}
		if _, err := s.st.SaveModel(model); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %s", m.ModelID, err.Error()))
		} else {
			created = append(created, m.ModelID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"provider":      map[string]any{"id": p.ID, "name": p.Name},
		"free_count":    len(res.Models),
		"created_count": len(created),
		"existed_count": len(existed),
		"created":       created,
		"existed":       existed,
		"failed":        failed,
	})
}
