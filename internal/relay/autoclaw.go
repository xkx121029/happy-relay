package relay

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/store"
)

// AutoGLM（智谱 autoclaw 客户端）账号渠道。
//
// 与 WorkBuddy 同一类形态：不是「填一个 API Key」，而是用手机号 + 短信验证码
// 登录客户端接口，换取 access_token / refresh_token，之后由本站代管续期；
// 调用模型时拿令牌直连客户端的反代端点。
//
// 客户端要求每个请求都带一套签名头（缺了直接 401/403）：
//
//	X-Auth-Appid:     100001
//	X-Auth-TimeStamp: unix 秒
//	X-Auth-Sign:      hex(SHA256("100001&<timestamp>&<secret>"))
//
// appid / secret 是客户端内置常量，来源：E:\account_office_decompiled 解包的
// C0395.m3450()。上游若更换常量，这里要同步更新。
const (
	// AutoClawDefaultBase 是客户端入口（含反代前缀），模型路径再拼 /v1/chat/completions。
	AutoClawDefaultBase = "https://autoglm-acceleration-api.zhipuai.cn/autoclaw-proxy/proxy/autoclaw"
	// AutoClawAuthHost 是账号接口所在域（登录 / 发码 / 刷新都挂在这里）。
	AutoClawAuthHost = "https://autoglm-acceleration-api.zhipuai.cn"

	autoClawAppID      = "100001"
	autoClawAppSecret  = "f327a8dd69decacbd47a7e388731f788"
	autoClawAppVersion = "1.18.5"
	autoClawSourceID   = "autoclaw"

	autoClawPathSendCode = "/userapi/v1/agent-send-code"
	autoClawPathLogin    = "/userapi/v1/agent-login"
	autoClawPathRefresh  = "/userapi/v1/refresh"
	// AutoClawModelConfigPath 是模型目录端点（不在 /v1/models 下）。
	AutoClawModelConfigPath = "/autoclaw-proxy/proxy/autoclaw-model-config"
)

// AutoClaw 渠道 Meta 键。令牌只落库、不下发前端。
const (
	MetaACAccessToken  = "access_token"
	MetaACRefreshToken = "refresh_token"
	MetaACExpiresAt    = "expires_at" // RFC3339
	MetaACPhone        = "phone"
	MetaACDeviceID     = "device_id"
	MetaACUserName     = "user_name"
	MetaACUserID       = "user_id"
	MetaACCookie       = "cookie"
)

// AutoClawToken 是登录 / 刷新返回的令牌集合。
type AutoClawToken struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	UserID       string
	UserName     string
	// Cookies 是登录/换票响应里的会话 Cookie。
	// 官方客户端是带 cookie jar 的，聊天接口可能要求会话与会话 Cookie 一致，
	// 只带 Bearer 会被网关回 406（空 body）。这里把 Set-Cookie 原样留存。
	Cookies []string
}

// AutoClawAuthHeaders 生成一套签名头（SHA-256）。
// 时间戳是当前时间，所以每次请求都要重算。
func AutoClawAuthHeaders() map[string]string {
	return autoClawSignedHeaders("sha256")
}

// autoClawSignedHeaders 按指定算法签名。
//
// 客户端在不同接口上用了两种哈希：常规接口（chat / 模型目录 / 发码 / 登录）用
// SHA-256，换票 /userapi/v1/refresh 用 MD5。搞混了上游只会回「请求签名有问题」，
// 这个坑实测踩过。
func autoClawSignedHeaders(algo string) map[string]string {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	raw := []byte(autoClawAppID + "&" + ts + "&" + autoClawAppSecret)
	var sign string
	if algo == "md5" {
		sum := md5.Sum(raw)
		sign = hex.EncodeToString(sum[:])
	} else {
		sum := sha256.Sum256(raw)
		sign = hex.EncodeToString(sum[:])
	}
	return map[string]string{
		"Content-Type":      "application/json",
		"Accept":            "application/json, text/plain, */*",
		"User-Agent":        "autoglm_app/1.0",
		"X-Version":         autoClawAppVersion,
		"X-Tm":              "mac",
		"X-Product":         autoClawSourceID,
		"X-Client-Type":     "pc",
		"X-Channel":         "official",
		"X-Lang":            "zh-CN",
		"X-Auth-Appid":      autoClawAppID,
		"X-Auth-TimeStamp":  ts,
		"X-Auth-Sign":       sign,
	}
}

// autoClawUpstream 构造一个只用于账号接口的临时 Upstream（不带渠道令牌）。
func autoClawUpstream() Upstream {
	return Upstream{
		BaseURL: AutoClawAuthHost,
		Headers: AutoClawAuthHeaders(),
		Client:  &http.Client{Transport: PooledTransport()},
	}
}

// AutoClawSendCode 发送短信验证码。
func AutoClawSendCode(ctx context.Context, phone, deviceID string) error {
	if strings.TrimSpace(phone) == "" {
		return errors.New("请填写手机号")
	}
	body := map[string]any{
		"phone":     phone,
		"source_id": autoClawSourceID,
		"device_id": deviceID,
	}
	resp, err := doJSON(ctx, autoClawUpstream(), "POST", AutoClawAuthHost+autoClawPathSendCode, nil, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return fmt.Errorf("验证码接口返回不是 JSON：%w", err)
	}
	if code := autoClawCode(out); code != 0 {
		msg := autoClawMsg(out)
		if msg == "" {
			msg = "code=" + strconv.Itoa(code)
		}
		return errors.New(msg)
	}
	return nil
}

// AutoClawLogin 用手机号 + 验证码换令牌。
func AutoClawLogin(ctx context.Context, phone, code, deviceID string) (AutoClawToken, error) {
	n, err := strconv.Atoi(strings.TrimSpace(code))
	if err != nil || n <= 0 {
		return AutoClawToken{}, errors.New("验证码要填数字")
	}
	body := map[string]any{
		"phone":     phone,
		"code":      n,
		"platform":  "web",
		"source_id": autoClawSourceID,
		"device_id": deviceID,
	}
	up := autoClawUpstream()
	jar, _ := cookiejar.New(nil)
	up.Client = &http.Client{Transport: PooledTransport(), Jar: jar}
	resp, err := doJSON(ctx, up, "POST", AutoClawAuthHost+autoClawPathLogin, nil, body)
	if err != nil {
		return AutoClawToken{}, err
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return AutoClawToken{}, fmt.Errorf("登录接口返回不是 JSON：%w", err)
	}
	if c := autoClawCode(out); c != 0 {
		msg := autoClawMsg(out)
		if msg == "" {
			msg = "code=" + strconv.Itoa(c)
		}
		return AutoClawToken{}, errors.New(msg)
	}
	data, _ := out["data"].(map[string]any)
	if data == nil {
		return AutoClawToken{}, errors.New("登录响应缺少 data")
	}
	tk := autoClawTokenFrom(data, phone)
	// 收集本次响应写入的会话 Cookie。
	for _, c := range jar.Cookies(resp.Request.URL) {
		tk.Cookies = append(tk.Cookies, c.Name+"="+c.Value)
	}
	return tk, nil
}

// AutoClawRefresh 用 refresh_token 换新令牌（官方是轮换式：旧 refresh 会作废）。
//
// 注意两点与其它接口不同：签名用 MD5；body 要带 source_id 与 device_id，
// 设备号变了上游会当作新设备拒绝换票。
func AutoClawRefresh(ctx context.Context, refreshToken, deviceID string) (AutoClawToken, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return AutoClawToken{}, errors.New("缺少 refresh_token，需要重新登录")
	}
	body := map[string]any{
		"refresh_token": refreshToken,
		"source_id":     autoClawSourceID,
	}
	if deviceID != "" {
		body["device_id"] = deviceID
	}
	up := autoClawUpstream()
	up.Headers = autoClawSignedHeaders("md5")
	jar, _ := cookiejar.New(nil)
	up.Client = &http.Client{Transport: PooledTransport(), Jar: jar}
	resp, err := doJSON(ctx, up, "POST", AutoClawAuthHost+autoClawPathRefresh, nil, body)
	if err != nil {
		return AutoClawToken{}, err
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return AutoClawToken{}, fmt.Errorf("刷新接口返回不是 JSON：%w", err)
	}
	if c := autoClawCode(out); c != 0 {
		msg := autoClawMsg(out)
		if msg == "" {
			msg = "code=" + strconv.Itoa(c)
		}
		return AutoClawToken{}, errors.New(msg)
	}
	// 刷新的返回可能是 {data:{...}}，也可能直接是顶层令牌，两种都兼容。
	if data, ok := out["data"].(map[string]any); ok {
		tk := autoClawTokenFrom(data, "")
		if tk.AccessToken == "" {
			log.Printf("WARN: [autoclaw] 换票响应里没有 access_token，data keys=%v", autoClawKeys(data))
		}
		return tk, nil
	}
	tk := autoClawTokenFrom(out, "")
	if tk.AccessToken == "" {
		log.Printf("WARN: [autoclaw] 换票响应里没有 access_token，top keys=%v", autoClawKeys(out))
	}
	return tk, nil
}

// autoClawKeys 只取键名，便于在日志里排查结构差异（绝不打印令牌值）。
func autoClawKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// autoClawTokenFrom 解析令牌字段，兼容 access_token / token 两种命名。
func autoClawTokenFrom(data map[string]any, phone string) AutoClawToken {
	str := func(k string) string {
		if v, ok := data[k].(string); ok {
			return v
		}
		return ""
	}
	t := AutoClawToken{AccessToken: str("access_token")}
	if t.AccessToken == "" {
		t.AccessToken = str("token")
	}
	t.RefreshToken = str("refresh_token")
	t.UserID = str("user_id")
	if t.UserID == "" {
		t.UserID = str("uid")
	}
	t.UserName = str("user_name")
	if t.UserName == "" {
		t.UserName = str("userName")
	}
	if t.UserName == "" {
		t.UserName = phone
	}
	// expires_at 可能是秒或毫秒；官方也有 expires_in 的写法。
	if v, ok := data["expires_at"]; ok {
		if f, ok := autoClawFloat(v); ok && f > 0 {
			if f > 1e12 {
				t.ExpiresAt = time.UnixMilli(int64(f))
			} else {
				t.ExpiresAt = time.Unix(int64(f), 0)
			}
		}
	}
	if t.ExpiresAt.IsZero() {
		if f, ok := autoClawFloat(data["expires_in"]); ok && f > 0 {
			t.ExpiresAt = time.Now().Add(time.Duration(f) * time.Second)
		}
	}
	return t
}

func autoClawFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	}
	return 0, false
}

func autoClawCode(out map[string]any) int {
	if v, ok := autoClawFloat(out["code"]); ok {
		return int(v)
	}
	return 0
}

func autoClawMsg(out map[string]any) string {
	for _, k := range []string{"msg", "errmsg", "message"} {
		if v, ok := out[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// AutoClawExpiry 从渠道 Meta 取令牌到期时间。
func AutoClawExpiry(meta map[string]string) time.Time {
	raw := strings.TrimSpace(meta[MetaACExpiresAt])
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	return time.Time{}
}

// AutoClawLoggedIn 判断渠道是否已拿到令牌，供面板展示。
func AutoClawLoggedIn(p store.Provider) bool {
	return p.Kind == store.KindAutoClaw && strings.TrimSpace(p.Meta[MetaACAccessToken]) != ""
}

// AutoClawModel 是模型目录里的一条记录。
type AutoClawModel struct {
	ID            string
	ContextLength int
	MaxTokens     int
	Reasoning     bool
	SupportsImage bool
	// CreditFactor 是倍率（creditCostFactor），1 表示基础价。
	CreditFactor float64
	Tooltip      string
	// AvailableFrom 非空且未到时间时，该模型当前不可用（上游按可用区间投放）。
	AvailableFrom time.Time
}

// AutoClawFetchModels 拉模型目录。
//
// 端点不是标准 /v1/models，而是 /autoclaw-proxy/proxy/autoclaw-model-config，
// 响应结构各家版本不一，这里按客户端源码的兼容顺序取值：
//
//	顶层 models | list | data(数组) | data.models | data.model_list
func AutoClawFetchModels(ctx context.Context, accessToken string) ([]AutoClawModel, error) {
	if strings.TrimSpace(accessToken) == "" {
		return nil, errors.New("该渠道尚未登录")
	}
	headers := AutoClawAuthHeaders()
	headers["Authorization"] = "Bearer " + accessToken
	headers["X-Authorization"] = "Bearer " + accessToken

	req, err := http.NewRequestWithContext(withContext(ctx), http.MethodGet, AutoClawAuthHost+AutoClawModelConfigPath, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: PooledTransport()}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("模型目录接口返回 %d：%s", resp.StatusCode, truncateText(string(raw), 200))
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("模型目录不是合法 JSON：%w", err)
	}
	items := autoClawPickList(out)
	models := make([]AutoClawModel, 0, len(items))
	for _, it := range items {
		obj, ok := it.(map[string]any)
		if !ok {
			continue
		}
		id := autoClawFirstString(obj, "id", "model", "model_id", "name")
		if id == "" {
			continue
		}
		m := AutoClawModel{ID: id}
		m.ContextLength = int(autoClawFirstFloat(obj, "contextWindow", "context_length", "contextLength", "maxInputTokens"))
		m.MaxTokens = int(autoClawFirstFloat(obj, "maxTokens", "max_tokens"))
		m.CreditFactor = autoClawFirstFloat(obj, "creditCostFactor", "credit_cost_factor", "creditFactor")
		m.Tooltip = autoClawFirstString(obj, "tooltip", "description", "desc")
		if b, ok := obj["reasoning"].(bool); ok {
			m.Reasoning = b
		}
		if in, ok := obj["input"].([]any); ok {
			for _, tag := range in {
				if s, ok := tag.(string); ok && strings.EqualFold(s, "image") {
					m.SupportsImage = true
				}
			}
		}
		// availability.from：未到时间的不投放给用户
		if avail, ok := obj["availability"].(map[string]any); ok {
			if from := autoClawFirstString(avail, "from"); from != "" {
				if t, err := time.Parse(time.RFC3339, from); err == nil {
					m.AvailableFrom = t
				}
			}
		}
		models = append(models, m)
	}
	return models, nil
}

// autoClawPickList 按兼容顺序从响应里取出模型数组。
func autoClawPickList(out any) []any {
	root, _ := out.(map[string]any)
	if root == nil {
		if arr, ok := out.([]any); ok {
			return arr
		}
		return nil
	}
	if arr, ok := root["models"].([]any); ok {
		return arr
	}
	if arr, ok := root["list"].([]any); ok {
		return arr
	}
	switch data := root["data"].(type) {
	case []any:
		return data
	case map[string]any:
		if arr, ok := data["models"].([]any); ok {
			return arr
		}
		if arr, ok := data["model_list"].([]any); ok {
			return arr
		}
		if arr, ok := data["list"].([]any); ok {
			return arr
		}
	}
	return nil
}

func autoClawFirstString(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func autoClawFirstFloat(obj map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if f, ok := autoClawFloat(obj[k]); ok {
			return f
		}
	}
	return 0
}

func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// AutoClawMapModel 把对外模型名映射成上游认的名字。
//
// 客户端只认带 zai_ / zaicoding_ 前缀的 ID，直接传 "auto" 或 "glm-5.3" 会被上游
// 当成空模型走默认值，表现为「调用成功但不是你要的那个模型」，所以要按源码
// mo218 的规则映射一遍。
func AutoClawMapModel(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return "zai_auto"
	}
	if strings.HasPrefix(n, "zai_") || strings.HasPrefix(n, "zaicoding_") {
		return name
	}
	switch {
	case n == "auto" || n == "main-auto":
		return "zai_auto"
	case strings.Contains(n, "glm-5.3-flashx-legal"):
		return "zai_glm-5.3-flashx-legal"
	case strings.Contains(n, "glm-5.3-flash"):
		return "zai_glm-5.3-flash"
	case strings.Contains(n, "glm-5.3"):
		return "zaicoding_glm-5.3"
	case strings.Contains(n, "glm-x-preview"):
		return "zai_glm-x-preview"
	case strings.Contains(n, "auto-fast"):
		return "zai_auto-fast"
	}
	return "zai_auto"
}

// ---------- 适配器 ----------

// AutoClawAdapter 复用 OpenAI 协议（该端点与 OpenAI 兼容），
// 只在发请求前把账号令牌与签名头贴上。
type AutoClawAdapter struct {
	st    *store.Store
	inner OpenAIAdapter
}

// prepare 注入令牌与签名头；令牌临期或为空时先用 refresh_token 换一次。
func (a *AutoClawAdapter) prepare(ctx context.Context, up Upstream) (Upstream, error) {
	p := up.Provider
	token := strings.TrimSpace(p.Meta[MetaACAccessToken])
	refresh := strings.TrimSpace(p.Meta[MetaACRefreshToken])
	exp := AutoClawExpiry(p.Meta)

	needRefresh := token == "" || (!exp.IsZero() && time.Now().After(exp.Add(-5*time.Minute)))
	if needRefresh && refresh != "" {
		tk, err := AutoClawRefresh(ctx, refresh, p.Meta[MetaACDeviceID])
		if err == nil && tk.AccessToken != "" {
			token = tk.AccessToken
			a.persist(p, tk)
		} else if token == "" {
			if err != nil {
				return up, fmt.Errorf("AutoGLM 令牌刷新失败：%w", err)
			}
			return up, errors.New("AutoGLM 令牌刷新失败，请重新登录")
		}
	}
	if token == "" {
		return up, errors.New("该 AutoGLM 渠道尚未登录，请先在渠道详情里用手机号验证码完成授权")
	}

	up.APIKey = token
	// 复制一份头再改，避免并发请求共用同一个 map 造成竞态。
	hdrs := make(map[string]string, len(up.Headers)+16)
	for k, v := range up.Headers {
		hdrs[k] = v
	}
	for k, v := range AutoClawAuthHeaders() {
		hdrs[k] = v
	}
	// 客户端在聊天接口上同时发 Authorization 与 X-Authorization，两者都带；
	// 只发一个上游会回 401 Invalid token。
	hdrs["Authorization"] = "Bearer " + token
	hdrs["X-Authorization"] = "Bearer " + token
	if ck := strings.TrimSpace(p.Meta[MetaACCookie]); ck != "" {
		hdrs["Cookie"] = ck
	}
	up.Headers = hdrs
	return up, nil
}

// persist 把刷新后的令牌写回渠道 Meta。重读最新对象再改，避免整行回写覆盖别的字段。
func (a *AutoClawAdapter) persist(p store.Provider, tk AutoClawToken) {
	if a.st == nil || p.ID == 0 {
		return
	}
	fresh, err := a.st.GetProvider(p.ID)
	if err != nil {
		return
	}
	meta := fresh.Meta
	if meta == nil {
		meta = map[string]string{}
	}
	meta[MetaACAccessToken] = tk.AccessToken
	if tk.RefreshToken != "" {
		meta[MetaACRefreshToken] = tk.RefreshToken
	}
	if !tk.ExpiresAt.IsZero() {
		meta[MetaACExpiresAt] = tk.ExpiresAt.Format(time.RFC3339)
	}
	if tk.UserID != "" {
		meta[MetaACUserID] = tk.UserID
	}
	if tk.UserName != "" {
		meta[MetaACUserName] = tk.UserName
	}
	fresh.Meta = meta
	_, _ = a.st.SaveProvider(fresh)
}

func (a *AutoClawAdapter) Chat(ctx context.Context, up Upstream, m store.Model, in *ChatInput, emit StreamFunc) (*ChatOutput, error) {
	up, err := a.prepare(ctx, up)
	if err != nil {
		return nil, err
	}
	// 上游只认带前缀的模型 ID，且要同时放进 X-Request-Model 头（客户端行为）。
	mm := m
	mm.UpstreamName = AutoClawMapModel(m.UpstreamName)
	up.Headers["X-Request-Model"] = mm.UpstreamName
	// 聊天接口的 Accept 与其它接口不同：客户端这里固定要事件流。
	// 用通用接口那套 "application/json, */*" 会被上游回 406。
	up.Headers["Accept"] = "text/event-stream, application/json"
	return a.inner.Chat(ctx, up, mm, in, emit)
}

func (a *AutoClawAdapter) Image(ctx context.Context, up Upstream, m store.Model, in *ImageInput) (*ImageOutput, error) {
	up, err := a.prepare(ctx, up)
	if err != nil {
		return nil, err
	}
	return a.inner.Image(ctx, up, m, in)
}

func (a *AutoClawAdapter) Embedding(ctx context.Context, up Upstream, m store.Model, in *EmbeddingInput) (*EmbeddingOutput, error) {
	up, err := a.prepare(ctx, up)
	if err != nil {
		return nil, err
	}
	return a.inner.Embedding(ctx, up, m, in)
}

func (a *AutoClawAdapter) Speech(ctx context.Context, up Upstream, m store.Model, in *SpeechInput) (*SpeechOutput, error) {
	up, err := a.prepare(ctx, up)
	if err != nil {
		return nil, err
	}
	return a.inner.Speech(ctx, up, m, in)
}

func (a *AutoClawAdapter) Transcription(ctx context.Context, up Upstream, m store.Model, in *TranscriptionInput) (*TranscriptionOutput, error) {
	up, err := a.prepare(ctx, up)
	if err != nil {
		return nil, err
	}
	return a.inner.Transcription(ctx, up, m, in)
}

// AutoClawProbeChat 用渠道令牌向聊天接口发一次最小请求，返回状态码与响应片段。
// 只用于面板的「连通自检」：能区分「签名/鉴权不过」和「请求形态不对」。
//
// stream 决定请求体是否带 stream:true；withSystem 决定是否注入客户端固定 system 提示词。
func AutoClawProbeChat(ctx context.Context, token string, stream, withSystem bool) (int, string, error) {
	return AutoClawProbeChatVariant(ctx, token, stream, withSystem, "full", "zai_auto", "zai_auto")
}

// AutoClawProbeChatVariant 是自检的变体入口：variant 用来去掉某些请求头，
// model 用来换模型，专门定位 406 这类「网关直接拒绝、body 为空」的触发条件。
func AutoClawProbeChatVariant(ctx context.Context, token string, stream, withSystem bool, variant, bodyModel, reqModel string) (int, string, error) {
	model := bodyModel
	msgs := []any{map[string]any{"role": "user", "content": "ping"}}
	if withSystem {
		msgs = append([]any{map[string]any{"role": "system", "content": autoClawSystemPrompt}}, msgs...)
	}
	body := map[string]any{
		"model":      model,
		"messages":   msgs,
		"max_tokens": 8,
	}
	if stream {
		body["stream"] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	hdrs := AutoClawAuthHeaders()
	hdrs["Authorization"] = "Bearer " + token
	hdrs["X-Authorization"] = "Bearer " + token
	hdrs["Accept"] = "text/event-stream, application/json"
	hdrs["X-Request-Model"] = reqModel
	// Go 的 Transport 默认加 Accept-Encoding: gzip，SSE 端点不接受压缩协商时
	// 网关直接回 406 且 body 为空（看起来像「鉴权通过但请求诡异」）。
	// 显式声明 identity，关掉这条自动行为。
	hdrs["Accept-Encoding"] = "identity"
	// split-model 复刻客户端行为：body.model 用原始名（auto），
	// X-Request-Model 才用映射后的 zai_auto。两者混用会被上游判非法。
	if variant == "split-model" {
		body["model"] = "auto"
		hdrs["X-Request-Model"] = "zai_auto"
	}
	// 客户端 OkHttp 用的媒体类型带 charset，网关可能严格匹配 Content-Type。
	if variant == "charset" {
		hdrs["Content-Type"] = "application/json; charset=utf-8"
	}
	switch variant {
	case "only-xauth":
		delete(hdrs, "Authorization")
	case "xauth-bare":
		hdrs["X-Authorization"] = token
	case "auth-bare":
		hdrs["Authorization"] = token
		delete(hdrs, "X-Authorization")
	case "no-request-model":
		delete(hdrs, "X-Request-Model")
	case "no-accept":
		delete(hdrs, "Accept")
	case "only-authorization":
		delete(hdrs, "X-Authorization")
	case "browser-ua":
		hdrs["User-Agent"] = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}

	raw, _ := json.Marshal(body)
	// bad-path 用来判别 406 是「网关层拦 POST」还是「业务层拒绝」：
	// 不存在路径也 406 → 网关/风控；返回 404 → 请求确实进了应用。
	url := AutoClawDefaultBase + "/v1/chat/completions"
	if variant == "bad-path" {
		url = AutoClawDefaultBase + "/v1/__nonexistent__"
	}
	req, err := http.NewRequestWithContext(withContext(ctx), http.MethodPost, url, strings.NewReader(string(raw)))
	if err != nil {
		return 0, "", err
	}
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: PooledTransport()}
	if variant == "http1" {
		// 部分网关对 HTTP/2 的 POST 直接回 406（空 body），
		// 强制走 HTTP/1.1 可验证是不是这层在拦。
		client = &http.Client{Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			ForceAttemptHTTP2:   false,
			TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{},
			DisableCompression:  true,
			MaxIdleConnsPerHost: 4,
		}}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	buf, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	// 406 这类错误网关常给空 body，把关键响应头一起带出来便于判断。
	for _, k := range []string{"Content-Type", "Server", "X-RateLimit-Remaining", "Www-Authenticate"} {
		if v := resp.Header.Get(k); v != "" {
			buf = append(buf, []byte(" | "+k+": "+v)...)
		}
	}
	return resp.StatusCode, truncateText(string(buf), 300), nil
}

// autoClawSystemPrompt 是客户端在 messages[0] 注入的固定提示词。
// 上游可能据此判定「请求来自官方客户端」，缺失时行为未知，自检里可对照。
const autoClawSystemPrompt = "You are a personal assistant running inside OpenClaw.\n\n## Tooling\nAvailable tools are policy-filtered. Names are case-sensitive; call exactly as listed.\n"
