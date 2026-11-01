package relay

// traePay.go — TRAE 中国区充值客户端：商品列表 / 创建订单 / 支付状态轮询。
//
// 端点逆向自官网 www.trae.cn 前端 JS（公开调用面，与签到同源同鉴权：
// Authorization: Cloud-IDE-JWT <token>，响应统一 {code,message,data} 信封）：
//
//	POST /trae/api/v1/pay/sellable_product_list   在售商品（按 type 分类，CN 商品 ¥ 计价）
//	    type=1 订阅·速通Pro  type=2 积分加量包  type=4 速通Pro+
//	    type=6 速通Ultra     type=8 会员Lite    （type=0 是美元 Free，跳过）
//	POST /trae/api/v2/pay/create_cn_order         创建订单 → pay_info.pay_data 即官方支付二维码内容
//	POST /trae/api/v2/pay/order_pay_status        轮询支付状态：0未知 1处理中 2成功 3失败 4超时
//
// 实测备注：积分加量包（type=2）下单会报 9050「订单参数错误」——官网对积分包
// 走的可能是另一条链路（v1 create_order + 活动campaign），待后续逆向；
// 订阅套餐（Lite/Pro/Pro+/Ultra）全链路已验证可用。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// TRAE 充值端点路径（相对 base）。
const (
	TraeSellableProductListPath = "/trae/api/v1/pay/sellable_product_list"
	TraeCreateCNOrderPath       = "/trae/api/v2/pay/create_cn_order"
	TraeOrderPayStatusPath      = "/trae/api/v2/pay/order_pay_status"
)

// TRAE 支付状态枚举（order_pay_status 字段）。
const (
	TraePayUnknown    = 0
	TraePayProcessing = 1 // 未支付/处理中
	TraePaySuccess    = 2
	TraePayFail       = 3
	TraePayTimeout    = 4
)

// sellableTypes 是要聚合拉取的商品类型：订阅 + 积分包。
var sellableTypes = []int{1, 2, 4, 6, 8}

// TraeProduct 是一个在售商品的规范化视图。
type TraeProduct struct {
	ID       string `json:"id"`                  // 商品 id（create_cn_order 的 product_id）
	Name     string `json:"name"`                // 如「速通 Pro」「积分加量包」
	Price    string `json:"price"`               // 如「¥89」
	Currency int    `json:"currency"`            // 1 = CNY
	Kind     string `json:"kind"`                // subscription / credits
	Type     int    `json:"type"`                // 上游 sellable type（1/2/4/6/8）
	Period   string `json:"period,omitempty"`    // 月付/季付…（订阅类才有）
	Credits  int64  `json:"credits,omitempty"`   // 积分含量（积分包才有）
	PeriodNo int    `json:"period_no,omitempty"` // 上游 period_type 原值
}

// traePayCall 打一次 pay 接口并解开 {code,message,data} 信封。
// data 缺省时退回整个响应体。scene 非空时同时写进 body.scene 与
// X-Trae-Commerce-Scene 头（官网行为：两处同一个值，缺省 "unknown"）。
func traePayCall(ctx context.Context, acc TraeAccount, path string, body map[string]any, scene string) (json.RawMessage, error) {
	if strings.TrimSpace(acc.Token) == "" {
		return nil, fmt.Errorf("TRAE 账号缺少 token")
	}
	if _, ok := body["req_source"]; !ok {
		body["req_source"] = traeReqSource(acc)
	}
	extra := map[string]string{}
	if scene != "" {
		body["scene"] = scene
		extra["X-Trae-Commerce-Scene"] = scene
	} else {
		extra["X-Trae-Commerce-Scene"] = "unknown"
	}
	httpCode, raw, err := traeRequestH(ctx, acc, path, body, extra)
	if err != nil {
		return nil, err
	}
	if httpCode < 200 || httpCode >= 300 {
		return nil, fmt.Errorf("TRAE %s 失败：HTTP %d：%s", path, httpCode, truncate(string(raw), 300))
	}
	var env struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("TRAE %s 响应解析失败：%v（原文：%s）", path, err, truncate(string(raw), 300))
	}
	if env.Code != TraeCodeOK {
		return nil, TraeCodeError(env.Code, env.Message)
	}
	if len(env.Data) == 0 {
		return raw, nil
	}
	return env.Data, nil
}

// TraeSellableProducts 聚合拉取中国区在售商品（订阅 + 积分包），已规范化。
func TraeSellableProducts(ctx context.Context, acc TraeAccount) ([]TraeProduct, error) {
	var out []TraeProduct
	seen := map[string]bool{}
	for _, ty := range sellableTypes {
		data, err := traePayCall(ctx, acc, TraeSellableProductListPath, map[string]any{"type": ty}, "")
		if err != nil {
			// 单个分类失败不拖垮整体（有的分类可能没货/下架），记录后继续。
			if len(out) == 0 && ty == sellableTypes[0] {
				return nil, err
			}
			continue
		}
		var env struct {
			Products []struct {
				ID            string `json:"id"`
				Name          string `json:"name"`
				DisplayPrice  string `json:"display_price"`
				Currency      int    `json:"currency"`
				Type          int    `json:"type"`
				ProductExtra  struct {
					SubscriptionExtra struct {
						PeriodType int `json:"period_type"`
					} `json:"subscription_extra"`
					PackageExtra struct {
						Quota struct {
							CreditsLimit int64 `json:"credits_limit"`
						} `json:"quota"`
					} `json:"package_extra"`
				} `json:"product_extra"`
			} `json:"products"`
		}
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		for _, p := range env.Products {
			if p.ID == "" || seen[p.ID] {
				continue
			}
			seen[p.ID] = true
			np := TraeProduct{
				ID: p.ID, Name: p.Name, Price: p.DisplayPrice,
				Currency: p.Currency, Type: p.Type,
			}
			switch p.Type {
			case 2:
				np.Kind = "credits"
				np.Credits = p.ProductExtra.PackageExtra.Quota.CreditsLimit
			default:
				np.Kind = "subscription"
				np.PeriodNo = p.ProductExtra.SubscriptionExtra.PeriodType
				np.Period = traePeriodLabel(np.PeriodNo)
			}
			out = append(out, np)
		}
	}
	return out, nil
}

// traePeriodLabel 上游 period_type 的可读名（0=月付 2=季付 12=年付，实测 0/2 出现过，
// 其余值原样显示数字）。
func traePeriodLabel(t int) string {
	switch t {
	case 0:
		return "月付"
	case 1:
		return "双月"
	case 2:
		return "季付"
	case 3:
		return "半年"
	case 12:
		return "年付"
	default:
		return ""
	}
}

// TraeCreateCNOrder 创建中国区订单。productID 来自 TraeSellableProducts；
// 成功响应的 data.pay_info.pay_data 是官方支付二维码内容（一个 tp-pay 链接），
// data.pay_info.order_id 用于轮询支付状态。productID 按 any 原样透传
// （官方按字符串传，数字会被服务端 400）。
func TraeCreateCNOrder(ctx context.Context, acc TraeAccount, productID any) (json.RawMessage, error) {
	return traePayCall(ctx, acc, TraeCreateCNOrderPath, map[string]any{"product_id": productID}, "")
}

// TraeOrderStatus 是 order_pay_status 的规范化结果。
type TraeOrderStatus struct {
	OrderID string `json:"order_id"`
	Status  int    `json:"status"` // 0未知 1处理中 2成功 3失败 4超时
}

// TraeOrderPayStatus 查询订单支付状态（下单后轮询用）。
func TraeOrderPayStatus(ctx context.Context, acc TraeAccount, orderID string) (TraeOrderStatus, error) {
	var out TraeOrderStatus
	data, err := traePayCall(ctx, acc, TraeOrderPayStatusPath, map[string]any{"order_id": orderID}, "")
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		// 宽松兜底：只取 order_pay_status 数字。
		var m struct {
			PayStatus int `json:"order_pay_status"`
		}
		if json.Unmarshal(data, &m) == nil {
			out.Status = m.PayStatus
		}
	}
	return out, nil
}

// TraeSwitchCNBillingVersion 切换中国区计费版本（老版本账号首次进收银台时
// 官网会自动调一次）。reqSource 官网传枚举 OfficialSite=0。
func TraeSwitchCNBillingVersion(ctx context.Context, acc TraeAccount, reqSource int) (json.RawMessage, error) {
	body := map[string]any{"req_source": reqSource, "client_version": "1.0.0"}
	return traePayCall(ctx, acc, "/trae/api/v2/pay/switch_cn_billing_version", body, "")
}

// TraePayProbe 通用 pay 端点探测（逆向调试用，调用方已限 pay 命名空间）。
func TraePayProbe(ctx context.Context, acc TraeAccount, path string, payload map[string]any) (json.RawMessage, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	return traePayCall(ctx, acc, path, payload, "")
}
