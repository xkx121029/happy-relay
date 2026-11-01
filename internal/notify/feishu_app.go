package notify

// ---------- 飞书应用通道（IM API 推送） ----------
//
// 通过飞书自建应用的身份（tenant_access_token）把消息以交互卡片形式
// 推送到指定会话（chat_id）。复用中转站「飞书整合」已配置的 App ID/Secret，
// 无需额外创建群机器人；告警与日报共用本通道。
//
// chat_id 获取方式：把机器人拉进群（群信息里有 chat_id），
// 或私聊机器人发一条消息，服务日志 [feishu-bridge] 会打印 chat_id。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FeishuAppSender 是飞书应用通道。零值不可用，请用 NewFeishuApp 创建。
type FeishuAppSender struct {
	AppID     string
	AppSecret string
	ChatID    string
	BaseURL   string // 留空用 https://open.feishu.cn

	// Label 是通道名（日志/面板展示用）。留空用默认 "feishu-app"。
	// 同一个应用可以对多个会话各建一个实例（如告警会话、日报会话），用 Label 区分。
	Label string
	// FootNote 是卡片底部的署名（如面板名称），留空不加。
	// v2 卡片渲染成灰色小字行；v1 卡片渲染成 note 元素。
	FootNote string
	// UseV2 开启卡片 JSON 2.0 渲染（副标题/图表组件/更规整的布局）。
	// 发送被上游判为卡片格式错误时自动永久降级回 v1，不影响通知送达。
	UseV2 bool

	// v2Dead 标记 2.0 渲染已被上游拒绝（格式不兼容），降级后不再尝试。
	v2Broken atomic.Bool

	mu          sync.Mutex
	token       string
	tokenExpire time.Time
}

// NewFeishuApp 创建飞书应用通道；任一必填参数为空返回 nil（表示通道未配置）。
func NewFeishuApp(appID, appSecret, chatID string) *FeishuAppSender {
	appID, appSecret, chatID = strings.TrimSpace(appID), strings.TrimSpace(appSecret), strings.TrimSpace(chatID)
	if appID == "" || appSecret == "" || chatID == "" {
		return nil
	}
	return &FeishuAppSender{AppID: appID, AppSecret: appSecret, ChatID: chatID}
}

func (f *FeishuAppSender) Name() string {
	if f.Label != "" {
		return f.Label
	}
	return "feishu-app"
}

func (f *FeishuAppSender) base() string {
	if f.BaseURL != "" {
		return strings.TrimRight(f.BaseURL, "/")
	}
	return "https://open.feishu.cn"
}

// tenantToken 获取（带缓存）应用身份 token，提前 5 分钟过期。
func (f *FeishuAppSender) tenantToken() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.token != "" && time.Now().Before(f.tokenExpire) {
		return f.token, nil
	}
	payload, _ := json.Marshal(map[string]string{"app_id": f.AppID, "app_secret": f.AppSecret})
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Post(f.base()+"/open-apis/auth/v3/tenant_access_token/internal", "application/json", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var out struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("token 响应解析失败: %w", err)
	}
	if out.Code != 0 || out.TenantAccessToken == "" {
		return "", fmt.Errorf("获取 tenant_access_token 失败（code=%d）：%s", out.Code, out.Msg)
	}
	f.token = out.TenantAccessToken
	f.tokenExpire = time.Now().Add(time.Duration(out.Expire-300) * time.Second)
	return f.token, nil
}

// feishuCard 组装 v1 交互卡片（降级用）：分节正文 + 迷你柱状图 + 按钮组 + note 脚注。
func feishuCard(msg Message, foot string) map[string]any {
	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "通知"
	}
	elements := feishuElements(msg)
	// 按钮组：显式 Actions 优先（可放多个入口）；没给就退化成单个「打开面板」。
	switch {
	case len(msg.Actions) > 0:
		btns := make([]map[string]any, 0, len(msg.Actions))
		for _, a := range msg.Actions {
			if strings.TrimSpace(a.URL) == "" {
				continue
			}
			text := strings.TrimSpace(a.Text)
			if text == "" {
				text = "打开"
			}
			btns = append(btns, map[string]any{
				"tag":  "button",
				"text": map[string]any{"tag": "plain_text", "content": text},
				"type": "primary",
				"url":  a.URL,
			})
		}
		if len(btns) > 0 {
			elements = append(elements, map[string]any{"tag": "action", "actions": btns})
		}
	case msg.URL != "":
		elements = append(elements, map[string]any{
			"tag": "action",
			"actions": []map[string]any{
				{
					"tag":  "button",
					"text": map[string]any{"tag": "plain_text", "content": "打开面板"},
					"type": "primary",
					"url":  msg.URL,
				},
			},
		})
	}
	if foot = strings.TrimSpace(foot); foot != "" {
		elements = append(elements, map[string]any{
			"tag": "note",
			"elements": []map[string]any{
				{"tag": "plain_text", "content": foot + " · " + time.Now().Format("01-02 15:04")},
			},
		})
	}
	return map[string]any{
		"header": map[string]any{
			"title":    map[string]any{"tag": "plain_text", "content": title},
			"template": cardTemplate(msg),
		},
		"elements": elements,
		"config":   map[string]any{"wide_screen_mode": true, "enable_forward": true},
	}
}

// feishuCardV2 组装卡片 JSON 2.0（已对真实 API 验证过每个组件）：
// 头图带副标题、markdown 直挂、彩色列、真图表组件、按钮直挂元素（无 action 容器）、
// 脚注用灰色 markdown（v1 的 note 标签在 2.0 已废弃）。
func feishuCardV2(msg Message, foot string) map[string]any {
	title := strings.TrimSpace(msg.Title)
	if title == "" {
		title = "通知"
	}
	elements := make([]map[string]any, 0, 16)
	// 数据瓦片：两列彩底网格。
	elements = append(elements, statGridV2(msg.Stats)...)

	// 分节正文（与 v1 同一套 md 规则，但 markdown 元素直挂）。
	var section []string
	flush := func() {
		if len(section) == 0 {
			return
		}
		elements = append(elements, map[string]any{
			"tag": "markdown", "content": strings.Join(section, "\n"),
		})
		section = nil
	}
	for _, raw := range msg.Lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "▎") {
			flush()
			elements = append(elements, map[string]any{"tag": "hr"})
			section = append(section, "**"+mdEscape(strings.TrimPrefix(t, "▎"))+"**")
			continue
		}
		section = append(section, mdLine(t))
	}
	flush()

	// 趋势图表组件（实验确认：chart_spec 用标准 VChart spec，data.values 键与 xField/yField 对应）。
	if msg.Trend != nil && len(msg.Trend.Points) > 0 {
		vals := make([]map[string]any, 0, len(msg.Trend.Points))
		for _, p := range msg.Trend.Points {
			vals = append(vals, map[string]any{"name": p.Name, "value": p.Value})
		}
		elements = append(elements, map[string]any{
			"tag": "chart",
			"chart_spec": map[string]any{
				"type":   "bar",
				"data":   []map[string]any{{"id": "trend", "values": vals}},
				"xField": "name",
				"yField": "value",
				"height": 180,
			},
		})
	}

	// 按钮：2.0 里直接放 elements，不需要 action 容器，url 字段与 v1 相同。
	btns := make([]map[string]any, 0, 4)
	for _, a := range msg.Actions {
		if strings.TrimSpace(a.URL) == "" {
			continue
		}
		text := strings.TrimSpace(a.Text)
		if text == "" {
			text = "打开"
		}
		btns = append(btns, map[string]any{
			"tag":  "button",
			"text": map[string]any{"tag": "plain_text", "content": text},
			"type": "primary",
			"url":  a.URL,
		})
	}
	if len(btns) == 0 && strings.TrimSpace(msg.URL) != "" {
		btns = append(btns, map[string]any{
			"tag":  "button",
			"text": map[string]any{"tag": "plain_text", "content": "打开面板"},
			"type": "primary",
			"url":  msg.URL,
		})
	}
	elements = append(elements, btns...)

	if foot = strings.TrimSpace(foot); foot != "" {
		elements = append(elements, map[string]any{
			"tag":     "markdown",
			"content": "<font color='grey'>" + mdEscape(foot) + " · " + time.Now().Format("01-02 15:04") + "</font>",
		})
	}
	return map[string]any{
		"schema": "2.0",
		"config": map[string]any{"update_multi": true},
		"header": map[string]any{
			"title":    map[string]any{"tag": "plain_text", "content": title},
			"template": cardTemplate(msg),
		},
		"body": map[string]any{"elements": elements},
	}
}

// cardTemplate 决定卡片头颜色：Level 显式指定优先，否则按标题关键词推断。
func cardTemplate(msg Message) string {
	switch msg.Level {
	case "ok":
		return "green"
	case "warn":
		return "orange"
	case "error":
		return "red"
	case "info":
		return "blue"
	}
	t := msg.Title
	switch {
	case containsAny(t, "失败", "不可用", "告警", "异常", "⛔", "屏蔽", "🔴"):
		return "red"
	case containsAny(t, "预警", "🆕", "🟠", "🟡", "限流"):
		return "orange"
	case containsAny(t, "✅", "恢复", "成功"):
		return "green"
	}
	return "blue"
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// feishuElements 把 Lines 渲染成卡片元素序列：
//   - "▎xxx" 行 → 分隔线 + 加粗小节标题（分节呈现，比一坨纯文本好读得多）
//   - 普通行   → mdLine 着色/加粗后并入当前小节
//   - 空行     → 忽略（分节本身就带来了呼吸感）
func feishuElements(msg Message) []map[string]any {
	var out []map[string]any
	// 数据瓦片：两列 column_set 网格，卡片一眼见关键数字。
	out = append(out, statGrid(msg.Stats)...)
	var section []string
	flush := func() {
		if len(section) == 0 {
			return
		}
		out = append(out, map[string]any{
			"tag":  "div",
			"text": map[string]any{"tag": "lark_md", "content": strings.Join(section, "\n")},
		})
		section = nil
	}
	for _, raw := range msg.Lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "▎") {
			flush()
			out = append(out, map[string]any{"tag": "hr"})
			section = append(section, "**"+mdEscape(strings.TrimPrefix(t, "▎"))+"**")
			continue
		}
		section = append(section, mdLine(t))
	}
	// Trend 退化形态：v1 卡片没有图表组件，用迷你柱状图 + 汇总数字代替。
	if msg.Trend != nil && len(msg.Trend.Points) > 0 {
		flush()
		vals := make([]int64, 0, len(msg.Trend.Points))
		var sum int64
		for _, p := range msg.Trend.Points {
			vals = append(vals, p.Value)
			sum += p.Value
		}
		out = append(out, map[string]any{"tag": "hr"})
		out = append(out, map[string]any{
			"tag":  "div",
			"text": map[string]any{"tag": "lark_md", "content": "**" + mdEscape(msg.Trend.Title) + "**\n" + Sparkline(vals) + fmt.Sprintf("（共 %d 次）", sum)},
		})
	}
	flush()
	if len(out) == 0 {
		out = append(out, map[string]any{
			"tag":  "div",
			"text": map[string]any{"tag": "lark_md", "content": "（无内容）"},
		})
	}
	return out
}

// statGrid 把 Stats 渲染成两列 column_set 网格（每行两个瓦片）。
// 每列底色跟随 Stat.Color（v1 卡片 column 的 background_style 支持颜色枚举，
// 客户端 7.9+ 生效，旧客户端优雅退化成白底）。flex_mode=bisect 保证手机上也是两列。
func statGrid(stats []Stat) []map[string]any {
	if len(stats) == 0 {
		return nil
	}
	valid := make([]Stat, 0, len(stats))
	for _, st := range stats {
		if strings.TrimSpace(st.Name) == "" {
			continue
		}
		valid = append(valid, st)
	}
	if len(valid) == 0 {
		return nil
	}
	col := func(st Stat) map[string]any {
		bg := strings.TrimSpace(st.Color)
		if bg == "" {
			bg = "grey"
		}
		return map[string]any{
			"tag":              "column",
			"width":            "weighted",
			"weight":           1,
			"background_style": bg,
			"vertical_align":   "top",
			"elements": []map[string]any{{
				"tag": "div",
				"text": map[string]any{"tag": "lark_md", "content": mdEscape(st.Name) + "\n**" + st.Value + "**"},
			}},
		}
	}
	var out []map[string]any
	for i := 0; i < len(valid); i += 2 {
		cols := []map[string]any{col(valid[i])}
		if i+1 < len(valid) {
			cols = append(cols, col(valid[i+1]))
		}
		out = append(out, map[string]any{
			"tag":                "column_set",
			"flex_mode":          "bisect",
			"horizontal_spacing": "small",
			"columns":            cols,
		})
	}
	return out
}

// statGridV2 是 statGrid 的 2.0 版：列内元素用 markdown 直挂（v1 用 div+lark_md）。
func statGridV2(stats []Stat) []map[string]any {
	grid := statGrid(stats)
	if len(grid) == 0 {
		return nil
	}
	for _, row := range grid {
		cols, ok := row["columns"].([]map[string]any)
		if !ok {
			continue
		}
		for _, c := range cols {
			els, ok := c["elements"].([]map[string]any)
			if !ok {
				continue
			}
			for i, e := range els {
				if e["tag"] == "div" {
					els[i] = map[string]any{
						"tag":     "markdown",
						"content": e["text"].(map[string]any)["content"],
					}
				}
			}
		}
	}
	return grid
}

// mdLine 渲染单行正文：状态 emoji → 整行着色；「主语 — 详情」→ 主语加粗。
func mdLine(t string) string {
	color := ""
	switch {
	case strings.Contains(t, "✅"):
		color = "green"
	case strings.Contains(t, "❌"), strings.Contains(t, "⛔"), strings.Contains(t, "🔴"):
		color = "red"
	case strings.Contains(t, "🟠"):
		color = "orange"
	case strings.Contains(t, "🟡"):
		color = "yellow"
	}
	t = mdBoldKey(t)
	if color != "" {
		return "<font color='" + color + "'>" + t + "</font>"
	}
	return t
}

// mdBoldKey 把「· 主语 — 详情」「1. 主语 — 详情」「主语：详情」里的主语加粗，
// 让一行里的重点先跳出来。主语超过 32 字或包含 URL 时不加粗（多半是句子不是键值对）。
func mdBoldKey(t string) string {
	sep, idx := "", -1
	if i := strings.Index(t, " — "); i > 0 {
		sep, idx = " — ", i
	} else if i := strings.Index(t, "："); i > 0 && i < 40 {
		sep, idx = "：", i
	} else if i := strings.Index(t, ": "); i > 0 && i < 40 {
		sep, idx = ": ", i
	}
	if idx <= 0 || idx > 32 {
		return t
	}
	key := t[:idx]
	// 前缀修饰符（·、1.、✅ 等）留在加粗之外更干净。
	prefix := ""
	for _, p := range []string{"· ", "🔴 ", "🟠 ", "🟡 ", "✅ ", "❌ ", "⛔ ", "⏳ ", "⏸ "} {
		if strings.HasPrefix(key, p) {
			prefix, key = p, strings.TrimPrefix(key, p)
			break
		}
	}
	if i := strings.IndexByte(key, '.'); i >= 0 && i <= 2 && len(key) > i+1 && key[0] >= '0' && key[0] <= '9' {
		prefix += key[:i+1] + " "
		key = strings.TrimSpace(key[i+1:])
	}
	if key == "" || strings.Contains(key, "http") {
		return t
	}
	return prefix + "**" + key + "**" + sep + t[idx+len(sep):]
}

// mdEscape 转义 lark_md 里会破坏格式的字符（目前只需要防方括号被当链接）。
func mdEscape(s string) string {
	s = strings.ReplaceAll(s, "[", "\\[")
	s = strings.ReplaceAll(s, "]", "\\]")
	return s
}

// Send 推送一条卡片消息到配置的会话。
// 开启 UseV2 时先发卡片 2.0（副标题/图表组件），被上游判为格式错误则永久降级 v1；
// 其他错误（网络抖动、限流）当次回落 v1 重试一次，保证通知必达。
func (f *FeishuAppSender) Send(msg Message) error {
	token, err := f.tenantToken()
	if err != nil {
		return err
	}
	if f.UseV2 && !f.v2Broken.Load() {
		err := f.postCard(token, feishuCardV2(msg, f.FootNote))
		if err == nil {
			return nil
		}
		if isCardReject(err) {
			f.v2Broken.Store(true)
		}
		// 无论哪种失败都回落 v1：v1 的结果就是本次的最终结果。
	}
	return f.postCard(token, feishuCard(msg, f.FootNote))
}

// cardRejectError 标记「上游拒绝了这个卡片内容」（格式/组件不兼容），
// 与网络类失败区分：只有它才会触发 v2 永久降级。
type cardRejectError struct{ msg string }

func (e *cardRejectError) Error() string { return e.msg }

func isCardReject(err error) bool {
	var cre *cardRejectError
	return errors.As(err, &cre)
}

// postCard 发送一张卡片并解析飞书响应；卡片内容被拒时返回 cardRejectError。
func (f *FeishuAppSender) postCard(token string, card map[string]any) error {
	content, err := json.Marshal(card)
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]string{
		"receive_id": f.ChatID,
		"msg_type":   "interactive",
		"content":    string(content),
	})
	client := &http.Client{Timeout: 8 * time.Second}
	req, err := http.NewRequest(http.MethodPost, f.base()+"/open-apis/im/v1/messages?receive_id_type=chat_id", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	_ = json.Unmarshal(body, &out)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || out.Code != 0 {
		head := string(body)
		if len(head) > 300 {
			head = head[:300]
		}
		msg := fmt.Sprintf("发送卡片失败（HTTP %d, code=%d）：%s", resp.StatusCode, out.Code, strings.TrimSpace(head))
		if resp.StatusCode == 400 || out.Code == 230099 {
			return &cardRejectError{msg: msg}
		}
		return errors.New(msg)
	}
	return nil
}
