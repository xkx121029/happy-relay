package api

// reqid_test.go —— 请求 ID 与上游错误加工的行为锁定。
//
// 这两块是「客户端报错时唯一可用的线索」，回归代价很高：
//   - ID 消失 → 用户投诉的报错在日志里找不到对应请求
//   - 加工退化成原始透传 → 用户又只能看到 code=-102 这种天书

import (
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"happy-relay/internal/relay"
)

func TestRequestIDHeaderAndErrorBody(t *testing.T) {
	h := withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusBadGateway, "upstream_error", "上游炸了")
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))

	id := rec.Header().Get(headerRequestID)
	if !strings.HasPrefix(id, "req_") || len(id) != 28 {
		t.Fatalf("响应头里的 request_id 不合规：%q", id)
	}

	var body struct {
		Error struct {
			Message   string `json:"message"`
			Type      string `json:"type"`
			Code      int    `json:"code"`
			RequestID string `json:"request_id"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("错误体不是 JSON：%v（%s）", err, rec.Body.String())
	}
	if body.Error.RequestID != id {
		t.Fatalf("错误体 request_id=%q，与响应头 %q 不一致", body.Error.RequestID, id)
	}
	if body.Error.Type != "upstream_error" || body.Error.Code != http.StatusBadGateway {
		t.Fatalf("错误形状被改坏了：%+v", body.Error)
	}
}

func TestRequestIDReusesInbound(t *testing.T) {
	h := withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := requestIDFrom(r.Context()); got != "gw-123456" {
			t.Errorf("context 里的 ID 没沿用调用方的：%q", got)
		}
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("x-request-id", "gw-123456") // 大小写不敏感
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get(headerRequestID); got != "gw-123456" {
		t.Fatalf("没有沿用调用方的 request_id：%q", got)
	}
}

func TestRequestIDRejectsGarbageInbound(t *testing.T) {
	h := withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set(headerRequestID, "bad\nid with spaces")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	got := rec.Header().Get(headerRequestID)
	if got == "" || strings.ContainsAny(got, "\n ") {
		t.Fatalf("脏 ID 没被替换成新生成的：%q", got)
	}
}

func TestUpstreamErrFieldsTencentStyle(t *testing.T) {
	// 真实样本：TRAE 弹给用户的那条 -102。
	err := &relay.UpstreamError{
		StatusCode: http.StatusInternalServerError,
		Body: `{"code":-102,"message":"network request failed: system exception (code: -102)",` +
			`"request_id":"req_b98411c5-4d98-4bce-bd32-a34850a2d234"}`,
		Message: "system exception",
	}
	msg, extra := upstreamErrFields(err)

	if !strings.Contains(msg, "上游渠道异常（HTTP 500）") {
		t.Fatalf("message 没有带上状态码人话：%q", msg)
	}
	if !strings.Contains(msg, "network request failed") {
		t.Fatalf("message 丢了上游原因：%q", msg)
	}
	if !strings.Contains(msg, "重试") {
		t.Fatalf("5xx 应标记可重试：%q", msg)
	}
	up, ok := extra["upstream"].(map[string]any)
	if !ok {
		t.Fatalf("缺少结构化 upstream 细节：%v", extra)
	}
	if code, _ := up["code"].(int64); code != -102 {
		t.Fatalf("上游业务码没解析出来：%v", up["code"])
	}
	if up["request_id"] != "req_b98411c5-4d98-4bce-bd32-a34850a2d234" {
		t.Fatalf("上游 request_id 没保留：%v", up["request_id"])
	}
	if up["retryable"] != true {
		t.Fatalf("retryable 标记丢了：%v", up)
	}
	if up["hint"] == "" || up["hint"] == nil {
		t.Fatalf("缺少排障提示：%v", up)
	}
}

func TestUpstreamErrFieldsNetworkFailure(t *testing.T) {
	// 传输层失败（没有 HTTP 状态码）：话术要指向网络，而不是「上游返回 0」。
	msg, extra := upstreamErrFields(&relay.UpstreamError{Message: "dial tcp: connection refused"})
	if !strings.Contains(msg, "上游网络异常") {
		t.Fatalf("网络失败话术不对：%q", msg)
	}
	if extra["upstream"].(map[string]any)["retryable"] != true {
		t.Fatalf("网络失败应可重试：%v", extra)
	}
}

func TestUpstreamErrFieldsKeepsNonUpstreamErrors(t *testing.T) {
	msg, extra := upstreamErrFields(assertErr("本地构造的错"))
	if msg != "本地构造的错" || extra != nil {
		t.Fatalf("非上游错误不该被套上上游话术：%q %v", msg, extra)
	}
}

func TestUpstreamErrFieldsTruncatesHugeBody(t *testing.T) {
	huge := strings.Repeat("<html>gateway</html>", 200)
	_, extra := upstreamErrFields(&relay.UpstreamError{StatusCode: http.StatusBadGateway, Body: huge})
	body, _ := extra["upstream"].(map[string]any)["body"].(string)
	if len([]rune(body)) > upstreamBodyLimit+1 {
		t.Fatalf("body 没截断，长度 %d", len([]rune(body)))
	}
}

func TestWriteUpstreamErrEnvelope(t *testing.T) {
	h := withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeUpstreamErr(w, &relay.UpstreamError{
			StatusCode: http.StatusBadGateway,
			Body:       `{"error":{"message":"upstream exploded","code":"bad_gateway"}}`,
		})
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("状态码应保持 502，实际 %d", rec.Code)
	}
	var body map[string]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("错误体不是 JSON：%v", err)
	}
	e := body["error"]
	if e["request_id"] == "" || e["request_id"] == nil {
		t.Fatalf("错误体缺 request_id：%v", e)
	}
	if !strings.Contains(e["message"].(string), "upstream exploded") {
		t.Fatalf("OpenAI 原生信封没被解析：%v", e["message"])
	}
}

// assertErr 让测试里能构造一个「非上游」的 error，同时避免引入 errors.New 的
// 全局变量噪音。
type assertErr string

func (e assertErr) Error() string { return string(e) }

// TestRequestIDSurvivesRealMiddlewareChain 锁住中间件顺序：withRequestID 必须紧贴
// mux（在最内层），否则 gzip/etag 的包装会让 writeErr 的类型断言落空，request_id
// 悄悄消失——那种回归只会在线上报错时才发现。
func TestRequestIDSurvivesRealMiddlewareChain(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestIDOf(w) == "" {
			t.Errorf("handler 拿到的 writer 上没有 request_id，中间件顺序被打乱了")
		}
		writeErr(w, http.StatusInternalServerError, "server_error", "boom")
	})
	h := gzipMiddleware(withRequestID(inner))

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Header().Get(headerRequestID) == "" {
		t.Fatalf("响应头没有 request_id")
	}
	gz, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("响应不是合法 gzip：%v", err)
	}
	defer gz.Close()
	var body struct {
		Error struct {
			RequestID string `json:"request_id"`
		} `json:"error"`
	}
	if err := json.NewDecoder(gz).Decode(&body); err != nil {
		t.Fatalf("gzip 后的错误体解析失败：%v", err)
	}
	if body.Error.RequestID == "" {
		t.Fatalf("gzip 路径下 request_id 丢了")
	}
}
