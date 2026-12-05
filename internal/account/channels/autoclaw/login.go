package autoclaw

// 登录 spec：AutoGLM 走专属短信验证流程（面板 /api/providers/{id}/autoclaw/*，
// 见 relay/autoclaw*.go），不是通用 LoginFlow，这里只注册元数据供前端/校验用。

import "happy-relay/internal/account/channel"

func init() {
	channel.RegisterLoginSpec(channel.LoginSpec{
		Channel: "autoclaw", Name: "AutoGLM 智谱", Mode: channel.LoginModeSMS,
		Hint: "输入手机号，走 AutoGLM 专属短信验证流程",
	})
}
