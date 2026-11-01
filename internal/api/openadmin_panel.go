package api

// ---------- 面板侧的开放 API 令牌管理 ----------
//
// 为什么需要这一层：开放 API（/open/v1/*）用 Token 鉴权且 fail-closed，
// 而面板侧（/api/*）用管理员密码鉴权。两套凭据互相独立，
// 于是出现一个先有鸡还是先有蛋的问题：想用开放 API，第一枚令牌从哪来？
//
// 答案不能是「只能配环境变量」——那意味着每次换机器、改部署方式都要回去改 env。
// 这里给面板开三个入口，用管理员密码就能生成/查看/吊销令牌，
// 生成的令牌存进 settings（只存哈希），与环境变量里的令牌合并生效。
//
// 安全上不构成后门：这三个接口挂在 /api/* 下，仍然受 withAdminGate 保护，
// 也就是「能开面板 = 能管令牌」。而开放 API 本身仍是 fail-closed 的。

import (
	"net/http"
	"sort"
	"strings"
)

// openTokenEntry 是返回给面板的一条令牌信息。
// 只有哈希的前缀，没有明文——服务端根本没存明文。
type openTokenEntry struct {
	Hash      string `json:"hash"`
	ShortHash string `json:"short_hash"`
	// Preview 是给人看的辨认标签：库里令牌显示哈希前缀，
	// 环境变量令牌显示打码后的原文（否则两枚都以同一串前缀开头，界面上分不清谁是谁）。
	Preview   string `json:"preview"`
	Source    string `json:"source"`
	CreatedAt string `json:"created_at"`
}

// handlePanelOpenTokens 列出已配置的令牌（只有哈希，无法还原明文）。
func (s *Server) handlePanelOpenTokens(w http.ResponseWriter, r *http.Request) {
	stored := strings.TrimSpace(s.st.GetSetting(SettingAdminAPITokens, ""))
	list := make([]openTokenEntry, 0, 4)
	for _, h := range strings.Split(stored, ",") {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		list = append(list, openTokenEntry{
			Hash: h, ShortHash: shortHash(h), Preview: shortHash(h) + "…", Source: "settings",
		})
	}
	env := strings.TrimSpace(s.cfg.AdminAPITokens)
	envCount := 0
	for _, h := range strings.Split(env, ",") {
		h = strings.TrimSpace(h)
		if h != "" {
			envCount++
			list = append(list, openTokenEntry{
				Hash: h, ShortHash: shortHash(h), Preview: envTokenPreview(h), Source: "env",
			})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Preview < list[j].Preview })

	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       s.openAPIEnabled(),
		"source":        s.openTokenSource(),
		"stored_count":  len(list) - envCount,
		"env_count":     envCount,
		"total_count":   len(list),
		"tokens":        list,
		"header":        "Authorization: Bearer <token>",
		"docs":          "/open/v1/meta",
		"env_hint":      "环境变量 RELAY_ADMIN_API_TOKENS 里的令牌不在库里管理，需改 env 后重启",
		"revoke_hint":   "吊销请用令牌哈希（short_hash 足够定位）",
	})
}

// shortHash 取哈希前 8 位便于界面辨认。
func shortHash(h string) string {
	if len(h) <= 8 {
		return h
	}
	return h[:8]
}

// handlePanelOpenTokenCreate 生成一枚新令牌，明文只在本次响应里返回。
func (s *Server) handlePanelOpenTokenCreate(w http.ResponseWriter, r *http.Request) {
	plain, hash, err := newOpenToken()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "server_error", "生成令牌失败："+err.Error())
		return
	}
	var cur []string
	if stored := strings.TrimSpace(s.st.GetSetting(SettingAdminAPITokens, "")); stored != "" {
		cur = strings.Split(stored, ",")
	}
	if err := s.setOpenTokens(append(cur, hash)); err != nil {
		writeStoreErr(w, err)
		return
	}
	base := s.publicBaseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"token": plain,
		"hash":  hash,
		"usage": "curl -H 'Authorization: Bearer " + plain + "' " + base + "/open/v1/meta",
		"note":  "令牌明文只返回这一次，请立即保存；服务端只保存哈希，无法再取回",
	})
}

// publicBaseURL 决定示例里用哪个地址拼 curl。
// 优先级：配置的 RELAY_PUBLIC_URL > 本次请求的实际 Host > 本机兜底。
// 直接用请求 Host 是因为面板可能跑在 8787，也可能被反代到别的端口／域名——
// 写死一个地址会让用户复制粘贴后直接 404。
func (s *Server) publicBaseURL(r *http.Request) string {
	if base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicURL), "/"); base != "" {
		return base
	}
	if r != nil {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		// 反代后面通常是 https，但服务端自己只能看到内部协议。
		// 优先采信 X-Forwarded-Proto，其次看 X-Forwarded-Host（多级反代时它更接近用户实际访问的地址）。
		if proto := firstForwarded(r.Header.Get("X-Forwarded-Proto")); proto == "http" || proto == "https" {
			scheme = proto
		}
		host := firstForwarded(r.Header.Get("X-Forwarded-Host"))
		if host == "" {
			host = strings.TrimSpace(r.Host)
		}
		if host != "" {
			return scheme + "://" + host
		}
	}
	return "http://127.0.0.1:8080"
}

// firstForwarded 取 X-Forwarded-* 的第一个值（多级反代会串成 "a, b"）。
func firstForwarded(v string) string {
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// envTokenPreview 给环境变量令牌生成一个「能认出是谁」的标签。
// 不能用 maskSecret：像 env_alpha 这种短串会被整体打成 ****，
// 两枚令牌在界面上就完全分不出来了（用户要改 env，得知道删哪一条）。
// 所以这里保留首尾各 3 位——足以区分，又不把整条令牌摊在屏幕上。
func envTokenPreview(tok string) string {
	tok = strings.TrimSpace(tok)
	if len(tok) <= 6 {
		return tok
	}
	return tok[:3] + "…" + tok[len(tok)-3:]
}

// handlePanelOpenTokenRevoke 吊销一枚令牌。
// 优先按哈希精确匹配；只给前 8 位时按前缀匹配，最多命中一枚才动手——
// 避免「前缀碰巧撞上多枚」把用户的其他令牌一起吊了。
func (s *Server) handlePanelOpenTokenRevoke(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.PathValue("hash"))
	if ref == "" {
		ref = strings.TrimSpace(r.URL.Query().Get("hash"))
	}
	if ref == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "缺少令牌哈希")
		return
	}
	// 环境变量里的令牌不能从库里删，明确拒绝而不是假装成功。
	for _, h := range strings.Split(s.cfg.AdminAPITokens, ",") {
		if strings.TrimSpace(h) == ref || strings.HasPrefix(strings.TrimSpace(h), ref) {
			writeErr(w, http.StatusBadRequest, "invalid_request_error",
				"这枚令牌来自环境变量 RELAY_ADMIN_API_TOKENS，需改 env 后重启才能生效")
			return
		}
	}
	stored := strings.TrimSpace(s.st.GetSetting(SettingAdminAPITokens, ""))
	var cur []string
	if stored != "" {
		cur = strings.Split(stored, ",")
	}
	var kept []string
	matches := 0
	var target string
	for _, h := range cur {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if h == ref || strings.HasPrefix(h, ref) {
			matches++
			target = h
			continue
		}
		kept = append(kept, h)
	}
	if matches == 0 {
		writeErr(w, http.StatusNotFound, "invalid_request_error", "没找到这枚令牌")
		return
	}
	if matches > 1 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error",
			"这个前缀匹配到多枚令牌，请补全哈希再吊销")
		return
	}
	if err := s.setOpenTokens(kept); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "revoked": shortHash(target), "remaining": len(kept),
	})
}
