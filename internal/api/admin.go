package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"happy-relay/internal/relay"
	"happy-relay/internal/store"
)

// ---------- 健康检查 ----------

// handleHealth 供部署探活使用，不鉴权也不触达数据库。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"time":   time.Now().Format(time.RFC3339),
	})
}

// ---------- 元信息 ----------

func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	settings, _ := s.st.AllSettings()
	writeJSON(w, http.StatusOK, map[string]any{
		"kinds": []map[string]any{
			{"value": store.KindOpenAI, "label": "OpenAI 兼容", "hint": "绝大多数中转商与自部署服务，接口为 /v1/chat/completions"},
			{"value": store.KindZhipu, "label": "智谱 GLM", "hint": "智谱开放平台，端点为 /api/paas/v4，协议与 OpenAI 一致"},
			{"value": store.KindGemini, "label": "Google Gemini", "hint": "官方 generateContent 协议，密钥走 x-goog-api-key"},
			{"value": store.KindAnthropic, "label": "Anthropic Claude", "hint": "官方 Messages 协议，密钥走 x-api-key"},
			{"value": store.KindTemplate, "label": "自定义模板", "hint": "手填请求体模板与响应字段路径，可接任意 HTTP 上游"},
			{"value": store.KindWorkBuddy, "label": "WorkBuddy 官方", "hint": "网页 CLI 授权直连官方（copilot.tencent.com / workbuddy.ai）：创建后点「官方授权」登录，自动拿令牌、拉模型、注释与倍率"},
			{"value": store.KindAutoClaw, "label": "智谱 AutoGLM", "hint": "手机号 + 短信验证码登录 AutoGLM 客户端，自动拿令牌并代管续期，直连其反代端点"},
			{"value": store.KindAccount, "label": "账号类上游", "hint": "账号类办公客户端内置的 12 家上游（Dumate / 小浣熊 / MiniMax / 华为云 / Qoder …），按 account_channel 选择具体渠道"},
		},
		"capabilities": []map[string]any{
			{"value": store.CapChat, "label": "文本对话", "endpoint": "POST /v1/chat/completions"},
			{"value": store.CapImage, "label": "图片生成", "endpoint": "POST /v1/images/generations"},
			{"value": store.CapVideo, "label": "视频生成", "endpoint": "POST /v1/videos"},
			{"value": store.CapEmbedding, "label": "文本向量", "endpoint": "POST /v1/embeddings"},
			{"value": store.CapSpeech, "label": "语音合成", "endpoint": "POST /v1/audio/speech"},
			{"value": store.CapTranscription, "label": "语音识别", "endpoint": "POST /v1/audio/transcriptions"},
		},
		"strategies": []map[string]any{
			{"value": "round_robin", "label": "轮询", "hint": "多个入口与密钥依次轮转，均摊压力"},
			{"value": "random", "label": "随机", "hint": "每次随机挑一个入口与密钥"},
			{"value": "failover", "label": "主备", "hint": "始终优先第一个入口，失败才切到后面的"},
		},
		"video_presets": videoPresets(),
		"model_presets": store.ModelPresets(),
		// provider_presets 是「上游平台模板」：一键把逆向/聚合类上游的
		// 入口地址与必需请求头填进新建渠道表单（来源见 store/presets.go）。
		"provider_presets": store.ProviderPresets(),
		"settings":         settings,
		// runtime 暴露当前生效的运行参数与默认值，供设置页展示「留空即用默认」。
		"runtime": map[string]any{
			"values":   s.options(),
			"defaults": s.defaultOptions(),
		},
	})
}

// ---------- 概览 ----------

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	stats, err := s.st.Stats()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	daily, _ := s.st.DailyCalls(14)
	logs, _ := s.st.ListUsageLogs(8, 0, "", "", store.UsageLogFilter{})
	tasks, _ := s.st.ListVideoTasks(5)
	writeJSON(w, http.StatusOK, map[string]any{
		"stats": stats, "daily": daily, "recent_logs": logs, "recent_tasks": tasks,
	})
}

// ---------- 渠道 ----------

func (s *Server) handleProviderList(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListProviders()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleProviderSave(w http.ResponseWriter, r *http.Request) {
	// proxy 走单独字段：Provider.Meta 是 json:"-"，前端回写渠道对象时带不上来。
	// 用指针区分「没传」（保持原值）和「传空串」（清掉代理）。
	var body struct {
		store.Provider
		Proxy *string `json:"proxy"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	p := body.Provider
	// 账号类上游的凭据经常是多字段（AK/SK、AppKey/AppSecret、COSY 密钥 + 机器码…），
	// 面板只有一个「凭据」输入框，允许直接粘贴 JSON，这里拆进 Meta 供渠道实现读取。
	expandAccountCredential(&p)
	if id := pathID(r); id > 0 {
		p.ID = id
	}
	if body.Proxy != nil {
		// 以库里现有 Meta 为底再改 proxy：Meta 非 nil 在 SaveProvider 语义里是
		// 「整体替换」，直接新建空 map 会把 workbuddy 的令牌一起抹掉。
		meta := map[string]string{}
		if p.ID > 0 {
			if cur, err := s.st.GetProvider(p.ID); err == nil {
				for k, v := range cur.Meta {
					meta[k] = v
				}
			}
		}
		if v := strings.TrimSpace(*body.Proxy); v != "" {
			meta["proxy"] = v
		} else {
			delete(meta, "proxy")
		}
		p.Meta = meta
	}
	// 保存前的旧凭据：用来判断「这次保存是否换了密钥/请求头」——
	// 用户换上新密钥就是在修渠道，应当立刻解除自动禁用、让它重新入池。
	var prevKeys []string
	var prevHeaders map[string]string
	if p.ID > 0 {
		if cur, err := s.st.GetProvider(p.ID); err == nil {
			prevKeys = cur.APIKeys
			prevHeaders = cur.Headers
		}
	}
	saved, err := s.st.SaveProvider(p)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if saved.Enabled && (keysChanged(prevKeys, saved.APIKeys) || headersChanged(prevHeaders, saved.Headers)) {
		if cleared, err := s.eng.ClearAutoDisabled(saved.ID); err == nil && cleared {
			log.Printf("[providers] 渠道「%s」保存了新凭据，自动禁用已解除", saved.Name)
		}
	}
	writeJSON(w, http.StatusOK, saved)
}

// keysChanged 判断密钥列表是否变化（顺序敏感：failover 策略下顺序有意义）。
func keysChanged(before, after []string) bool {
	if len(before) != len(after) {
		return true
	}
	for i := range before {
		if before[i] != after[i] {
			return true
		}
	}
	return false
}

// headersChanged 判断必需请求头是否变化。
func headersChanged(before, after map[string]string) bool {
	if len(before) != len(after) {
		return true
	}
	for k, v := range before {
		if after[k] != v {
			return true
		}
	}
	return false
}

func (s *Server) handleProviderDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteProvider(pathID(r)); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleProviderTest 探测渠道连通性：逐个入口地址 + 首个密钥试一次轻量请求。
func (s *Server) handleProviderTest(w http.ResponseWriter, r *http.Request) {
	var req probeRequest
	if err := decodeBody(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	targets, err := s.probeTargets(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": s.runProbes(r, targets)})
}

// probeRequest 是渠道探测的入参：给 id 就用库里那份配置，
// 否则用请求体里的 kind / base_url / api_key 试临时地址（还没入库也能先试连通）。
type probeRequest struct {
	ID            int64  `json:"id"`
	Kind          string `json:"kind"`
	BaseURL       string `json:"base_url"`
	APIKey        string `json:"api_key"`
	NoVersionPath bool   `json:"no_version_path"`
}

// probeTarget 是一个待探测的「协议 + 入口 + 密钥」三元组。
type probeTarget struct {
	Kind          string
	URL           string
	Key           string
	NoVersionPath bool
	// Provider 非空时表示这是「库里已有渠道」的探测，
	// 需要走渠道级探测（令牌存在 Meta 里的渠道如 WorkBuddy / AutoGLM 依赖它）。
	Provider *store.Provider
}

// probeTargets 把探测请求解析成一组待探测目标。
// 入口地址的优先级：已存渠道的地址 > 请求体 base_url > 该协议的默认地址。
func (s *Server) probeTargets(req probeRequest) ([]probeTarget, error) {
	kind := req.Kind
	noVersionPath := req.NoVersionPath
	var urls []string
	var provider *store.Provider
	key := strings.TrimSpace(req.APIKey)
	if req.ID > 0 {
		p, err := s.st.GetProvider(req.ID)
		if err != nil {
			return nil, err
		}
		if kind == "" {
			kind = p.Kind
		}
		noVersionPath = p.NoVersionPath
		urls = p.BaseURLs
		if key == "" && len(p.APIKeys) > 0 {
			key = p.APIKeys[0]
		}
		// 保留渠道对象：AutoGLM / WorkBuddy 这类令牌在 Meta 里的渠道，
		// 只有渠道级探测才能拿到令牌。
		provider = &p
	}
	if len(urls) == 0 && req.BaseURL != "" {
		urls = []string{req.BaseURL}
	}
	if len(urls) == 0 {
		if def := relay.DefaultBaseURL(kind); def != "" {
			urls = []string{def}
		}
	}
	if len(urls) == 0 {
		return nil, errors.New("请至少填写一个入口地址")
	}
	out := make([]probeTarget, 0, len(urls))
	for _, u := range urls {
		out = append(out, probeTarget{Kind: kind, URL: u, Key: key, NoVersionPath: noVersionPath, Provider: provider})
	}
	return out, nil
}

// runProbes 逐个探测目标，带整体超时。
func (s *Server) runProbes(r *http.Request, targets []probeTarget) []probeResult {
	results := make([]probeResult, 0, len(targets))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	for _, t := range targets {
		if t.Provider != nil {
			results = append(results, s.probeProviderUpstream(ctx, *t.Provider, t.URL, t.Key))
			continue
		}
		results = append(results, probeUpstream(ctx, probeClient, t.Kind, t.URL, t.Key, t.NoVersionPath))
	}
	return results
}

// probeModel 是探测到的某个上游模型及其推断出的能力。
type probeModel struct {
	ID         string `json:"id"`
	Capability string `json:"capability"` // chat | image | video | embedding，空表示未识别
	Hint       string `json:"hint,omitempty"`
	// ContextLength 是从上游模型列表里读到的上下文窗口，读不到时为 0。
	ContextLength int `json:"context_length,omitempty"`
	// InputModalities / OutputModalities 是推断出的输入与输出模态。
	InputModalities  []string `json:"input_modalities,omitempty"`
	OutputModalities []string `json:"output_modalities,omitempty"`
	// Free 表示该上游模型是否免费（每日限量或永久免费）。
	Free bool `json:"free,omitempty"`
	// DailyLimit 是每日免费请求上限；0 表示不限或上游未披露。
	DailyLimit int `json:"daily_limit,omitempty"`
	// FreeReason 说明为什么判定为免费（":free 后缀" / "pricing=0"）。
	FreeReason string `json:"free_reason,omitempty"`
}

// contextLengthKeys 是上游模型列表里可能出现的上下文长度字段。
// 顺序上把「明确的上下文窗口」排在「输出上限」之前。
var contextLengthKeys = []string{
	"context_length", "context_window", "max_context_length", "context_size",
	"max_input_tokens", "input_token_limit", "inputTokenLimit",
	"max_model_len", "max_tokens",
}

// pickContextLength 从模型元数据里取出上下文长度，兼容 OpenAI 兼容层、
// OpenRouter 与 Gemini 的常见字段命名；取不到时返回 0。
func pickContextLength(obj map[string]any) int {
	for _, key := range contextLengthKeys {
		if n := toPositiveInt(obj[key]); n > 0 {
			return n
		}
	}
	// 部分上游把信息放在嵌套对象里。
	for _, holder := range []string{"top_provider", "model_info", "metadata", "architecture", "limits"} {
		if sub, ok := obj[holder].(map[string]any); ok {
			if n := pickContextLength(sub); n > 0 {
				return n
			}
		}
	}
	return 0
}

// toPositiveInt 把可能是数字或数字字符串的取值转成正整数，无法转换时返回 0。
func toPositiveInt(v any) int {
	switch t := v.(type) {
	case float64:
		if t > 0 {
			return int(t)
		}
	case int:
		if t > 0 {
			return t
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// ---------- 上游模态标注解析 ----------
//
// 探测时尽量读上游模型条目里「官方标注」的输入/输出模态，只有拿不到才按
// 模型名推断。标注会写进模型库并在建模时自动填充，视觉/音频上游不用再手工声明。

// modalityInputKeys 是模型条目里可能出现的「输入模态数组」字段名。
var modalityInputKeys = []string{
	"input_modalities", "supported_input_modalities", "input_types",
}

// modalityHolderKeys 是模态标注可能所在的嵌套容器。
// OpenRouter 把它放在 architecture.input_modalities / architecture.output_modalities。
var modalityHolderKeys = []string{"architecture", "model_info", "top_provider", "metadata"}

// modalityAliases 把上游用的模态别名归一成系统常量；不在白名单里的值丢弃。
var modalityAliases = map[string]string{
	"text": store.ModalityText, "txt": store.ModalityText,
	"image": store.ModalityImage, "image_url": store.ModalityImage, "vision": store.ModalityImage,
	"audio": store.ModalityAudio, "speech": store.ModalityAudio,
	"video": store.ModalityVideo,
	"file":  store.ModalityFile, "pdf": store.ModalityFile, "document": store.ModalityFile,
}

// pickModalities 从上游模型条目里读官方标注的输入/输出模态，兼容三种形态：
//   - 顶层数组字段：input_modalities / supported_input_modalities（部分聚合站）；
//   - 嵌套容器：architecture.input_modalities 等（OpenRouter）；
//   - 老式字符串：modality = "text+image->text"（输入+输入 -> 输出）。
//
// 读不到或值都不可识别时返回 nil，调用方回退按名字推断。
func pickModalities(obj map[string]any) (in, out []string) {
	for _, key := range modalityInputKeys {
		if v := normalizeModalities(obj[key]); len(v) > 0 {
			in = v
			break
		}
	}
	for _, key := range []string{"output_modalities", "supported_output_modalities", "output_types"} {
		if v := normalizeModalities(obj[key]); len(v) > 0 {
			out = v
			break
		}
	}
	if m, ok := obj["modality"].(string); ok {
		in2, out2 := parseModalityString(m)
		if len(in) == 0 {
			in = in2
		}
		if len(out) == 0 {
			out = out2
		}
	}
	for _, holder := range modalityHolderKeys {
		sub, ok := obj[holder].(map[string]any)
		if !ok {
			continue
		}
		subIn, subOut := pickModalities(sub)
		if len(in) == 0 {
			in = subIn
		}
		if len(out) == 0 {
			out = subOut
		}
		if len(in) > 0 && len(out) > 0 {
			break
		}
	}
	return in, out
}

// parseModalityString 解析 OpenRouter 老式 modality 字符串，如 "text+image->text"。
func parseModalityString(s string) (in, out []string) {
	s = strings.ToLower(strings.TrimSpace(s))
	inPart, outPart := s, ""
	if arrow := strings.Index(s, "->"); arrow >= 0 {
		inPart, outPart = s[:arrow], s[arrow+2:]
	}
	split := func(part string) []string {
		return normalizeModalityNames(strings.FieldsFunc(part, func(r rune) bool {
			return r == '+' || r == ',' || r == '-' || r == '>'
		}))
	}
	in, out = split(inPart), split(outPart)
	return in, out
}

// normalizeModalityNames 把一批模态名归一成系统常量；非法值丢弃、未知模态忽略。
func normalizeModalityNames(names []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range names {
		m, ok := modalityAliases[strings.ToLower(strings.TrimSpace(s))]
		if !ok || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

// normalizeModalities 把上游的模态数组归一成系统常量；非法值丢弃、未知模态忽略。
func normalizeModalities(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(arr))
	for _, it := range arr {
		if s, ok := it.(string); ok {
			names = append(names, s)
		}
	}
	return normalizeModalityNames(names)
}

// probeResult 是单个入口地址的连通性探测结果。
type probeResult struct {
	URL     string       `json:"url"`
	OK      bool         `json:"ok"`
	Status  int          `json:"status"`
	Latency int64        `json:"latency_ms"`
	Detail  string       `json:"detail"`
	Models  []probeModel `json:"models,omitempty"`
}

// probeUpstream 探测某个入口地址是否连通。
// 返回值必须命名，否则 defer 里写回的延迟只会改到局部副本上，
// 调用方拿到的永远是 0——这个坑在巡检功能上线时才暴露出来。
func probeUpstream(ctx context.Context, client *http.Client, kind, baseURL, key string, noVersionPath bool) (out probeResult) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base != "" && !strings.HasPrefix(base, "http") {
		base = "https://" + base
	}
	out = probeResult{URL: baseURL}
	start := time.Now()
	defer func() { out.Latency = time.Since(start).Milliseconds() }()

	var method, url string
	headers := map[string]string{}
	switch kind {
	case store.KindGemini:
		url = base + "/models"
		method = http.MethodGet
		if key != "" {
			headers["x-goog-api-key"] = key
		}
	case store.KindAnthropic:
		url = base + "/models"
		method = http.MethodGet
		if key != "" {
			headers["x-api-key"] = key
		}
		headers["anthropic-version"] = "2023-06-01"
	case store.KindWorkBuddy:
		// WorkBuddy 官方：模型目录不在 <base>/v1/models，而在企业端点；
		// 令牌也不在 APIKeys 里（存在渠道 Meta），所以这条分支拿不到令牌就放弃。
		// 探测 WorkBuddy 渠道请走 probeProviderUpstream——它能从 Meta 取到令牌与 realm。
		out.Detail = "WorkBuddy 渠道请用渠道级探测（令牌在渠道元数据里）"
		return out
	default:
		// 已带版本段的端点（如智谱的 /api/paas/v4）不再补 /v1；
		// 标记 no_version_path 的端点（如 GitHub Models）接口挂在根路径，也不补。
		url = strings.TrimRight(base, "/")
		if !noVersionPath && !relay.HasVersionPath(url) {
			url += "/v1"
		}
		url += "/models"
		method = http.MethodGet
		if key != "" {
			headers["Authorization"] = "Bearer " + key
		}
	}
	if base == "" {
		out.Detail = "未填写入口地址"
		return out
	}
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		out.Detail = err.Error()
		return out
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		out.Detail = "连接失败：" + err.Error()
		return out
	}
	defer resp.Body.Close()
	out.Status = resp.StatusCode
	// 64KB 会把 OpenRouter（460+ 模型，约 1MB）这类大目录拦腰截断，
	// JSON unmarshal 失败后一个模型都解析不出来，这里放宽到 8MB。
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		out.OK = true
		out.Detail = "连通正常"
		var parsed map[string]any
		if json.Unmarshal(body, &parsed) == nil {
			out.Models = extractModels(parsed, kind)
		}
		if len(out.Models) > 0 {
			out.Detail = fmt.Sprintf("连通正常，发现 %d 个可用模型", len(out.Models))
		}
	} else {
		out.Detail = fmt.Sprintf("HTTP %d：%s", resp.StatusCode, truncateStr(string(body), 300))
	}
	return out
}

// extractModels 兼容 OpenAI / Gemini / Anthropic 的模型列表结构，
// 并对每个模型推断能力，便于面板一键导入为对外模型。
func extractModels(raw map[string]any, kind string) []probeModel {
	out := []probeModel{}
	seen := map[string]bool{}
	push := func(v any) {
		obj, ok := v.(map[string]any)
		if !ok {
			return
		}
		id := ""
		if s, ok := obj["id"].(string); ok {
			id = s
		} else if s, ok := obj["name"].(string); ok {
			id = strings.TrimPrefix(s, "models/")
		}
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		capability, hint := inferCapability(id, obj, kind)
		inputs, outputs := store.GuessModalities(id, capability)
		// 上游条目自带官方模态标注（OpenRouter 的 architecture 等）时优先用真实值，
		// 没有标注才按名字推断。探测值会写进模型库，建模时自动带上。
		if realIn, realOut := pickModalities(obj); len(realIn) > 0 {
			inputs = realIn
			if len(realOut) > 0 {
				outputs = realOut
			}
		}
		free, daily, reason := detectFreeModel(id, obj)
		out = append(out, probeModel{
			ID: id, Capability: capability, Hint: hint,
			ContextLength:    pickContextLength(obj),
			InputModalities:  inputs,
			OutputModalities: outputs,
			Free:             free,
			DailyLimit:       daily,
			FreeReason:       reason,
		})
	}
	switch data := raw["data"].(type) {
	case []any:
		for _, it := range data {
			push(it)
		}
	case map[string]any:
		if arr, ok := data["models"].([]any); ok {
			for _, it := range arr {
				push(it)
			}
		}
	}
	if arr, ok := raw["models"].([]any); ok {
		for _, it := range arr {
			push(it)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// detectFreeModel 判断上游模型是否免费，并返回每日限制与判定依据。
// 规则（命中任一条即判免费）：
//  1. 模型名以 ":free" 结尾（OpenRouter 约定，每日 200 次免费）；
//  2. 上游模型条目带 pricing，且 prompt 与 completion 价格均为 0。
//
// 注意：判定基于「上游模型列表里公开的元信息」，是信息性的——
// 中继本身并不强制上游的每日上限，调用方若要建立免费对外模型，
// 应自行在对外密钥上配 DailyQuota。
func detectFreeModel(id string, obj map[string]any) (free bool, daily int, reason string) {
	if strings.HasSuffix(strings.ToLower(id), ":free") {
		return true, 200, "模型名以 :free 结尾（OpenRouter 约定，每日 200 次免费）"
	}
	if p, ok := obj["pricing"].(map[string]any); ok {
		if isZeroPrice(p["prompt"]) && isZeroPrice(p["completion"]) {
			return true, 0, "上游 pricing.prompt/completion 均为 0（免费）"
		}
	}
	return false, 0, ""
}

// isZeroPrice 判断上游给出的价格是否为 0（兼容字符串 "0" / "0.0" / "0.0000" 与数字 0）。
func isZeroPrice(v any) bool {
	switch t := v.(type) {
	case string:
		f := strings.TrimSpace(t)
		if f == "" {
			return false
		}
		// 去掉尾随的 0（"0.0000" -> "0."），便于统一判定为 0。
		for strings.HasSuffix(f, "0") && len(f) > 1 {
			f = f[:len(f)-1]
		}
		return f == "0" || f == "0."
	case float64:
		return t == 0
	case int:
		return t == 0
	}
	return false
}

// capabilityRules 按名称特征推断模型能力，顺序即优先级。
var capabilityRules = []struct {
	capability string
	keywords   []string
	hint       string
}{
	{store.CapEmbedding,
		[]string{"embed", "bge-", "gte-", "m3e", "jina-embeddings", "text-embedding"},
		"名称含向量化关键词"},
	{store.CapVideo,
		[]string{"veo", "sora", "kling", "wan2", "wanx", "runway", "pika", "hailuo", "luma", "cogvideo", "seedance", "vidu", "mochi", "video"},
		"名称含视频关键词"},
	{store.CapImage,
		[]string{"dall-e", "dalle", "gpt-image", "imagen", "flux", "stable-diffusion", "sdxl", "sd3", "kolors", "seedream", "midjourney", "mj-", "banana", "image", "draw"},
		"名称含图片关键词"},
}

// unsupportedModelKeywords 命中的模型不属于四类能力，导入时默认不勾选。
var unsupportedModelKeywords = []string{
	"whisper", "tts", "audio", "speech", "moderation", "rerank", "transcribe",
}

// inferCapability 推断上游模型的能力：优先采信上游声明的字段，其次按名称特征判断。
func inferCapability(id string, obj map[string]any, kind string) (string, string) {
	if capability, hint := explicitCapability(obj); capability != "" {
		return capability, hint
	}
	lower := strings.ToLower(id)
	for _, kw := range unsupportedModelKeywords {
		if strings.Contains(lower, kw) {
			return "", "非对话/图片/视频/向量类模型"
		}
	}
	for _, rule := range capabilityRules {
		for _, kw := range rule.keywords {
			if strings.Contains(lower, kw) {
				return rule.capability, rule.hint
			}
		}
	}
	if kind == store.KindAnthropic {
		return store.CapChat, "Anthropic 模型默认按对话处理"
	}
	return store.CapChat, "未识别到特征，默认按对话处理"
}

// explicitCapability 读取上游返回里可能存在的显式能力标记。
func explicitCapability(obj map[string]any) (string, string) {
	for _, key := range []string{"capability", "type", "model_type", "modelType"} {
		raw, ok := obj[key].(string)
		if !ok {
			continue
		}
		if capability := normalizeCapability(raw); capability != "" {
			return capability, "上游声明 " + key + "=" + raw
		}
	}
	// Gemini 用 supportedGenerationMethods 描述可用方法。
	if methods, ok := obj["supportedGenerationMethods"].([]any); ok {
		for _, mv := range methods {
			method, _ := mv.(string)
			switch {
			case strings.Contains(method, "embedContent"),
				strings.Contains(method, "embedText"),
				strings.Contains(method, "batchEmbed"):
				return store.CapEmbedding, "上游声明 methods 含 " + method
			case strings.Contains(method, "predictLongRunning"),
				strings.Contains(method, "generateVideos"):
				return store.CapVideo, "上游声明 methods 含 " + method
			case strings.Contains(method, "generateContent"):
				return store.CapChat, "上游声明 methods 含 " + method
			}
		}
	}
	return "", ""
}

func normalizeCapability(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "chat", "text", "completion", "llm", "text-generation":
		return store.CapChat
	case "image", "images", "text-to-image", "image-generation":
		return store.CapImage
	case "video", "videos", "text-to-video", "video-generation":
		return store.CapVideo
	case "embedding", "embeddings", "embed":
		return store.CapEmbedding
	}
	return ""
}

// ---------- 模型 ----------

// modelView 在模型行上附加「当前是否可用」标记（是否有可用渠道兜底）。
type modelView struct {
	store.Model
	Usable bool `json:"usable"`
}

// handleModelList 返回模型列表。
// 默认只返回可用模型（至少绑定一个可用渠道），把调不通的挡在列表外；
// ?all=1 返回全量并给每行附带 usable 字段，供模型页做「可用/不可用」筛选与管理。
func (s *Server) handleModelList(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListModels()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	// 思考能力是运行时按「渠道类型 + 上游模型名 + 面板覆盖」算出来的，不落库。
	for i := range list {
		if spec := relay.ReasoningOf(list[i]); spec.Supported {
			list[i].Reasoning = spec
		}
	}
	if r.URL.Query().Get("all") == "1" {
		flags := s.modelUsableFlags(list)
		out := make([]modelView, len(list))
		for i, m := range list {
			out[i] = modelView{Model: m, Usable: flags[i]}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	writeJSON(w, http.StatusOK, s.filterUsableModels(list))
}

// handleModelTestUpstream 指定上游测试：对模型绑定的某个渠道发起一次最小
// chat 调用（ping + max_tokens=8），跳过调度/熔断/画像，用于逐上游排查连通性。
func (s *Server) handleModelTestUpstream(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID         int64 `json:"id"`
		ProviderID int64 `json:"provider_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请求体不是合法 JSON："+err.Error())
		return
	}
	if body.ID <= 0 || body.ProviderID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "缺少模型 ID 或上游渠道 ID")
		return
	}
	m, err := s.st.GetModel(body.ID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	ps, err := s.st.ListProviders()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	start := time.Now()
	out, p, err := s.eng.ChatTarget(r.Context(), m, ps, body.ProviderID, &relay.ChatInput{
		Model:    m.Name,
		Messages: []relay.ChatMessage{{Role: "user", Content: "ping"}},
		Options:  map[string]any{"max_tokens": 8},
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"provider": p.Name,
		"upstream": out.UpstreamName,
		"ms":       time.Since(start).Milliseconds(),
	})
}

func (s *Server) handleModelSave(w http.ResponseWriter, r *http.Request) {
	var m store.Model
	if err := decodeBody(r, &m); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	if id := pathID(r); id > 0 {
		m.ID = id
	}
	saved, err := s.st.SaveModel(m)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleModelDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteModel(pathID(r)); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 对外秘钥 ----------

// handleUpstreamStats 返回上游健康画像：以引擎内存实时值为主（含启动时载入的
// 历史基线 + 本次进程的增量），库里多余的条目兜底，重启不丢、面板看实时。
//
// 渠道名与渠道类型统一在这里补齐：内存里刚产生的条目还没有落盘，
// 库里那条 JOIN 出来的名字也不一定是最新的（渠道可能改过名）。
// WorkBuddy 渠道没有 API 密钥，只有元数据里的令牌——补上 kind 之后
// 面板才认得出「这条上游属于 WorkBuddy 官方渠道」而不是显示成一串 #id。
func (s *Server) handleUpstreamStats(w http.ResponseWriter, r *http.Request) {
	rows, err := s.upstreamStatRows()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

// upstreamStatRows 组装上游画像（面板与 agent 共用同一份口径）：
// 引擎内存实时值优先，库里尚未落盘的条目补齐，渠道名/类型统一由渠道表回填。
func (s *Server) upstreamStatRows() ([]map[string]any, error) {
	list, err := s.st.ListUpstreamStats()
	if err != nil {
		return nil, err
	}
	// 渠道索引：id → 名称 / 类型。
	providers, _ := s.st.ListProviders()
	byID := make(map[int64]store.Provider, len(providers))
	for _, p := range providers {
		byID[p.ID] = p
	}
	fill := func(pid int64, name, kind string) (string, string) {
		if p, ok := byID[pid]; ok {
			if p.Name != "" {
				name = p.Name
			}
			kind = p.Kind
		}
		if kind == "" {
			kind = store.KindOpenAI
		}
		return name, kind
	}

	mem := s.eng.StatsSnapshot()
	out := make([]map[string]any, 0, len(list))
	seen := map[string]bool{}
	for _, st := range list {
		key := fmt.Sprintf("%d::%s", st.ProviderID, st.UpstreamName)
		if v, ok := mem[key]; ok {
			st.OKCount, st.FailCount, st.ConsecFails = v.OKCount, v.FailCount, v.ConsecFails
			st.AvgLatencyMS = v.AvgLatencyMS
			st.LastOKAt, st.LastFailAt, st.LastError = v.LastOKAt, v.LastFailAt, v.LastError
		}
		seen[key] = true
		pname, kind := fill(st.ProviderID, st.ProviderName, "")
		st.ProviderName = pname
		row := statToMap(st)
		row["provider_kind"] = kind
		out = append(out, row)
	}
	// 内存里有、库里还没有（尚未落盘）的条目也补上。
	for key, v := range mem {
		if seen[key] {
			continue
		}
		pid := int64(0)
		var name string
		fmt.Sscanf(key, "%d::%s", &pid, &name)
		if pid <= 0 || name == "" {
			continue
		}
		pname, pkind := fill(pid, "", "")
		out = append(out, map[string]any{
			"provider_id": pid, "provider_name": pname, "provider_kind": pkind,
			"upstream_name": name,
			"ok_count":      v.OKCount, "fail_count": v.FailCount, "consec_fails": v.ConsecFails,
			"avg_latency_ms": v.AvgLatencyMS, "last_ok_at": v.LastOKAt,
			"last_fail_at": v.LastFailAt, "last_error": v.LastError,
		})
	}
	return out, nil
}

func statToMap(st store.UpstreamStat) map[string]any {
	return map[string]any{
		"provider_id": st.ProviderID, "provider_name": st.ProviderName, "upstream_name": st.UpstreamName,
		"ok_count": st.OKCount, "fail_count": st.FailCount, "consec_fails": st.ConsecFails,
		"avg_latency_ms": st.AvgLatencyMS, "success_rate": st.SuccessRate(),
		"last_ok_at": st.LastOKAt, "last_fail_at": st.LastFailAt, "last_error": st.LastError,
		"updated_at": st.UpdatedAt,
	}
}

func (s *Server) handleKeyList(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListAPIKeys()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleKeySave(w http.ResponseWriter, r *http.Request) {
	var k store.APIKey
	if err := decodeBody(r, &k); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	if id := pathID(r); id > 0 {
		k.ID = id
		if existing, err := s.st.FindAPIKeyByID(id); err == nil {
			k.Key = existing.Key
		}
	}
	saved, err := s.st.SaveAPIKey(k)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleKeyDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteAPIKey(pathID(r)); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 技能 ----------

func (s *Server) handleSkillList(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListSkills()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleSkillSave(w http.ResponseWriter, r *http.Request) {
	var sk store.Skill
	if err := decodeBody(r, &sk); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	if id := pathID(r); id > 0 {
		sk.ID = id
	}
	saved, err := s.st.SaveSkill(sk)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleSkillDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteSkill(pathID(r)); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 视频任务 ----------

func (s *Server) handleTaskList(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		fmt.Sscanf(v, "%d", &limit)
	}
	list, err := s.st.ListVideoTasks(limit)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, t := range list {
		out = append(out, s.taskResponse(t))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleTaskDelete 删除本地任务记录（面板用于取消任务）。
func (s *Server) handleTaskDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	task, err := s.st.GetVideoTaskByTaskID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "invalid_request_error", "视频任务不存在："+id)
		return
	}
	if err := s.st.DeleteVideoTask(task.ID); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 日志 ----------

func (s *Server) handleLogList(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		fmt.Sscanf(v, "%d", &limit)
	}
	// before = 上一页最后一条的 id，实现「加载更多」游标分页。
	var before int64
	fmt.Sscanf(r.URL.Query().Get("before"), "%d", &before)
	// 结构化筛选：key/model 精确匹配，exclude_keys 是日志页「屏蔽密钥」名单
	//（逗号分隔，在前端过滤会破坏游标分页的每页条数）。
	f := store.UsageLogFilter{
		KeyName: strings.TrimSpace(r.URL.Query().Get("key")),
		Model:   strings.TrimSpace(r.URL.Query().Get("model")),
	}
	if v := strings.TrimSpace(r.URL.Query().Get("exclude_keys")); v != "" {
		for _, k := range strings.Split(v, ",") {
			if k = strings.TrimSpace(k); k != "" {
				f.ExcludeKeys = append(f.ExcludeKeys, k)
			}
		}
	}
	list, err := s.st.ListUsageLogs(limit, before, r.URL.Query().Get("capability"), r.URL.Query().Get("q"), f)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleLogClear(w http.ResponseWriter, r *http.Request) {
	if err := s.st.ClearUsageLogs(); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleLogDetail 单条日志的完整正文（列表只带 600 字符预览，详情页按需取全量）。
func (s *Server) handleLogDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "无效的日志 id")
		return
	}
	l, err := s.st.GetUsageLog(id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

// ---------- 设置 ----------

// normalizePublicURL 规范化对外链接：去空白与尾部斜杠；没有 scheme 时补 https://。
// 穿透地址（frp / Cloudflare Tunnel 等）通常是 https，明文 http 需显式带上。
func normalizePublicURL(raw string) string {
	u := strings.TrimSpace(raw)
	u = strings.TrimRight(u, "/")
	if u != "" && !strings.Contains(u, "://") {
		u = "https://" + u
	}
	return u
}

// handlePublicURLCheck 校验「穿透后的对外链接」是否真的可达：服务端直接请求
// {url}/healthz 并回传状态码与耗时，用户配完穿透点一下就知道通没通。
// url 为空时用已保存的 public_url；请求体可选 {"url": "..."} 便于保存前先测。
func (s *Server) handlePublicURLCheck(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		URL string `json:"url"`
	}
	if err := decodeBody(r, &payload); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	raw := strings.TrimSpace(payload.URL)
	if raw == "" {
		raw = s.options().PublicURL
	}
	u := normalizePublicURL(raw)
	if u == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "请先填写对外链接")
		return
	}

	client := &http.Client{Timeout: 10 * time.Second, Transport: relay.PooledTransport()}
	start := time.Now()
	resp, err := client.Get(u + "/healthz")
	latency := time.Since(start).Milliseconds()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "url": u, "latency_ms": latency,
			"error": fmt.Sprintf("连接失败：%v（穿透未生效、端口没映射或证书不可信）", err),
		})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	ok := resp.StatusCode == http.StatusOK && strings.Contains(string(body), `"ok"`)
	result := map[string]any{
		"ok": ok, "url": u, "status": resp.StatusCode, "latency_ms": latency,
	}
	if !ok {
		result["error"] = fmt.Sprintf("能连上但响应异常（HTTP %d），确认地址指向的是本服务", resp.StatusCode)
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	settings, err := s.st.AllSettings()
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	// 密码哈希绝不下发，只告诉前端「是否已设」。
	delete(settings, SettingAdminPassword)
	delete(settings, SettingAdminSalt)
	settings["admin_password_set"] = boolStr(s.adminGateEnabled())
	writeJSON(w, http.StatusOK, settings)
}

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return ""
}

func (s *Server) handleSettingsSave(w http.ResponseWriter, r *http.Request) {
	var payload map[string]string
	if err := decodeBody(r, &payload); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request_error", "参数解析失败："+err.Error())
		return
	}
	// 管理员密码是特殊项：要哈希后单独落库，且不出现在普通设置 kv 里。
	if pw, has := payload["admin_password"]; has {
		if err := s.setAdminPassword(pw); err != nil {
			writeStoreErr(w, err)
			return
		}
		delete(payload, "admin_password")
	}
	if v := payload["admin_password_clear"]; v == "1" || v == "on" {
		if err := s.setAdminPassword(""); err != nil {
			writeStoreErr(w, err)
			return
		}
		delete(payload, "admin_password_clear")
	}
	for k, v := range payload {
		if err := s.st.SetSetting(k, v); err != nil {
			writeStoreErr(w, err)
			return
		}
	}
	// 让运行参数立即生效，无需重启服务。
	s.reloadOptions()
	// 再平衡的模式与阈值也来自设置，保存后立即刷新，
	// 否则用户改了模式要等下一轮巡检才会生效。
	s.refreshBalance()
	// 飞书长连接按最新设置同步（配置变了会自动关旧起新）。
	s.FeishuSyncWSClient()
	settings, _ := s.st.AllSettings()
	delete(settings, SettingAdminPassword)
	delete(settings, SettingAdminSalt)
	settings["admin_password_set"] = boolStr(s.adminGateEnabled())
	writeJSON(w, http.StatusOK, settings)
}

// ---------- 静态资源 ----------

func (s *Server) staticHandler() http.Handler {
	fileServer := http.FileServer(http.FS(s.static))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /v1/ 是客户端接口、/api/ 是面板接口、/open/ 是开放 API：
		// 这三族没命中路由就是拼错了，直接 404。
		// 尤其不能落到下面的 SPA 回落——那会返回一个 index.html，
		// 让调用方以为「接口通了但返回了 HTML」。
		for _, prefix := range []string{"/v1/", "/api/", "/open/"} {
			if strings.HasPrefix(r.URL.Path, prefix) {
				writeErr(w, http.StatusNotFound, "invalid_request_error", "接口不存在："+r.URL.Path)
				return
			}
		}
		// 版本段拼错/多拼的地址（如 /openai/v1/chat/completions、/v1/chat/completions/v1、
		// 漏了前导斜杠的 v1/chat/completions）同样按接口未命中处理：
		// 落到 SPA 回落会返回一个 HTML 200，调用方会以为「接口通了但返回了 HTML」，更难排查。
		if strings.Contains(r.URL.Path, "/v1/") || strings.HasSuffix(r.URL.Path, "/v1") {
			writeErr(w, http.StatusNotFound, "invalid_request_error",
				"接口不存在："+r.URL.Path+"（中转站的完整接口形如 /v1/chat/completions）")
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}
		// Vite 的 assets/ 产物文件名带内容 hash，可以放心缓存一年；
		// 其余（index.html 与 SPA 路由回落）标记 no-cache，
		// 保证发版后浏览器立刻拿到新 HTML，再由它引用新 hash 资源。
		if strings.HasPrefix(path, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		if _, err := s.static.Open(path); err != nil {
			// 前端为单页应用，未命中的路径统一回落到 index.html
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		fileServer.ServeHTTP(w, r)
	})
}

// videoPresets 提供常见视频上游的模板预设，方便一把导入。
func videoPresets() []map[string]any {
	zhipuSubmit, zhipuQuery := store.ZhipuVideoSpecs()
	return []map[string]any{
		{
			"name": "智谱 CogVideoX",
			"description": "创建走 /videos/generations，查询走 /async-result/{id}；" +
				"查询响应不含状态字段，由是否产出 video_result[0].url 判定完成。",
			"capability":  store.CapVideo,
			"video":       zhipuSubmit,
			"video_query": zhipuQuery,
		},
		{
			"name": "Agnes Video 2.5 Flash",
			"description": "创建走 /v1/videos，查询走根路径 /agnesapi；支持 text / keyframe / reference " +
				"三种模式，size 固定 720P，秒数为字符串。",
			"capability": store.CapVideo,
			"video": store.TemplateSpec{
				Method: "POST", Path: "/videos",
				// 空参数一律不下发：text 模式不允许出现图片/音频字段，传空会被判错。
				OmitEmpty: true,
				Body: map[string]any{
					"model":        "{{upstream_model}}",
					"prompt":       "{{prompt}}",
					"mode":         "{{mode}}",
					"seconds":      "{{duration_text}}",
					"size":         "720P",
					"aspect_ratio": "{{aspect_ratio}}",
					"first_frame":  "{{first_frame}}",
					"last_frame":   "{{last_frame}}",
					"images":       "{{images}}",
					"audios":       "{{audios}}",
				},
				Response: store.ResponseMap{
					TaskID: "video_id", Status: "status", Progress: "progress", VideoURL: "url",
				},
			},
			"video_query": store.TemplateSpec{
				Method: "GET", Path: "{{base_root}}/agnesapi",
				Query: map[string]string{
					"video_id":   "{{task_id}}",
					"model_name": "{{upstream_model}}",
				},
				Response: store.ResponseMap{
					TaskID: "id", Status: "status", Progress: "progress",
					VideoURL: "url", Error: "error",
				},
			},
		},
		{
			"name":        "通用任务式（提交返回 task_id）",
			"description": "适用于「POST 提交返回任务 ID，再 GET 查询」的绝大多数视频接口。",
			"capability":  store.CapVideo,
			"video": store.TemplateSpec{
				Method: "POST", Path: "/videos/generations",
				Body: map[string]any{"model": "{{upstream_model}}", "prompt": "{{prompt}}",
					"image": "{{image_url}}", "duration": "{{duration}}"},
				Response: store.ResponseMap{TaskID: "data.task_id", Status: "data.status",
					VideoURL: "data.video_url", Error: "message"},
			},
			"video_query": store.TemplateSpec{
				Method: "GET", Path: "/videos/generations/{{task_id}}",
				Response: store.ResponseMap{Status: "data.status", Progress: "data.progress",
					VideoURL: "data.video_url", Error: "message",
					StatusMap: map[string]string{"processing": "running", "done": "succeeded"}},
			},
		},
		{
			"name":        "OpenAI 风格视频接口（/v1/videos）",
			"description": "对齐 OpenAI 视频生成写法的上游：POST 建任务，GET /v1/videos/{id} 查询。",
			"capability":  store.CapVideo,
			"video": store.TemplateSpec{
				Method: "POST", Path: "/videos",
				Body:     map[string]any{"model": "{{upstream_model}}", "prompt": "{{prompt}}", "size": "{{size}}"},
				Response: store.ResponseMap{TaskID: "id", Status: "status", VideoURL: "video_url"},
			},
			"video_query": store.TemplateSpec{
				Method: "GET", Path: "/videos/{{task_id}}",
				Response: store.ResponseMap{TaskID: "id", Status: "status", Progress: "progress",
					VideoURL: "video_url"},
			},
		},
		{
			"name":        "同步返回视频地址",
			"description": "上游等待生成完成后直接返回视频链接，无需轮询。",
			"capability":  store.CapVideo,
			"video": store.TemplateSpec{
				Method: "POST", Path: "/generate",
				Body: map[string]any{"model": "{{upstream_model}}", "prompt": "{{prompt}}"},
				Response: store.ResponseMap{VideoURL: "data.video_url", Status: "data.status",
					SuccessValue: "success"},
			},
		},
	}
}

// errUnsupportedKind 用于提示渠道类型配置不当。
var errUnsupportedKind = errors.New("该渠道类型不支持所选能力，请改用「自定义模板」渠道")

// expandAccountCredential 把 kind=account 渠道里形如 {"ak":"…","sk":"…"} 的凭据
// 展开成 Meta 字段；单值凭据保持原样（当 token 用）。
func expandAccountCredential(p *store.Provider) {
	if p.Kind != store.KindAccount || len(p.APIKeys) != 1 {
		return
	}
	raw := strings.TrimSpace(p.APIKeys[0])
	if !strings.HasPrefix(raw, "{") {
		return
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return
	}
	if p.Meta == nil {
		p.Meta = map[string]string{}
	}
	// 键名与 relay.accountFromProvider 的读取约定一致。
	aliases := map[string]string{
		"token": "access_token", "access_token": "access_token",
		"refresh_token": "refresh_token", "cookie": "cookie",
		"ak": "ak", "sk": "sk", "st": "st", "pid": "pid", "project_id": "pid",
		"app_key": "app_key", "appkey": "app_key", "app_secret": "app_secret", "appsecret": "app_secret",
		"gateway": "gateway", "client_id": "client_id", "cid": "client_id", "jwk": "jwk",
		"org_code": "org_code", "orgcode": "org_code",
		"machine_id": "machine_id", "machineid": "machine_id",
		"device_id": "device_id", "deviceid": "device_id",
		"enterprise_id": "enterprise_id", "user_id": "user_id",
	}
	for k, v := range fields {
		key, ok := aliases[strings.ToLower(k)]
		if !ok {
			continue
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			p.Meta[key] = strings.TrimSpace(s)
		}
	}
	// 令牌已进 Meta，APIKeys 留空避免重复/混淆。
	p.APIKeys = nil
}
