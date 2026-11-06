package api

// WorkBuddy 官方授权的可复用逻辑。
//
// 为什么要抽出来：原来的授权流程全部写在 HTTP handler 里（handleWBAuthStart /
// handleWBAuthPoll），agent 工具调不到——agent 只能拿到 provider 列表和探测结果，
// 无法给 WorkBuddy 渠道授权，于是「agent 也不能处理 WorkBuddy 上游」。
//
// 这里把核心逻辑抽成普通函数：HTTP handler 与 agent 工具共用同一份实现，
// 不会出现两套行为。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbAuthStartResult 是发起授权的结果。
type wbAuthStartResult struct {
	State   string `json:"state"`
	AuthURL string `json:"auth_url"`
	Realm   string `json:"realm"`
}

// wbAuthPollResult 是轮询授权的结果。
type wbAuthPollResult struct {
	// Pending 为 true 表示用户还没在浏览器完成登录，需要继续轮询。
	Pending bool `json:"pending"`
	// Detail 是 pending 时的说明。
	Detail string `json:"detail,omitempty"`
	// Account 是授权成功后的账号标识（昵称或 uid）。
	Account string `json:"account,omitempty"`
	// Imported 是自动导入的模型数。
	Imported int `json:"imported,omitempty"`
}

// wbAuthStart 向官方申请一个授权链接（第一步）。
// 拿到的链接有效期很短，用户要在浏览器里完成登录。
func (s *Server) wbAuthStart(ctx context.Context, p store.Provider, realm string) (*wbAuthStartResult, error) {
	realm = relay.WBResolveRealm(realm, "")
	base := relay.WBBase(realm)

	data, status, err := wbEnvelopeCall(ctx, http.MethodPost,
		base+"/v2/plugin/auth/state?platform=CLI", wbLoginHeaders(realm), bytes.NewReader([]byte("{}")), strings.TrimSpace(p.Meta["proxy"]))
	if err != nil {
		return nil, fmt.Errorf("获取授权链接失败（HTTP %d）：%w", status, err)
	}
	var st struct {
		State   string `json:"state"`
		AuthURL string `json:"authUrl"`
	}
	if err := json.Unmarshal(data, &st); err != nil || st.State == "" || st.AuthURL == "" {
		return nil, fmt.Errorf("授权服务未返回 state/authUrl，请稍后重试")
	}
	if p.Meta == nil {
		p.Meta = map[string]string{}
	}
	p.Meta["state"] = st.State
	p.Meta["auth_url"] = st.AuthURL
	p.Meta["realm"] = realm
	p.Meta["login_state"] = "1"
	if _, err := s.st.SaveProvider(p); err != nil {
		return nil, fmt.Errorf("保存授权状态失败：%w", err)
	}
	return &wbAuthStartResult{State: st.State, AuthURL: st.AuthURL, Realm: realm}, nil
}

// wbAuthPoll 轮询授权结果（第二步）。
// 用户在浏览器完成登录后调用；拿到令牌就写进渠道并自动导入官方模型。
func (s *Server) wbAuthPoll(ctx context.Context, p store.Provider) (*wbAuthPollResult, error) {
	state := p.Meta["state"]
	realm := p.Meta["realm"]
	if state == "" || p.Meta["login_state"] == "" {
		return nil, fmt.Errorf("没有等待中的授权，请先调 wb_auth_start 获取授权链接")
	}
	base := relay.WBBase(realm)
	headers := wbLoginHeaders(realm)

	// token 端点：pending 时业务 code 非 0；完成时 code=0 + 令牌组。
	data, status, err := wbEnvelopeCall(ctx, http.MethodGet,
		base+"/v2/plugin/auth/token?state="+state, headers, nil, strings.TrimSpace(p.Meta["proxy"]))
	if err != nil {
		if status >= 500 {
			return nil, fmt.Errorf("授权服务异常（HTTP %d）：%w", status, err)
		}
		// 4xx / 业务失败：视为「还没登录完」，继续等。
		return &wbAuthPollResult{Pending: true, Detail: err.Error()}, nil
	}
	var tok struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
		Domain       string `json:"domain"`
	}
	if err := json.Unmarshal(data, &tok); err != nil || tok.AccessToken == "" {
		return &wbAuthPollResult{Pending: true, Detail: "等待登录完成"}, nil
	}

	// login/account 拿 uid/nickname（带 Bearer）。失败不阻断：昵称仅用于展示。
	var acct struct {
		UID          string `json:"uid"`
		EnterpriseID string `json:"enterpriseId"`
		Nickname     string `json:"nickname"`
	}
	acctHeaders := wbLoginHeaders(realm)
	acctHeaders["Authorization"] = "Bearer " + tok.AccessToken
	if acctData, _, errAcct := wbEnvelopeCall(ctx, http.MethodGet,
		base+"/v2/plugin/login/account?state="+state, acctHeaders, nil, strings.TrimSpace(p.Meta["proxy"])); errAcct == nil {
		_ = json.Unmarshal(acctData, &acct)
	}

	resolved := relay.WBResolveRealm(realm, tok.Domain)
	if p.Meta == nil {
		p.Meta = map[string]string{}
	}
	// 首次授权才触发自动接入；令牌作废后重新授权不算「新渠道」。
	firstAuth := p.Meta["access_token"] == ""
	p.Meta["access_token"] = tok.AccessToken
	p.Meta["refresh_token"] = tok.RefreshToken
	p.Meta["expires_at"] = fmt.Sprintf("%d", time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second).Unix())
	p.Meta["domain"] = tok.Domain
	p.Meta["realm"] = resolved
	p.Meta["uid"] = acct.UID
	p.Meta["enterprise_id"] = acct.EnterpriseID
	p.Meta["nickname"] = acct.Nickname
	// 记录来源：面板详情页要显示「这个号是怎么加进来的」。
	p.Meta[relay.MetaAddMethod] = "auth"
	// 清掉等待态。
	delete(p.Meta, "state")
	delete(p.Meta, "auth_url")
	delete(p.Meta, "login_state")
	// 重新授权拿到全新 refresh token，解除「已作废」熔断，自动续期随即恢复。
	delete(p.Meta, relay.MetaWBAuthInvalid)
	delete(p.Meta, relay.MetaWBAuthInvalidAt)
	delete(p.Meta, relay.MetaWBAuthInvalidWhy)
	// 官方入口写入渠道：chat 路径自带 /v2，base 不再补版本段。
	p.BaseURLs = []string{relay.WBBase(resolved)}
	p.NoVersionPath = true
	if _, err := s.st.SaveProvider(p); err != nil {
		return nil, fmt.Errorf("保存授权结果失败：%w", err)
	}
	log.Printf("workbuddy 渠道「%s」授权成功：%s（%s）", p.Name, acct.Nickname, resolved)

	// 新渠道首次授权：自动接到已有的纯 WorkBuddy 聚合模型上（纯追加、幂等）。
	if firstAuth {
		if _, _, e := s.wbAttachProviderToModels(p.ID); e != nil {
			log.Printf("WARN: [workbuddy] 渠道「%s」自动接入聚合模型失败：%v", p.Name, e)
		}
	}

	// 授权成功后立刻分配出口：这个号的第一次拉模型/第一次调用都用同一个 IP，
	// 不留「验证走本机、之后走代理」的裂口。
	if strings.TrimSpace(p.Meta["proxy"]) == "" {
		if spec, _, ok := s.wbAssignProxy(p); ok {
			log.Printf("workbuddy 渠道「%s」已自动分配出口代理：%s", p.Name, relay.MaskProxyForLog(spec))
		}
	}

	// 自动拉取模型（含注释与倍率）。失败不阻断授权结果，可手动重试导入。
	imported, importErr := s.wbImportModels(p, resolved, nil)
	if importErr != nil {
		log.Printf("workbuddy 渠道「%s」自动导入模型失败：%v", p.Name, importErr)
	}

	name := acct.Nickname
	if name == "" {
		name = acct.UID
	}
	if name == "" {
		name = "已授权账号"
	}
	return &wbAuthPollResult{Account: name, Imported: imported}, nil
}

// wbChannelAuthorized 判断 WorkBuddy 渠道是否已完成授权。
func wbChannelAuthorized(p store.Provider) bool {
	return p.Kind == store.KindWorkBuddy && strings.TrimSpace(p.Meta["access_token"]) != ""
}
