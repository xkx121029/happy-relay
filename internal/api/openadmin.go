package api

// ---------- 开放管理 API（/open/v1/*） ----------
//
// 面板管理接口（/api/*）是给网页用的，靠「管理员密码 + 逐请求带 X-Admin-Password 头」，
// 这套机制对脚本和 CI 不友好：密码得随每次请求传，且没有可编程的接口清单。
//
// 这里另开一族 /open/v1/* 路由，把同一套管理能力（渠道、模型、模型库、密钥、
// 任务、日志、设置、备份……）完整暴露给程序调用，并额外提供组合式的建模编排接口。
//
// 安全设计（三条硬规则）：
//  1. fail-closed：没配 Token 一律 401。绝不因为「忘了配置」就把管理面敞开。
//     面板锁没启用不代表开放 API 自动开放——两者是独立的授权面。
//  2. 与面板密码解耦：Token 走 Authorization: Bearer（或 X-Admin-Token），
//     不会把管理员密码明文塞进每条命令的日志里，也不与面板会话互相牵连。
//  3. 默认脱敏：渠道的上游密钥、对外密钥的明文默认打码，要看明文得显式 reveal=1。
//     免得脚本把列表结果打进 CI 日志就等于泄露凭据。

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"

	"happy-relay/internal/store"
)

const (
	// SettingAdminAPITokens 保存可用 Token 的哈希，格式为 "sha256hex:salt,..."，
	// 一行一个（逗号分隔）。明文只在生成的那一刻返回一次，服务端不留存。
	SettingAdminAPITokens = "admin_api_tokens"
	openTokenHeader       = "X-Admin-Token"
)

// openAPIEnabled 报告开放 API 是否已配置 Token。
// 未配置时一律拒绝——这是 fail-closed 的唯一判断入口。
func (s *Server) openAPIEnabled() bool {
	if len(s.openAPITokens()) > 0 {
		return true
	}
	return strings.TrimSpace(s.st.GetSetting(SettingAdminAPITokens, "")) != ""
}

// openAPITokens 汇总环境变量与设置里的全部 Token 哈希。
// 环境变量 RELAY_ADMIN_API_TOKENS 是容器化部署的兜底与救场通道（忘记密码时用它）。
func (s *Server) openAPITokens() []string {
	var out []string
	env := strings.TrimSpace(s.cfg.AdminAPITokens)
	if env != "" {
		out = append(out, strings.Split(env, ",")...)
	}
	if stored := strings.TrimSpace(s.st.GetSetting(SettingAdminAPITokens, "")); stored != "" {
		out = append(out, strings.Split(stored, ",")...)
	}
	clean := out[:0]
	for _, t := range out {
		if t = strings.TrimSpace(t); t != "" {
			clean = append(clean, t)
		}
	}
	return clean
}

// openAPIConfigured 报告当前环境变量里配了几枚 Token（设置页展示用，不含哈希）。
func (s *Server) openAPIConfigured() int {
	return len(s.openAPITokens())
}

// checkOpenToken 校验请求携带的开放 API Token。
// 逐枚恒定时间比较，任一枚命中即通过；总耗时与 Token 数量无关的细节不敏感。
func (s *Server) checkOpenToken(token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	// 明文直配（环境变量形态）也接受，方便用固定值做 CI。
	for _, h := range s.openAPITokens() {
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(h)), []byte(strings.ToLower(token))) == 1 {
			return true
		}
	}
	sum := sha256.Sum256([]byte(token))
	want := hex.EncodeToString(sum[:])
	for _, h := range s.openAPITokens() {
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(h)), []byte(want)) == 1 {
			return true
		}
	}
	return false
}

// openTokenFrom 依次从 Bearer、专用头与 query 里取 Token。
// query 仅供浏览器/curl 调试便利，正式脚本建议走 Bearer。
func openTokenFrom(r *http.Request) string {
	if v := bearerToken(r); v != "" {
		return v
	}
	if v := strings.TrimSpace(r.Header.Get(openTokenHeader)); v != "" {
		return v
	}
	return strings.TrimSpace(r.URL.Query().Get("admin_token"))
}

// withOpenToken 保护整族 /open/v1/*。
func (s *Server) withOpenToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.openAPIEnabled() {
			writeErr(w, http.StatusUnauthorized, "open_api_disabled",
				"开放管理 API 未启用：请设置环境变量 RELAY_ADMIN_API_TOKENS，或在设置页生成 API Token")
			return
		}
		if !s.checkOpenToken(openTokenFrom(r)) {
			writeErr(w, http.StatusUnauthorized, "open_api_unauthorized",
				"API Token 无效：请带上 Authorization: Bearer <token>")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// newOpenToken 生成一枚 Token，返回明文与其哈希。
// 明文只在生成时返回一次，库里只落哈希。
func newOpenToken() (plain, hash string, err error) {
	buf := make([]byte, 24)
	if _, err = rand.Read(buf); err != nil {
		return "", "", err
	}
	plain = "hk_" + hex.EncodeToString(buf)
	sum := sha256.Sum256([]byte(plain))
	return plain, hex.EncodeToString(sum[:]), nil
}

// setOpenTokens 用给定的哈希列表覆盖设置里的 Token（空列表等于全部吊销）。
func (s *Server) setOpenTokens(hashes []string) error {
	clean := make([]string, 0, len(hashes))
	for _, h := range hashes {
		if h = strings.TrimSpace(h); h != "" {
			clean = append(clean, h)
		}
	}
	sort.Strings(clean)
	return s.st.SetSetting(SettingAdminAPITokens, strings.Join(clean, ","))
}

// revokeOpenToken 按哈希吊销一枚 Token。
func (s *Server) revokeOpenToken(hash string) (bool, error) {
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return false, nil
	}
	var cur []string
	if stored := strings.TrimSpace(s.st.GetSetting(SettingAdminAPITokens, "")); stored != "" {
		cur = strings.Split(stored, ",")
	}
	kept := make([]string, 0, len(cur))
	removed := false
	for _, h := range cur {
		if strings.EqualFold(strings.TrimSpace(h), hash) {
			removed = true
			continue
		}
		kept = append(kept, h)
	}
	if removed {
		if err := s.setOpenTokens(kept); err != nil {
			return false, err
		}
	}
	return removed, nil
}

// ---------- 脱敏 ----------

// maskSecret 把密钥打成「前 6 位 + 掩码 + 后 4 位」，够认出是哪一把又不泄露。
// 太短的直接全掩，避免「短密钥整体暴露」。
func maskSecret(v string) string {
	v = strings.TrimSpace(v)
	if len(v) <= 10 {
		if v == "" {
			return ""
		}
		return strings.Repeat("*", len(v))
	}
	return v[:6] + strings.Repeat("*", 8) + v[len(v)-4:]
}

// revealRequested 判断调用方是否显式要求看明文。
func revealRequested(r *http.Request) bool {
	q := r.URL.Query()
	for _, k := range []string{"reveal", "plain", "unmask"} {
		v := strings.ToLower(strings.TrimSpace(q.Get(k)))
		if v == "1" || v == "true" || v == "on" || v == "yes" {
			return true
		}
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Reveal-Secrets")), "1") {
		return true
	}
	// POST 里也可以带 reveal 字段。
	var body struct {
		Reveal bool `json:"reveal"`
	}
	if r.Body != nil {
		_ = decodeBody(r, &body)
	}
	return body.Reveal
}

// redactProviders 给渠道列表打码上游密钥。
func redactProviders(list []store.Provider, reveal bool) []store.Provider {
	out := make([]store.Provider, len(list))
	copy(out, list)
	if reveal {
		return out
	}
	for i := range out {
		if len(out[i].APIKeys) > 0 {
			masked := make([]string, len(out[i].APIKeys))
			for j, k := range out[i].APIKeys {
				masked[j] = maskSecret(k)
			}
			out[i].APIKeys = masked
		}
	}
	return out
}

// redactKeys 给对外密钥列表打码。
func redactKeys(list []store.APIKey, reveal bool) []store.APIKey {
	out := make([]store.APIKey, len(list))
	copy(out, list)
	if reveal {
		return out
	}
	for i := range out {
		out[i].Key = maskSecret(out[i].Key)
	}
	return out
}