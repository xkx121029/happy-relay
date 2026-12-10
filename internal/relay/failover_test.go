package relay

import (
	"errors"
	"net/http"
	"testing"

	"happy-relay/internal/store"
)

func TestFailoverSummary(t *testing.T) {
	attempts := []FailoverAttempt{
		{ProviderID: 4, StatusCode: 400},
		{ProviderID: 7, StatusCode: 429},
		{ProviderID: 12, BizCode: "-102", StatusCode: 200},
	}
	got := FailoverSummary(attempts)
	want := "所有 3 个渠道均失败：#4:400 #7:429 #12:-102"
	if got != want {
		t.Fatalf("汇总格式不符：\n got=%s\nwant=%s", got, want)
	}
	codes := FailoverCodes(attempts)
	if len(codes) != 3 || codes[0] != "#4:400" || codes[2] != "#12:-102" {
		t.Fatalf("codes 不符：%v", codes)
	}
}

func TestFailoverSummaryEmpty(t *testing.T) {
	if got := FailoverSummary(nil); got != "所有渠道均失败" {
		t.Fatalf("空汇总：%s", got)
	}
	if got := FailoverSummary([]FailoverAttempt{{ProviderID: 1}}); got != "所有 1 个渠道均失败：#1:net" {
		t.Fatalf("网络错误标记：%s", got)
	}
}

func TestBizCodeFromBody(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{`{"code":-102,"message":"x"}`, "-102"},
		{`{"code":"insufficient_quota"}`, "insufficient_quota"},
		{`{"error":{"code":"rate_limit","message":"x"}}`, "rate_limit"},
		{`{"message":"no code"}`, ""},
		{`not json`, ""},
		{``, ""},
	}
	for _, c := range cases {
		if got := bizCodeFromBody(c.body); got != c.want {
			t.Errorf("bizCodeFromBody(%q)=%q want %q", c.body, got, c.want)
		}
	}
}

func TestAttemptCollectorDedupAndLimit(t *testing.T) {
	c := newAttemptCollector(2)
	p1 := store.Provider{ID: 1, Name: "甲"}
	p2 := store.Provider{ID: 2, Name: "乙"}
	p3 := store.Provider{ID: 3, Name: "丙"}

	// 同渠道换密钥失败两次，只留最后一条；两次 add 都返回 true（未达上限）。
	if more := c.add(p1, "m", &UpstreamError{StatusCode: 401, Body: `{"code":"bad_key"}`}); !more {
		t.Fatal("第一次 add 应允许继续")
	}
	if more := c.add(p1, "m", &UpstreamError{StatusCode: 429}); !more {
		t.Fatal("同渠道覆盖不应触发上限")
	}
	if len(c.list) != 1 {
		t.Fatalf("同渠道应去重，实际 %d 条", len(c.list))
	}
	if c.list[0].BizCode != "" || c.list[0].StatusCode != 429 {
		t.Fatalf("应保留最后一次错误：%+v", c.list[0])
	}

	// 第二个渠道后达到上限（limit=2）。
	if more := c.add(p2, "m", &UpstreamError{StatusCode: 500}); more {
		t.Fatal("达到上限后 add 应返回 false")
	}
	if !c.reachedLimit() {
		t.Fatal("reachedLimit 应为 true")
	}
	// 达到上限后第三个渠道不应再被记录（调用方会 break，这里直接验证不变）。
	before := len(c.list)
	c.add(p3, "m", &UpstreamError{StatusCode: 500})
	if len(c.list) != before {
		t.Fatal("达上限后不应再新增渠道记录")
	}
}

func TestAttemptCollectorUnlimited(t *testing.T) {
	c := newAttemptCollector(0)
	for i := int64(1); i <= 5; i++ {
		if more := c.add(store.Provider{ID: i}, "m", &UpstreamError{StatusCode: 500}); !more {
			t.Fatalf("不限模式下第 %d 个渠道应继续", i)
		}
	}
	if c.reachedLimit() {
		t.Fatal("不限模式不应触发上限")
	}
	if len(c.list) != 5 {
		t.Fatalf("应有 5 条，实际 %d", len(c.list))
	}
}

func TestFailoverErrorUnwrap(t *testing.T) {
	last := &UpstreamError{StatusCode: http.StatusTooManyRequests, Body: `{"code":"rate_limit"}`, RetryAfter: 5 * 1024 * 1024 * 1024}
	fe := &FailoverError{
		Attempts: []FailoverAttempt{{ProviderID: 1, StatusCode: 400}},
		Last:     last,
	}
	var ue *UpstreamError
	if !errors.As(fe, &ue) {
		t.Fatal("errors.As 应穿透 FailoverError 取到 UpstreamError")
	}
	if ue != last {
		t.Fatal("取到的不是最后一条错误")
	}
	if d := RetryAfterOf(fe); d <= 0 {
		t.Fatalf("RetryAfterOf 应穿透，实际 %v", d)
	}
}

func TestAttemptCollectorWrap(t *testing.T) {
	c := newAttemptCollector(0)
	// 没有真实渠道记录时，直接返回 lastErr 原文。
	last := errors.New("没有可用的上游渠道")
	if got := c.wrap(last); got != last {
		t.Fatalf("无记录应返回原文：%v", got)
	}
	// 有记录时包装成 FailoverError。
	c.add(store.Provider{ID: 9}, "m", &UpstreamError{StatusCode: 502})
	wrapped := c.wrap(last)
	if _, ok := AsFailover(wrapped); !ok {
		t.Fatal("有记录应包装为 FailoverError")
	}
	if wrapped.Error() != "所有 1 个渠道均失败：#9:502" {
		t.Fatalf("包装后 Error()：%s", wrapped.Error())
	}
}
