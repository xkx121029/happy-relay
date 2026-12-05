// Package channel —— 平台每日签到模块的可插拔注册表。
//
// 与 LoginFlow 同构：每个平台在自己的包里放一个 checkin.go，用 init() 调
// RegisterCheckiner 自注册。调度层（api/account_checkin.go）只认注册表，
// 新增一家平台 = 加一个模块文件，调度层零改动。
//
// 签到是对账号的「写操作」（领积分/奖励），所以有幂等要求：
//   - 状态由调度层按 Meta["checkin_last"] 判断（北京时区按天），同一天只签一次；
//   - Checkiner 自身也尽量返回「已签」而不是重复领取，双保险。
package channel

import (
	"context"
	"errors"
	"sort"
	"sync"
)

// CheckinResult 是单次签到的结果。
type CheckinResult struct {
	// Status 取值见下。调度层据此决定是否记「今日已签」、是否写失败流水。
	Status CheckinStatus
	// Points 本次到账积分（拿不到时留 0，不阻断签到成功）。
	Points float64
	// Detail 给面板看的一句话说明（到账/已签/上游原文摘要）。
	Detail string
}

type CheckinStatus int

const (
	CheckinOK         CheckinStatus = iota // 签到成功（领取到了）
	CheckinAlready                         // 今日已签（上游侧确认，算成功）
	CheckinNoActivity                      // 该账号没有签到活动，永久跳过
	CheckinNoCred                          // 缺凭据（未登录/令牌过期）
)

// Checkiner 是一个平台的签到实现。acc 由 accountFromProvider 组装，
// 各家按需取 Token / Cookie / AK-SK-ST 等字段。
type Checkiner interface {
	// Channel 返回渠道 ID（与 Adapter.ID() 一致）。
	Channel() string
	// Checkin 执行一次签到。返回 error 表示瞬时失败（网络/签名/限流），
	// 调度层记失败流水、下一轮重试；返回 CheckinNoActivity 类状态不算错误。
	Checkin(ctx context.Context, acc *Account) (*CheckinResult, error)
}

// ErrNoCheckinActivity 供 Checkiner 返回「该账号没有签到活动」。
var ErrNoCheckinActivity = errors.New("no checkin activity")

var (
	checkinMu    sync.RWMutex
	checkiners   = map[string]Checkiner{}
	checkinOrder []string
)

// RegisterCheckiner 注册平台签到实现。同 Channel 后注册者覆盖。
func RegisterCheckiner(c Checkiner) {
	if c == nil || c.Channel() == "" {
		return
	}
	checkinMu.Lock()
	defer checkinMu.Unlock()
	if _, ok := checkiners[c.Channel()]; !ok {
		checkinOrder = append(checkinOrder, c.Channel())
	}
	checkiners[c.Channel()] = c
}

// LookupCheckiner 取平台签到实现。
func LookupCheckiner(id string) (Checkiner, bool) {
	checkinMu.RLock()
	defer checkinMu.RUnlock()
	c, ok := checkiners[id]
	return c, ok
}

// CheckinerIDs 返回已注册平台（按注册顺序）。
func CheckinerIDs() []string {
	checkinMu.RLock()
	defer checkinMu.RUnlock()
	out := make([]string, len(checkinOrder))
	copy(out, checkinOrder)
	sort.Strings(out)
	return out
}
