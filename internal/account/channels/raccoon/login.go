package raccoon

// 网页内授权 spec：小浣熊官方登录页（解包 cd.java + C1839 WebView 分支 1）。

import "happy-relay/internal/account/channel"

func init() {
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: "raccoon", Name: "小浣熊", Mode: channel.LoginModeBrowser,
		StartURL: "https://xiaohuanxiong.com/login?redirect_url=%2F&lang=zh",
		Hosts:    []string{"xiaohuanxiong.com", "www.xiaohuanxiong.com"},
		Hint:     "在页面里登录小浣熊，登录成功跳到首页后点「完成登录」",
	})
}
