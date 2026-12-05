package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/channels/autoclaw"
	"happy-relay/internal/account/channels/codearts"
	"happy-relay/internal/account/channels/dumate"
	"happy-relay/internal/account/channels/loomy"
	"happy-relay/internal/account/channels/meoo"
	"happy-relay/internal/account/channels/minimax"
	"happy-relay/internal/account/channels/officeace"
	"happy-relay/internal/account/channels/qoder"
	"happy-relay/internal/account/channels/qwenoffice"
	"happy-relay/internal/account/channels/raccoon"
	"happy-relay/internal/account/channels/trae"
	"happy-relay/internal/account/channels/xfyun"
	"happy-relay/internal/account/oai"
	"happy-relay/internal/store"
)

// AccountAdapter 把「账号类办公客户端 12 家上游」的反代实现接进中转站。
//
// 这些上游各有各的鉴权（手机号登录、Cookie、华为云 AK/SK 签名、COSY 签名…），
// 单靠 base_url + 请求头表达不了。这里直接用 internal/account 下的渠道实现
// （从 E:\account_office_decompiled\网关实现 移植），中转站只负责：
// 选渠道 → 取凭据 → 调对应 channel.Adapter → 把 SSE 转成统一的 chat 输出。
//
// 渠道用同一个 kind（account），具体走哪家看 Meta["account_channel"]。
type AccountAdapter struct {
	st  *store.Store
	reg *channel.Registry
}

// AccountMetaChannel 是 Meta 里记录「走哪家上游」的键。
const AccountMetaChannel = "account_channel"

// newAccountRegistry 建一个注册好 12 家上游的注册表。
func newAccountRegistry() *channel.Registry {
	r := channel.NewRegistry()
	r.Register(autoclaw.New())
	r.Register(codearts.New())
	r.Register(dumate.New())
	r.Register(loomy.New())
	r.Register(meoo.New())
	r.Register(minimax.New())
	r.Register(officeace.New())
	r.Register(qoder.New())
	r.Register(qwenoffice.New())
	r.Register(raccoon.New())
	r.Register(trae.New())
	r.Register(xfyun.New())
	return r
}

// NewAccountAdapter 注册全部 12 家上游。
func NewAccountAdapter(st *store.Store) *AccountAdapter {
	return &AccountAdapter{st: st, reg: newAccountRegistry()}
}

// AccountChannelIDs 返回支持的上游标识列表（面板下拉用）。
func (a *AccountAdapter) AccountChannelIDs() []string { return a.reg.IDs() }

// Registry 暴露注册表，供探测/自检复用。
func (a *AccountAdapter) Registry() *channel.Registry { return a.reg }

// account 把中转站的渠道记录映射成 account 的账号凭据。
//
// 约定：令牌优先取 Meta["access_token"]（登录型渠道），其次取第一个密钥
// （粘贴型渠道）；其它字段按需从 Meta 里取。
// AccountFromProvider 把渠道记录映射成账号凭据（签到等跨包能力用）。
func AccountFromProvider(p store.Provider) *channel.Account { return accountFromProvider(p) }

func accountFromProvider(p store.Provider) *channel.Account {
	meta := p.Meta
	if meta == nil {
		meta = map[string]string{}
	}
	token := strings.TrimSpace(meta[MetaACAccessToken])
	if token == "" && len(p.APIKeys) > 0 {
		token = strings.TrimSpace(p.APIKeys[0])
	}
	acc := &channel.Account{
		ID:           strconv.FormatInt(p.ID, 10),
		Token:        token,
		RefreshToken: meta[MetaACRefreshToken],
		Cookie:       meta[MetaACCookie],
		UserID:       meta[MetaACUserID],
		Name:         meta[MetaACUserName],
		DeviceID:     meta[MetaACDeviceID],
		OrgCode:      meta["org_code"],
		MachineID:    meta["machine_id"],
		EnterpriseID: meta["enterprise_id"],
		AK:           meta["ak"],
		SK:           meta["sk"],
		ST:           meta["st"],
		ProjectID:    meta["pid"],
		AppKey:       meta["app_key"],
		AppSecret:    meta["app_secret"],
		Gateway:      meta["gateway"],
		ClientID:     meta["client_id"],
		JWK:          meta["jwk"],
	}
	// 老渠道凭据只存在 Cookie 字段的 JSON blob 里（登录端点早期不展开），
	// 专用键为空时从 blob 兜底取。纯 Cookie 渠道的 cookie 不是 JSON，跳过。
	if blob := parseCredentialBlob(meta[MetaACCookie]); blob != nil {
		fallback := func(dst *string, keys ...string) {
			if *dst != "" {
				return
			}
			for _, k := range keys {
				if v := strings.TrimSpace(blob[k]); v != "" {
					*dst = v
					return
				}
			}
		}
		fallback(&acc.RefreshToken, "rt", "refresh_token")
		fallback(&acc.UserID, "uid", "user_id")
		fallback(&acc.AK, "ak")
		fallback(&acc.SK, "sk")
		fallback(&acc.ST, "st")
		fallback(&acc.ProjectID, "pid", "project_id")
		fallback(&acc.AppKey, "appKey", "app_key", "appkey")
		fallback(&acc.AppSecret, "appSecret", "app_secret", "appsecret")
		fallback(&acc.Gateway, "gateway")
		fallback(&acc.ClientID, "cid", "client_id")
		fallback(&acc.JWK, "jwk")
	}
	acc.Options = map[string]string{}
	// 渠道自定义请求头里的非鉴权信息（UA / 客户端标识）当配置覆盖项传下去。
	for k, v := range p.Headers {
		acc.Options[strings.ToLower(k)] = RenderHeaderValue(v, token)
	}
	// 用户显式填了入口地址时，用它覆盖渠道默认 host（占位值不算）。
	if len(p.BaseURLs) > 0 {
		if u := strings.TrimRight(strings.TrimSpace(p.BaseURLs[0]), "/"); u != "" && !strings.Contains(u, "account.internal") {
			acc.Options["host"] = u
		}
	}
	return acc
}

// parseCredentialBlob 把 Cookie 字段里的多字段凭据 JSON 解出来；不是 JSON
// （纯 Cookie 串）或解析失败时返回 nil。
func parseCredentialBlob(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "{") {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

// adapterFor 取当前渠道对应的上游实现。
func (a *AccountAdapter) adapterFor(p store.Provider) (channel.Adapter, error) {
	id := strings.TrimSpace(p.Meta[AccountMetaChannel])
	// 老渠道（kind=autoclaw）没有 account_channel，按类型兜底到同名上游。
	if id == "" && p.Kind == store.KindAutoClaw {
		id = "autoclaw"
	}
	if id == "" {
		return nil, &channel.Error{Status: http.StatusBadRequest, Message: "该渠道没有指定上游（Meta.account_channel 为空）"}
	}
	ad, ok := a.reg.Get(id)
	if !ok {
		return nil, &channel.Error{Status: http.StatusBadRequest, Message: "未知上游：" + id}
	}
	return ad, nil
}

// Chat 走对应上游的聊天反代。
//
// 上游一律按流式请求（客户端实现就是流式），下游要不要流由 emit 决定：
// 非流式时把 SSE 聚合成完整响应再返回。
func (a *AccountAdapter) Chat(ctx context.Context, up Upstream, m store.Model, in *ChatInput, emit StreamFunc) (*ChatOutput, error) {
	// 上游只支持流式；emit 为 nil（客户端非流式请求）时换空 emit，
	// consumeStream 的聚合逻辑照常收集完整响应，否则调用即 panic（2026-12-05 线上事故）。
	if emit == nil {
		emit = func(StreamDelta) error { return nil }
	}
	// 令牌临期/为空时先用 refresh_token 换一次并落库，再取凭据。
	a.prepare(ctx, &up.Provider)
	ad, err := a.adapterFor(up.Provider)
	if err != nil {
		return nil, err
	}
	acc := accountFromProvider(up.Provider)

	// 客户端原始请求体透传，只改模型名；未知字段原样带给上游。
	raw := make(map[string]any, len(in.Raw)+2)
	for k, v := range in.Raw {
		raw[k] = v
	}
	if len(raw) == 0 {
		raw["messages"] = in.Messages
	}
	raw["model"] = m.UpstreamName
	// 上游只支持流式；非流式请求也先按流式拿，最后聚合。
	raw["stream"] = true
	if _, ok := raw["stream_options"]; !ok {
		raw["stream_options"] = map[string]any{"include_usage": true}
	}

	stream, err := ad.Chat(ctx, acc, oai.New(raw))
	if err != nil {
		if ue, ok := err.(*channel.Error); ok {
			return nil, &UpstreamError{StatusCode: ue.Status, Message: ue.Message}
		}
		return nil, err
	}
	if stream == nil || stream.Body == nil {
		return nil, &UpstreamError{StatusCode: http.StatusBadGateway, Message: "上游没有返回内容"}
	}

	body := io.ReadCloser(stream.Body)
	// 需要翻译的上游（如华为云/COSY 自定义 SSE）先在管道里转成 OpenAI chunk。
	if stream.Translate != nil {
		pr, pw := io.Pipe()
		go func() {
			_ = stream.Translate(pw, stream.Body)
			_ = pw.Close()
			_ = stream.Body.Close()
		}()
		body = pr
	}

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       body,
	}
	out, err := consumeStream(resp, m, in, emit)
	if err != nil {
		return nil, err
	}
	if out != nil {
		out.Model = m.Name
	}
	return out, nil
}

// Models 拉模型列表（探测用）。
func (a *AccountAdapter) Models(ctx context.Context, p store.Provider) ([]AccountModel, error) {
	a.prepare(ctx, &p)
	ad, err := a.adapterFor(p)
	if err != nil {
		return nil, err
	}
	list, err := ad.Models(ctx, accountFromProvider(p))
	if err != nil {
		return nil, err
	}
	out := make([]AccountModel, 0, len(list))
	for _, m := range list {
		out = append(out, AccountModel{
			ID:        m.ID,
			Name:      m.Name,
			MaxInput:  m.MaxInputTokens,
			MaxOutput: m.MaxOutputTokens,
			Credits:   m.Credits,
		})
	}
	return out, nil
}

// AccountModel 是翻译后的模型条目（避免 api 层直接依赖 account 类型）。
type AccountModel struct {
	ID        string
	Name      string
	MaxInput  int
	MaxOutput int
	Credits   string
}

// AccountModels 供 api 层探测使用：临时建注册表调对应上游的模型列表。
func AccountModels(ctx context.Context, p store.Provider) ([]AccountModel, error) {
	a := &AccountAdapter{reg: newAccountRegistry()}
	return a.Models(ctx, p)
}

// ---------- 不支持的模态 ----------

func (a *AccountAdapter) Image(ctx context.Context, up Upstream, m store.Model, in *ImageInput) (*ImageOutput, error) {
	return nil, ErrUnsupported
}

func (a *AccountAdapter) Embedding(ctx context.Context, up Upstream, m store.Model, in *EmbeddingInput) (*EmbeddingOutput, error) {
	return nil, ErrUnsupported
}

func (a *AccountAdapter) Speech(ctx context.Context, up Upstream, m store.Model, in *SpeechInput) (*SpeechOutput, error) {
	return nil, ErrUnsupported
}

func (a *AccountAdapter) Transcription(ctx context.Context, up Upstream, m store.Model, in *TranscriptionInput) (*TranscriptionOutput, error) {
	return nil, ErrUnsupported
}

// jsonBody 是给诊断/调试用的轻量序列化封装。
func jsonBody(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
