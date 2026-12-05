package codearts

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"happy-relay/internal/account/channel"
)

func init() { channel.RegisterCheckiner(&checkiner{}) }

type checkiner struct{}

func (*checkiner) Channel() string { return "codearts" }

// Checkin 复刻 mo209：三步（delivery → claim → confirm），全程 SDK-HMAC 签名。
// 签到 token 落在 AK/SK/ST 上（与聊天同凭据）。
func (*checkiner) Checkin(ctx context.Context, acc *channel.Account) (*channel.CheckinResult, error) {
	if acc.AK == "" || acc.SK == "" {
		return &channel.CheckinResult{Status: channel.CheckinNoCred}, nil
	}
	// 1) 查活动列表。
	status, _, data, err := request(ctx, acc, http.MethodGet, host(acc)+"/v1/ops/delivery?channel=IDE", baseHeaders(false), nil)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("查询签到活动失败 HTTP %d：%s", status, string(data[:minC(len(data), 160)]))
	}
	var delivery struct {
		Code int `json:"code"`
		Data struct {
			Items []struct {
				CampaignID   string `json:"campaignId"`
				ClaimActions []struct {
					Status    string `json:"status"`
					BenefitID string `json:"benefitId"`
				} `json:"claimActions"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &delivery); err != nil {
		return nil, err
	}
	if delivery.Code != 0 || len(delivery.Data.Items) == 0 {
		return &channel.CheckinResult{Status: channel.CheckinAlready, Detail: "没有可领取的签到活动"}, nil
	}
	item := delivery.Data.Items[0]
	benefit := ""
	for _, a := range item.ClaimActions {
		switch a.Status {
		case "CLAIMED", "CONFIRMED", "CONSUMED":
			continue
		}
		if a.BenefitID != "" {
			benefit = a.BenefitID
			break
		}
	}
	// 2) claim。
	idempotent := fmt.Sprintf("claim_%s_%s_%d", item.CampaignID, time.Now().Format("2006-01-02"), time.Now().UnixMilli())
	claimBody, _ := json.Marshal(map[string]any{
		"campaignId": item.CampaignID, "idempotentKey": idempotent,
		"channel": "IDE", "benefitId": benefit,
	})
	status, _, data, err = request(ctx, acc, http.MethodPost, host(acc)+"/v1/ops/claim", baseHeaders(false), claimBody)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("签到领取失败 HTTP %d：%s", status, string(data[:minC(len(data), 160)]))
	}
	// 3) confirm（最多 4 次，间隔 1.2s）。
	confirmBody, _ := json.Marshal(map[string]any{"campaignId": item.CampaignID, "benefitId": benefit})
	points := 0.0
	for i := 0; i < 4; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(1200 * time.Millisecond):
			}
		}
		st, _, cd, cerr := request(ctx, acc, http.MethodPost, host(acc)+"/v1/ops/confirm", baseHeaders(false), confirmBody)
		if cerr != nil || st < 200 || st >= 300 {
			continue
		}
		var root struct {
			Code int `json:"code"`
			Data struct {
				PendingTotalAmount float64 `json:"pendingTotalAmount"`
			} `json:"data"`
		}
		_ = json.Unmarshal(cd, &root)
		if root.Code == 0 {
			points = root.Data.PendingTotalAmount
			break
		}
	}
	return &channel.CheckinResult{Status: channel.CheckinOK, Points: points, Detail: "签到成功"}, nil
}

func minC(a, b int) int {
	if a < b {
		return a
	}
	return b
}
