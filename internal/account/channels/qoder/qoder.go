// Package qoder 复刻阿里云 Qoder（渠道 ID: qoder）的反代逻辑。
// 来源: rc.java + C2144.java。COSY 签名：MD5(meta + cosyKey + ts + body + path)，
// 其中 meta 里放 RSA 加密的随机 AES 密钥，Cosy-Key 头放 AES 加密的用户信息。
package qoder

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
	"happy-relay/internal/account/jx"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/account/util"
)

const (
	defaultHost     = "https://gateway.qoder.com.cn"
	defaultAuthHost = "https://openapi.qoder.com.cn"
	epChat          = "/algo/api/v2/service/pro/sse/agent_chat_generation?FetchKeys=llm_model_result&AgentId=agent_common&Encode=1"
	epModels        = "/algo/api/v2/model/list?Encode=1"
	epRefresh       = "/api/v1/deviceToken/refresh"
	cosyVersion     = "1.1.64"
)

// Adapter 实现 channel.Adapter 与 channel.Refresher。
type Adapter struct{}

// New 创建渠道实例。
func New() *Adapter { return &Adapter{} }

// ID 渠道标识。
func (a *Adapter) ID() string { return "qoder" }

// DefaultModel 由上游决定。
func (a *Adapter) DefaultModel() string { return "" }

func host(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("host", defaultHost), "/")
}

func authHost(acc *channel.Account) string {
	return strings.TrimRight(acc.Conf("authHost", defaultAuthHost), "/")
}

func uidOf(acc *channel.Account) string {
	return util.NonEmpty(acc.UserID, acc.ID, "anonymous")
}

// machine 复刻 C2144.m6222 的三个值。
func machine(uid string) (machineID, machineToken, machineType string) {
	machineID = util.Truncate(util.MD5HexStr("machine:"+uid), 36)
	machineType = util.Truncate(strings.ReplaceAll(util.MD5HexStr("machinetype:"+uid), "-", ""), 18)
	machineToken = util.Truncate(util.SHA512Base64URL("machinetoken:"+uid), 43)
	return
}

// deviceHeaders 复刻 m1805：openapi 域（/sash、/api/v1）的设备头构造。
// 官方 flag 语义（m1805 内 i&2 为 0 才跳过 auth → i&2!=0 时带 Bearer）：
//   i=10（签到）→ Bearer + Cosy-MachineToken 都带；i=20（换票）→ 只带 Bearer。
// 2026-12-06 修正：之前签到误用 gateway 域的 COSY Bearer 签名头，上游回
// TOKEN_INVALID——/sash 系端点要的是设备头 + Bearer，不是 /algo 系的 COSY 签名。
func deviceHeaders(acc *channel.Account, flags int, extra map[string]string) map[string]string {
	uid := uidOf(acc)
	const authBit, cosyBit = 1, 2
	h := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json, text/plain, */*",
		"User-Agent":   "qoder/1.0.0",
		// X-Request-ID 复刻：req<m6221(uid,"req")>-<nano%1e6 补零 6 位>
		"X-Request-ID": util.Truncate(util.MD5HexStr("req:"+uid), 36) + "-" + util.Truncate(util.Itoa(util.NowSec()%1000000), 6),
		"X-Machine-ID": util.Truncate(util.MD5HexStr("machine:"+uid), 36),
		"X-Session-ID": util.Truncate(util.MD5HexStr("session:"+uid), 36),
	}
	if flags&authBit != 0 {
		h["Authorization"] = "Bearer " + acc.GetToken()
	}
	if flags&cosyBit != 0 {
		_, mToken, mType := machine(uid)
		h["Cosy-MachineToken"] = mToken
		h["Cosy-MachineType"] = mType
	}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

// sign 复刻 m1797。
func sign(acc *channel.Account, fullURL, body, modelKey string, isChat bool, accept string) map[string]string {
	uid := uidOf(acc)
	tok := acc.GetToken()
	rand16 := util.Truncate(util.UUIDNoDash(), 16)

	orgID, orgName := acc.EnterpriseID, ""
	if orgID != "" {
		if i := strings.Index(orgID, "|"); i >= 0 {
			orgName = orgID[i+1:]
			orgID = orgID[:i]
		}
	}
	info := util.SortedJSON(map[string]any{
		"name":                 acc.Name,
		"aid":                  uid,
		"uid":                  uid,
		"yx_uid":               "",
		"organization_id":      orgID,
		"organization_name":    orgName,
		"user_type":            "personal_professional_trial",
		"security_oauth_token": tok,
		"refresh_token":        acc.RefreshToken,
	})
	infoEnc, keyEnc, err := util.CosyWrapInfo(info, []byte(rand16))
	if err != nil {
		infoEnc = ""
		keyEnc = ""
	}
	meta := base64.StdEncoding.EncodeToString([]byte(util.SortedJSON(map[string]any{
		"cosyVersion": cosyVersion,
		"ideVersion":  "",
		"info":        infoEnc, // AES 加密的用户信息（qc.f3067）
		"requestId":   util.UUID(),
		"version":     "v1",
	})))
	ts := util.Itoa(util.NowSec())
	path := urlPath(fullURL)
	raw := meta + "\n" + keyEnc + "\n" + ts + "\n" + body + "\n" + path
	auth := "Bearer COSY." + meta + "." + util.MD5HexStr(raw)

	mID, mToken, mType := machine(uid)
	h := map[string]string{
		"cosy-data-policy":  "AGREE",
		"content-type":      "application/json",
		"cosy-machinetype":  mType,
		"cosy-clienttype":   "5",
		"cosy-date":         ts,
		"cosy-user":         uid,
		"cosy-key":          keyEnc, // RSA 加密的随机 AES 密钥（qc.f3068）
		"accept":            accept,
		"cosy-clientip":     "169.254.198.161",
		"authorization":     auth,
		"accept-encoding":   "identity",
		"cosy-version":      cosyVersion,
		"cosy-machineid":    mID,
		"cosy-machinetoken": mToken,
		"login-version":     "v2",
		"user-agent":        "Go-http-client/2.0",
	}
	if isChat {
		h["cache-control"] = "no-cache"
	}
	if modelKey != "" {
		h["x-model-key"] = modelKey
		h["x-model-source"] = "system"
	}
	return h
}

func urlPath(fullURL string) string {
	u, err := url.Parse(fullURL)
	if err != nil || u.Path == "" {
		return "/"
	}
	p := u.Path
	if strings.HasPrefix(p, "/algo") {
		p = p[5:]
	}
	if p == "" {
		return "/"
	}
	return p
}

// Chat 聊天反代（请求体编码 + COSY 签名，SSE 透传）。
func (a *Adapter) Chat(ctx context.Context, acc *channel.Account, req *oai.Request) (*channel.Stream, error) {
	if acc.GetToken() == "" {
		return nil, channel.NewError(http.StatusUnauthorized, nil, "Qoder 未登录")
	}
	body := req.Clone()
	body.Set("stream", true)
	encoded := util.CosyBodyEncode(body.JSON())
	fullURL := host(acc) + acc.Conf("epChat", epChat)
	h := sign(acc, fullURL, encoded, req.Model(), true, "text/event-stream")

	resp, err := httpx.DoStream(ctx, http.MethodPost, fullURL, h, []byte(encoded))
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Qoder 请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	// 上游 SSE 是信封格式（OpenAI chunk 序列化在 body 字段里），需解封。
	return &channel.Stream{
		ContentType: "text/event-stream",
		Body:        resp.Body,
		Translate: func(w io.Writer, r io.Reader) error {
			return oai.TranslateEnvelopeSSE(w, r)
		},
	}, nil
}

// Models 模型列表。
func (a *Adapter) Models(ctx context.Context, acc *channel.Account) ([]oai.Model, error) {
	encoded := util.CosyBodyEncode(nil)
	fullURL := host(acc) + acc.Conf("epModels", epModels)
	h := sign(acc, fullURL, encoded, "", false, "application/json")
	resp, data, err := httpx.Do(ctx, http.MethodGet, fullURL, h, nil)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Qoder 模型列表请求失败: "+err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Qoder 模型列表返回非 JSON")
	}
	// 上游 /model/list 按场景分组返回（chat / assistant / qcode / byok_* 等），
	// chat 组即对话模型清单（2026-12-05 实测顶层键）。
	items := jx.PickMaps(root, "models", "data.models", "data.list", "data", "chat")
	out := make([]oai.Model, 0, len(items))
	for _, it := range items {
		id := util.NonEmpty(jx.Str(it, "key"), jx.Str(it, "id"), jx.Str(it, "model"), jx.Str(it, "name"))
		if id == "" {
			continue
		}
		m := oai.Model{ID: id, Object: "model", OwnedBy: "qoder"}
		m.Name = util.NonEmpty(jx.Str(it, "display_name"), jx.Str(it, "name"), id)
		m.Description = jx.Str(it, "description")
		if pf, ok := jx.Float(it, "price_factor"); ok && pf >= 0 {
			m.Credits = "x" + strings.TrimRight(strings.TrimRight(util.FormatFloat(pf), "0"), ".")
		}
		m.SupportsImages = jx.Bool(it, "is_vl")
		m.SupportsReasoning = jx.Bool(it, "is_reasoning")
		m.MaxInputTokens = jx.Int(it, "max_input_tokens")
		m.IsDefault = jx.Bool(it, "is_free")
		if v, ok := it["enable"].(bool); ok && !v {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

// Refresh 设备 token 刷新（无 Bearer、无机器头）。
// Refresh 换票（复刻 rc.mo213：POST /api/v1/deviceToken/refresh，带设备头 + 旧 Bearer，
// 官方 i=20 = auth 有、cosy 无）。响应解析 token/access_token/device_token 任一。
func (a *Adapter) Refresh(ctx context.Context, acc *channel.Account) (*channel.TokenSet, error) {
	rt := util.NonEmpty(acc.RefreshToken, acc.GetToken())
	if rt == "" {
		return nil, channel.NewError(http.StatusBadRequest, nil, "Qoder 缺少 refresh_token")
	}
	body, _ := util.MarshalNoEscape(map[string]any{"refresh_token": rt})
	h := deviceHeaders(acc, 1, nil) // auth=yes, cosy=no
	resp, data, err := httpx.Do(ctx, http.MethodPost, authHost(acc)+acc.Conf("epRefresh", epRefresh), h, body)
	if err != nil {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Qoder 换票失败: "+err.Error())
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, channel.ParseUpstreamError(resp.StatusCode, resp.Header, data)
	}
	var root map[string]any
	_ = json.Unmarshal(data, &root)
	// 官方解析顺序：token → access_token → device_token（全在根级）。
	tok := util.NonEmpty(jx.Str(root, "token"), jx.Str(root, "access_token"), jx.Str(root, "device_token"))
	if tok == "" {
		return nil, channel.NewError(http.StatusBadGateway, nil, "Qoder 换票响应缺少 access_token："+util.Truncate(string(data), 160))
	}
	newRT := util.NonEmpty(jx.Str(root, "refresh_token"), jx.Str(root, "refreshToken"), rt)
	acc.SetToken(tok)
	acc.RefreshToken = newRT
	set := &channel.TokenSet{AccessToken: tok, RefreshToken: newRT}
	// expires_at / expiresAt：秒时间戳或 RFC3339，官方 m1799 兼容两种。
	if v := jx.Int64(root, "expires_at"); v > 0 {
		if v < 1e12 {
			v *= 1000 // 秒 → 毫秒
		}
		set.ExpiresAt = v
	} else if v := jx.Int64(root, "expiresAt"); v > 0 {
		if v < 1e12 {
			v *= 1000
		}
		set.ExpiresAt = v
	}
	return set, nil
}
