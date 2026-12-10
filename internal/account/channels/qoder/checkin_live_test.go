package qoder

// 线上诊断：用生产库里的真实凭据打上游，dump 真实响应，修 campaigns 解析。
// 用法：LIVE_DB=<relay.db 路径> go test ./internal/account/channels/qoder/ -run TestLiveCampaigns -v
// 不设 LIVE_DB 时整体跳过，不影响 CI。

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func liveAccount(t *testing.T, providerID int64) *channel.Account {
	t.Helper()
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
		UserID:       meta["user_id"],
		Name:         meta["user_name"],
		Options:      map[string]string{},
	}
}

func TestLiveCampaigns(t *testing.T) {
	acc := liveAccount(t, 69)
	ctx := context.Background()
	listURL := authHost(acc) + "/sash/api/v1/me/campaigns"
	h := sign(acc, listURL, "", "", false, "application/json")
	h["cosy-clienttype"] = "10"
	_, data, err := httpx.Do(ctx, "GET", listURL, h, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	t.Logf("RAW (%d bytes): %s", len(data), string(data))
	var pretty map[string]any
	_ = json.Unmarshal(data, &pretty)
	out, _ := json.MarshalIndent(pretty, "", "  ")
	t.Logf("PRETTY: %s", string(out[:min(len(out), 3000)]))
}
