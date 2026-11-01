package relay

import (
	"testing"

	"happy-relay/internal/store"
)

// wbEngine 构造一个只用于选路逻辑测试的最小 Engine（不碰 store/网络）。
func wbEngine() *Engine {
	return &Engine{rr: map[int64]int{}, rrModel: map[int64]int{}}
}

// wbTargets 生成 n 个纯 workbuddy 目标，ID = 1..n。
func wbTargets(n int) []Target {
	ts := make([]Target, 0, n)
	for i := 1; i <= n; i++ {
		ts = append(ts, Target{Provider: store.Provider{ID: int64(i), Kind: store.KindWorkBuddy}})
	}
	return ts
}

func idsOf(ts []Target) []int64 {
	out := make([]int64, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.Provider.ID)
	}
	return out
}

func sameIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestPreferRichWeightedRotation 核心回归：余额 900/100/10 的三个账号，
// 轮转领跑应近似按 9:1:0.1 分摊——最富的号不再永久霸占首位。
func TestPreferRichWeightedRotation(t *testing.T) {
	e := wbEngine()
	credits := map[int64]int64{1: 900, 2: 100, 3: 10}
	e.SetWorkBuddyCredits(credits)

	ts := wbTargets(3)
	lead := map[int64]int{}
	for i := 0; i < 400; i++ {
		out := e.preferRichWorkBuddy(ts)
		if len(out) != 3 {
			t.Fatalf("输出目标数错误：%d", len(out))
		}
		lead[out[0].Provider.ID]++
	}
	// 900 积分账号应领跑绝大多数请求；100 积分与 10 积分账号权重都压到
	// 下限 1 档（防止展开爆炸的有意设计），领跑次数约为主账号的 1/10。
	if lead[1] < 320 {
		t.Fatalf("大余额账号领跑次数过低：%v", lead)
	}
	if lead[2] < 8 || lead[2] > 90 {
		t.Fatalf("中余额账号领跑次数异常：%v", lead)
	}
	if lead[3] < 8 || lead[3] > 90 {
		t.Fatalf("小余额账号领跑次数异常：%v", lead)
	}
}

// TestPreferRichEmptySinks 余额耗尽的账号必须沉底，不再前排硬吃 429。
func TestPreferRichEmptySinks(t *testing.T) {
	e := wbEngine()
	e.SetWorkBuddyCredits(map[int64]int64{1: 0, 2: 500, 3: 0, 4: 300})

	out := e.preferRichWorkBuddy(wbTargets(4))
	got := idsOf(out)
	// 有余额的（4/2）在前（顺序由轮转决定，只断言分组），耗尽的（1/3）在后且保序。
	if got[0] != 4 && got[0] != 2 {
		t.Fatalf("首位应是尚有余额的账号，实际 %v", got)
	}
	tail := got[2:]
	if !sameIDs(tail, []int64{1, 3}) {
		t.Fatalf("耗尽账号应沉底且保持原相对顺序 1,3，实际 %v", got)
	}
}

// TestPreferRichSkipped 混合渠道、单一目标、无积分快照时不得干预原顺序。
func TestPreferRichSkipped(t *testing.T) {
	e := wbEngine()
	// 混入一个 openai 渠道：不介入。
	mixed := append(wbTargets(2), Target{Provider: store.Provider{ID: 9, Kind: store.KindOpenAI}})
	if out := e.preferRichWorkBuddy(mixed); !sameIDs(idsOf(out), []int64{1, 2, 9}) {
		t.Fatalf("混合渠道不应重排：%v", idsOf(out))
	}
	// 无快照：不介入。
	e2 := wbEngine()
	if out := e2.preferRichWorkBuddy(wbTargets(3)); !sameIDs(idsOf(out), []int64{1, 2, 3}) {
		t.Fatalf("无积分快照不应重排：%v", idsOf(out))
	}
	// 全部耗尽：不介入（交给熔断/画像兜底）。
	e3 := wbEngine()
	e3.SetWorkBuddyCredits(map[int64]int64{1: 0, 2: 0, 3: 0})
	if out := e3.preferRichWorkBuddy(wbTargets(3)); !sameIDs(idsOf(out), []int64{1, 2, 3}) {
		t.Fatalf("全部耗尽不应重排：%v", idsOf(out))
	}
	// 单目标：不介入。
	e4 := wbEngine()
	e4.SetWorkBuddyCredits(map[int64]int64{1: 999})
	if out := e4.preferRichWorkBuddy(wbTargets(1)); !sameIDs(idsOf(out), []int64{1}) {
		t.Fatalf("单目标不应重排：%v", idsOf(out))
	}
}
