package meoo

// 线上诊断：用生产库里的真实 Cookie 打上游，dump 真实响应，修 entitlement 解析。
// 用法：LIVE_META='{"cookie":"..."}' go test ./internal/account/channels/meoo/ -run TestLiveEntitlement -v

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func liveMeooAccount(t *testing.T) *channel.Account {
	raw := os.Getenv("LIVE_META")
	if raw == "" {
		t.Skip("LIVE_META not set")
	}
	var meta map[string]string
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatalf("LIVE_META: %v", err)
	}
	return &channel.Account{ID: "1", Cookie: meta["cookie"], Options: map[string]string{}}
}

func TestLiveEntitlement(t *testing.T) {
	acc := liveMeooAccount(t)
	ctx := context.Background()
	h := headers(acc, cleanCookie(acc.Cookie))
	_, data, err := httpx.Do(ctx, "GET", host(acc)+"/api/mc/entitlement/get", h, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	var pretty map[string]any
	_ = json.Unmarshal(data, &pretty)
	out, _ := json.MarshalIndent(pretty, "", "  ")
	if len(out) > 4000 {
		out = out[:4000]
	}
	t.Logf("RAW (%d bytes): %s", len(data), string(out))
}
