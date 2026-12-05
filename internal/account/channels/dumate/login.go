package dumate

// 网页内授权 spec：百度搭子只在官方 WebView 里登录（解包 C1143 / C1833），
// App 靠 CookieManager 读 Cookie；服务端复刻 = 共享代理引擎代理官方登录页抓
// Cookie（见 internal/api/account_browser.go），平台模块只提供起始页与白名单。

import (
	"net/url"

	"happy-relay/internal/account/channel"
)

func init() {
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: "dumate", Name: "百度搭子", Mode: channel.LoginModeBrowser,
		StartURL: "https://login.bce.baidu.com/?redirect=" + url.QueryEscape("https://console.bce.baidu.com/"),
		Hosts: []string{
			"login.bce.baidu.com", "console.bce.baidu.com", "dumate.baidu.com",
			"dumate-svc.baidu.com", "passport.baidu.com", "u.baidu.com",
		},
		Hint: "在页面里用百度账号登录，登录成功并跳到控制台后点「完成登录」",
	})
}
