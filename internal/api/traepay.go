package api

// traePay.go — TRAE 充值的面板接口：商品列表 / 下单 / 支付状态。
//
// 路由（挂在 /api/* 下自动受管理锁保护）：
//
//	GET  /api/trae/recharge/products?account=<providerID>
//	POST /api/trae/recharge/order   body: {"account_id":28,"product_id":"215"}
//	GET  /api/trae/recharge/status?account=<providerID>&order_id=<orderID>
//	POST /api/trae/recharge/probe   逆向调试用（限 pay 命名空间）
//
// 令牌只在服务端使用（traeAccountFrom 从渠道 Meta 读取），任何响应都不含 token 本体。

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// traeRechargeProvider 校验并取出 ?account= 指定的 TRAE 渠道。
func (s *Server) traeRechargeProvider(r *http.Request) (*store.Provider, error) {
	idQ := r.URL.Query().Get("account")
	if idQ == "" {
		return nil, errTraeNoToken
	}
	id, err := strconv.ParseInt(idQ, 10, 64)
	if err != nil {
		return nil, err
	}
	p, err := s.st.GetProvider(id)
	if err != nil {
		return nil, err
	}
	if p.Kind != store.KindTrae {
		return nil, errTraeNoToken
	}
	return &p, nil
}

// handleTraeRechargeProducts 拉中国区在售商品（订阅 + 积分包，已规范化）。
func (s *Server) handleTraeRechargeProducts(w http.ResponseWriter, r *http.Request) {
	p, err := s.traeRechargeProvider(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_account", "缺少或无效的 account 参数："+err.Error())
		return
	}
	products, err := relay.TraeSellableProducts(r.Context(), traeAccountFrom(*p))
	if err != nil {
		writeErr(w, http.StatusBadGateway, "trae_products_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account_id": p.ID, "products": products})
}

// handleTraeRechargeOrder 创建充值订单，返回官方支付二维码内容与订单号。
func (s *Server) handleTraeRechargeOrder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID int64  `json:"account_id"`
		ProductID string `json:"product_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "请求体解析失败："+err.Error())
		return
	}
	if strings.TrimSpace(req.ProductID) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "缺少 product_id")
		return
	}
	p, err := s.st.GetProvider(req.AccountID)
	if err != nil || p.Kind != store.KindTrae {
		writeErr(w, http.StatusBadRequest, "bad_account", "找不到该 TRAE 账号")
		return
	}
	data, err := relay.TraeCreateCNOrder(r.Context(), traeAccountFrom(p), req.ProductID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "trae_order_failed", err.Error())
		return
	}
	// 解出 pay_info：pay_data（二维码内容）+ order_id（轮询用）。解析失败也把
	// 原文带上，方便排查上游改字段。
	var pay struct {
		PayInfo struct {
			OrderID      string `json:"order_id"`
			PayData      string `json:"pay_data"`
			ExpireTimeMs int64  `json:"expire_time_ms"`
		} `json:"pay_info"`
		PriceInfo json.RawMessage `json:"price_info"`
	}
	_ = json.Unmarshal(data, &pay)
	writeJSON(w, http.StatusOK, map[string]any{
		"account_id": p.ID,
		"order_id":   pay.PayInfo.OrderID,
		"pay_url":    pay.PayInfo.PayData,
		"expire_ms":  pay.PayInfo.ExpireTimeMs,
		"price_info": pay.PriceInfo,
		"raw":        json.RawMessage(data),
	})
}

// handleTraeRechargeStatus 轮询订单支付状态。
func (s *Server) handleTraeRechargeStatus(w http.ResponseWriter, r *http.Request) {
	p, err := s.traeRechargeProvider(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_account", "缺少或无效的 account 参数："+err.Error())
		return
	}
	orderID := r.URL.Query().Get("order_id")
	if orderID == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "缺少 order_id")
		return
	}
	st, err := relay.TraeOrderPayStatus(r.Context(), traeAccountFrom(*p), orderID)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "trae_status_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"account_id": p.ID,
		"order_id":   st.OrderID,
		"status":     st.Status,
		"paid":       st.Status == relay.TraePaySuccess,
		"status_label": map[int]string{
			relay.TraePayUnknown:    "未知",
			relay.TraePayProcessing: "待支付",
			relay.TraePaySuccess:    "支付成功",
			relay.TraePayFail:       "支付失败",
			relay.TraePayTimeout:    "已超时",
		}[st.Status],
	})
}

// handleTraeRechargeProbe 临时探测接口：带令牌调任意 /trae/api/v*/pay/* 端点。
// 仅限 pay 命名空间，管理锁保护，用于后续上游改版时快速摸形状。
// body: {"account_id":28,"path":"/trae/api/v2/pay/xxx","payload":{...},"rs":0}
func (s *Server) handleTraeRechargeProbe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID int64           `json:"account_id"`
		Path      string          `json:"path"`
		Payload   json.RawMessage `json:"payload"`
		RS        *int            `json:"rs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if !strings.HasPrefix(req.Path, "/trae/api/v") || !strings.Contains(req.Path, "/pay/") {
		writeErr(w, http.StatusBadRequest, "bad_path", "仅允许 /trae/api/v*/pay/* 探测")
		return
	}
	p, err := s.st.GetProvider(req.AccountID)
	if err != nil || p.Kind != store.KindTrae {
		writeErr(w, http.StatusBadRequest, "bad_account", "找不到该 TRAE 账号")
		return
	}
	acc := traeAccountFrom(p)
	if req.RS != nil {
		acc.ReqSource = *req.RS
	}
	var payload map[string]any
	if len(req.Payload) > 0 {
		_ = json.Unmarshal(req.Payload, &payload)
	}
	data, err := relay.TraePayProbe(r.Context(), acc, req.Path, payload)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "trae_probe_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": req.Path, "data": json.RawMessage(data)})
}
