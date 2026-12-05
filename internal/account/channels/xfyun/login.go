package xfyun

// 网页内授权 spec：讯飞星辰（解包 ck0.java，Cookie 登录，Models 里自动提取
// api_key）。无 Refresher：Cookie 落库即可用（CookieOnly）。

import "happy-relay/internal/account/channel"

func init() {
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: "xfyun", Name: "讯飞星辰", Mode: channel.LoginModeBrowser,
		StartURL: "https://agent.xfyun.cn/",
		Hosts: []string{
			"agent.xfyun.cn", "account.xfyun.cn", "login.xfyun.cn",
			"maas-api.cn-huabei-1.xf-yun.com",
		},
		Hint:       "用手机号登录（先滑块再填短信验证码），成功后点「完成登录」",
		CookieOnly: true,
	})
}
