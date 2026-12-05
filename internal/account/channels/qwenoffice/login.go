package qwenoffice

// 网页内授权 spec：千问办公（解包 fc.java + z9.java，WebView 登录抓 Cookie，
// Refresh 用 Cookie 调 /user/info 提取 JWT）。

import "happy-relay/internal/account/channel"

func init() {
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: "qwen_office", Name: "千问办公", Mode: channel.LoginModeBrowser,
		StartURL: "https://qwenwork.cn/signin?return_to=%2Fapp%2F",
		Hosts:    []string{"qwenwork.cn", "www.qwenwork.cn", "gateway.qwenwork.cn"},
		Hint:     "用手机号或扫码登录千问办公，进入工作台后点「完成登录」",
	})
}
