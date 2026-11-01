package relay

// trae.go — TRAE / TraeWork 每日积分签到客户端。
//
// 端点（逆向自官方桌面客户端，公开 app 常量，无用户数据）：
//
//	POST /trae/api/v2/ug/checkin_credits/status  今日签到状态与奖励额度
//	POST /trae/api/v2/ug/checkin_credits/claim   执行签到（幂等，每日一次）
//	POST /trae/api/v2/pay/user_current_entitlement_list  剩余积分快照
//
// 鉴权：Authorization: Cloud-IDE-JWT <token> + x-device-id。
// token 是登录态 JWT，由用户从桌面 app / 浏览器登录态里手动取出粘贴——
// 中转站跑在 NAS 上，读不到用户电脑的 storage.json，也不该去读。
//
// 与 workbuddy 的差别：没有刷新令牌机制。token 过期（业务码 1001）只能
// 让用户重新贴一个，系统能做的只有标记出来、当天不再重试。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// TraeBaseURL 是 TRAE 签到 API 的默认域名。凭据里可以带自己的 host
// （不同地区部署不同），缺省用这个。
const TraeBaseURL = "https://api.trae.cn"

// TRAE 签到端点路径（相对 base）。
const (
	TraeCheckinStatusPath = "/trae/api/v2/ug/checkin_credits/status"
	TraeCheckinClaimPath  = "/trae/api/v2/ug/checkin_credits/claim"
	TraeCreditsPath       = "/trae/api/v2/pay/user_current_entitlement_list"
)

// TRAE 业务码（HTTP 200 也可能带，顶层 code 字段）。
const (
	TraeCodeOK           = 0    // 成功
	TraeCodeAuthExpired  = 1001 // 登录态过期：只能重新贴 token
	TraeCodeDeviceStale  = 9004 // 设备注册过期：跑一次桌面 app 刷新
	TraeCodeRateLimited  = 9074 // 高峰期限流（早 8-10 点常见），稍后重试
)

// TraeReqSourceNormal / TraeReqSourceSolo 对应普通版与 SOLO 版客户端。
// 请求体必须带上，服务端按它发奖。
const (
	TraeReqSourceNormal = 1
	TraeReqSourceSolo   = 2
)

// TraeAccount 是一个 TRAE 签到账号的最小凭证集。
type TraeAccount struct {
	Token     string // Cloud-IDE-JWT 的 token 本体
	DeviceID  string // x-device-id；可为空（部分账号不需要）
	ReqSource int    // 1 = 普通版，2 = SOLO 版
	Host      string // 缺省 TraeBaseURL
	Proxy     string // 可选：走指定代理出口
}

// TraeCheckinStatus 是 /status 的响应。
type TraeCheckinStatus struct {
	CheckedIn    bool  // 今天是否已签到
	Enabled      bool  // 该账号是否有签到活动（免费号才有）
	Credits      int64 // 基础奖励
	ExtraCredits int64 // 额外奖励
}

// TraeCheckinCredits 是 /claim 成功后的到账明细。
type TraeCheckinCredits struct {
	Credits      int64
	ExtraCredits int64
}

// traeStatusEnvelope 覆盖 /status 响应：字段在顶层，code/message 承载错误。
type traeStatusEnvelope struct {
	Code         int    `json:"code"`
	Message      string `json:"message"`
	CheckedIn    bool   `json:"checked_in"`
	Enable       bool   `json:"enable"`
	Credits      int64  `json:"credits"`
	ExtraCredits int64  `json:"extra_credits"`
}

// traeClaimEnvelope 覆盖 /claim 响应：成功看顶层 code==0。
type traeClaimEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Credits int64  `json:"credits"`
}

// TraeBase 取账号的 API base（缺省官方域名，去掉尾斜杠）。
func TraeBase(host string) string {
	if strings.TrimSpace(host) == "" {
		return TraeBaseURL
	}
	return strings.TrimRight(host, "/")
}

// TraeAuthExpired 判断错误是否「登录态过期」（业务码 1001）。
// 这种错误重试无意义，只能让用户换 token。
func TraeAuthExpired(err error) bool {
	return traeHasCode(err, TraeCodeAuthExpired)
}

// TraeDeviceStale 判断错误是否「设备注册过期」（业务码 9004）。
func TraeDeviceStale(err error) bool {
	return traeHasCode(err, TraeCodeDeviceStale)
}

// TraeRateLimited 判断错误是否「高峰期限流」（业务码 9074）。
func TraeRateLimited(err error) bool {
	return traeHasCode(err, TraeCodeRateLimited)
}

// TraeNotEnabled 判断 status 是否明确说「该账号没有签到活动」。
// 与 WBCheckinUnavailable 同性质：认一次就永久跳过，别每天撞墙。
func TraeNotEnabled(err error) bool {
	return err != nil && strings.Contains(err.Error(), "trae_not_enabled")
}

// traeHasCode 在错误链里找 TRAE 业务码。业务码可能由 HTTP 200 的
// code≠0 产生，也可能由 HTTP 4xx/5xx 的 body 产生，统一在文案里带
// "trae code <n>" 标记，这里只认标记，避免把别的数字误判成业务码。
func traeHasCode(err error, code int) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), fmt.Sprintf("trae code %d", code))
}

// TraeCodeError 把 TRAE 的业务错误包装成带标记的 error，
// 让上面的判据函数能认出来。msg 保留上游原文（截断）。
func TraeCodeError(code int, msg string) error {
	return fmt.Errorf("trae code %d: %s", code, truncate(msg, 200))
}

// traeRequest 发一次 TRAE API 请求，返回 HTTP 状态码与响应体。
func traeRequest(ctx context.Context, acc TraeAccount, path string, body any) (int, []byte, error) {
	return traeRequestH(ctx, acc, path, body, nil)
}

// traeRequestH 同 traeRequest，额外附加自定义请求头（充值接口要带
// X-Trae-Commerce-Scene）。
func traeRequestH(ctx context.Context, acc TraeAccount, path string, body any, extra map[string]string) (int, []byte, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	url := TraeBase(acc.Host) + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Cloud-IDE-JWT "+acc.Token)
	if acc.DeviceID != "" {
		req.Header.Set("x-device-id", acc.DeviceID)
		req.Header.Set("x-device-brand", "PC")
		req.Header.Set("x-device-type", "Windows")
	}
	req.Header.Set("x-app-version", "1.0.0")
	for k, v := range extra {
		req.Header.Set(k, v)
	}

	client := &http.Client{Transport: TransportForProxy(acc.Proxy), Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if rerr != nil {
		return resp.StatusCode, nil, rerr
	}
	return resp.StatusCode, raw, nil
}

// TraeStatus 查询今日签到状态与奖励额度。
func TraeStatus(ctx context.Context, acc TraeAccount) (TraeCheckinStatus, error) {
	var out TraeCheckinStatus
	if strings.TrimSpace(acc.Token) == "" {
		return out, fmt.Errorf("TRAE 账号缺少 token")
	}
	code, raw, err := traeRequest(ctx, acc, TraeCheckinStatusPath, map[string]any{
		"req_source": traeReqSource(acc),
	})
	if err != nil {
		return out, err
	}
	if code < 200 || code >= 300 {
		return out, fmt.Errorf("TRAE 查询签到状态失败：HTTP %d：%s", code, truncate(string(raw), 200))
	}
	var env traeStatusEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return out, fmt.Errorf("TRAE 签到状态响应解析失败：%v", err)
	}
	if env.Code != TraeCodeOK {
		return out, TraeCodeError(env.Code, env.Message)
	}
	out.CheckedIn = env.CheckedIn
	out.Enabled = env.Enable
	out.Credits = env.Credits
	out.ExtraCredits = env.ExtraCredits
	return out, nil
}

// TraeCheckin 执行签到。内部先查状态，没签且活动开着才 claim，
// claim 后再查一次状态复核——网络抖动时以服务端为准，保证幂等。
// 返回 already=true 表示今天已签过（含本次之前就已签）。
func TraeCheckin(ctx context.Context, acc TraeAccount) (already bool, credits TraeCheckinCredits, err error) {
	if strings.TrimSpace(acc.Token) == "" {
		return false, credits, fmt.Errorf("TRAE 账号缺少 token")
	}
	st, err := TraeStatus(ctx, acc)
	if err != nil {
		// 「没有签到活动」不是故障，单独标记让调用方永久跳过。
		if TraeNotEnabled(err) || (!st.Enabled && err == nil) {
			return false, credits, fmt.Errorf("trae_not_enabled：该账号没有签到活动")
		}
		return false, credits, err
	}
	if !st.Enabled {
		return false, credits, fmt.Errorf("trae_not_enabled：该账号没有签到活动")
	}
	if st.CheckedIn {
		return true, TraeCheckinCredits{Credits: st.Credits, ExtraCredits: st.ExtraCredits}, nil
	}

	code, raw, err := traeRequest(ctx, acc, TraeCheckinClaimPath, map[string]any{
		"req_source": traeReqSource(acc),
	})
	if err != nil {
		return false, credits, err
	}
	var env traeClaimEnvelope
	_ = json.Unmarshal(raw, &env)
	if code >= 200 && code < 300 && env.Code == TraeCodeOK {
		// 复核一次，防「请求超时但服务端已记帐」的假失败。无论复核结果如何，
		// claim 已被服务端接受（code=0），本次就是签上了，already=false。
		if st2, serr := TraeStatus(ctx, acc); serr == nil && st2.CheckedIn {
			return false, TraeCheckinCredits{Credits: st2.Credits, ExtraCredits: st2.ExtraCredits}, nil
		}
		return false, TraeCheckinCredits{Credits: env.Credits}, nil
	}
	// claim 被拒：可能是别的端刚刚抢先签了（幂等），先复核再下结论。
	if st2, serr := TraeStatus(ctx, acc); serr == nil && st2.CheckedIn {
		return true, TraeCheckinCredits{Credits: st2.Credits, ExtraCredits: st2.ExtraCredits}, nil
	}
	if code >= 200 && code < 300 {
		return false, credits, TraeCodeError(env.Code, env.Message)
	}
	return false, credits, fmt.Errorf("TRAE 签到失败：HTTP %d：%s", code, truncate(string(raw), 200))
}

// TraeCreditPack 是一个积分权益包的快照（会员月度额度 / 增购积分包 /
// 活动奖励积分）。字段全部宽松解析——entitlement 列表的字段名官方改过
// 几轮，认不出就整包不显示，不影响总积分。
type TraeCreditPack struct {
	Name     string     `json:"name"`
	Credits  int64      `json:"credits"`
	Total    int64      `json:"total,omitempty"`     // 总积分（0 = 上游没给）
	ExpireAt *time.Time `json:"expire_at,omitempty"` // 到期时间（nil = 未知/不过期）
}

// TraeEntitlement 是账号的权益总览：各积分包 + 合计剩余。
type TraeEntitlement struct {
	Packs []TraeCreditPack `json:"packs"`
	Total int64            `json:"total"`
}

// TraeEntitlements 查账号权益明细：各积分包（剩余 / 到期）+ 合计。
// 与 TraeCredits 同一个端点，解析深一层。包判定要求「有名字 且
// （有积分 或 有到期时间）」——纯合计字段（如 usage_summary）不算包，
// 免得把总数当包再计一遍。
func TraeEntitlements(ctx context.Context, acc TraeAccount) (TraeEntitlement, error) {
	var out TraeEntitlement
	if strings.TrimSpace(acc.Token) == "" {
		return out, fmt.Errorf("TRAE 账号缺少 token")
	}
	code, raw, err := traeRequest(ctx, acc, TraeCreditsPath, map[string]any{})
	if err != nil {
		return out, err
	}
	if code < 200 || code >= 300 {
		return out, fmt.Errorf("TRAE 查询积分失败：HTTP %d：%s", code, truncate(string(raw), 200))
	}
	var env any
	if err := json.Unmarshal(raw, &env); err != nil {
		return out, fmt.Errorf("TRAE 积分响应解析失败：%v", err)
	}
	out.Packs = traeFindCreditPacks(env)
	for _, p := range out.Packs {
		out.Total += p.Credits
	}
	if out.Total == 0 {
		// 一个包都没解析出来（或都是空的）：退回旧的「递归找第一个 credits」，
		// 总积分这条老路不能断。
		if v, ok := findFirstCredits(env); ok {
			out.Total = v
		}
	}
	return out, nil
}

// TraeCredits 查账号剩余积分。优先按积分包求和，解析不出包时退回
// 「递归找第一个 credits 字段」。
func TraeCredits(ctx context.Context, acc TraeAccount) (remain int64, err error) {
	ent, err := TraeEntitlements(ctx, acc)
	if err != nil {
		return 0, err
	}
	return ent.Total, nil
}

// traeFindCreditPacks 在任意嵌套的 JSON 里找积分包。同名包只留信息最全的
// 一条（详情层通常比摘要层字段全）——宁可少显示一个包，也不能把同一个包
// 的积分计两遍。
func traeFindCreditPacks(v any) []TraeCreditPack {
	var packs []TraeCreditPack
	richer := map[string]int{} // 包名 -> packs 下标
	var walk func(any)
	walk = func(cur any) {
		switch t := cur.(type) {
		case map[string]any:
			if p, ok := traePackFrom(t); ok {
				if i, dup := richer[p.Name]; dup {
					if traePackRicher(p, packs[i]) {
						packs[i] = p
					}
				} else {
					richer[p.Name] = len(packs)
					packs = append(packs, p)
				}
			}
			for _, sub := range t {
				walk(sub)
			}
		case []any:
			for _, sub := range t {
				walk(sub)
			}
		}
	}
	walk(v)
	return packs
}

// traePackFrom 从一个 JSON 对象里宽松提取积分包字段。候选字段名覆盖
// 已知几轮官方改名的常见形态；认不出关键字段就返回 false（不是包）。
// credits 只认「剩余」语义——没有剩余字段就是 0，不拿总数顶着猜
// （猜多了误导充值决策，猜少了顶多多充一次）。
func traePackFrom(m map[string]any) (TraeCreditPack, bool) {
	name := traeFirstString(m, "entitlement_name", "name", "title", "pack_name",
		"sku_name", "product_name", "benefit_name", "plan_name")
	credits := traeFirstInt(m, "credits", "credits_amount", "remain_credits",
		"remaining_credits", "left_credits", "balance")
	// total 的候选名刻意收紧：amount 这类字段在别的位置可能是「价格」，
	// 拿价格当积分总数显示就是误导。
	total := traeFirstInt(m, "total_credits", "credits_total", "origin_credits",
		"initial_credits", "quota")
	expire := traeFirstTime(m, "expire_time", "expires_at", "expired_at",
		"expiry_time", "end_time", "valid_until", "expire_at")
	if name == "" || (credits <= 0 && expire == nil) {
		return TraeCreditPack{}, false
	}
	return TraeCreditPack{Name: name, Credits: credits, Total: total, ExpireAt: expire}, true
}

func traeFirstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s := traeAnyString(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func traeFirstInt(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		v, ok := m[k]
		if !ok {
			continue
		}
		switch n := v.(type) {
		case float64:
			return int64(n)
		case json.Number:
			if i, err := n.Int64(); err == nil {
				return i
			}
		case string:
			if i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil {
				return i
			}
		}
	}
	return 0
}

func traeFirstTime(m map[string]any, keys ...string) *time.Time {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if t := traeParseWhen(v); t != nil {
				return t
			}
		}
	}
	return nil
}

// traeParseWhen 解析上游各种形态的时间字段：unix 秒/毫秒（数字或数字串）、
// RFC3339、"2006-01-02 15:04:05"、裸日期。认不出返回 nil。
func traeParseWhen(v any) *time.Time {
	switch t := v.(type) {
	case float64:
		return traeWhenPtr(traeNormalizeEpoch(int64(t)))
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return traeWhenPtr(traeNormalizeEpoch(i))
		}
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return nil
		}
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return traeWhenPtr(traeNormalizeEpoch(i))
		}
		for _, layout := range []string{
			time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02",
		} {
			if ts, err := time.Parse(layout, s); err == nil {
				return &ts
			}
		}
	}
	return nil
}

func traeWhenPtr(sec int64) *time.Time {
	if sec <= 0 {
		return nil
	}
	t := time.Unix(sec, 0)
	return &t
}

// traePackRicher 比较两条同名包记录谁的信息全（有积分/有总数/有到期时间
// 各算一分）。
func traePackRicher(a, b TraeCreditPack) bool {
	score := func(p TraeCreditPack) int {
		n := 0
		if p.Credits > 0 {
			n++
		}
		if p.Total > 0 {
			n++
		}
		if p.ExpireAt != nil {
			n++
		}
		return n
	}
	return score(a) > score(b)
}

// traeReqSource 归一化 req_source：非法值回落普通版。
func traeReqSource(acc TraeAccount) int {
	if acc.ReqSource == TraeReqSourceSolo {
		return TraeReqSourceSolo
	}
	return TraeReqSourceNormal
}

// findFirstCredits 在任意嵌套的 JSON 里找第一个数值型 credits 字段。
// entitlement 列表的字段名官方改过几轮，宽松解析比硬编码字段名耐用。
func findFirstCredits(v any) (int64, bool) {
	switch t := v.(type) {
	case map[string]any:
		if raw, ok := t["credits"]; ok {
			switch n := raw.(type) {
			case float64:
				return int64(n), true
			case json.Number:
				i, err := n.Int64()
				return i, err == nil
			}
		}
		for _, sub := range t {
			if got, ok := findFirstCredits(sub); ok {
				return got, true
			}
		}
	case []any:
		for _, sub := range t {
			if got, ok := findFirstCredits(sub); ok {
				return got, true
			}
		}
	}
	return 0, false
}
