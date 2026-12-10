package autoclaw

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"happy-relay/internal/account/channel"
	"happy-relay/internal/account/httpx"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "autoclaw" }

// Checkin 复刻：GET task-list 找 daily_signin 任务，若未 completed 则
// POST task-complete {"task_id":"daily_signin"} 领取。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.GetToken() == "" && acc.Cookie == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	h := authHeaders(acc, false)
	listURL := host(acc) + "/autoclaw-proxy/proxy/autoclaw-task-list"
	_, data, err := httpx.Do(ctx, http.MethodGet, listURL, h, nil)
	if err != nil {
		return nil, err
	}
	// 上游 data 可能是数组，也可能是 {list:[...]} / {tasks:[...]}，三种形态都兼容。
	type task struct {
		TaskID string `json:"task_id"`
		Type   string `json:"task_type"`
		Status string `json:"status"`
	}
	var root struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		raw := string(data)
		if len(raw) > 300 {
			raw = raw[:300]
		}
		return nil, fmt.Errorf("任务列表响应解析失败：%w；原文=%s", err, raw)
	}
	var tasks []task
	// 先试数组。
	if err := json.Unmarshal(root.Data, &tasks); err != nil {
		// 再试对象里的 list / tasks。
		var obj struct {
			List  []task `json:"list"`
			Tasks []task `json:"tasks"`
		}
		if e2 := json.Unmarshal(root.Data, &obj); e2 != nil {
			raw := string(root.Data)
			if len(raw) > 300 {
				raw = raw[:300]
			}
			return nil, fmt.Errorf("任务列表结构无法识别：%s", raw)
		}
		tasks = append(obj.List, obj.Tasks...)
	}
	var found *struct {
		taskID string
		status string
	}
	for _, t := range tasks {
		if t.Type == "daily_signin" || t.TaskID == "daily_signin" {
			found = &struct {
				taskID string
				status string
			}{t.TaskID, t.Status}
			break
		}
	}
	if found == nil {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "上游没有下发每日签到任务"}, nil
	}
	if found.status == "completed" {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日已签到"}, nil
	}
	body, _ := json.Marshal(map[string]string{"task_id": found.taskID})
	_, data, err = httpx.Do(ctx, http.MethodPost, host(acc)+"/autoclaw-proxy/proxy/autoclaw-task-complete", h, body)
	if err != nil {
		return nil, err
	}
	var done struct {
		AlreadyCompleted bool    `json:"already_completed"`
		Success          bool    `json:"success"`
		RewardPoints     float64 `json:"reward_points"`
	}
	_ = json.Unmarshal(data, &done)
	if done.AlreadyCompleted {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "今日已签到"}, nil
	}
	if !done.Success {
		return nil, fmt.Errorf("签到失败：%s", string(data[:minA(len(data), 160)]))
	}
	return &channel.CheckinResult{Status: channel.CheckinOK, Points: done.RewardPoints, Detail: "签到成功"}, nil
}

func minA(a, b int) int {
	if a < b {
		return a
	}
	return b
}
