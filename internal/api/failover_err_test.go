package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"happy-relay/internal/relay"
)

// TestFailoverErrorToClient 锁定「多渠道全失败」的错误体形状：
// message 用「#渠道号:错误码」汇总，attempts/codes 结构化字段齐全，
// 且中转站 request_id 自动回填到 error.request_id。
func TestFailoverErrorToClient(t *testing.T) {
	fe := &relay.FailoverError{
		Attempts: []relay.FailoverAttempt{
			{ProviderID: 4, ProviderName: "甲", StatusCode: 400, Message: "参数错"},
			{ProviderID: 7, ProviderName: "乙", StatusCode: 429, Message: "限流"},
			{ProviderID: 9, ProviderName: "丙", BizCode: "-102", StatusCode: 200, Message: "系统异常"},
		},
		Last: &relay.UpstreamError{StatusCode: 429, Body: `{"code":"rate_limit"}`},
	}

	msg, _ := upstreamErrFields(fe)
	if !strings.Contains(msg, "#4:400") || !strings.Contains(msg, "#7:429") || !strings.Contains(msg, "#9:-102") {
		t.Fatalf("message 未汇总所有渠道错误码：%s", msg)
	}

	// 走完整的 writeErr → request_id 回填 → JSON 序列化。
	h := withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeUpstreamErr(w, fe)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))

	var body struct {
		Error struct {
			Message    string              `json:"message"`
			RequestID  string              `json:"request_id"`
			Attempts   []relay.FailoverAttempt `json:"attempts"`
			Codes      []string            `json:"codes"`
			Upstream   map[string]any      `json:"upstream"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("错误体不是合法 JSON：%v / %s", err, rec.Body.String())
	}
	if !strings.HasPrefix(body.Error.RequestID, "req_") {
		t.Fatalf("错误体缺中转站 request_id：%s", rec.Body.String())
	}
	if len(body.Error.Attempts) != 3 || len(body.Error.Codes) != 3 {
		t.Fatalf("attempts/codes 字段缺失：%s", rec.Body.String())
	}
	if body.Error.Attempts[2].ProviderID != 9 || body.Error.Attempts[2].BizCode != "-102" {
		t.Fatalf("第三个渠道明细不对：%+v", body.Error.Attempts[2])
	}
	if rec.Header().Get(headerRequestID) != body.Error.RequestID {
		t.Fatal("响应头与错误体 request_id 不一致")
	}
	// 429 应透传状态码（且带 Retry-After 的可能），这里主要验证没被错误映射成 502。
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("429 应透传，实际 %d", rec.Code)
	}
}
