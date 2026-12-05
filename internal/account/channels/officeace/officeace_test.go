package officeace

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPermissionValidateParse 复刻上游响应结构（subscription.model_info.*），
// 验证 appKey/appSecret/gateway/userName 的提取与签名头存在。
func TestPermissionValidateParse(t *testing.T) {
	var gotAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.Header.Get("X-Sdk-Date") == "" {
			t.Errorf("缺少 X-Sdk-Date 签名头")
		}
		if !strings.HasPrefix(r.URL.Path, "/v1/claw/client-permission-validate") {
			t.Errorf("路径不对：%s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"model_info": {
				"model_auth_info": {
					"model_app_key": "ak-123",
					"model_app_secret": "sk-456"
				},
				"model_api_url_base": "modelgw-0004.officeace.cn-southwest-2.huaweicloud-agentarts.com"
			},
			"subscription": { "user_name": "果办用户" }
		}`))
	}))
	defer up.Close()

	appKey, appSecret, gateway, userName, err := PermissionValidate(
		context.Background(), up.URL, "sts-ak", "sts-sk", "sts-token", "pid-1")
	if err != nil {
		t.Fatalf("权限校验失败：%v", err)
	}
	if appKey != "ak-123" || appSecret != "sk-456" {
		t.Fatalf("appKey/appSecret 提取错误：%q / %q", appKey, appSecret)
	}
	if gateway != "https://modelgw-0004.officeace.cn-southwest-2.huaweicloud-agentarts.com" {
		t.Fatalf("gateway 未补 https:// 前缀：%q", gateway)
	}
	if userName != "果办用户" {
		t.Fatalf("userName 提取错误：%q", userName)
	}
	if !strings.HasPrefix(gotAuth, "SDK-HMAC-SHA256 Access=sts-ak, ") {
		t.Fatalf("Authorization 不是 SDK-HMAC-SHA256 格式：%q", gotAuth)
	}
}

// TestPermissionValidateMissingFields 响应缺 app_key 时要报错而非静默通过。
func TestPermissionValidateMissingFields(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"subscription": {"model_info": {}}}`))
	}))
	defer up.Close()

	_, _, _, _, err := PermissionValidate(context.Background(), up.URL, "ak", "sk", "", "")
	if err == nil || !strings.Contains(err.Error(), "model_app_key") {
		t.Fatalf("缺字段应报错，实际：%v", err)
	}
}
