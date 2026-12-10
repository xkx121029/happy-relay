package minimax

// 线上诊断：用生产库里的真实凭据打上游，dump 签到接口真实响应。
// 用法：LIVE_META='{"access_token":"..."}' go test ./internal/account/channels/minimax/ -run TestLiveSignin -v
// 注意：本测试**不做 refresh**（轮换式 refresh token，本地换票不落库会作废线上旧票）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"testing"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func liveMinimaxAccount(t *testing.T) *channel.Account {
	raw := os.Getenv("LIVE_META")
	if raw == "" {
		t.Skip("LIVE_META not set")
	}
	var meta map[string]string
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatalf("LIVE_META: %v", err)
	}
	return &channel.Account{
		ID:           "1",
		Token:        meta["access_token"],
		RefreshToken: meta["refresh_token"],
		Cookie:       meta["cookie"],
		Options:      map[string]string{},
	}
}

func TestLiveSignin(t *testing.T) {
	acc := liveMinimaxAccount(t)
	ctx := context.Background()
	t.Logf("TOKEN head=%.16s len=%d", acc.GetToken(), len(acc.GetToken()))

	// 对照组：mavis models 接口——验证 token 对 mavis 域是否有效。
	modelsURL := host(acc) + "/mavis/api/v1/models?region=cn&buildEnv=prod"
	hModels := map[string]string{
		"Authorization": "Bearer " + acc.GetToken(),
		"Accept":        "application/json",
	}
	for k, v := range mavisHeaders(acc, buildSessionID(acc, nil), "MiniMaxAgent") {
		hModels[k] = v
	}
	resp3, data3, err3 := httpx.Do(ctx, http.MethodGet, modelsURL, hModels, nil)
	if err3 == nil {
		t.Logf("MODELS HTTP %d, %d bytes, head=%.200s", resp3.StatusCode, len(data3), string(data3))
	} else {
		t.Logf("MODELS ERR: %v", err3)
	}

	// 目标：signin/claim，官方头全套。
	tz := url.QueryEscape("Asia/Shanghai")
	u := host(acc) + "/minimax-cloud/api/v1/signin/claim" + "?timezone_id=" + tz
	h := mavisHeaders(acc, buildSessionID(acc, nil), "MiniMaxCode")
	h["Content-Type"] = "application/json"
	h["Accept"] = "application/json"
	resp, data, err := httpx.Do(ctx, http.MethodPost, u, h, []byte("{}"))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	t.Logf("CLAIM HTTP %d RAW: %.600s", resp.StatusCode, string(data))

	// 变体 A：不带 x-api-key。
	hA := map[string]string{}
	for k, v := range h {
		hA[k] = v
	}
	delete(hA, "x-api-key")
	respA, dataA, errA := httpx.Do(ctx, http.MethodPost, u, hA, []byte("{}"))
	if errA == nil {
		t.Logf("CLAIM-noplacekey HTTP %d RAW: %.300s", respA.StatusCode, string(dataA))
	}

	// 变体 B：signin/status GET（只查状态不签）。
	statusURL := host(acc) + "/minimax-cloud/api/v1/signin/status" + "?timezone_id=" + tz
	resp2, data2, err2 := httpx.Do(ctx, http.MethodGet, statusURL, h, nil)
	if err2 == nil {
		t.Logf("STATUS HTTP %d RAW: %.600s", resp2.StatusCode, string(data2))
	}

	// 变体 C：cloud 域名直打（有些部署把 minimax-cloud 挂在独立域）。
	for _, alt := range []string{"https://minimax-cloud.cn", "https://api.minimax.cn"} {
		altURL := alt + "/minimax-cloud/api/v1/signin/claim?timezone_id=" + tz
		respC, dataC, errC := httpx.Do(ctx, http.MethodPost, altURL, h, []byte("{}"))
		if errC == nil {
			t.Logf("ALT %s HTTP %d RAW: %.200s", alt, respC.StatusCode, string(dataC))
		} else {
			t.Logf("ALT %s ERR: %v", alt, errC)
		}
	}
}
