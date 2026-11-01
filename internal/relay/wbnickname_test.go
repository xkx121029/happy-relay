package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// wbnickname_test.go — 验证改名不破坏账号其它属性（这是这个功能唯一的真风险）。
//
// 上游是「全量回写」语义：POST 什么就存什么。所以测试的重点不是「昵称改了没」，
// 而是「openid / unionid / wechat_phone_bound 这些绑定关系还在不在」——
// 少一个，这个号就丢了微信绑定，等于废了。

// wbFakeAccount 是一个最小可用替身：GET 返回带一堆属性的 representation，
// POST 记下收到的 body，之后 GET 返回更新后的内容。
func wbFakeAccount(t *testing.T, mutateReply func(rep map[string]any) map[string]any) (*httptest.Server, *map[string]any) {
	t.Helper()
	cur := map[string]any{
		"id":         "7ba9869e-180d-458f-a237-b2f7cc73f2f7",
		"username":   "18624423900",
		"enabled":    true,
		"emailVerified": false,
		"attributes": map[string]any{
			"nickname":               []any{"974****3"},
			"phoneNumberVerified":    []any{"true"},
			"openid:weixin:codebuddy": []any{"oX9-abc"},
			"unionid":                []any{"u-123"},
			"wechat_phone_bound":     []any{"1"},
			"tencentCloudUIN":        []any{"1000123456"},
		},
	}
	var posted map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wbAccountPath {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(cur)
		case http.MethodPost:
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			posted = body
			if mutateReply != nil {
				body = mutateReply(body)
			}
			if body != nil {
				cur = body // 模拟服务端真的存下来了
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	return srv, &posted
}

func testWBAccount() wbAccount {
	return wbAccount{Realm: "cn", AccessToken: "tok", UID: "u-1"}
}

// TestWBSetNicknameChangesOnlyNickname：改名成功，且其余属性一个不丢。
func TestWBSetNicknameChangesOnlyNickname(t *testing.T) {
	srv, posted := wbFakeAccount(t, nil)
	defer srv.Close()

	if err := wbSetNicknameAt(context.Background(), srv.URL, testWBAccount(), "林予安"); err != nil {
		t.Fatalf("改名应成功，实际：%v", err)
	}

	body := *posted
	if body == nil {
		t.Fatal("没有收到 POST")
	}
	attrs, _ := body["attributes"].(map[string]any)
	if attrs == nil {
		t.Fatal("回写体里没有 attributes")
	}
	// 昵称变了
	if got := wbAttrFirst(body, "nickname"); got != "林予安" {
		t.Fatalf("昵称应为 林予安，实际 %q", got)
	}
	// 其它绑定属性必须原样保留
	for _, k := range []string{"openid:weixin:codebuddy", "unionid", "wechat_phone_bound", "tencentCloudUIN", "phoneNumberVerified"} {
		if wbAttrFirst(body, k) == "" {
			t.Errorf("属性 %q 在回写时丢失了 —— 这会导致账号绑定关系被清空", k)
		}
	}
	// 顶层字段也要带回
	if body["id"] != "7ba9869e-180d-458f-a237-b2f7cc73f2f7" {
		t.Errorf("顶层 id 丢失：%v", body["id"])
	}
	if body["username"] != "18624423900" {
		t.Errorf("顶层 username 丢失：%v", body["username"])
	}
}

// TestWBSetNicknameVerifiesWrite：上游收下 204 但没真改（字段被过滤）时必须报错，
// 不能把「提交成功」当成「改名成功」写进面板。
func TestWBSetNicknameVerifiesWrite(t *testing.T) {
	srv, _ := wbFakeAccount(t, func(rep map[string]any) map[string]any {
		return nil // 丢弃：模拟服务端不接受这个字段
	})
	defer srv.Close()

	err := wbSetNicknameAt(context.Background(), srv.URL, testWBAccount(), "林予安")
	if err == nil {
		t.Fatal("上游未接受昵称时必须报错")
	}
	if !strings.Contains(err.Error(), "未接受") {
		t.Fatalf("错误信息应说明上游未接受，实际：%v", err)
	}
}

// TestWBSetNicknameRejectsBadInput：本地先挡掉空/过短昵称，不打上游。
func TestWBSetNicknameRejectsBadInput(t *testing.T) {
	srv, posted := wbFakeAccount(t, nil)
	defer srv.Close()

	cases := []string{"", "  ", "林"}
	for _, c := range cases {
		if err := wbSetNicknameAt(context.Background(), srv.URL, testWBAccount(), c); err == nil {
			t.Errorf("昵称 %q 应被拒绝", c)
		}
	}
	if *posted != nil {
		t.Error("非法输入不该发出 POST")
	}
}

// TestWBSetNicknameNoToken：没有令牌时直接报错。
func TestWBSetNicknameNoToken(t *testing.T) {
	acc := wbAccount{Realm: "cn"}
	if err := WBSetNickname(context.Background(), acc, "林予安"); err == nil {
		t.Fatal("无令牌时应报错")
	}
}

// TestWBSetNicknameUpstreamUnauthorized：401 时错误信息要带上游原文，便于排查。
func TestWBSetNicknameUpstreamUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_token"}`))
	}))
	defer srv.Close()

	err := wbSetNicknameAt(context.Background(), srv.URL, testWBAccount(), "林予安")
	if err == nil {
		t.Fatal("401 时应报错")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Fatalf("错误信息应含状态码，实际：%v", err)
	}
}

// TestWBRandomNicknameBranches：三档生成都能覆盖，且都不为空、无异常字符。
func TestWBRandomNicknameBranches(t *testing.T) {
	// 姓名档：姓 + 名，两个字以上，纯汉字
	name := wbRandomNickname(0.1, 3)
	if len([]rune(name)) < 2 {
		t.Errorf("姓名档太短：%q", name)
	}
	// 网名档：应命中别名池
	alias := wbRandomNickname(0.7, 5)
	if alias != wbPick(wbNickAlias, 5) {
		t.Errorf("网名档未取别名池：%q", alias)
	}
	// 带数字档：末两位是数字
	withNum := wbRandomNickname(0.95, 42)
	if !strings.HasSuffix(withNum, "42") {
		t.Errorf("数字档后缀不符：%q", withNum)
	}
}

// TestWBRandomNicknameVariety：一批 300 个昵称要有足够多样性，
// 否则整批号还是会看着像同一套规则生成的。
func TestWBRandomNicknameVariety(t *testing.T) {
	seen := map[string]int{}
	for i := 0; i < 300; i++ {
		seen[WBRandomNickname()]++
	}
	if len(seen) < 120 {
		t.Fatalf("多样性不足：300 次只生成 %d 个不同昵称", len(seen))
	}
}

// TestWBPickNicknameAvoidsTaken：已有昵称不能被重复生成。
func TestWBPickNicknameAvoidsTaken(t *testing.T) {
	taken := map[string]bool{}
	for i := 0; i < 200; i++ {
		n := WBPickNickname(taken, 20)
		if taken[n] {
			t.Fatalf("生成了重名昵称：%q", n)
		}
		taken[n] = true
	}
}

// TestWBPickNicknameFallback：池子被占满时仍要返回一个可用值（带后缀），不能空转。
func TestWBPickNicknameFallback(t *testing.T) {
	// tries=0 走默认 20；构造一个「永远冲突」的集合是不可能的（池子很大），
	// 这里只验证 tries 参数被正确接受且返回值非空。
	if n := WBPickNickname(map[string]bool{}, 0); n == "" {
		t.Fatal("tries=0 时应回退到默认次数并返回昵称")
	}
}
