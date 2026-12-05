package api

// wbcred.go — 用「凭据文件」直接添加 WorkBuddy 上游。
//
// 官方 CLI 把自己的登录态落成一个 JSON 文件（workbuddy-<uid>.json）：
//
//	{
//	  "account": {"enterpriseId": "", "nickname": "974****3", "uid": "a43037f0-…"},
//	  "auth": {
//	    "accessToken": "eyJhbGciOi…", "refreshToken": "eyJhbGciOi…",
//	    "domain": "www.codebuddy.cn", "realm": "cn", "expiresAt": 1795089262
//	  }
//	}
//
// 有了这个文件就不必再走「开浏览器点登录」那一步：面板上传 → 校验令牌 →
// 建渠道 → 拉官方模型目录。命令行 `relay wb-import <文件>` 走的是同一段逻辑，
// 忘记管理密码时也能加账号。
//
// 令牌属于敏感信息：只写进渠道 Meta（json:"-" 不出网），响应里只回派生摘要。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// wbCredential 是凭据文件归一化后的结果（嵌套/平铺两种格式都收敛到这里）。
type wbCredential struct {
	UID          string
	Nickname     string
	EnterpriseID string
	AccessToken  string
	RefreshToken string
	Domain       string
	Realm        string
	ExpiresAt    int64 // Unix 秒，0 表示未知
	// Proxy 是导入时分配到的出口代理（来自代理池），空表示直连。
	// 导入时拉模型目录也要走它，否则这个号第一次露面就是两个出口。
	Proxy string
}

// wbCredentialName 给新渠道取默认名：wb-<uid 前 8 位>。
// 文件里的 nickname 是打码的（974****3），拿它当渠道名不好看也不好读。
func wbCredentialName(uid string) string {
	if uid == "" {
		return "wb-imported"
	}
	short := uid
	if i := strings.IndexByte(short, '-'); i > 0 {
		short = short[:i] // UUID → 取第一段
	}
	if len(short) > 8 {
		short = short[:8]
	}
	return "wb-" + short
}

// parseWBCredential 解析凭据文件，尽量宽容：
//   - 官方嵌套格式（account / auth）；
//   - 平铺格式（accessToken、refreshToken 直接放顶层，部分客户端这样存）；
//   - 数组格式（第三方账号管理工具导出的 [ {...}, ... ]，取第一项）；
//   - snake_case 字段（access_token / expires_at）与 auth_raw / profile_raw 内嵌对象
//     （第三方工具的完整导出形态，expires_at 为毫秒时间戳）；
//   - uid / expiresAt 缺失时从 accessToken 的 JWT 载荷里兜底（sub / exp）。
func parseWBCredential(raw []byte) (wbCredential, error) {
	var out wbCredential
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return out, errors.New("凭据文件是空的")
	}

	// 数组形态：取第一项继续走对象解析（第三方工具常导出整个账号清单）。
	if strings.HasPrefix(text, "[") {
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 {
			return out, errors.New("凭据文件是数组但为空或不可解析")
		}
		raw = arr[0]
	}

	var nested struct {
		Account struct {
			EnterpriseID string `json:"enterpriseId"`
			Nickname     string `json:"nickname"`
			UID          string `json:"uid"`
		} `json:"account"`
		Auth struct {
			AccessToken  string      `json:"accessToken"`
			RefreshToken string      `json:"refreshToken"`
			Domain       string      `json:"domain"`
			Realm        string      `json:"realm"`
			ExpiresAt    json.Number `json:"expiresAt"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(raw, &nested); err != nil {
		return out, fmt.Errorf("不是合法 JSON：%v", err)
	}
	out.UID = strings.TrimSpace(nested.Account.UID)
	out.Nickname = strings.TrimSpace(nested.Account.Nickname)
	out.EnterpriseID = strings.TrimSpace(nested.Account.EnterpriseID)
	out.AccessToken = strings.TrimSpace(nested.Auth.AccessToken)
	out.RefreshToken = strings.TrimSpace(nested.Auth.RefreshToken)
	out.Domain = strings.TrimSpace(nested.Auth.Domain)
	out.Realm = strings.TrimSpace(nested.Auth.Realm)
	if n, err := nested.Auth.ExpiresAt.Int64(); err == nil && n > 0 {
		out.ExpiresAt = n
	}

	// 平铺格式兜底：把同一层里的 camelCase 字段读一遍，缺什么补什么。
	if out.AccessToken == "" || out.UID == "" || out.ExpiresAt == 0 {
		var flat struct {
			AccessToken  string      `json:"accessToken"`
			RefreshToken string      `json:"refreshToken"`
			UID          string      `json:"uid"`
			Domain       string      `json:"domain"`
			Realm        string      `json:"realm"`
			ExpiresAt    json.Number `json:"expiresAt"`
			Nickname     string      `json:"nickname"`
		}
		if err := json.Unmarshal(raw, &flat); err == nil {
			if out.AccessToken == "" {
				out.AccessToken = strings.TrimSpace(flat.AccessToken)
			}
			if out.RefreshToken == "" {
				out.RefreshToken = strings.TrimSpace(flat.RefreshToken)
			}
			if out.UID == "" {
				out.UID = strings.TrimSpace(flat.UID)
			}
			if out.Domain == "" {
				out.Domain = strings.TrimSpace(flat.Domain)
			}
			if out.Realm == "" {
				out.Realm = strings.TrimSpace(flat.Realm)
			}
			if out.Nickname == "" {
				out.Nickname = strings.TrimSpace(flat.Nickname)
			}
			if out.ExpiresAt == 0 {
				if n, err := flat.ExpiresAt.Int64(); err == nil && n > 0 {
					out.ExpiresAt = n
				}
			}
		}
	}

	// snake_case 兜底：第三方账号管理工具的导出形态（access_token / expires_at 毫秒 /
	// auth_raw / profile_raw），另见数组形态处理。
	if out.AccessToken == "" || out.RefreshToken == "" || out.ExpiresAt == 0 || out.UID == "" {
		var snake struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			UID          string `json:"uid"`
			Domain       string `json:"domain"`
			Nickname     string `json:"nickname"`
			ExpiresAt    int64  `json:"expires_at"` // 毫秒时间戳
			AuthRaw      struct {
				AccessToken  string `json:"accessToken"`
				RefreshToken string `json:"refreshToken"`
				Domain       string `json:"domain"`
			} `json:"auth_raw"`
			ProfileRaw struct {
				UID      string `json:"uid"`
				Nickname string `json:"nickname"`
			} `json:"profile_raw"`
		}
		if err := json.Unmarshal(raw, &snake); err == nil {
			if out.AccessToken == "" {
				out.AccessToken = strings.TrimSpace(snake.AccessToken)
			}
			if out.RefreshToken == "" {
				out.RefreshToken = strings.TrimSpace(snake.RefreshToken)
			}
			if out.UID == "" {
				out.UID = strings.TrimSpace(snake.UID)
			}
			if out.Nickname == "" {
				out.Nickname = strings.TrimSpace(snake.Nickname)
			}
			if out.Domain == "" {
				out.Domain = strings.TrimSpace(snake.Domain)
			}
			if out.ExpiresAt == 0 && snake.ExpiresAt > 0 {
				out.ExpiresAt = snake.ExpiresAt
				if out.ExpiresAt > 1e12 { // 毫秒 → 秒
					out.ExpiresAt /= 1000
				}
			}
			if out.AccessToken == "" {
				out.AccessToken = strings.TrimSpace(snake.AuthRaw.AccessToken)
			}
			if out.RefreshToken == "" {
				out.RefreshToken = strings.TrimSpace(snake.AuthRaw.RefreshToken)
			}
			if out.Domain == "" {
				out.Domain = strings.TrimSpace(snake.AuthRaw.Domain)
			}
			if out.UID == "" {
				out.UID = strings.TrimSpace(snake.ProfileRaw.UID)
			}
			if out.Nickname == "" {
				out.Nickname = strings.TrimSpace(snake.ProfileRaw.Nickname)
			}
		}
	}

	// realm 缺失时按 domain 兜底（www.codebuddy.cn → cn）。
	if out.Realm == "" && out.Domain != "" {
		out.Realm = relay.WBResolveRealm("", out.Domain)
	}

	if out.AccessToken == "" {
		return out, errors.New("缺少 accessToken：这不是 WorkBuddy 的凭据文件")
	}

	// JWT 兜底：官方令牌是 RS256 JWT，sub 就是 uid，exp 是过期时间。
	if claims, ok := wbJWTClaims(out.AccessToken); ok {
		if out.UID == "" {
			if sub, _ := claims["sub"].(string); sub != "" {
				out.UID = sub
			}
		}
		if out.ExpiresAt == 0 {
			if exp, ok := claims["exp"].(float64); ok && exp > 0 {
				out.ExpiresAt = int64(exp)
			}
		}
	}
	if out.UID == "" {
		return out, errors.New("缺少 account.uid（令牌里也读不到 sub），无法确认账号")
	}
	if out.Domain == "" {
		if out.Realm == "global" {
			out.Domain = "www.workbuddy.ai"
		} else {
			out.Domain = "www.codebuddy.cn"
		}
	}
	out.Realm = relay.WBResolveRealm(out.Realm, out.Domain)
	return out, nil
}

// wbJWTClaims 解出 JWT 的载荷（不验签：只用来读 sub/exp 兜底，令牌真伪由上游校验）。
func wbJWTClaims(token string) (map[string]any, bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, false
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, false
	}
	return claims, true
}

// wbCredImportRequest 是导入入参：走面板时带文件原文，走命令行时由文件读取。
type wbCredImportRequest struct {
	Name       string `json:"name"`        // 渠道名，留空自动取 wb-<uid 前 8 位>
	Text       string `json:"text"`        // 凭据文件原文（也接受 JSON 对象转成的字符串）
	ProviderID int64  `json:"provider_id"` // 指定渠道 ID 时复用该渠道（重新导入令牌）
	File       string `json:"file"`        // 原始文件名（仅用于批量导入时回报哪一条失败）

	// StaggerIdx 是这一条在批量导入里的序号（0 起），配合 plan 决定
	// 首次改名 / 首次活跃的时间。单条导入时两者为零值，走默认随机延迟。
	StaggerIdx int `json:"stagger_idx"`
	// plan 是批量导入的整批错峰计划，由 handleWBCredentialImportBatch 注入。
	// 非导出字段，不参与 JSON 解析，也不会被外部请求伪造。
	plan *wbStaggerPlan
}

// wbImportSchedule 是新账号的「错峰计划」，全部是相对现在的量。
type wbImportSchedule struct {
	RenameInMin int `json:"rename_in_min"` // 多少分钟后自动改名
	ActiveInMin int `json:"active_in_min"` // 多少分钟后发第一条活跃消息
	TrialInHour int `json:"trial_in_hour"` // 多少小时后观察期满
}

// wbStaggerPlan 是一整批导入的错峰计划：导入前一次性算好每个号的
// 改名 / 首次活跃延迟，保证「序号越大越晚动作」。
//
// 为什么不在每次导入时各自随机：各自随机会出现「第 1 个号排 24 分钟、
// 第 2 个号排 16 分钟」，一批号仍然可能挤在相邻几分钟里动作。先算整批、
// 再按序号取，才能保证时间轴是散开的单增序列。
type wbStaggerPlan struct {
	rename []time.Duration
	active []time.Duration
}

// wbNewStaggerPlan 为 n 个账号生成错峰计划。
//
// 起点随机（改名 5~24 分钟、活跃 40~129 分钟），之后每个号再累加一段
// 随机间隔（改名 2~13 分钟、活跃 5~29 分钟）。10 个号导入后改名散在
// 一两小时里、活跃散在半天里——而不是同一分钟一起动。
func wbNewStaggerPlan(n int) *wbStaggerPlan {
	if n <= 0 {
		return &wbStaggerPlan{}
	}
	pl := &wbStaggerPlan{
		rename: make([]time.Duration, n),
		active: make([]time.Duration, n),
	}
	r := time.Duration(5+rand.Intn(20)) * time.Minute
	a := time.Duration(40+rand.Intn(90)) * time.Minute
	for i := 0; i < n; i++ {
		pl.rename[i] = r
		pl.active[i] = a
		r += time.Duration(2+rand.Intn(12)) * time.Minute
		a += time.Duration(5+rand.Intn(25)) * time.Minute
	}
	return pl
}

// For 返回第 i 个账号的 (改名延迟, 首次活跃延迟)。plan 为 nil 时给默认值，
// 这样单条导入（不走批量）也能拿到一段合理的随机等待。
func (pl *wbStaggerPlan) For(i int) (renameIn, activeIn time.Duration) {
	if pl == nil || i < 0 || i >= len(pl.rename) {
		return time.Duration(5+rand.Intn(20)) * time.Minute,
			time.Duration(40+rand.Intn(90)) * time.Minute
	}
	return pl.rename[i], pl.active[i]
}

// wbCredImportResult 是对外结果：只含派生摘要，不含任何令牌。
type wbCredImportResult struct {
	Status     string `json:"status"`
	Created    bool   `json:"created"`
	ProviderID int64  `json:"provider_id"`
	Name       string `json:"name"`
	File       string `json:"file,omitempty"`
	Account    struct {
		Nickname     string `json:"nickname"`
		UID          string `json:"uid"`
		EnterpriseID string `json:"enterprise_id"`
		Realm        string `json:"realm"`
		Domain       string `json:"domain"`
		ExpiresAt    int64  `json:"expires_at"`
	} `json:"account"`
	// Schedule 只在新建渠道时出现：告诉前端这个号何时改名 / 何时开始活跃。
	Schedule *wbImportSchedule `json:"schedule,omitempty"`
	Imported int               `json:"imported"`
	Warning  string            `json:"warning,omitempty"`
	Credits  *struct {
		Remain int64 `json:"remain"`
		Used   int64 `json:"used"`
		Size   int64 `json:"size"`
		Packs  int   `json:"packs"`
	} `json:"credits,omitempty"`
}

// handleWBCredentialImport 上传凭据文件添加/更新 WorkBuddy 渠道。
func (s *Server) handleWBCredentialImport(w http.ResponseWriter, r *http.Request) {
	var req wbCredImportRequest
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	res, err := s.importWBCredential(ctx, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ImportWBCredentialFile 是命令行入口（relay wb-import <文件>）：同一段导入逻辑，
// 不经过 HTTP 与管理密码。
func (s *Server) ImportWBCredentialFile(path, name string) (wbCredImportResult, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return wbCredImportResult{}, fmt.Errorf("读取凭据文件失败：%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	return s.importWBCredential(ctx, wbCredImportRequest{Name: name, Text: string(raw)})
}

// wbShouldPickProxy 判断这次导入该不该从池子里挑代理。
//
// 判据只有一条：这个号当前有没有代理。
//   - 有（哪怕是空白串之外的任何值）：绝不碰。重复导入通常只是更新令牌，
//     顺手把出口换掉既突兀又危险——那个代理可能是用户手工指定的；
//   - 没有：挑一个。新号让它的第一个请求就走独立出口，
//     老号则相当于把漏配的号纳入自动管理。
func wbShouldPickProxy(p store.Provider) bool {
	// 用户明确要求强制直连：绝不自动分配出口代理。
	if strings.TrimSpace(p.Meta["proxy_mode"]) == "direct" {
		return false
	}
	return strings.TrimSpace(p.Meta["proxy"]) == ""
}

// importWBCredential 是导入主流程：
//  1. 解析文件 → 2. 用令牌拉官方模型目录（这一步既是「测试」也是导入数据源）
//     → 3. 建/更新渠道并写令牌 → 4. 落模型。
//
// 顺序刻意把「验证」放在「写库」之前：令牌无效时不会留下一个调不通的空渠道。
func (s *Server) importWBCredential(ctx context.Context, req wbCredImportRequest) (wbCredImportResult, error) {
	var res wbCredImportResult
	cred, err := parseWBCredential([]byte(req.Text))
	if err != nil {
		return res, err
	}

	// 1) 找到可复用的渠道：优先指定 ID，其次同名，最后同账号 uid。
	//    必须赶在「挑代理」之前——只有知道这是新号还是老号，才能决定要不要动它的出口。
	p, found := s.wbFindCredentialTarget(req, cred)

	// 2) 定出口：新号（或老号本来没有代理）才从池子里挑一个，挑「占用最少的健康代理」。
	//    已有代理的账号一律不碰：那个代理可能是用户手工指定的，擅自换掉既突兀又危险。
	//    挑选必须赶在「拉模型目录 / 查积分」之前——这个号第一次露面就该只有一个出口，
	//    不能「验证走本机 IP、之后聊天走代理」。
	var pickedPoolID int64
	if wbShouldPickProxy(p) {
		if e, ok := s.wbPickProxy(); ok {
			cred.Proxy = e.Spec
			pickedPoolID = e.ID
		}
	}

	// 3) 验令牌 + 顺手取模型目录。失败时再用积分接口复核一次：
	//    少数账号模型目录接口受限，但令牌本身可用，那就只记警告不拦。
	infos, fetchErr := wbFetchModels(ctx, cred.Realm, cred.UID, cred.AccessToken, cred.Proxy)
	if fetchErr != nil {
		if _, _, _, _, cerr := wbCredProbeCredits(ctx, &cred); cerr != nil {
			return res, fmt.Errorf("令牌校验失败（%s）：%v", cred.Realm, fetchErr)
		}
	}

	created := false
	if !found {
		p = store.Provider{
			Name:          strings.TrimSpace(req.Name),
			Kind:          store.KindWorkBuddy,
			BaseURLs:      []string{relay.WBBase(cred.Realm)},
			NoVersionPath: true,
			Enabled:       true,
			Remark:        "凭据文件导入",
		}
		if p.Name == "" {
			p.Name = wbCredentialName(cred.UID)
		}
		created = true
	}
	if p.Meta == nil {
		p.Meta = map[string]string{}
	}
	// 记录「这是不是这个渠道第一次拿到令牌」：只有首次授权才触发
	// 「自动接入已有纯 WorkBuddy 对外模型」，老号刷新令牌不该反复动模型。
	firstAuth := p.Meta["access_token"] == ""
	p.Meta["access_token"] = cred.AccessToken
	if cred.RefreshToken != "" {
		p.Meta["refresh_token"] = cred.RefreshToken
	}
	if cred.ExpiresAt > 0 {
		p.Meta["expires_at"] = fmt.Sprintf("%d", cred.ExpiresAt)
	}
	p.Meta["domain"] = cred.Domain
	p.Meta["realm"] = cred.Realm
	p.Meta["uid"] = cred.UID
	p.Meta["enterprise_id"] = cred.EnterpriseID
	if cred.Nickname != "" {
		p.Meta["nickname"] = cred.Nickname
	}
	p.Meta[relay.MetaAddMethod] = "credential"
	// 清掉可能残留的等待登录态。
	delete(p.Meta, "state")
	delete(p.Meta, "auth_url")
	delete(p.Meta, "login_state")
	// 新导入的账号先进观察期：不参与生产路由，避免没验证过的号把 403 打进
	// 49 个模型的路由里；观察期内照常每日签到，期满由 wbTrialLoop 自动探测入池。
	// 重复导入同一渠道（只更新令牌）时不动观察期状态，免得把已入池的号打回隔离。
	var sched *wbImportSchedule
	if created {
		days := relay.WBTrialDaysDefault
		// 观察期加随机抖动（0~8 小时）：整批号不会在同一分钟一起验证入池。
		until := time.Now().AddDate(0, 0, days).Add(time.Duration(rand.Intn(8*60)) * time.Minute)
		// 每个号按序号错开：改名 / 首次活跃各有一段自己的随机延迟。
		renameIn, activeIn := req.plan.For(req.StaggerIdx)
		now := time.Now()

		p.Meta[relay.MetaTrialUntil] = until.Format(time.RFC3339)
		p.Meta[relay.MetaTrialDays] = fmt.Sprintf("%d", days)
		delete(p.Meta, relay.MetaRestrictedAt)
		delete(p.Meta, relay.MetaRestrictedReason)
		delete(p.Meta, relay.MetaLastProbe)
		// 观察期里也要有活动痕迹：排第一次心跳。
		delete(p.Meta, relay.MetaHeartbeatOff)
		p.Meta[relay.MetaHeartbeatNext] = now.Add(activeIn).Format(time.RFC3339)
		p.Meta[relay.MetaHeartbeatFail] = "0"
		// 昵称现在还是手机号打码 / 数字号，到点自动换成本系统生成的名字。
		delete(p.Meta, relay.MetaRenameOff)
		delete(p.Meta, relay.MetaRenameTry)
		delete(p.Meta, relay.MetaRenameErr)
		p.Meta[relay.MetaRenameNext] = now.Add(renameIn).Format(time.RFC3339)

		sched = &wbImportSchedule{
			RenameInMin: int(renameIn.Minutes()),
			ActiveInMin: int(activeIn.Minutes()),
			TrialInHour: int(until.Sub(now).Hours()),
		}
	}
	// 官方入口规范成当前 realm 的 base（realm 可能和渠道原来配的不一致）。
	p.BaseURLs = []string{relay.WBBase(cred.Realm)}
	p.Kind = store.KindWorkBuddy
	p.NoVersionPath = true

	// 把挑选结果写进 Meta：与令牌同一次保存，避免「渠道建好了但代理没记上」。
	// 没挑过（pickedPoolID=0）时一个字都不写，老号的代理原样保留。
	if pickedPoolID > 0 {
		p.Meta["proxy"] = cred.Proxy
		p.Meta["proxy_pool_id"] = strconv.FormatInt(pickedPoolID, 10)
	}

	saved, err := s.st.SaveProvider(p)
	if err != nil {
		return res, fmt.Errorf("保存渠道失败：%v", err)
	}
	if pickedPoolID > 0 {
		// 只有真落库了才计数，否则保存失败会让占用数虚高。
		_ = s.st.BumpProxyAssigned(pickedPoolID, 1)
	}
	if created {
		log.Printf("workbuddy 渠道「%s」已通过凭据文件创建：%s（%s，出口 %s）",
			saved.Name, cred.Nickname, cred.Realm, relay.MaskProxyForLog(saved.Meta["proxy"]))
	} else {
		log.Printf("workbuddy 渠道「%s」已通过凭据文件更新令牌：%s（%s）", saved.Name, cred.Nickname, cred.Realm)
	}
	// 新号首次拿到令牌：把渠道自动接到已有的纯 WorkBuddy 聚合模型上。
	// 纯追加且幂等，原有模型 / 渠道 / 配置全部保留。
	if firstAuth {
		if _, _, e := s.wbAttachProviderToModels(saved.ID); e != nil {
			log.Printf("WARN: [workbuddy] 渠道「%s」自动接入聚合模型失败：%v", saved.Name, e)
		}
	}

	// 3) 落模型。目录为空（fetchErr）时只记警告，渠道仍可用（模型可稍后手拉）。
	if fetchErr != nil {
		res.Warning = "令牌可用，但拉取官方模型目录失败：" + fetchErr.Error()
	} else {
		n, applyErr := s.wbApplyModels(saved, infos)
		if applyErr != nil {
			res.Warning = "模型导入失败：" + applyErr.Error()
		}
		res.Imported = n
	}

	// 4) 积分摘要（拿不到不影响结果，只做展示）。
	//    这次探测若触发了令牌刷新，新令牌必须立刻落库：渠道已经建好了，
	//    库里留着已作废的 refresh token 的话，下一次续期就直接 invalid_grant。
	if remain, used, size, packs, cerr := wbCredProbeCredits(ctx, &cred); cerr == nil {
		if cur, gerr := s.st.GetProvider(saved.ID); gerr == nil && cur.Meta["access_token"] != cred.AccessToken {
			patch := map[string]string{"access_token": cred.AccessToken}
			if cred.RefreshToken != "" {
				patch["refresh_token"] = cred.RefreshToken
			}
			if cred.ExpiresAt > 0 {
				patch["expires_at"] = strconv.FormatInt(cred.ExpiresAt, 10)
			}
			s.wbSetTokenMeta(cur, patch)
		}
		res.Credits = &struct {
			Remain int64 `json:"remain"`
			Used   int64 `json:"used"`
			Size   int64 `json:"size"`
			Packs  int   `json:"packs"`
		}{remain, used, size, packs}
	}

	res.Status = "ok"
	res.Created = created
	res.ProviderID = saved.ID
	res.Name = saved.Name
	res.File = req.File
	res.Schedule = sched

	// 5) 新账号自动跑一遍成长计划：领新手任务奖励，首领任务送小猫。
	//    异步执行不拖慢导入；失败只进日志与 Meta，不影响导入结果。
	go func(id int64) {
		defer func() { _ = recover() }()
		time.Sleep(15 * time.Second) // 等令牌与模型目录落稳
		if fresh, err := s.st.GetProvider(id); err == nil {
			if err := s.wbGrowthOnboard(fresh); err != nil {
				log.Printf("[workbuddy] 渠道「%s」成长计划自动领取未完成：%v", fresh.Name, err)
			}
		}
	}(saved.ID)
	res.Account.Nickname = cred.Nickname
	res.Account.UID = cred.UID
	res.Account.EnterpriseID = cred.EnterpriseID
	res.Account.Realm = cred.Realm
	res.Account.Domain = cred.Domain
	res.Account.ExpiresAt = cred.ExpiresAt
	return res, nil
}

// wbFindCredentialTarget 找出这次导入应该落到哪个渠道：
// 指定 ID > 同名渠道 > 同账号 uid 的 workbuddy 渠道（重复导入同一账号不会建重复渠道）。
func (s *Server) wbFindCredentialTarget(req wbCredImportRequest, cred wbCredential) (store.Provider, bool) {
	if req.ProviderID > 0 {
		if p, err := s.st.GetProvider(req.ProviderID); err == nil && p.Kind == store.KindWorkBuddy {
			return p, true
		}
	}
	list, err := s.st.ListProviders()
	if err != nil {
		return store.Provider{}, false
	}
	if name := strings.TrimSpace(req.Name); name != "" {
		for _, p := range list {
			if p.Kind == store.KindWorkBuddy && strings.EqualFold(strings.TrimSpace(p.Name), name) {
				return p, true
			}
		}
	}
	for _, p := range list {
		if p.Kind == store.KindWorkBuddy && p.Meta["uid"] == cred.UID {
			return p, true
		}
	}
	return store.Provider{}, false
}

// wbCredProbeCredits 用凭据算一次积分余额：既做令牌复核，也给面板展示。
//
// st 传 nil：只在内存里构造账号快照，不落库。但**刷新结果必须回填到 cred**：
// 上游刷新是轮换式的，这里换了新令牌却丢掉，调用方随后把 cred 里那份已作废的
// 旧 refresh token 写进渠道，号从导入那一刻起就是死的——只靠新的 access token
// 撑一段，下一次续期必然 invalid_grant。调用方拿到回填后的 cred 负责落库。
func wbCredProbeCredits(ctx context.Context, cred *wbCredential) (remain, used, size int64, packs int, err error) {
	if cred == nil {
		return 0, 0, 0, 0, fmt.Errorf("凭据为空")
	}
	p := store.Provider{
		Kind: store.KindWorkBuddy,
		Meta: map[string]string{
			"access_token":  cred.AccessToken,
			"refresh_token": cred.RefreshToken,
			"realm":         cred.Realm,
			"domain":        cred.Domain,
			"uid":           cred.UID,
			"expires_at":    fmt.Sprintf("%d", cred.ExpiresAt),
		},
	}
	acc, err := relay.WBEnsureToken(ctx, nil, p, false)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	// 回填刷新结果，绝不丢弃（否则 rotate 后的新 refresh token 只活在这份快照里）。
	if acc.AccessToken != "" && acc.AccessToken != cred.AccessToken {
		cred.AccessToken = acc.AccessToken
	}
	if acc.RefreshToken != "" && acc.RefreshToken != cred.RefreshToken {
		cred.RefreshToken = acc.RefreshToken
	}
	if acc.ExpiresAt > 0 {
		cred.ExpiresAt = acc.ExpiresAt
	}
	return relay.WBResource(ctx, acc)
}

// ---------- 批量导入 ----------
//
// 一次拖 10 个凭据文件进来是很自然的用法（换号的时候往往一次性拿到一批）。
// 这里刻意做成**串行**：每个号都要打一次上游拉模型目录，并发 10 路既容易被
// 上游看作异常，也会把连接池打满。串行 + 每条独立错误回报，一条坏文件
// 不影响其余账号导入。

// wbCredBatchRequest 是批量导入入参。
type wbCredBatchRequest struct {
	Items []wbCredImportRequest `json:"items"`
}

// wbCredBatchItem 是单条导入结果（失败时 Result 为空、Error 有值）。
type wbCredBatchItem struct {
	File   string              `json:"file"`
	OK     bool                `json:"ok"`
	Error  string              `json:"error,omitempty"`
	Result *wbCredImportResult `json:"result,omitempty"`
}

// wbCredBatchResult 是批量导入的汇总。
type wbCredBatchResult struct {
	Status  string            `json:"status"`
	Total   int               `json:"total"`
	Created int               `json:"created"`
	Updated int               `json:"updated"`
	Failed  int               `json:"failed"`
	Items   []wbCredBatchItem `json:"items"`
}

// wbCredBatchMax 是单次批量导入的条数上限。
// 再多就该分批做：串行导入一条要 1~3 秒，50 条已经要一两分钟，
// 期间浏览器请求会超时（前端按 60s 计）。
const wbCredBatchMax = 50

// handleWBCredentialImportBatch 批量导入凭据文件。
//
//	POST /api/providers/wb-credential/batch
//	{"items":[{"file":"a.json","text":"{...}"},{"file":"b.json","text":"{...}"}]}
//
// 每一条按序号自动错开首次改名 / 首次活跃时间（见 wbBatchStagger）。
func (s *Server) handleWBCredentialImportBatch(w http.ResponseWriter, r *http.Request) {
	var req wbCredBatchRequest
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	if len(req.Items) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "没有要导入的凭据")
		return
	}
	if len(req.Items) > wbCredBatchMax {
		writeErr(w, http.StatusBadRequest, "invalid_request_error",
			fmt.Sprintf("一次最多导入 %d 个凭据（收到 %d 个）", wbCredBatchMax, len(req.Items)))
		return
	}

	out := wbCredBatchResult{Status: "ok", Total: len(req.Items)}
	out.Items = make([]wbCredBatchItem, 0, len(req.Items))

	// 整批先算好错峰计划，再逐条导入 —— 见 wbStaggerPlan 的说明。
	plan := wbNewStaggerPlan(len(req.Items))

	for i, it := range req.Items {
		it.StaggerIdx = i // 序号决定错峰偏移，越靠后越晚动作
		it.plan = plan
		item := wbCredBatchItem{File: it.File}
		if strings.TrimSpace(it.Text) == "" {
			item.Error = "凭据内容为空"
			out.Failed++
			out.Items = append(out.Items, item)
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		res, err := s.importWBCredential(ctx, it)
		cancel()
		if err != nil {
			item.Error = err.Error()
			out.Failed++
			out.Items = append(out.Items, item)
			continue
		}
		item.OK = true
		item.Result = &res
		if res.Created {
			out.Created++
		} else {
			out.Updated++
		}
		out.Items = append(out.Items, item)
	}
	log.Printf("workbuddy 批量导入完成：共 %d 条，新建 %d，更新 %d，失败 %d",
		out.Total, out.Created, out.Updated, out.Failed)
	writeJSON(w, http.StatusOK, out)
}
