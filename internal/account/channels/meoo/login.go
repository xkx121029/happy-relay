package meoo

// 网页内授权 spec：秒悟 Meoo（解包 C25568.java，纯 Cookie 鉴权）。
// /api/auth/login_redirect 会 302 到阿里云统一登录（account.aliyun.com），
// 登录完跳回 meoo.com/aliyunLogin，所以这几个 host 都要放行。
// 无 Refresher：Cookie 落库即可用（CookieOnly）。

import "happy-relay/internal/account/channel"

func init() {
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: "meoo", Name: "秒悟 Meoo", Mode: channel.LoginModeBrowser,
		StartURL: "https://meoo.com/api/auth/login_redirect?redirect=%2F",
		Hosts: []string{
			"meoo.com", "www.meoo.com",
			"account.aliyun.com", "login.aliyun.com", "passport.aliyun.com",
		},
		Hint:       "在页面里用阿里云账号登录秒悟，登录成功跳回首页后点「完成登录」",
		CookieOnly: true,
	})
}
