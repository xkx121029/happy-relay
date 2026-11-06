package relay

// wbtravel.go — WorkBuddy「派猫猫旅行」活动的自动化客户端。
//
// 玩法：把猫猫派去某个地点（咖啡馆/古镇客栈/健身房…），随机 1~4 小时后回来，
// 归来后可领积分奖励；每日领取有上限。
//
// 端点（社区逆向实测，2026-09 实测 HTTP 200；域名 www.workbuddy.cn，
// 路径不带 /v2 前缀，仅需 Bearer Token，无需设备指纹）：
//
//	GET  /activity/growth/buddy/travel/status   查当前状态
//	GET  /activity/growth/buddy/travel/config   查可去地点（可选）
//	POST /activity/growth/buddy/travel/depart   派出（body {"location_id":N}）
//	POST /activity/growth/buddy/travel/claim    领取（body {}）
//
// 业务响应 {"code":0,"data":{...}}，以 data.state 为唯一权威状态（idle/traveling/arrived）。
//
// 幂等状态机（轮询驱动，动作完全由服务端状态决定，天然不重不漏）：
//
//	arrived → claim（领取，只一次）
//	traveling → 跳过（绝不重复派）
//	daily_limit_reached → 跳过（今日已领满）
//	idle → 随机派一个地点

import (
	"bytes"
	"errors"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	WBTravelStatusPath = "/activity/growth/buddy/travel/status"
	WBTravelConfigPath = "/activity/growth/buddy/travel/config"
	WBTravelDepartPath = "/activity/growth/buddy/travel/depart"
	WBTravelClaimPath  = "/activity/growth/buddy/travel/claim"

	// MetaTravelOff 该账号上游没有旅行活动（端点 404）时置 1，永久跳过。
	MetaTravelOff = "travel_off"
	// MetaTravelOffWhy 关闭原因（面板回显）。
	MetaTravelOffWhy = "travel_off_why"
	// MetaTravelState 最近一次巡检的状态（traveling/claimed/limit/error）。
	MetaTravelState = "travel_state"
	// MetaTravelLastAt / MetaTravelLastMsg 最近一次动作时间与摘要。
	MetaTravelLastAt  = "travel_last_at"
	MetaTravelLastMsg = "travel_last_msg"
	// MetaTravelCredit 最近一次领取的积分；MetaTravelTotal 累计领取次数。
	MetaTravelCredit = "travel_credit"
	MetaTravelTotal  = "travel_total"
	// MetaTravelArriveAt 在途时的预计到达时间（Unix 秒）；MetaTravelLocation 旅行地点。
	MetaTravelArriveAt = "travel_arrive_at"
	MetaTravelLocation = "travel_location"
)

// wbTravelBase 按 realm 返回旅行活动站点。社区实测国内站 www.workbuddy.cn；
// 国际版域名同构（workbuddy.ai），活动是否开放以 status 实际返回为准——
// 404 会被上层标记 travel_off 永久跳过，不会反复撞墙。
func wbTravelBase(realm string) string {
	if realm == "global" {
		return "https://www.workbuddy.ai"
	}
	return "https://www.workbuddy.cn"
}

// WBTravelStatus 是 /status 的 data 关键字段（导出：手动派出与面板需要它的 arrive_at/location）。
// 数字字段上游在 number/string 之间摇摆过，宽松解析。
type WBTravelStatus struct {
	State             string  // idle | traveling | arrived（空串视作 unknown）
	DailyLimitReached bool    // 今日是否已领满
	ArriveAt          int64   // 预计到达时间戳（秒）
	RewardCredit      float64 // 本次奖励积分
	LocationName      string  // 当前/上次旅行地点名
	RecordID          string
	ServerNow         int64 // 服务端当前时间戳
}

// WBTravelLocation 是 config 里的一个可去地点。
type WBTravelLocation struct {
	ID   int64
	Name string
}

// ErrTravelUnavailable 表示该账号没有旅行活动：端点存在、鉴权通过，但 status
// 返回空 data（实测国际版账号如此）。调度层应据此标记 travel_off 永久跳过。
var ErrTravelUnavailable = errors.New("该账号没有旅行活动")

// wbTravelBaseFor 是 wbTravelBase 的可注入形态（单测重定向到 httptest 服务器）。
var wbTravelBaseFor = wbTravelBase

// wbTravelRequest 发一次旅行活动请求并解开 {"code":0,"data":...} 信封，
// 返回 data 原始 JSON。GET 时忽略 body（但发空 {} 以对齐上游的 POST-only 心智）。
func wbTravelRequest(ctx context.Context, acc wbAccount, method, path string, body any) (json.RawMessage, error) {
	var rdr io.Reader = bytes.NewReader([]byte("{}"))
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, wbTravelBaseFor(acc.Realm)+path, rdr)
	if err != nil {
		return nil, err
	}
	for k, v := range wbBillingHeaders(acc) {
		req.Header.Set(k, v)
	}
	// 直连账号用逐 IP 限时拨号（EdgeOne 轮询节点部分不可达，坏 IP 快速跳过）；
	// 有代理的账号维持代理池（出口一致性优先）。
	transport := TransportForProxy(acc.Proxy)
	if acc.Proxy == "" {
		transport = WBFastTransport()
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("HTTP 404：该账号域下没有旅行活动端点")
	}
	if resp.StatusCode >= 400 {
		msg := TruncateText(string(raw), 200)
		return nil, &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("HTTP %d：%s", resp.StatusCode, msg),
			Body:       msg,
		}
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("响应解析失败：%w", err)
	}
	if env.Code != 0 {
		return nil, fmt.Errorf("code=%d msg=%s", env.Code, env.Msg)
	}
	return env.Data, nil
}

// flexNum 宽松解析 number|string 形态的数值字段。
func flexNum(raw json.RawMessage) float64 {
	if len(raw) == 0 {
		return 0
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return f
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		f, _ = strconv.ParseFloat(strings.TrimSpace(s), 64)
	}
	return f
}

// flexString 宽松解析 number|string 形态的字符串字段。
func flexString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return ""
}

// WBTravelStatus 查询猫猫旅行当前状态。
func WBTravelGetStatus(ctx context.Context, acc wbAccount) (WBTravelStatus, error) {
	data, err := wbTravelRequest(ctx, acc, http.MethodGet, WBTravelStatusPath, nil)
	if err != nil {
		return WBTravelStatus{}, err
	}
	var raw struct {
		State             string          `json:"state"`
		DailyLimitReached bool            `json:"daily_limit_reached"`
		ArriveAt          int64           `json:"arrive_at"`
		RewardCredit      json.RawMessage `json:"reward_credit"`
		RecordID          json.RawMessage `json:"record_id"`
		ServerNow         int64           `json:"server_now"`
		Location          struct {
			Name string `json:"name"`
		} `json:"location"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return WBTravelStatus{}, fmt.Errorf("status 解析失败：%w", err)
	}
	st := WBTravelStatus{
		State:             strings.TrimSpace(raw.State),
		DailyLimitReached: raw.DailyLimitReached,
		ArriveAt:          raw.ArriveAt,
		RewardCredit:      flexNum(raw.RewardCredit),
		LocationName:      raw.Location.Name,
		RecordID:          flexString(raw.RecordID),
		ServerNow:         raw.ServerNow,
	}
	// data 为空（{} / null）= 该账号没有旅行活动（国际版实测如此），
	// 结构性的，不是抖动——返回专用错误让调度层标记 travel_off。
	if len(data) == 0 || string(data) == "{}" || string(data) == "null" {
		return WBTravelStatus{}, ErrTravelUnavailable
	}
	// state 为空但响应非空 = 该账号域的 status 形态和预期不同，
	// 打原始响应便于一次性定位字段差异（噪声可控：仅空 state 时打）。
	if st.State == "" && len(data) > 2 {
		log.Printf("[workbuddy] travel status 响应形态异常（realm=%s）：%s", acc.Realm, TruncateText(string(data), 400))
	}
	return st, nil
}

// WBTravelLocations 查可去地点。config 的 data 形态社区没有完全定型，
// 兼容 data.locations / data.list / data 直接是数组三种摆法；全失败返回空切片不报错
// （派出时用随机常见 id 兜底）。
func WBTravelLocations(ctx context.Context, acc wbAccount) []WBTravelLocation {
	data, err := wbTravelRequest(ctx, acc, http.MethodGet, WBTravelConfigPath, nil)
	if err != nil || len(data) == 0 {
		return nil
	}
	type rawLoc struct {
		ID   json.RawMessage `json:"id"`
		Name string          `json:"name"`
	}
	conv := func(rl rawLoc) WBTravelLocation {
		id := int64(flexNum(rl.ID))
		return WBTravelLocation{ID: id, Name: rl.Name}
	}
	var withLocs struct {
		Locations []rawLoc `json:"locations"`
		List      []rawLoc `json:"list"`
	}
	if json.Unmarshal(data, &withLocs) == nil {
		if len(withLocs.Locations) > 0 {
			out := make([]WBTravelLocation, 0, len(withLocs.Locations))
			for _, rl := range withLocs.Locations {
				out = append(out, conv(rl))
			}
			return out
		}
		if len(withLocs.List) > 0 {
			out := make([]WBTravelLocation, 0, len(withLocs.List))
			for _, rl := range withLocs.List {
				out = append(out, conv(rl))
			}
			return out
		}
	}
	var direct []rawLoc
	if json.Unmarshal(data, &direct) == nil && len(direct) > 0 {
		out := make([]WBTravelLocation, 0, len(direct))
		for _, rl := range direct {
			out = append(out, conv(rl))
		}
		return out
	}
	return nil
}

// WBTravelDepart 派猫猫去指定地点。
func WBTravelDepart(ctx context.Context, acc wbAccount, locationID int64) error {
	_, err := wbTravelRequest(ctx, acc, http.MethodPost, WBTravelDepartPath, map[string]any{"location_id": locationID})
	return err
}

// WBTravelClaim 领取到达奖励，返回本次到账积分（上游不给数值就 0）。
func WBTravelClaim(ctx context.Context, acc wbAccount) (float64, error) {
	data, err := wbTravelRequest(ctx, acc, http.MethodPost, WBTravelClaimPath, map[string]any{})
	if err != nil {
		return 0, err
	}
	var raw struct {
		RewardCredit  json.RawMessage `json:"reward_credit"`
		ClaimedCredit json.RawMessage `json:"claimed_credit"`
		Credit        json.RawMessage `json:"credit"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return 0, nil // 领取成功但响应形态没认出来，奖励算 0（别因解析失败把功劳弄丢）
	}
	for _, f := range []json.RawMessage{raw.ClaimedCredit, raw.RewardCredit, raw.Credit} {
		if v := flexNum(f); v > 0 {
			return v, nil
		}
	}
	return 0, nil
}

// WBTravelRound 跑一轮幂等状态机，返回动作、到账积分与最新服务端状态
// （state/arrive_at/location 供调度层落 Meta 供面板算剩余时间）：
//   - "claim"：已到达并领取（credit 为到账积分）
//   - "traveling"：在途，跳过
//   - "limit"：今日已领满，跳过
//   - "depart[:地点名]"：刚派出
func WBTravelRound(ctx context.Context, acc wbAccount) (action string, credit float64, st WBTravelStatus, err error) {
	st, err = WBTravelGetStatus(ctx, acc)
	if err != nil {
		return "", 0, st, err
	}
	switch st.State {
	case "arrived":
		c, err := WBTravelClaim(ctx, acc)
		if err != nil {
			return "", 0, st, err
		}
		// 领完再读一次状态：上游可能直接回 idle。
		if st2, err := WBTravelGetStatus(ctx, acc); err == nil {
			st = st2
		}
		return "claim", c, st, nil
	case "traveling":
		return "traveling", 0, st, nil
	default:
		// idle（或未识别的状态）：没领满就随机派一地。
		if st.DailyLimitReached {
			return "limit", 0, st, nil
		}
		locs := WBTravelLocations(ctx, acc)
		if len(locs) == 0 {
			// config 拿不到就随机一个常见 id，游戏本身也是随机选地。
			id := int64(1 + rand.Intn(6))
			if err := WBTravelDepart(ctx, acc, id); err != nil {
				return "", 0, st, err
			}
		} else {
			loc := locs[rand.Intn(len(locs))]
			if err := WBTravelDepart(ctx, acc, loc.ID); err != nil {
				return "", 0, st, err
			}
			if loc.Name != "" {
				st.LocationName = loc.Name
			}
		}
		// 派出后读一次状态，把 arrive_at 带回来给面板算剩余时间。
		if st2, err := WBTravelGetStatus(ctx, acc); err == nil && st2.State == "traveling" {
			st = st2
		}
		action = "depart"
		if st.LocationName != "" {
			action = "depart:" + st.LocationName
		}
		return action, 0, st, nil
	}
}

// WBTravelManualDepart 手动「立即派出」：到达先领奖再派（一趟不浪费），
// 在途拒绝（上游也不接受），领满拒绝。返回本次顺手领到的积分与最新状态。
func WBTravelManualDepart(ctx context.Context, acc wbAccount) (claimed float64, st WBTravelStatus, err error) {
	st, err = WBTravelGetStatus(ctx, acc)
	if err != nil {
		return 0, st, err
	}
	if st.DailyLimitReached {
		return 0, st, fmt.Errorf("今日已领满，明天再来")
	}
	if st.State == "traveling" {
		loc := st.LocationName
		if loc != "" {
			return 0, st, fmt.Errorf("猫猫还在「%s」途中，回来才能再派", loc)
		}
		return 0, st, fmt.Errorf("猫猫还在途中，回来才能再派")
	}
	if st.State == "arrived" {
		c, err := WBTravelClaim(ctx, acc)
		if err != nil {
			return 0, st, fmt.Errorf("上一趟奖励领取失败：%w", err)
		}
		claimed = c
	}
	// 领完（或本来就是 idle）直接派出：随机一地。
	locs := WBTravelLocations(ctx, acc)
	if len(locs) == 0 {
		id := int64(1 + rand.Intn(6))
		if err := WBTravelDepart(ctx, acc, id); err != nil {
			return claimed, st, err
		}
	} else {
		loc := locs[rand.Intn(len(locs))]
		if err := WBTravelDepart(ctx, acc, loc.ID); err != nil {
			return claimed, st, err
		}
		if loc.Name != "" {
			st.LocationName = loc.Name
		}
	}
	// 读回最新状态（traveling + 新的 arrive_at）。
	if st2, err := WBTravelGetStatus(ctx, acc); err == nil && st2.State == "traveling" {
		st = st2
	}
	return claimed, st, nil
}
