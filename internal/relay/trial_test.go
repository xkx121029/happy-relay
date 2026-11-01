package relay

import (
	"testing"
	"time"

	"happy-relay/internal/store"
)

func wbProviderWithMeta(meta map[string]string) store.Provider {
	return store.Provider{Name: "wb-test", Kind: store.KindWorkBuddy, Meta: meta}
}

func TestWBTrialUntilParsing(t *testing.T) {
	// 没设 / 空串 / 格式非法都应视为「不在观察期」，不能因为一条脏数据把渠道永久隔离。
	for _, meta := range []map[string]string{
		nil,
		{},
		{MetaTrialUntil: ""},
		{MetaTrialUntil: "   "},
		{MetaTrialUntil: "2026/10/26"},
	} {
		p := wbProviderWithMeta(meta)
		if !WBTrialUntil(p).IsZero() {
			t.Errorf("meta=%v 应返回零值时间", meta)
		}
		if WBInTrial(p) || WBTrialExpired(p) {
			t.Errorf("meta=%v 不该被判为观察期或已到期", meta)
		}
	}
}

func TestWBTrialWindow(t *testing.T) {
	future := wbProviderWithMeta(map[string]string{
		MetaTrialUntil: time.Now().Add(48 * time.Hour).Format(time.RFC3339),
	})
	if !WBInTrial(future) {
		t.Fatalf("48 小时后到期应判为观察期内")
	}
	if WBTrialExpired(future) {
		t.Fatalf("未到期不该判为已到期")
	}

	past := wbProviderWithMeta(map[string]string{
		MetaTrialUntil: time.Now().Add(-time.Minute).Format(time.RFC3339),
	})
	if WBInTrial(past) {
		t.Fatalf("一分钟前到期不该判为观察期内")
	}
	if !WBTrialExpired(past) {
		t.Fatalf("已过期应判为到期（触发探测）")
	}
}

func TestWBIsRestricted(t *testing.T) {
	if WBIsRestricted(wbProviderWithMeta(nil)) {
		t.Fatalf("没有 Meta 不应判为受限")
	}
	if WBIsRestricted(wbProviderWithMeta(map[string]string{MetaRestrictedAt: "  "})) {
		t.Fatalf("空值不应判为受限")
	}
	if !WBIsRestricted(wbProviderWithMeta(map[string]string{
		MetaRestrictedAt:     "2026-10-23T22:00:00+08:00",
		MetaRestrictedReason: "账号存在异常行为，已被限制使用",
	})) {
		t.Fatalf("有受限时间应判为受限")
	}
}
