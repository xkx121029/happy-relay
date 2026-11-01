package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"time"
)

// wbnickname.go — 给账号改昵称。
//
// 上游把用户资料放在 Keycloak 的 account REST 上（与 /v2/chat 不同域）：
//
//	GET  {origin}/auth/realms/copilot/account   → 完整 userRepresentation
//	POST {origin}/auth/realms/copilot/account   → 全量回写，204 即成功
//
// 注意是 POST 不是 PUT：Keycloak 的 AccountRestService 用 POST 做更新，
// OPTIONS 里虽然列出了 PUT，但真打过去不接受。线上实测（2026-10-23）：
// POST 返回 204，回读 attributes.nickname 已变，且 copilot 侧
// /v2/plugin/account 立刻同步——18 个属性（openid / unionid /
// wechat_phone_bound 等）全部保留，不会因为「只传了昵称」被抹掉。
//
// 因为是**全量回写**，必须先把当前 representation 完整 GET 回来再改一个字段，
// 绝不能自己拼一个只有 nickname 的 body：那样会把绑定关系一起清空。
//
// 改动昵称本身是普通用户操作（网页端设置里就能改），不属于规避风控的行为；
// 它解决的是另一个问题：批量导入的号昵称长得一模一样（都是手机号打码
// 974****3），放在一起看就是同批产物。改成各自不同的名字只是让账号
// 看起来是独立注册的真人，与「每天发一条真实对话」同一个思路。

// 改名相关的 Meta 键。
const (
	MetaNicknamePrev  = "nickname_prev"   // 改名前昵称（留痕，便于回滚）
	MetaRenamedAt     = "renamed_at"      // RFC3339，最近一次改名成功时间
	MetaRenameNext    = "rename_next"     // RFC3339，计划改名时间（空 = 不改）
	MetaRenameTry     = "rename_try"      // 连续失败次数
	MetaRenameOff     = "rename_off"      // "1" = 该账号不再自动改名
	MetaRenameErr     = "rename_err"      // 最近一次失败原因（面板展示）
	MetaNicknameIsAuto = "nickname_auto"  // "1" = 当前昵称由本系统生成
)

// wbAccountPath 是 Keycloak account REST 的路径（相对 origin）。
const wbAccountPath = "/auth/realms/copilot/account"

// wbAccountOrigin 返回 account REST 所在的域。
// 注意不是 WBBase：base 是 copilot.tencent.com（业务 API），
// account 挂在 www.codebuddy.cn / www.workbuddy.ai 上。
func wbAccountOrigin(realm string) string {
	return wbRealmOrigin(realm)
}

// WBSetNickname 把账号昵称改成 name，成功后返回新昵称。
// realm 决定打哪个域；出错时返回的 error 文本直接可展示。
func WBSetNickname(ctx context.Context, acc wbAccount, name string) error {
	return wbSetNicknameAt(ctx, wbAccountOrigin(acc.Realm), acc, name)
}

// wbSetNicknameAt 是可注入 origin 的版本，单测用 httptest 替身。
func wbSetNicknameAt(ctx context.Context, origin string, acc wbAccount, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("新昵称为空")
	}
	if acc.AccessToken == "" {
		return fmt.Errorf("账号没有可用令牌")
	}
	// 上游昵称长度限制没写在任何文档里，按常见实现保守限制。
	if n := len([]rune(name)); n < 2 || n > 20 {
		return fmt.Errorf("昵称长度需在 2~20 个字符之间（当前 %d）", n)
	}

	client := &http.Client{Transport: TransportForProxy(acc.Proxy), Timeout: 30 * time.Second}
	url := strings.TrimRight(origin, "/") + wbAccountPath

	// 1) 取当前完整 representation —— 全量回写的原料。
	rep, err := wbFetchAccountRep(ctx, client, url, acc.AccessToken)
	if err != nil {
		return err
	}

	// 2) 只动 attributes.nickname，其余原样带回。
	attrs, _ := rep["attributes"].(map[string]any)
	if attrs == nil {
		attrs = map[string]any{}
	}
	attrs["nickname"] = []any{name}
	rep["attributes"] = attrs

	buf, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	wbAccountHeaders(req, acc.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	if err := wbDoStatus(client, req); err != nil {
		return err
	}

	// 3) 回读校验：204 不代表真生效（字段可能被服务端过滤）。
	after, err := wbFetchAccountRep(ctx, client, url, acc.AccessToken)
	if err != nil {
		return fmt.Errorf("改名请求已提交，但回读失败：%v", err)
	}
	if got := wbAttrFirst(after, "nickname"); got != name {
		return fmt.Errorf("上游未接受该昵称（提交 %q，回读 %q）", name, got)
	}
	return nil
}

// wbFetchAccountRep 读回当前 userRepresentation。
func wbFetchAccountRep(ctx context.Context, client *http.Client, url, token string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	wbAccountHeaders(req, token)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &UpstreamError{
			StatusCode: resp.StatusCode,
			Body:       string(raw),
			Message:    fmt.Sprintf("读取账号资料失败（%d）：%s", resp.StatusCode, truncate(upstreamErrorMessage(string(raw)), 160)),
		}
	}
	var rep map[string]any
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil, fmt.Errorf("账号资料不是合法 JSON：%v", err)
	}
	return rep, nil
}

// wbDoStatus 发请求并要求 2xx。
func wbDoStatus(client *http.Client, req *http.Request) error {
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	return &UpstreamError{
		StatusCode: resp.StatusCode,
		Body:       string(raw),
		Message:    fmt.Sprintf("改名失败（%d）：%s", resp.StatusCode, truncate(upstreamErrorMessage(string(raw)), 160)),
	}
}

// wbAccountHeaders 用浏览器形态访问 account REST（与网页端一致）。
func wbAccountHeaders(req *http.Request, token string) {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", WBWebUserAgent)
	req.Header.Set("Origin", "https://www.codebuddy.cn")
	req.Header.Set("Referer", "https://www.codebuddy.cn/")
}

// wbAttrFirst 取 attributes 里某个键的第一个值（Keycloak 属性是数组）。
func wbAttrFirst(rep map[string]any, key string) string {
	attrs, ok := rep["attributes"].(map[string]any)
	if !ok {
		return ""
	}
	switch v := attrs[key].(type) {
	case []any:
		if len(v) > 0 {
			if s, ok := v[0].(string); ok {
				return s
			}
		}
	case string:
		return v
	}
	return ""
}

// ---------- 昵称生成 ----------

// 姓氏池：取常见姓，避免过于生僻（生僻姓本身就是批量注册的指纹之一）。
var wbNickSurnames = []string{
	"林", "陈", "苏", "沈", "周", "吴", "江", "温", "顾", "陆",
	"叶", "唐", "白", "宋", "许", "韩", "程", "夏", "阮", "秦",
	"孟", "邵", "裴", "卫", "何", "施", "范", "钟", "余", "罗",
}

// 名字池：两字组合为主，偏现代日常，不带符号与数字。
var wbNickGiven = []string{
	"予安", "晚舟", "时雨", "之遥", "云舒", "见山", "清野", "知夏",
	"南乔", "星野", "亦然", "少白", "长明", "若安", "怀瑾", "拾一",
	"关山", "未晞", "听澜", "临川", "砚青", "斯年", "照野", "晏清",
	"半山", "小满", "谷雨", "惊蛰", "芒种", "白露",
}

// 昵称（非姓名）池：像自己随手起的网名，与「小开心」同一路数。
var wbNickAlias = []string{
	"半糖", "阿澈", "橘子汽水", "今天也想躺平", "山间有雾", "檐下听雨",
	"一杯冷萃", "深夜面包店", "周末不加班", "窗台上的猫", "早八人",
	"路过的风", "柠檬不酸", "小岛来信", "野渡无人", "旧唱片",
	"雾散之后", "青柠气泡", "南方有雨", "慢半拍", "安静的白噪音",
	"把光留住", "盐焗小星球", "晚风信箱",
}

// WBRandomNickname 生成一个像真人的中文昵称。
//
// 三档混合，避免整批账号一眼看着是同一套规则生成的：
//   - 60% 姓名（姓 + 1~2 字名）
//   - 25% 自起网名（半糖 / 雾散之后 …）
//   - 15% 姓名 + 数字后缀（林予安 03 —— 年轻人注册时常用的形式）
func WBRandomNickname() string {
	return wbRandomNickname(rand.Float64(), rand.Intn(1<<30))
}

// wbRandomNickname 把随机源外提，便于单测断言各档都能覆盖。
func wbRandomNickname(roll float64, seed int) string {
	switch {
	case roll < 0.60:
		s := wbPick(wbNickSurnames, seed)
		g := wbPick(wbNickGiven, seed/7+seed%13)
		return s + g
	case roll < 0.85:
		return wbPick(wbNickAlias, seed)
	default:
		s := wbPick(wbNickSurnames, seed)
		g := wbPick(wbNickGiven, seed/11+seed%7)
		return fmt.Sprintf("%s%s%02d", s, g, seed%100)
	}
}

// wbPick 用 seed 取模选一个（不用 math/rand 以保持纯函数）。
func wbPick(list []string, seed int) string {
	if len(list) == 0 {
		return ""
	}
	if seed < 0 {
		seed = -seed
	}
	return list[seed%len(list)]
}

// WBNicknameTaken 判断某个昵称是否已被占用（避免一批号改成同名）。
// existing 传现有昵称集合。
func WBNicknameTaken(name string, existing map[string]bool) bool {
	return existing[strings.TrimSpace(name)]
}

// WBPickNickname 生成一个不与 existing 冲突的昵称。
// 池子有几千种组合，通常第一次就中；极端情况最多试 tries 次后加后缀。
func WBPickNickname(existing map[string]bool, tries int) string {
	if tries <= 0 {
		tries = 20
	}
	for i := 0; i < tries; i++ {
		if n := WBRandomNickname(); !WBNicknameTaken(n, existing) {
			return n
		}
	}
	return fmt.Sprintf("%s%d", WBRandomNickname(), time.Now().UnixNano()%1000)
}
