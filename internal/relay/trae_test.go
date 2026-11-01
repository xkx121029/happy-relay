package relay

// trae_test.go — TRAE 签到客户端的协议层测试（httptest 假上游，不打真网络）。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// traeFake 是一个记录请求的假 TRAE 上游。
type traeFake struct {
	srv *httptest.Server
	// statusBody / claimBody / entBody 由测试按场景设置。
	statusBody string
	claimBody  string
	entBody    string
	// hits 记录每个路径被打了多少次。
	hits map[string]int
	// lastHeaders / lastBody 记录最后一次请求，供断言。
	lastHeaders http.Header
	lastBody    string
	// failStatusWith 让 status 端点返回该 HTTP 码。
	failStatusWith int
	// hooks 在每次请求处理前调用，测试用它按请求次数切换响应体。
	hooks []func(hits map[string]int)
}

func newTraeFake(t *testing.T) *traeFake {
	t.Helper()
	f := &traeFake{
		hits:           map[string]int{},
		statusBody:     `{"code":0,"checked_in":false,"enable":true,"credits":200,"extra_credits":0}`,
		claimBody:      `{"code":0,"message":"success"}`,
		entBody:        `{"code":0,"data":{"credits":1234}}`,
		failStatusWith: 200,
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range f.hooks {
			h(f.hits)
		}
		f.hits[r.URL.Path]++
		f.lastHeaders = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		f.lastBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/checkin_credits/status"):
			if f.failStatusWith != 200 {
				w.WriteHeader(f.failStatusWith)
			}
			_, _ = w.Write([]byte(f.statusBody))
		case strings.HasSuffix(r.URL.Path, "/checkin_credits/claim"):
			_, _ = w.Write([]byte(f.claimBody))
		case strings.HasSuffix(r.URL.Path, "/user_current_entitlement_list"):
			_, _ = w.Write([]byte(f.entBody))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *traeFake) acc() TraeAccount {
	return TraeAccount{
		Token:     "test.jwt.token",
		DeviceID:  "dev-123",
		ReqSource: TraeReqSourceNormal,
		Host:      f.srv.URL,
	}
}

// 完整签到流：status（未签）→ claim → status 复核（签上了）。三条请求都要打对。
func TestTraeCheckinClaimFlow(t *testing.T) {
	f := newTraeFake(t)
	// claim 之后服务端状态就变了：复核时是已签。hooks 在 hits++ 前跑，
	// 第 2 次 status 请求时计数为 1。
	f.hooks = append(f.hooks, func(hits map[string]int) {
		if hits["/trae/api/v2/ug/checkin_credits/status"] >= 1 {
			f.statusBody = `{"code":0,"checked_in":true,"enable":true,"credits":200,"extra_credits":0}`
		}
	})
	already, credits, err := TraeCheckin(context.Background(), f.acc())
	if err != nil {
		t.Fatalf("签到应成功：%v", err)
	}
	if already {
		t.Fatalf("首次签到不应返回 already")
	}
	if f.hits["/trae/api/v2/ug/checkin_credits/status"] != 2 {
		t.Fatalf("status 应被打 2 次（签前+复核），实际 %d", f.hits["/trae/api/v2/ug/checkin_credits/status"])
	}
	if f.hits["/trae/api/v2/ug/checkin_credits/claim"] != 1 {
		t.Fatalf("claim 应被打 1 次，实际 %d", f.hits["/trae/api/v2/ug/checkin_credits/claim"])
	}
	if credits.Credits != 200 {
		t.Fatalf("复核后的奖励应是 200，实际 %d", credits.Credits)
	}
	// 请求头：Authorization 前缀 + device 头 + app 版本。
	if got := f.lastHeaders.Get("Authorization"); got != "Cloud-IDE-JWT test.jwt.token" {
		t.Fatalf("Authorization 头不对：%q", got)
	}
	if got := f.lastHeaders.Get("x-device-id"); got != "dev-123" {
		t.Fatalf("x-device-id 头不对：%q", got)
	}
	if got := f.lastHeaders.Get("x-app-version"); got != "1.0.0" {
		t.Fatalf("x-app-version 头不对：%q", got)
	}
	// 请求体必须带 req_source。
	var body map[string]any
	if err := json.Unmarshal([]byte(f.lastBody), &body); err != nil {
		t.Fatalf("请求体不是 JSON：%v", err)
	}
	if body["req_source"] != float64(1) {
		t.Fatalf("req_source 应为 1，实际 %v", body["req_source"])
	}
}

// 已签过的账号只查状态，绝不打 claim（幂等，不多一次请求）。
func TestTraeCheckinAlreadySkipsClaim(t *testing.T) {
	f := newTraeFake(t)
	f.statusBody = `{"code":0,"checked_in":true,"enable":true,"credits":200,"extra_credits":50}`
	already, credits, err := TraeCheckin(context.Background(), f.acc())
	if err != nil {
		t.Fatalf("已签到应算成功：%v", err)
	}
	if !already {
		t.Fatalf("应返回 already=true")
	}
	if credits.Credits != 200 || credits.ExtraCredits != 50 {
		t.Fatalf("奖励解析不对：%+v", credits)
	}
	if f.hits["/trae/api/v2/ug/checkin_credits/claim"] != 0 {
		t.Fatalf("已签过不该打 claim，实际 %d 次", f.hits["/trae/api/v2/ug/checkin_credits/claim"])
	}
}

// 该账号没有签到活动：认一次，返回可被 TraeNotEnabled 识别的错误。
func TestTraeCheckinNotEnabled(t *testing.T) {
	f := newTraeFake(t)
	f.statusBody = `{"code":0,"checked_in":false,"enable":false}`
	_, _, err := TraeCheckin(context.Background(), f.acc())
	if err == nil {
		t.Fatalf("没有签到活动应报错")
	}
	if !TraeNotEnabled(err) {
		t.Fatalf("错误应能被 TraeNotEnabled 识别，实际：%v", err)
	}
	if f.hits["/trae/api/v2/ug/checkin_credits/claim"] != 0 {
		t.Fatalf("没开活动不该打 claim")
	}
}

// 登录态过期（1001）：重试无意义，必须能被识别出来单独标记。
func TestTraeAuthExpired(t *testing.T) {
	f := newTraeFake(t)
	f.statusBody = `{"code":1001,"message":"token expired"}`
	_, _, err := TraeCheckin(context.Background(), f.acc())
	if err == nil {
		t.Fatalf("1001 应报错")
	}
	if !TraeAuthExpired(err) {
		t.Fatalf("1001 应被 TraeAuthExpired 识别，实际：%v", err)
	}
}

// 高峰限流（9074）与设备过期（9004）也要能分类——排期与提示全靠它们。
func TestTraeRateLimitedAndDeviceStale(t *testing.T) {
	f := newTraeFake(t)
	f.claimBody = `{"code":9074,"message":"too many requests"}`
	_, _, err := TraeCheckin(context.Background(), f.acc())
	if err == nil || !TraeRateLimited(err) {
		t.Fatalf("9074 应被 TraeRateLimited 识别，实际：%v", err)
	}
	f.claimBody = `{"code":9004,"message":"device stale"}`
	_, _, err = TraeCheckin(context.Background(), f.acc())
	if err == nil || !TraeDeviceStale(err) {
		t.Fatalf("9004 应被 TraeDeviceStale 识别，实际：%v", err)
	}
}

// claim 被打超时/拒了，但复核发现已签上：按幂等成功处理，不冤枉账号。
func TestTraeCheckinClaimRejectedButAlreadyOn(t *testing.T) {
	f := newTraeFake(t)
	f.claimBody = `{"code":9004,"message":"stale"}`
	// 第 1 次 status 说没签，第 2 次（claim 后的复核）说签上了。
	// hooks 在 hits++ 之前跑，所以第 2 次 status 请求时计数是 1。
	f.statusBody = `{"code":0,"checked_in":false,"enable":true,"credits":200}`
	f.hooks = append(f.hooks, func(hits map[string]int) {
		if hits["/trae/api/v2/ug/checkin_credits/status"] >= 1 {
			f.statusBody = `{"code":0,"checked_in":true,"enable":true,"credits":200}`
		}
	})
	already, _, err := TraeCheckin(context.Background(), f.acc())
	if err != nil {
		t.Fatalf("复核已签应按成功：%v", err)
	}
	if !already {
		t.Fatalf("复核已签应返回 already=true")
	}
}

// 积分查询：宽松解析，字段藏在 data 里也要能挖出来。
func TestTraeCredits(t *testing.T) {
	f := newTraeFake(t)
	remain, err := TraeCredits(context.Background(), f.acc())
	if err != nil {
		t.Fatalf("查积分应成功：%v", err)
	}
	if remain != 1234 {
		t.Fatalf("积分应为 1234，实际 %d", remain)
	}
}

// 空 token 连请求都不该发。
func TestTraeEmptyTokenRejected(t *testing.T) {
	f := newTraeFake(t)
	acc := f.acc()
	acc.Token = ""
	if _, _, err := TraeCheckin(context.Background(), acc); err == nil {
		t.Fatalf("空 token 应直接报错")
	}
	if f.hits["/trae/api/v2/ug/checkin_credits/status"] != 0 {
		t.Fatalf("空 token 不该打任何请求")
	}
}

// SOLO 版的 req_source 必须是 2。
func TestTraeSoloReqSource(t *testing.T) {
	f := newTraeFake(t)
	acc := f.acc()
	acc.ReqSource = TraeReqSourceSolo
	_, _, _ = TraeCheckin(context.Background(), acc)
	var body map[string]any
	_ = json.Unmarshal([]byte(f.lastBody), &body)
	if body["req_source"] != float64(2) {
		t.Fatalf("SOLO 版 req_source 应为 2，实际 %v", body["req_source"])
	}
}

// 没有 device_id 时不发 device 头（部分账号不需要，发了反而 9004）。
func TestTraeNoDeviceIDOmitsHeaders(t *testing.T) {
	f := newTraeFake(t)
	acc := f.acc()
	acc.DeviceID = ""
	_, _, _ = TraeCheckin(context.Background(), acc)
	if got := f.lastHeaders.Get("x-device-id"); got != "" {
		t.Fatalf("无 device_id 时不该发 x-device-id 头，实际 %q", got)
	}
}

// ---------- 权益明细（积分包）----------

// entitlement 列表形态：每个包有名字+积分+到期时间，总积分按包求和。
func TestTraeEntitlementsPacks(t *testing.T) {
	f := newTraeFake(t)
	f.entBody = `{"code":0,"Result":{"entitlements":[
		{"entitlement_name":"会员 Pro 月度积分","credits":3800,"total_credits":4000,"expire_time":1893456000},
		{"entitlement_name":"增购积分包","remain_credits":1500,"expires_at":"2030-01-01T00:00:00Z"}
	]}}`
	ent, err := TraeEntitlements(context.Background(), f.acc())
	if err != nil {
		t.Fatalf("查权益应成功：%v", err)
	}
	if len(ent.Packs) != 2 {
		t.Fatalf("应解析出 2 个积分包，实际 %d：%+v", len(ent.Packs), ent.Packs)
	}
	if ent.Packs[0].Name != "会员 Pro 月度积分" || ent.Packs[0].Credits != 3800 || ent.Packs[0].Total != 4000 {
		t.Fatalf("第一个包不对：%+v", ent.Packs[0])
	}
	if ent.Packs[0].ExpireAt == nil || !ent.Packs[0].ExpireAt.Equal(time.Unix(1893456000, 0)) {
		t.Fatalf("第一个包的到期时间不对：%v", ent.Packs[0].ExpireAt)
	}
	if ent.Packs[1].Name != "增购积分包" || ent.Packs[1].Credits != 1500 {
		t.Fatalf("第二个包不对（remain_credits 也该认）：%+v", ent.Packs[1])
	}
	if ent.Packs[1].ExpireAt == nil || !ent.Packs[1].ExpireAt.Equal(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("第二个包的到期时间不对：%v", ent.Packs[1].ExpireAt)
	}
	if ent.Total != 5300 {
		t.Fatalf("总积分应按包求和 = 5300，实际 %d", ent.Total)
	}
}

// 同一个包在摘要层和详情层各出现一次：只留信息全的，不能计两遍。
func TestTraeEntitlementsDedupSamePack(t *testing.T) {
	f := newTraeFake(t)
	f.entBody = `{"code":0,"data":{
		"summary":[{"name":"月度积分","credits":3000}],
		"detail":{"name":"月度积分","credits":3000,"total_credits":4000,"expire_time":1893456000}
	}}`
	ent, err := TraeEntitlements(context.Background(), f.acc())
	if err != nil {
		t.Fatalf("查权益应成功：%v", err)
	}
	if len(ent.Packs) != 1 {
		t.Fatalf("同名包应合并成 1 个，实际 %d：%+v", len(ent.Packs), ent.Packs)
	}
	if ent.Packs[0].Total != 4000 || ent.Packs[0].ExpireAt == nil {
		t.Fatalf("该留信息更全的那条：%+v", ent.Packs[0])
	}
	if ent.Total != 3000 {
		t.Fatalf("总积分不该翻倍，实际 %d", ent.Total)
	}
}

// 解析不出包（老形态只有裸 credits 字段）：退回「递归找第一个 credits」。
func TestTraeEntitlementsFallsBackToCredits(t *testing.T) {
	f := newTraeFake(t)
	ent, err := TraeEntitlements(context.Background(), f.acc())
	if err != nil {
		t.Fatalf("查权益应成功：%v", err)
	}
	if len(ent.Packs) != 0 || ent.Total != 1234 {
		t.Fatalf("应无包、总积分 1234，实际 packs=%+v total=%d", ent.Packs, ent.Total)
	}
	// TraeCredits 老接口行为不变。
	remain, err := TraeCredits(context.Background(), f.acc())
	if err != nil || remain != 1234 {
		t.Fatalf("TraeCredits 应仍返回 1234，实际 %d / %v", remain, err)
	}
}

// 啥都解析不出来：不报错（总积分 0），调用方按「没查到」处理。
func TestTraeEntitlementsEmptyResponse(t *testing.T) {
	f := newTraeFake(t)
	f.entBody = `{"code":0}`
	ent, err := TraeEntitlements(context.Background(), f.acc())
	if err != nil {
		t.Fatalf("空响应不该报错：%v", err)
	}
	if len(ent.Packs) != 0 || ent.Total != 0 {
		t.Fatalf("空响应应无包无总分，实际 %+v", ent)
	}
}

// 没有名字的对象不算包（usage_summary 这种纯合计字段）；
// 只有总数、没有剩余也没有到期时间的也不算——那更像套餐目录条目
// （比如响应里夹带的各档位权益说明），不是真持有的包。
func TestTraePackFromRequiresName(t *testing.T) {
	if _, ok := traePackFrom(map[string]any{"credits": float64(9999), "consumed": float64(1)}); ok {
		t.Fatalf("没有名字的对象不该被当成积分包")
	}
	if _, ok := traePackFrom(map[string]any{"name": "包", "credits": float64(0)}); ok {
		t.Fatalf("没积分也没到期时间的空壳不该被当成积分包")
	}
	if _, ok := traePackFrom(map[string]any{"name": "目录条目", "total_credits": float64(500)}); ok {
		t.Fatalf("只有总数的对象不该被当成积分包")
	}
	if p, ok := traePackFrom(map[string]any{"name": "包", "credits": float64(0), "expire_time": float64(1893456000)}); !ok || p.Credits != 0 {
		t.Fatalf("有到期时间但零积分：该认（包快过期了），积分显示 0：%+v %v", p, ok)
	}
}

// 时间字段的各种形态。
func TestTraeParseWhen(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want int64 // unix 秒；0 = 该解析不出
	}{
		{"unix 秒", float64(1893456000), 1893456000},
		{"unix 毫秒", float64(1893456000000), 1893456000},
		{"数字串", "1893456000", 1893456000},
		{"RFC3339", "2030-01-01T00:00:00Z", time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()},
		{"日期时间", "2030-01-01 08:30:00", time.Date(2030, 1, 1, 8, 30, 0, 0, time.UTC).Unix()},
		{"裸日期", "2030-01-01", time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Unix()},
		{"空串", "", 0},
		{"垃圾串", "soon", 0},
		{"零值", float64(0), 0},
		{"负数", float64(-1), 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := traeParseWhen(c.in)
			if c.want == 0 {
				if got != nil {
					t.Fatalf("该解析不出，实际 %v", got)
				}
				return
			}
			if got == nil || got.Unix() != c.want {
				t.Fatalf("应为 %d，实际 %v", c.want, got)
			}
		})
	}
}
