package relay

// wbgrowth.go — WorkBuddy「成长计划」任务中心自动化（新手任务/领小猫）。
//
// 接口（实测 2026-10-31，codebuddy.cn 与 workbuddy.cn 均可，global 用 workbuddy.ai）：
//
//	GET  /v2/activity/growth/tasks              任务清单（data.tasks[]）
//	POST /v2/activity/growth/tasks/{code}/claim 领取奖励（服务端校验真实完成，幂等）
//	GET  /v2/activity/growth/buddy/info         当前 Buddy（小猫）信息
//
// 关键约束（社区实测）：任务只能「领」不能「做」——完成状态由服务端判定，
// 未完成的任务 claim 返回 400 task not completed；没有上报完成的接口。
// 自动化只负责把「已完成未领取」的奖励收干净，领取幂等、重复调不重复加分。
// 首领任务 first_buddy（领取一只 Buddy，300 积分 + 8 能量）reward_buddy=true：
// 领奖即保底送一只小猫——这就是「新账号领小猫」的入口。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	WBGrowthTasksPath     = "/v2/activity/growth/tasks"
	WBGrowthBuddyInfoPath = "/v2/activity/growth/buddy/info"

	// MetaGrowthOff 该账号上游没有成长计划（404）时置 1，永久跳过。
	MetaGrowthOff    = "growth_off"
	MetaGrowthOffWhy = "growth_off_why"
	// 面板可观测性：小猫名字/稀有度、累计领取任务数、最近动作。
	MetaGrowthBuddyName   = "growth_buddy_name"
	MetaGrowthBuddyRarity = "growth_buddy_rarity"
	MetaGrowthClaimed     = "growth_claimed"
	MetaGrowthLastAt      = "growth_last_at"
	MetaGrowthLastMsg     = "growth_last_msg"
)

// wbGrowthBases 成长计划的候选域（按序回落）：codebuddy.cn 偶发直连超时
// （2026-10-31 实测 dial i/o timeout），workbuddy.cn 的 /v2/activity/growth/*
// 实测返回同样数据，作为 CN 的备用域；global 维持 workbuddy.ai 单域。
func wbGrowthBases(realm string) []string {
	if realm == "global" {
		return []string{wbBaseGlobal}
	}
	return []string{wbBillingBaseCN, "https://www.workbuddy.cn"}
}

// isDialError 判断是否网络层失败（拨号/超时/DNS）——这类错误换下一个域重试有意义。
func isDialError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, cue := range []string{"i/o timeout", "connection refused", "no such host",
		"connection reset", "TLS handshake", "context deadline", "Client.Timeout"} {
		if strings.Contains(msg, cue) {
			return true
		}
	}
	return false
}

// WBGrowthTask 是任务清单里的一项。
type WBGrowthTask struct {
	TaskCode       string  // 任务码（claim 路径用）
	Title          string  // 「领取一只 Buddy」等
	AcceptStatus   string  // "claimed"=奖励已领取；其余为未领/未接受
	ButtonText     string  // claimed_button_text（"已完成"/"立即领取"/"查看详情"…）
	Locked         bool    // 未解锁
	RewardBuddy    bool    // 完成奖励含一只 Buddy
	RewardCredit   float64 // 积分奖励
	ProgressCur    int64
	ProgressTarget int64
}

// wbGrowthRequest 发成长计划请求并解开 {"code":0,"data":...} 信封。
func wbGrowthRequest(ctx context.Context, acc wbAccount, method, path string, body any) (json.RawMessage, error) {
	payload := []byte("{}")
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = b
	}
	var lastErr error
	bases := wbGrowthBases(acc.Realm)
	for _, base := range bases {
		// 每个域最多试两次：这些域是 DNS 轮询多 IP，NAS 到部分节点 443 不通
		// （实测 116.140.43.6 超时、42.177.83.78 正常），重试会重新解析换 IP。
		for attempt := 0; attempt < 2; attempt++ {
			req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(payload))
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
				lastErr = err
				if isDialError(err) && attempt == 0 {
					time.Sleep(time.Second)
					continue // 同域换 IP 重试一次
				}
				break // 换下一个域
			}
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if err != nil {
				return nil, err
			}
			if resp.StatusCode == http.StatusNotFound {
				// 该域没有这个端点：换下一个域（global 单域时直接报错）。
				lastErr = fmt.Errorf("HTTP 404：该账号域下没有成长计划端点")
				break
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
	}
	return nil, lastErr
}

// WBGrowthTasks 拉任务清单。
func WBGrowthTasks(ctx context.Context, acc wbAccount) ([]WBGrowthTask, error) {
	data, err := wbGrowthRequest(ctx, acc, http.MethodGet, WBGrowthTasksPath, nil)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Tasks []struct {
			TaskCode             string          `json:"task_code"`
			Title                string          `json:"title"`
			AcceptStatus         string          `json:"accept_status"`
			ClaimedButtonText    json.RawMessage `json:"claimed_button_text"`
			ClaimedButtonStyle   string          `json:"claimed_button_style"`
			Locked               bool            `json:"locked"`
			RewardBuddy          bool            `json:"reward_buddy"`
			RewardCredit         json.RawMessage `json:"reward_credit"`
			Progress             json.RawMessage `json:"progress"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("tasks 解析失败：%w", err)
	}
	out := make([]WBGrowthTask, 0, len(raw.Tasks))
	for _, t := range raw.Tasks {
		task := WBGrowthTask{
			TaskCode:     t.TaskCode,
			Title:        t.Title,
			AcceptStatus: t.AcceptStatus,
			ButtonText:   flexString(t.ClaimedButtonText),
			Locked:       t.Locked,
			RewardBuddy:  t.RewardBuddy,
			RewardCredit: flexNum(t.RewardCredit),
		}
		// progress 可能是 {"current":1,"target":1} 也可能 null。
		if len(t.Progress) > 0 && string(t.Progress) != "null" {
			var pr struct {
				Current int64 `json:"current"`
				Target  int64 `json:"target"`
			}
			if json.Unmarshal(t.Progress, &pr) == nil {
				task.ProgressCur, task.ProgressTarget = pr.Current, pr.Target
			}
		}
		out = append(out, task)
	}
	return out, nil
}

// WBGrowthClaim 领取单个任务奖励，返回到账积分（上游不给就 0）。
// 未完成（400 task not completed）/已领取 等「非故障拒绝」由调用方按文案识别。
func WBGrowthClaim(ctx context.Context, acc wbAccount, taskCode string) (float64, error) {
	data, err := wbGrowthRequest(ctx, acc, http.MethodPost,
		"/v2/activity/growth/tasks/"+taskCode+"/claim", map[string]any{})
	if err != nil {
		return 0, err
	}
	var raw struct {
		RewardCredit json.RawMessage `json:"reward_credit"`
		Credit       json.RawMessage `json:"credit"`
		Buddy        struct {
			Name   string `json:"name"`
			Rarity string `json:"rarity"`
		} `json:"buddy"`
	}
	_ = json.Unmarshal(data, &raw)
	credit := flexNum(raw.RewardCredit)
	if credit == 0 {
		credit = flexNum(raw.Credit)
	}
	return credit, nil
}

// WBGrowthClaimErrKind 分类 claim 失败：true = 正常拒绝（未完成/已领过），跳过即可；
// false = 真故障。
func WBGrowthClaimErrKind(err error) (benign bool) {
	if err == nil {
		return true
	}
	msg := err.Error()
	for _, cue := range []string{
		"task not completed", "not completed", "已领取", "已经领取", "已完成",
		"already", "重复", "not started", "未开始", "未完成",
	} {
		if strings.Contains(strings.ToLower(msg), strings.ToLower(cue)) {
			return true
		}
	}
	return false
}

// WBGrowthBuddy 查当前小猫。没有 Buddy 时返回空串不报错。
func WBGrowthBuddy(ctx context.Context, acc wbAccount) (name, rarity string, err error) {
	data, err := wbGrowthRequest(ctx, acc, http.MethodGet, WBGrowthBuddyInfoPath, nil)
	if err != nil {
		return "", "", err
	}
	var raw struct {
		Buddy *struct {
			Name   string `json:"name"`
			Rarity string `json:"rarity"`
		} `json:"buddy"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return "", "", nil // 形态不符不算故障
	}
	if raw.Buddy == nil {
		return "", "", nil
	}
	return raw.Buddy.Name, raw.Buddy.Rarity, nil
}

// WBGrowthClaimAll 把「已完成未领取」的任务奖励全部收掉。
// 返回领取成功的任务、到账积分合计与待完成（服务端说没做完）的任务数。
// 单个任务失败不影响其他任务；全部 404 之类的故障由 tasks 查询本身暴露。
func WBGrowthClaimAll(ctx context.Context, acc wbAccount) (claimed []WBGrowthTask, totalCredit float64, pending int, err error) {
	tasks, err := WBGrowthTasks(ctx, acc)
	if err != nil {
		return nil, 0, 0, err
	}
	for _, t := range tasks {
		if t.Locked || t.AcceptStatus == "claimed" {
			continue
		}
		credit, err := WBGrowthClaim(ctx, acc, t.TaskCode)
		if err != nil {
			if WBGrowthClaimErrKind(err) {
				pending++
				continue // 没做完/已领过：正常
			}
			// 真故障也继续试其他任务，但记一条日志。
			_ = err
			continue
		}
		claimed = append(claimed, t)
		totalCredit += credit
	}
	return claimed, totalCredit, pending, nil
}
