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
