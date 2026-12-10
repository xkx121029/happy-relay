package minimax

// 线上诊断：验证 minimax-cloud 的 x-signature 方案（网页版 JS 逆向还原）。
// 用法：LIVE_META='{"access_token":"..."}' go test ./internal/account/channels/minimax/ -run TestLiveSig -v
// 注意：本测试**不做 refresh**（轮换式 refresh token，本地换票不落库会作废线上旧票）。

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"happy-relay/internal/account/httpx"
)

func sigSecret() string { return "I*7Cf%WZ#S&%1RlZJ&C2" }

func xSig(ts int64, body string) string {
	sum := md5.Sum([]byte(fmt.Sprintf("%d%s%s", ts, sigSecret(), body)))
	return hex.EncodeToString(sum[:])
}

func TestLiveSig(t *testing.T) {
	acc := liveMinimaxAccount(t)
	ctx := context.Background()
	t.Logf("TOKEN head=%.16s len=%d", acc.GetToken(), len(acc.GetToken()))

	tz := url.QueryEscape("Asia/Shanghai")
	base := host(acc) + "/minimax-cloud/api/v1/signin/claim?timezone_id=" + tz

	ts := time.Now().Unix()
	h := mavisHeaders(acc, buildSessionID(acc, nil), "MiniMaxCode")
	h["Content-Type"] = "application/json"
	h["Accept"] = "application/json"
	h["Authorization"] = "Bearer " + acc.GetToken()
	h["x-timestamp"] = strconv.FormatInt(ts, 10)
	h["x-signature"] = xSig(ts, "{}")

	resp, data, err := httpx.Do(ctx, http.MethodPost, base, h, []byte("{}"))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	t.Logf("CLAIM+sig HTTP %d RAW: %.400s", resp.StatusCode, string(data))

	// 变体：加 region=cn 查询参数（网页版所有 API URL 都会追加）。
	u2 := base + "&region=cn"
	ts2 := time.Now().Unix()
	h2 := map[string]string{}
	for k, v := range h {
		h2[k] = v
	}
	h2["x-timestamp"] = strconv.FormatInt(ts2, 10)
	h2["x-signature"] = xSig(ts2, "{}")
	resp2, data2, err2 := httpx.Do(ctx, http.MethodPost, u2, h2, []byte("{}"))
	if err2 == nil {
		t.Logf("CLAIM+sig+region HTTP %d RAW: %.400s", resp2.StatusCode, string(data2))
	}

	// 对照：错误签名应被拒（确认服务端真的在校验而不是无条件通过）。
	ts3 := time.Now().Unix()
	h3 := map[string]string{}
	for k, v := range h {
		h3[k] = v
	}
	h3["x-timestamp"] = strconv.FormatInt(ts3, 10)
	h3["x-signature"] = xSig(ts3+9999, "{}")
	resp3, data3, err3 := httpx.Do(ctx, http.MethodPost, base, h3, []byte("{}"))
	if err3 == nil {
		t.Logf("CLAIM-badsig HTTP %d RAW: %.200s", resp3.StatusCode, string(data3))
	}

	// 变体：signin/status GET 带签名（body 空）。
	ts4 := time.Now().Unix()
	h4 := map[string]string{}
	for k, v := range h {
		h4[k] = v
	}
	h4["x-timestamp"] = strconv.FormatInt(ts4, 10)
	h4["x-signature"] = xSig(ts4, "")
	resp4, data4, err4 := httpx.Do(ctx, http.MethodGet, host(acc)+"/minimax-cloud/api/v1/signin/status?timezone_id="+tz, h4, nil)
	if err4 == nil {
		t.Logf("STATUS+sig HTTP %d RAW: %.400s", resp4.StatusCode, string(data4))
	}
}

func TestLiveSigOffset0(t *testing.T) {
	acc := liveMinimaxAccount(t)
	ctx := context.Background()
	tz := url.QueryEscape("Asia/Shanghai")
	base := host(acc) + "/minimax-cloud/api/v1/signin/claim?timezone_id=" + tz
	ts := time.Now().Unix()
	h := map[string]string{
		"Authorization":           "Bearer " + acc.GetToken(),
		"Content-Type":            "application/json",
		"Accept":                  "application/json",
		"X-Mavis-Agent-Id":        "main",
		"X-Mavis-Timezone-Offset": "0",
		"X-Mavis-Session-Id":      buildSessionID(acc, nil),
		"x-api-key":               "sk-xxx",
		"User-Agent":              "MiniMaxCode",
		"x-timestamp":             strconv.FormatInt(ts, 10),
		"x-signature":             xSig(ts, "{}"),
	}
	resp, data, err := httpx.Do(ctx, http.MethodPost, base, h, []byte("{}"))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	t.Logf("OFFSET0 HTTP %d len=%d RAW: %.300s", resp.StatusCode, len(data), string(data))
}

func TestLiveRealCheckin(t *testing.T) {
	acc := liveMinimaxAccount(t)
	ctx := context.Background()
	res, err := (&checkiner{}).Checkin(ctx, acc)
	if err != nil {
		t.Logf("CHECKIN ERR: %v", err)
		return
	}
	t.Logf("CHECKIN status=%v points=%v detail=%s", res.Status, res.Points, res.Detail)
}
