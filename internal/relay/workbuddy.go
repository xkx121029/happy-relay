package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"happy-relay/internal/store"
)

// workbuddy.go — WorkBuddy（CodeBuddy）官方渠道适配器。
//
// 与 OpenAIAdapter 的「反代 workbuddy2api 网关」模式不同，这里直连官方上游：
//   - cn     → https://copilot.tencent.com（Origin/Referer 为 www.codebuddy.cn）
//   - global → https://www.workbuddy.ai（Origin/Referer 同域）
//
// 授权走网页 CLI 设备授权（state → 浏览器登录 → token），令牌存渠道 Meta
// （见 api 层 wb-auth-* handler），本文件只负责「带着令牌说话」：
//
//	POST {base}/v2/chat/completions（cn/global 同路径）
//
// 上游协议整体与 OpenAI 兼容（SSE 流、usage、tool_calls），但有若干硬性差异，
// 不做翻译就会被 400（code=11101/11128）：
//   - 强制 stream:true（拒绝非流式）
//   - max_completion_tokens 只认 max_tokens
//   - tool_choice 只收字符串
//   - image_url 只收对象形态
//   - role 白名单不含 developer
//   - tool_calls 与 tool 结果必须配对完整
//
// 这些翻译集中在 wbPrepareBody；请求头集中在 wbChatHeaders（对齐官方桌面端指纹）。

// WorkBuddy 上游常量（与官方客户端行为对齐，来源 workbuddy2api 上游实现）。
const (
	wbBaseCN      = "https://copilot.tencent.com"
	wbBaseGlobal  = "https://www.workbuddy.ai"
	wbOriginCN    = "https://www.codebuddy.cn"
	wbOriginGLB   = "https://www.workbuddy.ai"
	wbClientVer   = "5.5.4"   // 桌面端版本段（UA 的 WorkBuddy/<ver>）
	wbCLIVer      = "2.137.1" // UA 的 CLI/<ver> 段
	wbChatPath    = "/v2/chat/completions"
	wbRefreshPath = "/v2/plugin/auth/token/refresh"

	// 令牌临期阈值：剩余寿命不足 5 分钟就先刷新，避免请求中途掉线。
	wbRefreshWithin = 5 * time.Minute

	// 授权失效标记：refresh token 被服务端作废后，凭本地凭据再怎么刷也刷不回来，
	// 必须重新走网页 CLI 授权。打上标记后所有刷新路径直接短路，避免每个后台任务
	// 每轮都拿废令牌去撞 401（日志刷屏 + 给上游送多余的风控信号）。
	// 授权成功（wbAuthPoll）时会清掉，自动续期随即恢复。
	MetaWBAuthInvalid    = "auth_invalid"        // "1" = 凭据已作废，需重新授权
	MetaWBAuthInvalidAt  = "auth_invalid_at"     // RFC3339，判定时间
	MetaWBAuthInvalidWhy = "auth_invalid_reason" // 上游原文，面板/告警回显用
)

// wbRealmBase 按 realm 返回官方上游 base（login/模型目录/chat 共用）。
func wbRealmBase(realm string) string {
	if realm == "global" {
		return wbBaseGlobal
	}
	return wbBaseCN
}

// WBBase / WBOrigin / WBResolveRealm / WBCommonHeaders 是导出包装，
// 供 api 层的授权 handler 与模型导入复用同一套协议常量。
func WBBase(realm string) string                          { return wbRealmBase(realm) }
func WBOrigin(realm string) string                        { return wbRealmOrigin(realm) }
func WBResolveRealm(explicit, domain string) string       { return wbResolveRealm(explicit, domain) }
func WBCommonHeaders(realm, uid string) map[string]string { return wbCommonHeaders(realm, uid) }

// TruncateText 截断长文本（api 层错误透传用）。
func TruncateText(s string, n int) string { return truncate(s, n) }

// wbRealmOrigin 按 realm 返回 Origin/Referer 基础域。
func wbRealmOrigin(realm string) string {
	if realm == "global" {
		return wbOriginGLB
	}
	return wbOriginCN
}

// wbResolveRealm 归一化 realm：显式值优先，否则按 domain 后缀推断（.workbuddy.ai → global）。
func wbResolveRealm(explicit, domain string) string {
	explicit = strings.ToLower(strings.TrimSpace(explicit))
	if explicit == "global" || explicit == "cn" {
		return explicit
	}
	d := strings.ToLower(strings.TrimSpace(domain))
	if d == "workbuddy.ai" || strings.HasSuffix(d, ".workbuddy.ai") {
		return "global"
	}
	return "cn"
}

// wbAccount 是从渠道 Meta 里取出的账号凭证快照。
type wbAccount struct {
	Realm        string
	AccessToken  string
	RefreshToken string
	ExpiresAt    int64 // Unix 秒
	Domain       string
	UID          string
	EnterpriseID string
	Nickname     string
	// Proxy 是该账号的出口代理（渠道 Meta["proxy"]），空表示走全局直连池。
	// 签到 / 查积分 / 换令牌这些不带渠道上下文的调用也靠它保持出口一致，
	// 否则同一账号的请求会一半走代理、一半走本机 IP，反而更可疑。
	Proxy string
	// SensitiveWords 渠道级扩展敏感词（Meta["sensitive_words"]，逗号分隔），
	// 与内置词表合并后用于聊天内容的打散净化。
	SensitiveWords []string
}

// wbAccountFromMeta 从渠道 Meta 读凭证。没有 access_token 时 ok=false（未授权）。
func wbAccountFromMeta(p store.Provider) (wbAccount, bool) {
	m := p.Meta
	if len(m) == 0 || m["access_token"] == "" {
		return wbAccount{}, false
	}
	a := wbAccount{
		Realm:        wbResolveRealm(m["realm"], m["domain"]),
		AccessToken:  m["access_token"],
		RefreshToken: m["refresh_token"],
		Domain:       m["domain"],
		UID:          m["uid"],
		EnterpriseID: m["enterprise_id"],
		Nickname:     m["nickname"],
		Proxy:        strings.TrimSpace(m["proxy"]),
	}
	if extra := strings.TrimSpace(m["sensitive_words"]); extra != "" {
		for _, w := range strings.FieldsFunc(extra, func(r rune) bool {
			return r == ',' || r == '，' || r == '、' || r == ' ' || r == ';' || r == '；'
		}) {
			if w = strings.TrimSpace(w); w != "" {
				a.SensitiveWords = append(a.SensitiveWords, w)
			}
		}
	}
	fmt.Sscanf(m["expires_at"], "%d", &a.ExpiresAt)
	return a, true
}

// wbSaveAccount 把凭证写回渠道 Meta 并落库（刷新令牌后调用）。
// 只更新凭证相关键，不动渠道其余配置；bumpGen 会让渠道缓存失效。
//
// 写前必须重读：SaveProvider 对 meta 是整列替换，而刷新要发一次 HTTP（最长 30s），
// 调用方手里的快照可能是几十秒前的。不重读就把期间别人刚写的字段（另一条路径
// 换好的新令牌、签到/心跳时间、代理绑定）一并覆盖回旧值——refresh token 被覆盖回
// 已作废的旧值正是「续期成功一次、下一轮必掉」的典型成因。
func wbSaveAccount(st *store.Store, p store.Provider, a wbAccount) error {
	if st != nil && p.ID > 0 {
		if fresh, err := st.GetProvider(p.ID); err == nil {
			p = fresh
		}
	}
	meta := p.Meta
	if meta == nil {
		meta = map[string]string{}
	}
	meta["access_token"] = a.AccessToken
	if a.RefreshToken != "" {
		meta["refresh_token"] = a.RefreshToken
	}
	if a.ExpiresAt > 0 {
		meta["expires_at"] = fmt.Sprintf("%d", a.ExpiresAt)
	}
	if a.Domain != "" {
		meta["domain"] = a.Domain
	}
	if a.Realm != "" {
		meta["realm"] = a.Realm
	}
	if a.UID != "" {
		meta["uid"] = a.UID
	}
	if a.EnterpriseID != "" {
		meta["enterprise_id"] = a.EnterpriseID
	}
	if a.Nickname != "" {
		meta["nickname"] = a.Nickname
	}
	p.Meta = meta
	// BaseURLs 为空时补上官方入口（老数据 / 手改过的不动）。
	if len(p.BaseURLs) == 0 {
		p.BaseURLs = []string{wbRealmBase(a.Realm)}
		p.NoVersionPath = true
	}
	_, err := st.SaveProvider(p)
	return err
}

// wbNeedsRefresh 判断令牌是否将在 within 内过期（或无过期时间——保守视为需要）。
func (a wbAccount) wbNeedsRefresh(within time.Duration) bool {
	if a.ExpiresAt <= 0 {
		return false // 无过期时间（可能上游没下发）：不主动刷，用到失败为止
	}
	return time.Now().Add(within).Unix() >= a.ExpiresAt
}

// isUnauthorized 判断错误是否上游鉴权失败（401）——用于令牌被服务端作废时触发强刷重试。
func isUnauthorized(err error) bool {
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return ue.StatusCode == http.StatusUnauthorized
	}
	return false
}

// WBIsUnauthorized 是 isUnauthorized 的导出版本，供 api 层判断上游 401。
func WBIsUnauthorized(err error) bool { return isUnauthorized(err) }

// WBIsRefreshRevoked 判断刷新失败是否属于「refresh token 已被作废/过期」这类
// 确定性失败——本地凭据已经救不回来，只能重新走网页 CLI 授权。
// 它与网络抖动 / 5xx 严格区分：后者要留着下轮重试，绝不能把渠道判成需重新授权。
// 匹配上游原文（含 invalid_grant / refresh token revoked 等）与包装后的错误消息。
func WBIsRefreshRevoked(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "invalid_grant") ||
		strings.Contains(s, "refresh token revoked") ||
		strings.Contains(s, "refresh token expired") ||
		strings.Contains(s, "refresh_token_invalid")
}

// wbStableID 按 uid+用途派生稳定设备/会话标识（36 hex）：官方桌面端
// 「每账号一台固定虚拟设备」语义，防多号被按设备指纹缺失风控。
func wbStableID(uid, purpose string) string {
	sum := sha256.Sum256([]byte("wb2a:" + purpose + ":" + uid))
	return hex.EncodeToString(sum[:18])
}

// wbUserAgent 出站 UA：官方桌面端三段式形态，global 的平台段是 WorkBuddy AI。
func wbUserAgent(realm string) string {
	platform := "WorkBuddy"
	if realm == "global" {
		platform = "WorkBuddy AI"
	}
	return "WorkBuddy/" + wbClientVer + " " + platform + "/" + wbClientVer + " CLI/" + wbCLIVer
}

// wbCommonHeaders 所有官方 API 共享的请求头（对齐官方客户端指纹）。
func wbCommonHeaders(realm, uid string) map[string]string {
	origin := wbRealmOrigin(realm)
	h := map[string]string{
		"Content-Type":        "application/json",
		"Accept":              "application/json",
		"X-Requested-With":    "XMLHttpRequest",
		"Origin":              origin,
		"Referer":             origin + "/",
		"User-Agent":          wbUserAgent(realm),
		"X-CodeBuddy-Request": "1",
		"Accept-Language":     "zh-CN",
	}
	if realm == "global" {
		h["Accept-Language"] = "en-US"
	}
	if uid != "" {
		h["X-Machine-ID"] = wbStableID(uid, "machine")
		h["X-Session-ID"] = wbStableID(uid, "session")
	}
	return h
}

// wbChatHeaders chat 出站请求头：CommonHeaders 之上叠账号与流式声明。
func wbChatHeaders(a wbAccount) map[string]string {
	h := wbCommonHeaders(a.Realm, a.UID)
	h["Accept"] = "application/json, text/event-stream"
	if a.AccessToken != "" {
		h["Authorization"] = "Bearer " + a.AccessToken
	} else {
		h["X-No-Authorization"] = "1"
	}
	if a.UID != "" {
		h["X-User-Id"] = a.UID
	} else {
		h["X-No-User-Id"] = "1"
	}
	if a.Realm != "global" {
		// cn：企业与域头原样透传，缺省用 X-No-* 约定。
		if a.EnterpriseID != "" {
			h["X-Enterprise-Id"] = a.EnterpriseID
		} else {
			h["X-No-Enterprise-Id"] = "1"
		}
		if a.Domain != "" {
			h["X-Domain"] = a.Domain
		} else {
			h["X-No-Department-Info"] = "1"
		}
	} else {
		// global：个人账号无企业 ID，显式声明国际版形态。
		h["X-No-Enterprise-Id"] = "1"
		h["X-Domain"] = "www.workbuddy.ai"
	}
	// 用量归属头：真实桌面端必发，缺失会出现在上游用量统计的「网关特征」里。
	h["X-Agent-Purpose"] = "conversation"
	h["X-IDE-Name"] = "WorkBuddy"
	h["X-IDE-Type"] = "WorkBuddy"
	h["X-IDE-Version"] = wbClientVer
	h["X-Product"] = "WorkBuddy"
	// 会话头族：国际站的渠道校验要求这一组头齐备，缺任何一个都会被判成
	// 「不是官方客户端发出的」，返回 400 code=11128 "request illegal"。
	// 逐项实测过：只留 X-Conversation-ID / X-Conversation-Request-ID 仍然 400，
	// 必须整套带上才放行；校验不检查会话是否真实存在，值给新生成的就够。
	wbInjectSessionHeaders(h, a.Realm)
	return h
}

// wbInjectSessionHeaders 写入官方客户端的会话头族（对话/请求/消息/链路四层）。
// 只为过国际站的渠道校验而补：cn 站目前不校验，保持原样避免行为变化。
func wbInjectSessionHeaders(h map[string]string, realm string) {
	wbInjectSessionHeadersWithKey(h, realm, "")
}

// wbInjectSessionHeadersWithKey 与 wbInjectSessionHeaders 相同，但允许指定
// 对话 ID。为空时随机生成（保持旧行为）。
//
// 对话 ID 必须在一段对话内保持稳定：上游靠它划分 prompt cache 分段，
// 每轮都换新 ID 的话，前缀缓存一次都命不中，等于每次都全量重算。
func wbInjectSessionHeadersWithKey(h map[string]string, realm string, convID string) {
	if realm != "global" {
		return
	}
	if convID == "" {
		convID = wbUUID()
	}
	msgID := wbHex(16)
	h["X-Conversation-ID"] = convID
	h["X-Conversation-Request-ID"] = convID
	// 消息级 ID 与 X-Request-ID 同值（官方 CLI 就是这么发的）。
	h["X-Conversation-Message-ID"] = msgID
	h["X-Request-ID"] = msgID
	h["X-Root-Request-ID"] = convID
	h["X-Trace-ID"] = convID
	// B3 规范只认 16/32 位 hex，UUID 去掉连字符正好 32 位。
	h["X-B3-TraceId"] = strings.ReplaceAll(convID, "-", "")
	h["X-B3-SpanId"] = msgID[:16]
	h["X-B3-Sampled"] = "0"
}

// wbConversationIDFor 由请求的会话亲和键派生一个稳定的对话 ID。
//
// 亲和键本身是 "h:X-Session-ID:xxx" / "f:哈希" 这样的字符串，
// 直接塞进 X-Conversation-ID 会带上前缀冒号，不符合 UUID 形态。
// 这里取其哈希重新生成一个 UUID——同一段对话的亲和键稳定，
// 派生出的 UUID 也稳定；不同对话则不同。
//
// 没有亲和键（短对话、程序化调用）时返回空，交给上层随机生成。
func wbConversationIDFor(in *ChatInput) string {
	if in == nil {
		return ""
	}
	key := affinityKeyFor(in, nil)
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	h := hex.EncodeToString(sum[:16]) // 32 位 hex
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// wbUUID 生成 v4 UUID，供会话头使用（标准库没有 uuid 包，这里手搓）。
func wbUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 随机源不可用时退回时间戳，保证头仍然在场——值不重要，在场才重要。
		ts := time.Now().UnixNano()
		for i := 0; i < 8; i++ {
			b[i] = byte(ts >> (8 * i))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// wbHex 生成 n 字节的 hex 串（2n 个字符）。
func wbHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		ts := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(ts >> (uint(i%8) * 8))
		}
	}
	return hex.EncodeToString(b)
}

// wbRefreshHeaders 刷新令牌专用头：X-Refresh-Token 只允许出现在这里。
func wbRefreshHeaders(a wbAccount) map[string]string {
	h := wbCommonHeaders(a.Realm, a.UID)
	h["X-Refresh-Token"] = a.RefreshToken
	if a.EnterpriseID != "" {
		h["X-Enterprise-Id"] = a.EnterpriseID
	}
	h["X-Auth-Refresh-Source"] = "plugin"
	return h
}

// ---------- 请求体翻译 ----------

// wbPrepareBody 把 OpenAI 风格请求体翻译成 WorkBuddy 上游接受的形态。
// 原地修改并返回同一 map。翻译清单见文件头注释。
func wbPrepareBody(obj map[string]any, realm string) map[string]any {
	// 0. messages 归一成 []any：从 JSON 解出来的天然是 []any，但 buildBody 在
	//    请求体里没带 messages 时会用 openAIMessages() 生成 []map[string]any。
	//    下面各步都按 []any 取值，不先抹平就会静默跳过（system 前置、tool 配对全失效）。
	wbNormalizeMessagesShape(obj)
	// 1. 强制流式：上游拒绝非流式请求。
	obj["stream"] = true
	// 2. max_completion_tokens → max_tokens（显式 max_tokens 优先，别名只删不译）。
	if alias, has := obj["max_completion_tokens"]; has {
		delete(obj, "max_completion_tokens")
		if _, explicit := obj["max_tokens"]; !explicit {
			switch v := alias.(type) {
			case float64:
				if v > 0 && v == float64(int64(v)) {
					obj["max_tokens"] = int64(v)
				}
			case int64:
				if v > 0 {
					obj["max_tokens"] = v
				}
			case int:
				if v > 0 {
					obj["max_tokens"] = int64(v)
				}
			}
		}
	}
	// 3. stream_options：官方 CLI 流式必发，上游据此在末帧返回 usage。
	if _, has := obj["stream_options"]; !has {
		obj["stream_options"] = map[string]any{"include_usage": true}
	}
	// 4. tool_choice 只收字符串。
	wbNormalizeToolChoice(obj)
	// 5. role 白名单：developer → system。
	if msgs, ok := obj["messages"].([]any); ok {
		for _, m := range msgs {
			msg, ok := m.(map[string]any)
			if !ok {
				continue
			}
			if role, _ := msg["role"].(string); strings.EqualFold(strings.TrimSpace(role), "developer") {
				msg["role"] = "system"
			}
		}
	}
	// 6. image_url 只收对象形态。
	if msgs, ok := obj["messages"].([]any); ok {
		for _, m := range msgs {
			msg, ok := m.(map[string]any)
			if !ok {
				continue
			}
			parts, ok := msg["content"].([]any)
			if !ok {
				continue
			}
			for _, pv := range parts {
				part, ok := pv.(map[string]any)
				if !ok || part["type"] != "image_url" {
					continue
				}
				if s, ok := part["image_url"].(string); ok && s != "" {
					part["image_url"] = map[string]any{"url": s}
				}
			}
		}
	}
	// 7. tool 配对修复：先重排（tool 结果紧随其 tool_calls 消息），再清理孤儿。
	if msgs, ok := obj["messages"].([]any); ok {
		msgs = wbRepackToolResults(msgs)
		msgs = wbDropOrphanToolResults(msgs)
		obj["messages"] = msgs
	}
	// 8. 国际站要求 messages[0] 必须是 system，否则 400 "first message is not system prompt"。
	//    国内站不强制，所以只在 global 兜底，避免改变 CN 侧的模型行为。
	//    纯 user 的单轮请求（调试台随手测一句）最容易踩这条。
	if realm == "global" {
		wbEnsureSystemFirst(obj)
	}
	return obj
}

// wbNormalizeMessagesShape 把 messages 统一成 []any，供后续各步按同一形态处理。
// []map[string]any 来自 openAIMessages()，[]any 来自 JSON 解码，两种都要能吃。
func wbNormalizeMessagesShape(obj map[string]any) {
	switch msgs := obj["messages"].(type) {
	case []map[string]any:
		out := make([]any, len(msgs))
		for i, m := range msgs {
			out[i] = m
		}
		obj["messages"] = out
	case []any:
		// 已是目标形态。
	}
}

// wbEnsureSystemFirst 在首条不是 system 时补一条中性的 system 前置。
// 上游只校验「首条是 system」这个形状，不校验内容。
func wbEnsureSystemFirst(obj map[string]any) {
	msgs, ok := obj["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return
	}
	if first, ok := msgs[0].(map[string]any); ok {
		if role, _ := first["role"].(string); strings.EqualFold(strings.TrimSpace(role), "system") {
			return
		}
	}
	obj["messages"] = append([]any{
		map[string]any{"role": "system", "content": "You are a helpful assistant."},
	}, msgs...)
}

// wbNormalizeToolChoice 把 tool_choice 归一为上游接受的字符串形态：
// none → 删字段并连带删 tools/functions；auto/required → 原字符串；
// function 对象 → 函数名；其他畸形 → 删字段。
func wbNormalizeToolChoice(obj map[string]any) {
	tc, present := obj["tool_choice"]
	if !present {
		return
	}
	suppress := func() {
		delete(obj, "tools")
		delete(obj, "functions")
	}
	switch v := tc.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(v), "none") {
			delete(obj, "tool_choice")
			suppress()
		}
	case map[string]any:
		typ, _ := v["type"].(string)
		switch strings.ToLower(strings.TrimSpace(typ)) {
		case "none":
			delete(obj, "tool_choice")
			suppress()
		case "auto", "required":
			obj["tool_choice"] = strings.ToLower(strings.TrimSpace(typ))
		case "function":
			name := ""
			if fn, ok := v["function"].(map[string]any); ok {
				name, _ = fn["name"].(string)
			}
			if name == "" {
				name, _ = v["name"].(string)
			}
			if name = strings.TrimSpace(name); name != "" {
				obj["tool_choice"] = name
			} else {
				obj["tool_choice"] = "auto"
			}
		default:
			delete(obj, "tool_choice")
		}
	default:
		delete(obj, "tool_choice")
	}
}

// wbRepackToolResults 把「结果与请求被非 tool 消息隔断」的配对重排：
// 带工具结果的 assistant 消息紧跟其携带 tool_calls 的前驱，中间的非 tool 消息
// 挪到配对块之后（保持原相对顺序）。无断裂时返回原 slice。
func wbRepackToolResults(msgs []any) []any {
	// 找到每条带 tool_call_id 的 tool 结果消息。
	isToolResult := func(m map[string]any) bool {
		r, _ := m["role"].(string)
		_, hasID := m["tool_call_id"]
		return r == "tool" && hasID
	}
	changed := false
	out := make([]any, 0, len(msgs))
	i := 0
	for i < len(msgs) {
		msg, ok := msgs[i].(map[string]any)
		if !ok {
			out = append(out, msgs[i])
			i++
			continue
		}
		// assistant + tool_calls：把紧随其后的 tool 结果收拢（跳过的非 tool 消息先寄存）。
		if role, _ := msg["role"].(string); role == "assistant" {
			if _, hasCalls := msg["tool_calls"]; hasCalls {
				out = append(out, msg)
				i++
				var deferred []any
				for i < len(msgs) {
					nm, ok := msgs[i].(map[string]any)
					if ok && isToolResult(nm) {
						out = append(out, nm)
						i++
						continue
					}
					// 下一条又是 assistant+tool_calls → 当前配对块结束，寄存的消息排前面。
					if ok {
						if r, _ := nm["role"].(string); r == "assistant" {
							if _, hc := nm["tool_calls"]; hc {
								break
							}
						}
					}
					deferred = append(deferred, msgs[i])
					i++
				}
				if len(deferred) > 0 {
					changed = true
					// 寄存消息插回到配对块之后：先记下当前位置，
					// 后续循环里它们会按原顺序排在下一个配对块之前。
					out = append(out, deferred...)
				}
				continue
			}
		}
		out = append(out, msg)
		i++
	}
	if !changed {
		return msgs
	}
	return out
}

// wbDropOrphanToolResults 删除没有对应 tool_calls 的 tool 结果消息：
// 不完整配对会让上游对之后每条消息都返 400，剔除孤儿是保命的安全网。
func wbDropOrphanToolResults(msgs []any) []any {
	// 先收集全部 tool_calls id。
	callIDs := map[string]bool{}
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		tcs, ok := msg["tool_calls"].([]any)
		if !ok {
			continue
		}
		for _, tv := range tcs {
			tc, ok := tv.(map[string]any)
			if !ok {
				continue
			}
			if id, _ := tc["id"].(string); id != "" {
				callIDs[id] = true
			}
		}
	}
	if len(callIDs) == 0 {
		// 没有任何 tool_calls：所有 tool 结果都是孤儿。
		out := make([]any, 0, len(msgs))
		dropped := false
		for _, m := range msgs {
			msg, ok := m.(map[string]any)
			if ok {
				if r, _ := msg["role"].(string); r == "tool" {
					dropped = true
					continue
				}
			}
			out = append(out, m)
		}
		if !dropped {
			return msgs
		}
		return out
	}
	out := make([]any, 0, len(msgs))
	dropped := false
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if ok {
			if r, _ := msg["role"].(string); r == "tool" {
				if id, _ := msg["tool_call_id"].(string); id == "" || !callIDs[id] {
					dropped = true
					continue
				}
			}
		}
		out = append(out, m)
	}
	if !dropped {
		return msgs
	}
	return out
}

// ---------- 适配器 ----------

// WorkBuddyAdapter 直连 WorkBuddy 官方上游（cn / global 双域）。
// st 用于刷新令牌后回写渠道 Meta；为 nil 时只刷新内存态不落库（测试用）。
type WorkBuddyAdapter struct {
	st *store.Store
}

// wbToken 确保令牌可用：临期先刷新（带落库），返回最新快照。
func (a *WorkBuddyAdapter) wbToken(ctx context.Context, up Upstream) (wbAccount, error) {
	return WBEnsureToken(ctx, a.st, up.Provider, false)
}

// wbRefreshMu 串行化令牌刷新，防止并发请求各自触发一次刷新
// （上游 rotate refresh token，双刷新虽然都有效但会抖动 ExpiresAt）。
var wbRefreshMu sync.Mutex

// WBEnsureToken 确保渠道令牌可用：临期（<wbRefreshWithin）先调官方刷新端点换新令牌，
// 刷新结果经 st 回写渠道 Meta；返回最新账号快照。供适配器出站与签到调度共用。
// st 为 nil 时只刷新内存态不落库（测试用）。
// force=true 时忽略 exp 临近判断、始终尝试用 refresh token 换新令牌——
// 用于上游返回 401（令牌被服务端作废/轮换，但本地 JWT exp 仍显示有效）时的自愈重试。
func WBEnsureToken(ctx context.Context, st *store.Store, p store.Provider, force bool) (wbAccount, error) {
	// 已判定凭据作废的渠道直接短路：不再拿废 refresh token 去撞上游，
	// 也避免每个后台任务每轮都重复报同一条 401。
	if p.Meta[MetaWBAuthInvalid] == "1" {
		return wbAccount{}, &UpstreamError{
			StatusCode: http.StatusUnauthorized,
			Message:    "该 workbuddy 渠道的 refresh token 已作废，请在渠道面板重新完成网页 CLI 授权",
		}
	}
	acc, ok := wbAccountFromMeta(p)
	if !ok {
		return wbAccount{}, &UpstreamError{
			StatusCode: http.StatusUnauthorized,
			Message:    "该 workbuddy 渠道还未完成网页 CLI 授权，请先在渠道面板完成官方登录",
		}
	}
	// 非强制：未临期或无刷新令牌就直接用现有令牌。
	if !force && (!acc.wbNeedsRefresh(wbRefreshWithin) || acc.RefreshToken == "") {
		return acc, nil
	}
	// 强制但没刷新令牌：没法刷，原样返回交给上层判死。
	if force && acc.RefreshToken == "" {
		return acc, nil
	}
	// 临期/强制刷新。刷新是渠道级操作，串行化避免并发双刷。
	wbRefreshMu.Lock()
	defer wbRefreshMu.Unlock()
	// 等锁期间别人可能已经刷过。上游是轮换刷新（rotate）：旧 refresh token
	// 用过一次即作废，所以这里必须重读库里的最新快照——否则拿着自己进场时那份
	// 旧凭据再去刷，必然撞 invalid_grant: refresh token revoked，把本来好好的
	// 渠道误判成「授权失效」。强制刷新同样要走这一步，不能跳过。
	if st != nil {
		if latest, err := st.GetProvider(p.ID); err == nil {
			if fa, ok := wbAccountFromMeta(latest); ok {
				// 非强制：别人已刷过且新令牌不临期，直接复用。
				if !force && !fa.wbNeedsRefresh(wbRefreshWithin) {
					return fa, nil
				}
				// 强制：库里的 access_token 已不是进场时那份 → 并发方刚换发成功，
				// 直接用新的，别再拿旧 refresh token 做二次刷新。
				if force && fa.AccessToken != acc.AccessToken {
					return fa, nil
				}
				acc = fa
				p = latest // 基于最新渠道落库，别覆盖期间的其它配置改动
			}
		}
	}
	// 刷新必须走该账号自己的出口：不带 proxy 的话，换令牌这个动作会从本机 IP 发出，
	// 而上游看到的聊天请求却来自代理 IP——同一账号两个出口，正是最典型的批量特征。
	base := Upstream{BaseURL: wbRealmBase(acc.Realm), Proxy: acc.Proxy}
	refreshed, err := wbRefreshToken(ctx, base, acc)
	if err != nil {
		log.Printf("WARN: [workbuddy] token refresh failed: %v", err)
		// 非强制刷新失败且旧令牌还没真过期：再给旧令牌一次机会（可能只是刷新端点抖动）。
		if !force && time.Now().Unix() < acc.ExpiresAt {
			return acc, nil
		}
		// 确定性作废：判 401，让调用方提示重新授权。
		if WBIsRefreshRevoked(err) {
			return wbAccount{}, &UpstreamError{
				StatusCode: http.StatusUnauthorized,
				Message:    "workbuddy refresh token 已作废，请在渠道面板重新完成网页 CLI 授权：" + err.Error(),
			}
		}
		// 网络抖动 / 5xx 属可重试故障，别把渠道误判成「需重新授权」。
		return wbAccount{}, &UpstreamError{
			StatusCode: http.StatusBadGateway,
			Message:    "workbuddy 令牌刷新失败（可重试）：" + err.Error(),
		}
	}
	acc.AccessToken = refreshed.AccessToken
	if refreshed.RefreshToken != "" {
		acc.RefreshToken = refreshed.RefreshToken
	}
	if refreshed.Domain != "" {
		acc.Domain = refreshed.Domain
		acc.Realm = wbResolveRealm(acc.Realm, refreshed.Domain)
	}
	if refreshed.ExpiresIn > 0 {
		acc.ExpiresAt = time.Now().Add(time.Duration(refreshed.ExpiresIn) * time.Second).Unix()
	}
	if st != nil {
		if err := wbSaveAccount(st, p, acc); err != nil {
			log.Printf("WARN: [workbuddy] save refreshed token: %v", err)
		}
	}
	return acc, nil
}

// wbTokenRefreshResult 是刷新端点的响应体。
type wbTokenRefreshResult struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresIn    int64  `json:"expiresIn"`
	Domain       string `json:"domain"`
}

// wbRefreshToken 调官方刷新端点换新令牌。
func wbRefreshToken(ctx context.Context, up Upstream, a wbAccount) (wbTokenRefreshResult, error) {
	var out wbTokenRefreshResult
	url := strings.TrimRight(up.BaseURL, "/") + wbRefreshPath
	resp, err := doJSON(ctx, up, http.MethodPost, url, wbRefreshHeaders(a), nil)
	if err != nil {
		return out, err
	}
	raw, err := decodeJSONBytes(resp)
	if err != nil {
		return out, err
	}
	// 官方响应包 {code,msg,data} 信封；data 里才是令牌。
	data := raw
	if env, ok := raw["data"].(map[string]any); ok {
		data = env
	}
	if b, err := json.Marshal(data); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	if out.AccessToken == "" {
		return out, fmt.Errorf("refresh_failed: no accessToken in response")
	}
	return out, nil
}

// wbURL 拼上游地址。官方 base 不带版本段，路径自带 /v2。
func wbURL(up Upstream, path string) string {
	return strings.TrimRight(up.BaseURL, "/") + path
}

// ---------- 每日签到 ----------

// billing 域端点（对齐官方客户端白名单头组）：签到走 billingBase 而非 chatBase——
// cn 的计费域是 www.codebuddy.cn（与 chat 的 copilot.tencent.com 不同域）；
// global 同域（workbuddy.ai），/billing/meter/* 404 时回落 /v2 前缀。
const (
	wbBillingBaseCN     = "https://www.codebuddy.cn"
	wbCheckinPathV2     = "/v2/billing/meter/daily-checkin"
	wbCheckinPathNoV2   = "/billing/meter/daily-checkin"
	wbBillingUA         = "WorkBuddy/" + wbClientVer // 白名单类接口单段 UA（不带 CLI 段）
	wbAlreadyCheckinCue = "已签到"
)

// wbCheckinPaths 按 realm 返回签到端点候选：global 先无 /v2 再 /v2；cn 单路径 /v2。
func wbCheckinPaths(realm string) []string {
	if realm == "global" {
		return []string{wbCheckinPathNoV2, wbCheckinPathV2}
	}
	return []string{wbCheckinPathV2}
}

// wbBillingHeaders 计费/签到域请求头（对齐官方 banner/check-in 白名单头组）：
// 单段 UA + Bearer + 用户/企业/域头，与 chat 的三段式 UA 是两套指纹。
func wbBillingHeaders(a wbAccount) map[string]string {
	h := map[string]string{
		"Authorization":       "Bearer " + a.AccessToken,
		"Accept":              "application/json",
		"Content-Type":        "application/json",
		"X-CodeBuddy-Request": "1",
		"Accept-Language":     "zh-CN",
		"User-Agent":          wbBillingUA,
	}
	if a.Realm == "global" {
		h["Accept-Language"] = "en-US"
	}
	if a.UID != "" {
		h["X-User-Id"] = a.UID
	}
	if a.EnterpriseID != "" {
		h["X-Enterprise-Id"] = a.EnterpriseID
		h["X-Tenant-Id"] = a.EnterpriseID
	}
	if a.Domain != "" {
		h["X-Domain"] = a.Domain
	}
	return h
}

// wbLooksAlreadyCheckin 判断错误文本是否是「今天已签到」（上游幂等拒绝）。
// 只认带响应体的错误（HTTP 错误或业务 code≠0），网络层失败不算。
func wbLooksAlreadyCheckin(text string) bool {
	return strings.Contains(text, wbAlreadyCheckinCue) ||
		strings.Contains(strings.ToLower(text), "already")
}

// WBCheckin 执行每日签到。返回 already=true 表示今天已签过（幂等成功）。
// 签到前调用方需自行保证令牌可用（WBEnsureToken）。
func WBCheckin(ctx context.Context, acc wbAccount) (already bool, err error) {
	base := wbBillingBaseCN
	if acc.Realm == "global" {
		base = wbBaseGlobal
	}
	client := &http.Client{Transport: TransportForProxy(acc.Proxy), Timeout: 30 * time.Second}
	var lastErr error
	for i, path := range wbCheckinPaths(acc.Realm) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader([]byte("{}")))
		if err != nil {
			return false, err
		}
		for k, v := range wbBillingHeaders(acc) {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return false, err
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if rerr != nil {
			return false, rerr
		}
		body := string(raw)
		if resp.StatusCode >= 400 {
			// HTTP 404 → 换候选路径重试（global 无 /v2 端点的部署）；其余按错误处理，
			// 但先看一眼 body 里有没有「已签到」——有的上游用 HTTP 错误承载幂等拒绝。
			if wbLooksAlreadyCheckin(body) {
				return true, nil
			}
			// 用 UpstreamError 承载状态码，便于上层（如签到）识别 401 触发强制刷新重试。
			msg := truncate(body, 200)
			lastErr = &UpstreamError{StatusCode: resp.StatusCode, Message: fmt.Sprintf("HTTP %d：%s", resp.StatusCode, msg), Body: msg}
			if resp.StatusCode == http.StatusNotFound && i < len(wbCheckinPaths(acc.Realm))-1 {
				continue
			}
			return false, lastErr
		}
		// 2xx：解析 {code,msg,data} 信封；code≠0 且文案含「已签到」视为幂等成功。
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.Unmarshal(raw, &env)
		if env.Code != 0 {
			if wbLooksAlreadyCheckin(env.Msg + " " + body) {
				return true, nil
			}
			return false, fmt.Errorf("code=%d msg=%s", env.Code, env.Msg)
		}
		return false, nil
	}
	return false, lastErr
}

// WBToday 返回北京时区的今天日期（YYYY-MM-DD）。签到按官方的每日重置（北京时间）判定，
// 与容器本地时区无关。
func WBToday() string {
	loc := time.FixedZone("CST", 8*3600)
	return time.Now().In(loc).Format("2006-01-02")
}

// ---------- 积分余额 ----------

const (
	wbResourcePathV2   = "/v2/billing/meter/get-user-resource" // cn 现状 / global 回落
	wbResourcePathNoV2 = "/billing/meter/get-user-resource"    // global 首选（国际版无 /v2 前缀）
	wbPackageEndLayout = "2006-01-02 15:04:05"                 // 上游套餐到期时间格式（墙钟 UTC+8）
)

// wbResourcePaths 按 realm 返回余额端点候选：global 先无 /v2 再 /v2；cn 单路径 /v2。
func wbResourcePaths(realm string) []string {
	if realm == "global" {
		return []string{wbResourcePathNoV2, wbResourcePathV2}
	}
	return []string{wbResourcePathV2}
}

// wbPackageRemainUsed 聚合单套餐的 remain/used/size（对齐 workbuddy2api packageRemainUsed）：
// Cycle 期套餐优先用 CycleCapacity 三字段，used = max(CycleUsed, size-remain)；
// 否则回退 Capacity 三字段，used==0 且 size>remain 时按差值推 used。
func wbPackageRemainUsed(capRemain, capUsed, capSize, cycRemain, cycUsed, cycSize int64) (remain, used, size int64) {
	if cycSize > 0 {
		remain = cycRemain
		size = cycSize
		if remain < 0 {
			remain = 0
		}
		if remain > size {
			remain = size
		}
		used = size - remain
		if cycUsed > used {
			used = cycUsed
			if size >= used {
				remain = size - used
			}
		}
		return remain, used, size
	}
	remain = capRemain
	used = capUsed
	size = capSize
	if used == 0 && size > remain {
		used = size - remain
	}
	return remain, used, size
}

// WBResource 查询账号积分余额，返回 (remain 剩余可花, used 已用, size 总量, packs 套餐数)。
// 口径对齐 workbuddy2api ResourceSummary：逐套餐聚合，TotalDosage 作 size 下限。
func WBResource(ctx context.Context, acc wbAccount) (remain, used, size int64, packs int, err error) {
	base := wbBillingBaseCN
	if acc.Realm == "global" {
		base = wbBaseGlobal
	}
	client := &http.Client{Transport: TransportForProxy(acc.Proxy), Timeout: 30 * time.Second}
	loc := time.FixedZone("CST", 8*3600)
	now := time.Now().In(loc)
	// 请求体对齐官方 get-user-resource 的分页/套餐过滤形态。
	body, _ := json.Marshal(map[string]any{
		"PageNumber":               1,
		"PageSize":                 100,
		"ProductCode":              "p_tcaca",
		"Status":                   []int{0, 3},
		"PackageEndTimeRangeBegin": now.Format(wbPackageEndLayout),
		"PackageEndTimeRangeEnd":   now.Add(365 * 101 * 24 * time.Hour).Format(wbPackageEndLayout),
	})
	var lastErr error
	paths := wbResourcePaths(acc.Realm)
	for i, path := range paths {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
		if err != nil {
			return 0, 0, 0, 0, err
		}
		for k, v := range wbBillingHeaders(acc) {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if rerr != nil {
			return 0, 0, 0, 0, rerr
		}
		if resp.StatusCode >= 400 {
			// 404 → 换候选路径（global 无 /v2 前缀端点时）。
			if resp.StatusCode == http.StatusNotFound && i < len(paths)-1 {
				lastErr = fmt.Errorf("HTTP %d：%s", resp.StatusCode, truncate(string(raw), 200))
				continue
			}
			msg := truncate(string(raw), 200)
			return 0, 0, 0, 0, &UpstreamError{
				StatusCode: resp.StatusCode,
				Message:    fmt.Sprintf("HTTP %d：%s", resp.StatusCode, msg),
				Body:       msg,
			}
		}
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				Response struct {
					Data struct {
						TotalDosage int64 `json:"TotalDosage"`
						Accounts    []struct {
							CapacitySize        int64 `json:"CapacitySize"`
							CapacityRemain      int64 `json:"CapacityRemain"`
							CapacityUsed        int64 `json:"CapacityUsed"`
							CycleCapacitySize   int64 `json:"CycleCapacitySize"`
							CycleCapacityRemain int64 `json:"CycleCapacityRemain"`
							CycleCapacityUsed   int64 `json:"CycleCapacityUsed"`
						} `json:"Accounts"`
					} `json:"Data"`
				} `json:"Response"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return 0, 0, 0, 0, fmt.Errorf("余额响应解析失败：%w", err)
		}
		if env.Code != 0 {
			return 0, 0, 0, 0, fmt.Errorf("code=%d msg=%s", env.Code, env.Msg)
		}
		accts := env.Data.Response.Data.Accounts
		for _, a := range accts {
			r, u, s := wbPackageRemainUsed(a.CapacityRemain, a.CapacityUsed, a.CapacitySize,
				a.CycleCapacityRemain, a.CycleCapacityUsed, a.CycleCapacitySize)
			if r < 0 {
				r = 0
			}
			remain += r
			used += u
			size += s
		}
		packs = len(accts)
		if size > 0 {
			if derived := size - remain; derived > used {
				used = derived
			}
		}
		// TotalDosage 作 size 下限：已消耗的不该比总剂量还小。
		if dosage := env.Data.Response.Data.TotalDosage; dosage > size {
			size = dosage
			if derived := size - remain; derived > used {
				used = derived
			}
		}
		return remain, used, size, packs, nil
	}
	return 0, 0, 0, 0, lastErr
}

func (a *WorkBuddyAdapter) Chat(ctx context.Context, up Upstream, m store.Model, in *ChatInput, emit StreamFunc) (*ChatOutput, error) {
	acc, err := a.wbToken(ctx, up)
	if err != nil {
		return nil, err
	}
	// 上游强制流式（我们永远发 stream:true），因此无论调用方是否要流都按 SSE 消费：
	// 要流的透传增量，不要流的用 no-op emit 聚合成完整结果（consumeStream 返回值即全文）。
	emitter := emit
	if emitter == nil {
		emitter = func(StreamDelta) error { return nil }
	}
	resp, err := a.wbChatRequest(ctx, up, m, in, acc)
	if err != nil {
		// 上游 401：令牌被服务端作废/轮换（JWT exp 仍显示有效）。强制刷新一次后重试，
		// 避免整个渠道因一行过期的本地令牌缓存而打挂。若刷新后令牌没变（刷新失败或上游回原值）
		// 则不再重试，直接把错误交出去。
		if isUnauthorized(err) && acc.RefreshToken != "" {
			if fresh, ferr := WBEnsureToken(ctx, a.st, up.Provider, true); ferr == nil && fresh.AccessToken != acc.AccessToken {
				acc = fresh
				resp, err = a.wbChatRequest(ctx, up, m, in, acc)
			}
		}
		if err != nil {
			return nil, err
		}
	}
	return consumeStream(resp, m, in, emitter)
}

// wbChatRequest 发一次聊天请求（令牌由调用方确保），返回原始响应或 UpstreamError（含 401）。
func (a *WorkBuddyAdapter) wbChatRequest(ctx context.Context, up Upstream, m store.Model, in *ChatInput, acc wbAccount) (*http.Response, error) {
	body := buildBody(m, in)
	body = wbPrepareBody(body, acc.Realm)
	// 敏感词打散：对抗上游的关键词风控扫描（首字后插零宽空格，语义对模型不变）。
	wbSanitizeMessages(body, acc.SensitiveWords)
	// 会话头里的 X-Conversation-ID 用来标识「一次对话」。
	// 原实现每轮随机生成，上游侧就没法把同一段对话归到同一个缓存分段，
	// 前缀缓存永远命不中。这里改成由会话亲和键派生：
	// 同一段对话的连续请求拿到同一个 ID，上游才能复用缓存。
	hdrs := wbChatHeaders(acc)
	wbInjectSessionHeadersWithKey(hdrs, acc.Realm, wbConversationIDFor(in))
	return doJSON(ctx, up, http.MethodPost, wbURL(up, wbChatPath), hdrs, body)
}

func (a *WorkBuddyAdapter) Image(ctx context.Context, up Upstream, m store.Model, in *ImageInput) (*ImageOutput, error) {
	return nil, ErrUnsupported
}

func (a *WorkBuddyAdapter) Embedding(ctx context.Context, up Upstream, m store.Model, in *EmbeddingInput) (*EmbeddingOutput, error) {
	return nil, ErrUnsupported
}

func (a *WorkBuddyAdapter) Speech(ctx context.Context, up Upstream, m store.Model, in *SpeechInput) (*SpeechOutput, error) {
	return nil, ErrUnsupported
}

func (a *WorkBuddyAdapter) Transcription(ctx context.Context, up Upstream, m store.Model, in *TranscriptionInput) (*TranscriptionOutput, error) {
	return nil, ErrUnsupported
}
