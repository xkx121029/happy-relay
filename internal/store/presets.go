package store

import "strconv"

// ---------- 内置免费模型预设 ----------

// SettingBuiltinSeeded 记录内置免费渠道与模型是否已写入数据库。
// 用户删掉内置模型后不会又被塞回来，因为标记与渠道 / 模型本身的存亡无关。
const SettingBuiltinSeeded = "builtin_seeded"

// BuiltinSeedVersion 是内置预设的版本号。新增平台后把它 +1，
// 已部署的实例会在下次启动时补种新增的内置渠道；
// 已存在的同名渠道不会被覆盖，用户删掉的也不会被复活。
//
// v4：只保留「永久免费（无需充值）」的平台；播种不再直接创建模型——
// 模型只在渠道配置完成且连通测试通过后，由面板「配置向导」写入。
const BuiltinSeedVersion = 4

// SettingBuiltinProviderID 记录内置渠道的 ID，供面板首次进入时定位引导目标。
const SettingBuiltinProviderID = "builtin_provider_id"

// ModelPreset 是一个开箱即用的模型预设：
// 只要选好渠道，其余参数（上游模型名、能力、模态、上下文、视频模板）都会自动填好。
type ModelPreset struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ProviderKind string `json:"provider_kind"` // 需要绑定哪种渠道类型
	ProviderName string `json:"provider_name"` // 建议的渠道名
	UpstreamName string `json:"upstream_name"`
	Capability   string `json:"capability"`
	// ContextLength 是官方公布的上下文窗口，会写入模型配置。
	ContextLength    int      `json:"context_length,omitempty"`
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
	Free             bool     `json:"free"`
	Description      string   `json:"description"`
	// DefaultParams 是建议写入模型「默认参数」的内容。
	DefaultParams map[string]any `json:"default_params,omitempty"`
	// Video 为真时表示该预设需要一并写入内置的视频提交 / 查询模板。
	Video bool `json:"video,omitempty"`

	// ---------- 渠道落点（同一平台的所有预设共用） ----------

	// ProviderBaseURL 是该平台的内置入口地址。国内主流大模型平台
	// （硅基流动、魔搭、百炼、千帆、火山方舟、讯飞星火 …）协议都是 OpenAI 兼容，
	// 差异只在 base_url 与模型名，因此统一用 KindOpenAI 承载，
	// 由预设把入口地址带进去，避免为每个平台新增一种渠道类型。
	ProviderBaseURL string `json:"provider_base_url,omitempty"`
	// SignupURL 是申请该平台 API Key 的地址，供面板直接给出跳转链接。
	SignupURL string `json:"signup_url,omitempty"`
	// ProviderNote 是该平台的开通前置条件提示（实名认证、绑阿里云账号等）。
	ProviderNote string `json:"provider_note,omitempty"`
	// NoVersionPath 为真时，该平台接口直接挂在根路径下（如 GitHub Models），
	// 不再按 OpenAI 兼容协议自动补 /v1，否则会被拼成 404。
	NoVersionPath bool `json:"no_version_path,omitempty"`
	// RealnameRequired 为真表示开通该平台需要实名认证（大陆平台普遍要求）。
	// 面板据此把平台分成「无需实名」与「需实名」两类，供用户按需选择。
	RealnameRequired bool `json:"realname_required,omitempty"`
}

// Model 把预设转成绑定到指定渠道的对外模型。
// 面板的一键导入与首次启动的内置播种共用这份转换，避免两处参数走偏。
func (p ModelPreset) Model(providerID int64) Model {
	cfg := ModelConfig{ContextLength: p.ContextLength}
	if len(p.DefaultParams) > 0 {
		cfg.Defaults = p.DefaultParams
	}
	if p.Video {
		submit, query := ZhipuVideoSpecs()
		cfg.Video, cfg.VideoQuery = &submit, &query
	}
	return Model{
		Name:         p.Name,
		UpstreamName: p.UpstreamName,
		Capability:   p.Capability,
		Inputs: []ModelInput{{
			ProviderID:       providerID,
			UpstreamName:     p.UpstreamName,
			InputModalities:  p.InputModalities,
			OutputModalities: p.OutputModalities,
		}},
		Config:  cfg,
		Enabled: true,
		Remark:  p.Description,
	}
}

// SignupURL 返回各渠道类型对应的 API Key 申请地址，供面板引导用户去获取。
// 内置平台渠道走 KindOpenAI，申请地址随预设携带（见 ModelPreset.SignupURL）。
func SignupURL(kind string) string {
	switch kind {
	case KindZhipu:
		return "https://open.bigmodel.cn/usercenter/apikeys"
	case KindOpenAI:
		return "https://platform.openai.com/api-keys"
	case KindGemini:
		return "https://aistudio.google.com/app/apikey"
	case KindAnthropic:
		return "https://console.anthropic.com/settings/keys"
	}
	return ""
}

// ---------- 上游平台模板 ----------

// ProviderPreset 描述一个「非标准公开 API」的上游平台：入口地址、必需请求头、
// 凭据形态与建议模型名。面板的「新建渠道」可以直接套用，免去手抄 base_url 与
// 一堆 UA / 客户端标识头。
//
// 这些平台多数来自桌面客户端的公开端点（逆向得到），请求头里的客户端标识是
// 服务端用来判定「这是不是官方客户端」的依据，缺了会被直接拒。令牌写在渠道
// 密钥里，请求头用 {{key}} 引用，轮换密钥时不用改头。
type ProviderPreset struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Kind 对应渠道类型；协议与 OpenAI 一致时用 openai。
	Kind string `json:"kind"`
	// BaseURL 是平台入口；openai 类型会自动补 /v1（除非 NoVersionPath）。
	BaseURL       string            `json:"base_url"`
	Headers       map[string]string `json:"headers,omitempty"`
	NoVersionPath bool              `json:"no_version_path,omitempty"`
	// Credential 说明该平台要填什么凭据（通常不是公开 API Key）。
	Credential string `json:"credential"`
	// ModelsPath 是模型目录的相对路径；留空按协议默认。
	ModelsPath string `json:"models_path,omitempty"`
	// AccountChannel 是 kind=account 时对应的上游标识（internal/account 的渠道 ID）。
	AccountChannel string `json:"account_channel,omitempty"`
	// Models 是建议的模型名示例（真实列表以探测结果为准）。
	Models []string `json:"models,omitempty"`
	// Note 是补充说明与已知限制。
	Note string `json:"note,omitempty"`
	// SignupURL 是获取凭据的入口（网页版 / 开放平台控制台）。
	SignupURL string `json:"signup_url,omitempty"`
	// Unsupported 表示当前还接不了（需要请求签名或自定义协议）。
	Unsupported bool `json:"unsupported,omitempty"`
	// UnsupportedReason 说明为什么接不了，面板灰显时展示。
	UnsupportedReason string `json:"unsupported_reason,omitempty"`

	// LoginMode 是站内登录方式：
	//   sms    —— 手机号 + 短信验证码（loomy）
	//   device —— 设备码扫码授权（minimax / qoder）
	//   manual —— 只能在官方客户端获取凭据后粘贴（含 oauth/cookie 类）
	// 空值等价于 manual。
	LoginMode string `json:"login_mode,omitempty"`
	// CredentialFields 是 manual 模式下要粘贴的凭据字段，前端据此渲染表单。
	CredentialFields []PresetCredentialField `json:"credential_fields,omitempty"`

	// ---------- magpie 导入的厂商预设专用（2026-12） ----------
	//
	// 以下字段用于承载从 magpie 搬运过来的 71 个标准化上游厂商预设。
	// 它们与上面的「办公客户端逆向」预设（KindAccount）共用 ProviderPreset，
	// 靠 VendorKind 区分来源与分类，前端据此分组展示。

	// VendorKind 是厂商来源分类，仅用于前端分组：
	//   vendor —— 模型官方厂商（Anthropic / OpenAI / DeepSeek …）
	//   relay  —— 聚合中转平台（OpenRouter / Together / SiliconFlow …）
	//   local  —— 本机服务（Ollama / LM Studio …）
	//   remote —— 另一台机器的 magpie
	// 办公客户端类（KindAccount）留空。
	VendorKind string `json:"vendor_kind,omitempty"`
	// Icon 是图标标识（如 claude-color / openai / gemini-color），前端据此渲染厂商标识；
	// 留空时前端回退到名称首字母。
	Icon string `json:"icon,omitempty"`
	// Short 是添加面板用的短名（Name 过长时展示）。
	Short string `json:"short,omitempty"`
	// AnthropicURL 是原生的 Anthropic Messages 端点（该厂商同时支持 Claude 协议时提供）。
	// 面板可据此提示用户「同一 Key 也能走 Claude 协议」。
	AnthropicURL string `json:"anthropic_url,omitempty"`
	// ResponsesURL 是 OpenAI Responses API 端点（若上游支持）。
	ResponsesURL string `json:"responses_url,omitempty"`
	// Website 是厂商官网，区别于 SignupURL（取 Key 页）。
	Website string `json:"website,omitempty"`
	// NoKey 为真表示该上游（通常是本地服务）无需密钥，密钥可选。
	NoKey bool `json:"no_key,omitempty"`
}

// PresetCredentialField 是手动粘贴型渠道的一个凭据输入项。
type PresetCredentialField struct {
	Key         string `json:"key"`                   // Meta 键名（小写别名，如 token / cookie / ak）
	Label       string `json:"label"`                 // 表单标签
	Placeholder string `json:"placeholder,omitempty"` // 输入提示
	Secret      bool   `json:"secret,omitempty"`      // 是否掩码显示
	Required    bool   `json:"required,omitempty"`    // 是否必填
}

// autoClawPresetBase 是 AutoGLM 渠道的默认入口（与 relay.AutoClawDefaultBase 一致；
// store 不依赖 relay，所以这里单独声明一份）。
const autoClawPresetBase = "https://autoglm-acceleration-api.zhipuai.cn/autoclaw-proxy/proxy/autoclaw"

// AutoClawDefaultBaseForPreset 供预设引用 AutoGLM 入口。
func AutoClawDefaultBaseForPreset() string { return autoClawPresetBase }

// ProviderPresets 返回内置的上游平台模板。
//
// 数据来源：对 账号类办公客户端的解包分析（E:\account_office_decompiled），
// 其 provider 配置表里记录了各上游的 host / epChat / 必需请求头。
// 提取于 2026-11。上游随时可能改端点或加签名，连不通时以抓包为准。
func ProviderPresets() []ProviderPreset {
	const chromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	presets := []ProviderPreset{
		{
			ID:         "autoclaw",
			Name:       "智谱 AutoGLM",
			Kind:       KindAutoClaw,
			BaseURL:    AutoClawDefaultBaseForPreset(),
			Credential: "手机号 + 短信验证码（在渠道详情里登录，无需填密钥）",
			LoginMode:  "sms",
			Models:     []string{"zai_auto", "zaicoding_glm-5.3", "zai_glm-5.3-flash"},
			Note:       "已内置专属渠道类型：建好后在渠道详情用手机号登录，令牌自动续期，模型点「探测」即可拉取。",
			SignupURL:  "https://autoglm.zhipuai.cn",
		},
		{
			ID:   "dumate",
			Name: "百度 Dumate",
			Kind: KindAccount, AccountChannel: "dumate",
			BaseURL: "https://dumate-svc.baidu.com/gateway/apis",
			Headers: map[string]string{
				"X-Dumate-Client-Type": "web",
				"User-Agent":           chromeUA,
			},
			Credential: "Dumate 网页 Cookie（登录后从浏览器抓取，站点自动换 token）",
			ModelsPath: "https://dumate-svc.baidu.com/gateway/apis/v1/models",
			Models:     []string{"deepseek-v41-flash", "dm-auto-model/text.L0", "dm-auto-model/text.L1"},
			Note:       "登录 dumate.baidu.com 后抓 Cookie 粘贴；站点用 /api/dumate/app/token/get 自动换 token 并续期。",
			SignupURL:  "https://dumate.baidu.com",
			LoginMode:  "browser",
			CredentialFields: []PresetCredentialField{
				{Key: "cookie", Label: "百度 Cookie", Placeholder: "含 BDUSS / STOKEN / hmaccount 的完整 Cookie", Secret: true, Required: true},
			},
		},
		{
			ID:   "raccoon",
			Name: "小浣熊 Raccoon",
			Kind: KindAccount, AccountChannel: "raccoon",
			BaseURL:       "https://xiaohuanxiong.com/api/web/llm/v2",
			NoVersionPath: true,
			Headers: map[string]string{
				"Authorization":      "Bearer {{key}}",
				"X-Client-Platform":  "desktop-windows",
				"X-Raccoon-Language": "zh",
				"User-Agent":         "Raccoon Work/1.0.35 (Windows)",
			},
			Credential: "小浣熊 token + 组织码（客户端登录后抓取）",
			ModelsPath: "https://xiaohuanxiong.com/api/web/llm/v2/model_catalog",
			Models:     []string{"sensenova-6.0-flash"},
			Note:       "登录 xiaohuanxiong.com 后抓 access_token 与 X-Org-Code；站点自动续期。",
			SignupURL:  "https://xiaohuanxiong.com",
			LoginMode:  "browser",
			CredentialFields: []PresetCredentialField{
				{Key: "token", Label: "access_token", Placeholder: "Bearer 后面的 token", Secret: true, Required: true},
				{Key: "org_code", Label: "组织码 X-Org-Code", Placeholder: "客户端请求头里的 X-Org-Code", Required: true},
				{Key: "cookie", Label: "Cookie（可选）", Placeholder: "含 raccoon_refresh_token 的 Cookie，用于自动续期", Secret: true},
			},
		},
		{
			ID:   "minimax",
			Name: "MiniMax Agent",
			Kind: KindAccount, AccountChannel: "minimax",
			BaseURL: "https://agent.minimax.cn/mavis/api/v1/llm/v1",
			Headers: map[string]string{
				"Authorization":     "Bearer {{key}}",
				"anthropic-version": "2023-06-01",
			},
			Credential: "MiniMax 账号授权（设备码扫码，站内一键登录）",
			ModelsPath: "https://agent.minimax.cn/mavis/api/v1/models",
			Models:     []string{"MiniMax-M3", "MiniMax-M3.1-Flash-Preview"},
			Note:       "站内点「一键登录」生成设备码，浏览器授权后自动拿 token 并续期。Anthropic Messages 协议。",
			SignupURL:  "https://account.minimax.cn",
			LoginMode:  "device",
		},
		{
			ID:   "loomy",
			Name: "Loomy 讯飞",
			Kind: KindAccount, AccountChannel: "loomy",
			BaseURL:       "https://loomyad.xunfei.cn/api/v1",
			NoVersionPath: true,
			Headers: map[string]string{
				"token":      "{{key}}",
				"User-Agent": "Loomy|Desktop|Electron|macOS",
			},
			Credential: "讯飞账号手机号 + 短信验证码（站内一键登录）",
			ModelsPath: "https://loomyad.xunfei.cn/api/v1/models",
			Note:       "站内点「一键登录」收短信验证码，自动换取 session 令牌。OpenAI 兼容；鉴权走自定义 token 头。",
			SignupURL:  "https://loomyad.xunfei.cn",
			LoginMode:  "sms",
		},
		{
			ID:   "xfyun",
			Name: "讯飞星辰 AStudio",
			Kind: KindAccount, AccountChannel: "xfyun",
			BaseURL: "https://agent.xfyun.cn/xingchen-studio",
			Headers: map[string]string{
				"Authorization": "Bearer {{key}}",
			},
			Credential: "讯飞星辰 Cookie（手机号登录后抓取）",
			ModelsPath: "https://agent.xfyun.cn/xingchen-studio/bot/models/configs",
			Note:       "登录 agent.xfyun.cn 后抓 Cookie；站点自动从 /bot/models/configs 取 api_key。",
			SignupURL:  "https://agent.xfyun.cn",
			LoginMode:  "browser",
			CredentialFields: []PresetCredentialField{
				{Key: "cookie", Label: "星辰 Cookie", Placeholder: "含 ssoSessionId / account_id 的完整 Cookie", Secret: true, Required: true},
			},
		},
		{
			ID:   "officeace",
			Name: "果办 OfficeAce",
			Kind: KindAccount, AccountChannel: "officeace",
			BaseURL:       "https://agentarts.cn-southwest-2.myhuaweicloud.com",
			NoVersionPath: true,
			Headers: map[string]string{
				// Basic base64(appKey:appSecret)，把整串 base64 填进渠道密钥即可
				"Authorization": "Basic {{key}}",
			},
			Credential: "果办账号授权（内嵌官方页登录，服务端自动换凭据）",
			ModelsPath: "https://agentarts.cn-southwest-2.myhuaweicloud.com/v2/models",
			Note:       "站内点「一键接入」打开华为云授权页，登录后服务端轮询拿 code、用 DPoP 自动换 ak/sk/st 并拉取模型。",
			SignupURL:  "https://www.officeace.com",
			LoginMode:  "device",
			CredentialFields: []PresetCredentialField{
				{Key: "app_key", Label: "AppKey", Required: true},
				{Key: "app_secret", Label: "AppSecret", Secret: true, Required: true},
				{Key: "refresh_token", Label: "refresh_token", Secret: true},
				{Key: "jwk", Label: "DPoP 私钥 JWK（JSON）", Placeholder: `{"kty":"EC","crv":"P-256","x":"...","y":"...","d":"..."}`, Secret: true},
				{Key: "client_id", Label: "client_id（可选）", Placeholder: "默认 pdp5_for_agentarts"},
			},
		},
		{
			ID:   "codearts",
			Name: "华为 CodeArts",
			Kind: KindAccount, AccountChannel: "codearts",
			BaseURL:    "https://snap-access.cn-north-4.myhuaweicloud.com",
			Credential: "华为云 CodeArts 账号授权（内嵌官方页登录，服务端自动换凭据）",
			Note:       "站内点「一键接入」打开华为云授权页，登录后服务端轮询 ticket 自动换 ak/sk/st 并拉取模型。",
			SignupURL:  "https://codearts.huaweicloud.com",
			LoginMode:  "device",
			CredentialFields: []PresetCredentialField{
				{Key: "ak", Label: "AccessKeyId", Required: true},
				{Key: "sk", Label: "SecretAccessKey", Secret: true, Required: true},
				{Key: "st", Label: "SecurityToken", Secret: true},
				{Key: "refresh_token", Label: "refresh_token（用于自动续期）", Secret: true},
				{Key: "jwk", Label: "DPoP 私钥 JWK（JSON）", Placeholder: `{"kty":"EC","crv":"P-256",...}`, Secret: true},
				{Key: "client_id", Label: "client_id（可选）", Placeholder: "默认 codearts-agent"},
			},
		},
		{
			ID:   "qwen_office",
			Name: "千问办公 QwenWork",
			Kind: KindAccount, AccountChannel: "qwen_office",
			BaseURL:    "https://gateway.qwenwork.cn",
			Credential: "千问办公登录态（JWT + Cookie，网页登录后抓取）",
			Note:       "登录 qwenwork.cn 后抓 JWT 与 Cookie；站点用 /user/info 自动续 JWT。COSY 签名由适配器处理。",
			SignupURL:  "https://qwenwork.cn",
			LoginMode:  "browser",
			CredentialFields: []PresetCredentialField{
				{Key: "token", Label: "access_token（JWT）", Placeholder: "eyJ... 三段式 JWT", Secret: true, Required: true},
				{Key: "cookie", Label: "Cookie", Placeholder: "qwenwork.cn 登录后的 Cookie", Secret: true, Required: true},
				{Key: "user_id", Label: "用户 ID（可选）"},
			},
		},
		{
			ID:   "qoder",
			Name: "Qoder 阿里云",
			Kind: KindAccount, AccountChannel: "qoder",
			BaseURL:    "https://gateway.qoder.com.cn",
			Credential: "Qoder 账号授权（设备码扫码，站内一键登录）",
			Note:       "站内点「一键登录」打开授权页，扫码确认后自动拿 token 并续期。COSY 签名由适配器处理。",
			SignupURL:  "https://qoder.cn",
			LoginMode:  "device",
		},
		{
			ID:   "meoo",
			Name: "秒悟 Meoo",
			Kind: KindAccount, AccountChannel: "meoo",
			BaseURL:    "https://meoo.com",
			Credential: "秒悟 Meoo Cookie（网页登录后抓取）",
			Note:       "登录 meoo.com 后抓 Cookie 粘贴；对话走 /api/assistant/start，适配器翻译协议。",
			SignupURL:  "https://meoo.com",
			LoginMode:  "browser",
			CredentialFields: []PresetCredentialField{
				{Key: "cookie", Label: "meoo Cookie", Placeholder: "meoo.com 登录后的完整 Cookie", Secret: true, Required: true},
			},
		},
		{
			ID:   "trae",
			Name: "TRAE 字节",
			Kind: KindAccount, AccountChannel: "trae",
			BaseURL:    "https://trae-api-cn.mchost.guru",
			Credential: "TRAE 账号授权（内嵌官方页登录，服务端自动换凭据）",
			Note:       "站内点「一键接入」打开 TRAE 授权页，同意后回调中转站，服务端自动换 JWT 并拉取模型。若官方拒绝回调地址，可退回粘贴凭据。",
			SignupURL:  "https://www.trae.cn",
			LoginMode:  "device",
			CredentialFields: []PresetCredentialField{
				{Key: "token", Label: "access_token（Cloud-IDE-JWT）", Secret: true, Required: true},
				{Key: "refresh_token", Label: "refresh_token", Secret: true, Required: true},
				{Key: "user_id", Label: "用户 ID (uid)", Required: true},
				{Key: "enterprise_id", Label: "企业 ID（可选）"},
			},
		},
	}
	// 合并从 magpie 搬运的标准化上游厂商模板（见 presets_magpie.go），
	// 让「新建渠道」除了办公客户端逆向模板外，也能直接选官方 / 中转 / 本地厂商；
	// 再合并 magpie 社区插件里的订阅账号模板（见 presets_subs.go），
	// 以及 catalog 里的增量上游（见 presets_catalog.go）。
	presets = append(presets, magpiePresets()...)
	presets = append(presets, catalogPresets()...)
	return append(presets, subscriptionPresets()...)
}

// joinModalities 按顺序合并多组模态并去重，避免在字面量里嵌套 append。
func joinModalities(groups ...[]string) []string {
	out := []string{}
	for _, g := range groups {
		out = append(out, g...)
	}
	return CleanModalities(out)
}

// 内置平台的入口地址。集中定义，避免同一平台的多个预设各写一遍字符串写错。
const (
	baseSiliconFlow = "https://api.siliconflow.cn/v1"
	baseModelScope  = "https://api-inference.modelscope.cn/v1"
	baseQianfan     = "https://qianfan.baidubce.com/v2"
	baseSpark       = "https://spark-api-open.xf-yun.com/v1"
	baseOpenRouter  = "https://openrouter.ai/api/v1"
	baseNvidiaNIM   = "https://integrate.api.nvidia.com/v1"
	baseGroq        = "https://api.groq.com/openai/v1"
	baseHunyuan     = "https://api.hunyuan.cloud.tencent.com/v1"
)

// ModelPresets 返回内置的永久免费模型预设（无需充值，仅有账号 / 实名 / 限速门槛）。
// 按「无需实名」与「需实名」两类打标，供面板筛选展示。
//
// 说明：免费政策与模型 ID 由各平台随时调整，这里的记录核对于 2026-09。
// 开通后建议在「模型库」页点一次「探测」，以平台实际返回的模型列表为准。
func ModelPresets() []ModelPreset {
	text := []string{ModalityText}
	image := []string{ModalityImage}
	video := []string{ModalityVideo}
	file := []string{ModalityFile}

	// 视觉模型与视觉推理模型都能读图 / 视频 / 文档，只有 4v-flash 仅支持图片。
	visionFull := joinModalities(text, image, video, file)
	visionImage := joinModalities(text, image)

	zhipu := []ModelPreset{
		{
			ID: "zhipu-glm-4.7-flash", Name: "GLM-4.7-Flash",
			ProviderKind: KindZhipu, ProviderName: "智谱 GLM",
			UpstreamName: "glm-4.7-flash", Capability: CapChat,
			ContextLength: 200000, Free: true,
			InputModalities: text, OutputModalities: text,
			Description: "免费文本模型，200K 上下文，默认开启深度思考",
			// 默认开启思考模式；不想要就删掉这条默认参数。
			DefaultParams: map[string]any{"thinking": map[string]any{"type": "enabled"}},
			SignupURL:     SignupURL(KindZhipu),
			ProviderNote:  "智谱开放平台，需实名认证；GLM-Flash 系列为官方永久免费模型。",
		},
		{
			ID: "zhipu-glm-4.6v-flash", Name: "GLM-4.6V-Flash",
			ProviderKind: KindZhipu, ProviderName: "智谱 GLM",
			UpstreamName: "glm-4.6v-flash", Capability: CapChat,
			ContextLength: 128000, Free: true,
			InputModalities: visionFull, OutputModalities: text,
			Description:  "免费视觉模型，可读图 / 视频 / 文档，128K 上下文",
			SignupURL:    SignupURL(KindZhipu),
			ProviderNote: "智谱开放平台，需实名认证；GLM-Flash 系列为官方永久免费模型。",
		},
		{
			ID: "zhipu-glm-4v-flash", Name: "GLM-4V-Flash",
			ProviderKind: KindZhipu, ProviderName: "智谱 GLM",
			UpstreamName: "glm-4v-flash", Capability: CapChat,
			Free:             true,
			InputModalities:  visionImage,
			OutputModalities: text,
			Description:      "免费图像理解模型，适合图表问答与图片描述",
			SignupURL:        SignupURL(KindZhipu),
			ProviderNote:     "智谱开放平台，需实名认证；GLM-Flash 系列为官方永久免费模型。",
		},
		{
			ID: "zhipu-glm-4.1v-thinking-flash", Name: "GLM-4.1V-Thinking-Flash",
			ProviderKind: KindZhipu, ProviderName: "智谱 GLM",
			UpstreamName: "glm-4.1v-thinking-flash", Capability: CapChat,
			Free:             true,
			InputModalities:  visionFull,
			OutputModalities: text,
			Description:      "免费视觉推理模型，内置深度思考，擅长图表与 GUI 任务",
			SignupURL:        SignupURL(KindZhipu),
			ProviderNote:     "智谱开放平台，需实名认证；GLM-Flash 系列为官方永久免费模型。",
		},
		{
			ID: "zhipu-cogview-3-flash", Name: "CogView-3-Flash",
			ProviderKind: KindZhipu, ProviderName: "智谱 GLM",
			UpstreamName: "cogview-3-flash", Capability: CapImage,
			Free:             true,
			InputModalities:  text,
			OutputModalities: image,
			Description:      "免费文生图模型，数秒出图",
			// 该模型的 size 是固定枚举，给一个稳妥的默认值。
			DefaultParams: map[string]any{"size": "1024x1024"},
			SignupURL:     SignupURL(KindZhipu),
			ProviderNote:  "智谱开放平台，需实名认证；GLM-Flash 系列为官方永久免费模型。",
		},
		{
			ID: "zhipu-cogvideox-flash", Name: "CogVideoX-Flash",
			ProviderKind: KindZhipu, ProviderName: "智谱 GLM",
			UpstreamName: "cogvideox-flash", Capability: CapVideo,
			Free:             true,
			InputModalities:  joinModalities(text, image),
			OutputModalities: video,
			Description:      "免费视频生成模型，支持文生视频与图生视频",
			Video:            true,
			SignupURL:        SignupURL(KindZhipu),
			ProviderNote:     "智谱开放平台，需实名认证；GLM-Flash 系列为官方永久免费模型。",
		},
	}

	// 硅基流动：9B 参数以下的小模型官方承诺永久免费，另有注册赠送额度。
	// 模型 ID 带社团前缀，必须原样透传。
	silicon := []ModelPreset{
		{
			ID: "silicon-qwen3-8b", Name: "Qwen3-8B（硅基流动）",
			ProviderKind: KindOpenAI, ProviderName: "硅基流动 SiliconFlow",
			ProviderBaseURL: baseSiliconFlow, SignupURL: "https://cloud.siliconflow.cn/account/ak",
			UpstreamName: "Qwen/Qwen3-8B", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "永久免费的 8B 小模型，日常问答与文案够用，限速 1000 RPM",
			ProviderNote: "需实名认证；9B 以下小模型永久免费，注册另赠初始额度。",
		},
		{
			ID: "silicon-deepseek-r1-7b", Name: "DeepSeek-R1-Distill-Qwen-7B（硅基流动）",
			ProviderKind: KindOpenAI, ProviderName: "硅基流动 SiliconFlow",
			ProviderBaseURL: baseSiliconFlow, SignupURL: "https://cloud.siliconflow.cn/account/ak",
			UpstreamName: "deepseek-ai/DeepSeek-R1-Distill-Qwen-7B", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "永久免费，把 R1 的推理能力压进 7B，适合数学与代码",
			ProviderNote: "需实名认证；9B 以下小模型永久免费，注册另赠初始额度。",
		},
		{
			ID: "silicon-glm-4-9b", Name: "GLM-4-9B-Chat（硅基流动）",
			ProviderKind: KindOpenAI, ProviderName: "硅基流动 SiliconFlow",
			ProviderBaseURL: baseSiliconFlow, SignupURL: "https://cloud.siliconflow.cn/account/ak",
			UpstreamName: "THUDM/glm-4-9b-chat", Capability: CapChat,
			ContextLength: 32768, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "永久免费，中文对话与长文本理解表现稳定",
			ProviderNote: "需实名认证；9B 以下小模型永久免费，注册另赠初始额度。",
		},
		{
			ID: "silicon-glm-4.1v-9b", Name: "GLM-4.1V-9B-Thinking（硅基流动）",
			ProviderKind: KindOpenAI, ProviderName: "硅基流动 SiliconFlow",
			ProviderBaseURL: baseSiliconFlow, SignupURL: "https://cloud.siliconflow.cn/account/ak",
			UpstreamName: "THUDM/GLM-4.1V-9B-Thinking", Capability: CapChat,
			ContextLength: 66560, Free: true,
			InputModalities: visionImage, OutputModalities: text,
			Description:  "永久免费的视觉推理小模型，可读图并输出思考过程",
			ProviderNote: "需实名认证；9B 以下小模型永久免费，注册另赠初始额度。",
		},
		{
			ID: "silicon-deepseek-ocr", Name: "DeepSeek-OCR（硅基流动）",
			ProviderKind: KindOpenAI, ProviderName: "硅基流动 SiliconFlow",
			ProviderBaseURL: baseSiliconFlow, SignupURL: "https://cloud.siliconflow.cn/account/ak",
			UpstreamName: "deepseek-ai/DeepSeek-OCR", Capability: CapChat,
			Free:             true,
			InputModalities:  visionImage,
			OutputModalities: text,
			Description:      "永久免费的文档识别模型，OCR 与表格提取专用",
			ProviderNote:     "需实名认证；9B 以下小模型永久免费，注册另赠初始额度。",
		},
	}

	// 魔搭 ModelScope（阿里）：每天 2000 次免费调用，单模型上限 500 次。
	modelscope := []ModelPreset{
		{
			ID: "modelscope-qwen3.5-35b", Name: "Qwen3.5-35B-A3B（魔搭）",
			ProviderKind: KindOpenAI, ProviderName: "魔搭 ModelScope",
			ProviderBaseURL: baseModelScope, SignupURL: "https://modelscope.cn/my/myaccesstoken",
			UpstreamName: "Qwen/Qwen3.5-35B-A3B", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: visionImage, OutputModalities: text,
			Description:  "每日 2000 次免费调用，MoE 稀疏激活，文本 + 视觉",
			ProviderNote: "必须先在魔搭绑定阿里云账号，否则调用直接报错。",
		},
		{
			ID: "modelscope-qwen3.5-27b", Name: "Qwen3.5-27B（魔搭）",
			ProviderKind: KindOpenAI, ProviderName: "魔搭 ModelScope",
			ProviderBaseURL: baseModelScope, SignupURL: "https://modelscope.cn/my/myaccesstoken",
			UpstreamName: "Qwen/Qwen3.5-27B", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "每日 2000 次免费调用，纯文本稠密模型",
			ProviderNote: "必须先在魔搭绑定阿里云账号，否则调用直接报错。",
		},
		{
			ID: "modelscope-qwen-image", Name: "Qwen-Image（魔搭）",
			ProviderKind: KindOpenAI, ProviderName: "魔搭 ModelScope",
			ProviderBaseURL: baseModelScope, SignupURL: "https://modelscope.cn/my/myaccesstoken",
			UpstreamName: "Qwen/Qwen-Image", Capability: CapImage,
			Free:             true,
			InputModalities:  text,
			OutputModalities: image,
			Description:      "每日免费额度内可用的文生图模型",
			ProviderNote:     "必须先在魔搭绑定阿里云账号；生成类模型有单独配额。",
		},
	}

	// 阿里云百炼 DashScope 与火山方舟（豆包）此前收录过，但它们的免费额度
	// 是「试用赠送 / 每日限量」，并非永久免费模型，v4 起不再收录。

	// 百度千帆：ERNIE-Speed / ERNIE-3.5-8K 永久免费不限量。
	qianfan := []ModelPreset{
		{
			ID: "qianfan-ernie-speed-8k", Name: "ERNIE-Speed-8K（千帆）",
			ProviderKind: KindOpenAI, ProviderName: "百度千帆",
			ProviderBaseURL: baseQianfan, SignupURL: "https://console.bce.baidu.com/iam/#/iam/apikey/list",
			UpstreamName: "ernie-speed-8k", Capability: CapChat,
			ContextLength: 8192, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "官方永久免费不限量，QPS 较高，适合国内合规场景",
			ProviderNote: "需实名认证；ERNIE-Speed / ERNIE-3.5-8K 永久免费。",
		},
		{
			ID: "qianfan-ernie-3.5-8k", Name: "ERNIE-3.5-8K（千帆）",
			ProviderKind: KindOpenAI, ProviderName: "百度千帆",
			ProviderBaseURL: baseQianfan, SignupURL: "https://console.bce.baidu.com/iam/#/iam/apikey/list",
			UpstreamName: "ernie-3.5-8k", Capability: CapChat,
			ContextLength: 8192, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "官方永久免费不限量，中文理解扎实",
			ProviderNote: "需实名认证；ERNIE-Speed / ERNIE-3.5-8K 永久免费。",
		},
	}

	// 讯飞星火：spark-lite 永久免费，Token 不限量，QPS=2。
	spark := []ModelPreset{
		{
			ID: "spark-lite", Name: "Spark-Lite（讯飞星火）",
			ProviderKind: KindOpenAI, ProviderName: "讯飞星火",
			ProviderBaseURL: baseSpark, SignupURL: "https://console.xfyun.cn/services/bm4",
			UpstreamName: "lite", Capability: CapChat,
			ContextLength: 8192, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "永久免费、Token 不限量，仅受 QPS=2 限制",
			ProviderNote: "需实名认证；HTTP 端点的密钥格式为「APIKey:APISecret」拼接，文档见 xf-yun.com。",
		},
	}

	// OpenRouter：名称带 :free 后缀的模型免费，每天 200 次请求。
	openrouter := []ModelPreset{
		{
			ID: "openrouter-deepseek-r1-free", Name: "DeepSeek-R1（OpenRouter 免费）",
			ProviderKind: KindOpenAI, ProviderName: "OpenRouter",
			ProviderBaseURL: baseOpenRouter, SignupURL: "https://openrouter.ai/settings/keys",
			UpstreamName: "deepseek/deepseek-r1:free", Capability: CapChat,
			ContextLength: 163840, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "免费池里的强推理模型，每天 200 次请求",
			ProviderNote: "免费模型 ID 必须带 :free 后缀；国内访问需自备网络条件，部分模型会 403。",
		},
		{
			ID: "openrouter-llama-3.3-70b-free", Name: "Llama-3.3-70B（OpenRouter 免费）",
			ProviderKind: KindOpenAI, ProviderName: "OpenRouter",
			ProviderBaseURL: baseOpenRouter, SignupURL: "https://openrouter.ai/settings/keys",
			UpstreamName: "meta-llama/llama-3.3-70b-instruct:free", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "免费池里的通用大模型，中英双语均衡",
			ProviderNote: "免费模型 ID 必须带 :free 后缀；国内访问需自备网络条件，部分模型会 403。",
		},
		{
			ID: "openrouter-qwen3-235b-free", Name: "Qwen3-235B-A22B（OpenRouter 免费）",
			ProviderKind: KindOpenAI, ProviderName: "OpenRouter",
			ProviderBaseURL: baseOpenRouter, SignupURL: "https://openrouter.ai/settings/keys",
			UpstreamName: "qwen/qwen3-235b-a22b:free", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "免费池里的超大 MoE，中文表现好",
			ProviderNote: "免费模型 ID 必须带 :free 后缀；国内访问需自备网络条件，部分模型会 403。",
		},
		{
			ID: "openrouter-gemini-flash-free", Name: "Gemini-2.0-Flash（OpenRouter 免费）",
			ProviderKind: KindOpenAI, ProviderName: "OpenRouter",
			ProviderBaseURL: baseOpenRouter, SignupURL: "https://openrouter.ai/settings/keys",
			UpstreamName: "google/gemini-2.0-flash-exp:free", Capability: CapChat,
			ContextLength: 1048576, Free: true,
			InputModalities: visionImage, OutputModalities: text,
			Description:  "免费池里的长上下文视觉模型，1M 窗口",
			ProviderNote: "免费模型 ID 必须带 :free 后缀；国内访问需自备网络条件，部分模型会 403。",
		},
	}

	// NVIDIA NIM：开发者计划免费，约 40 RPM，无每日 token 上限。模型 ID 带组织前缀。
	nvidia := []ModelPreset{
		{
			ID: "nvidia-deepseek-r1", Name: "DeepSeek-R1（NVIDIA NIM）",
			ProviderKind: KindOpenAI, ProviderName: "NVIDIA NIM",
			ProviderBaseURL: baseNvidiaNIM, SignupURL: "https://build.nvidia.com/settings/api-keys",
			UpstreamName: "deepseek-ai/deepseek-r1", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "免费但限速约 40 RPM，不设每日 token 上限",
			ProviderNote: "需注册 NVIDIA 开发者计划并做手机号验证；仅限原型与评估用途。",
		},
		{
			ID: "nvidia-nemotron-super-49b", Name: "Llama-3.3-Nemotron-Super-49B（NVIDIA NIM）",
			ProviderKind: KindOpenAI, ProviderName: "NVIDIA NIM",
			ProviderBaseURL: baseNvidiaNIM, SignupURL: "https://build.nvidia.com/settings/api-keys",
			UpstreamName: "nvidia/llama-3.3-nemotron-super-49b-v1.5", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "面向 Agent 场景优化的开源模型，TensorRT 加速",
			ProviderNote: "需注册 NVIDIA 开发者计划并做手机号验证；仅限原型与评估用途。",
		},
		{
			ID: "nvidia-llama-3.2-11b-vision", Name: "Llama-3.2-11B-Vision（NVIDIA NIM）",
			ProviderKind: KindOpenAI, ProviderName: "NVIDIA NIM",
			ProviderBaseURL: baseNvidiaNIM, SignupURL: "https://build.nvidia.com/settings/api-keys",
			UpstreamName: "meta/llama-3.2-11b-vision-instruct", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: visionImage, OutputModalities: text,
			Description:  "免费视觉模型，适合图片理解与图文问答",
			ProviderNote: "需注册 NVIDIA 开发者计划并做手机号验证；仅限原型与评估用途。",
		},
	}

	// Groq：免费层每日额度较大，推理速度极快。
	groq := []ModelPreset{
		{
			ID: "groq-llama-3.3-70b", Name: "Llama-3.3-70B-Versatile（Groq）",
			ProviderKind: KindOpenAI, ProviderName: "Groq",
			ProviderBaseURL: baseGroq, SignupURL: "https://console.groq.com/keys",
			UpstreamName: "llama-3.3-70b-versatile", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "免费层可用，LPU 推理速度极快",
			ProviderNote: "免费层有每日请求与 token 上限；国内访问需自备网络条件。",
		},
		{
			ID: "groq-gpt-oss-120b", Name: "GPT-OSS-120B（Groq）",
			ProviderKind: KindOpenAI, ProviderName: "Groq",
			ProviderBaseURL: baseGroq, SignupURL: "https://console.groq.com/keys",
			UpstreamName: "openai/gpt-oss-120b", Capability: CapChat,
			ContextLength: 131072, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "免费层可用的大参数开源模型",
			ProviderNote: "免费层有每日请求与 token 上限；国内访问需自备网络条件。",
		},
	}

	// DeepSeek / Moonshot Kimi / MiniMax / 阶跃星辰此前收录过，但它们都是
	// 「注册送额度、持续使用需充值」的按量计费平台，并非永久免费，v4 起不再收录。

	// 腾讯混元：hunyuan-lite 官方永久免费。turbos 只有每月额度，v4 起不再收录。
	hunyuan := []ModelPreset{
		{
			ID: "hunyuan-lite", Name: "Hunyuan-Lite（腾讯混元）",
			ProviderKind: KindOpenAI, ProviderName: "腾讯混元",
			ProviderBaseURL: baseHunyuan, SignupURL: "https://console.cloud.tencent.com/hunyuan/api-key",
			UpstreamName: "hunyuan-lite", Capability: CapChat,
			ContextLength: 262144, Free: true,
			InputModalities: text, OutputModalities: text,
			Description:  "官方永久免费，256K 上下文，适合国内合规场景兜底",
			ProviderNote: "hunyuan-lite 永久免费，需腾讯云账号（实名认证）。",
		},
	}

	out := make([]ModelPreset, 0, 32)
	out = append(out, zhipu...)
	out = append(out, silicon...)
	out = append(out, modelscope...)
	out = append(out, qianfan...)
	out = append(out, spark...)
	out = append(out, openrouter...)
	out = append(out, nvidia...)
	out = append(out, groq...)
	out = append(out, hunyuan...)

	// realnameByPlatform 标记各平台是否需要实名认证。
	// 大陆平台普遍要求实名；海外平台（Groq / OpenRouter / NVIDIA）
	// 只要注册账号，NVIDIA 另需手机号验证但不是实名认证。
	realnameByPlatform := map[string]bool{
		"智谱 GLM":           true,
		"硅基流动 SiliconFlow": true,
		"魔搭 ModelScope":    true,
		"百度千帆":             true,
		"讯飞星火":             true,
		"腾讯混元":             true,
		"OpenRouter":       false,
		"NVIDIA NIM":       false,
		"Groq":             false,
	}
	for i := range out {
		out[i].RealnameRequired = realnameByPlatform[out[i].ProviderName]
	}
	return out
}

// FindModelPreset 按 ID 查找预设。
func FindModelPreset(id string) (ModelPreset, bool) {
	for _, p := range ModelPresets() {
		if p.ID == id {
			return p, true
		}
	}
	return ModelPreset{}, false
}

// ZhipuVideoSpecs 返回智谱视频生成的提交与查询模板。
// 创建走 /videos/generations 拿到 id，查询走 /async-result/{id}，
// 视频地址在 video_result[0].url；查询响应不含状态字段，
// 因此由「是否已产出视频地址」判定完成（见 relay.PollVideo）。
func ZhipuVideoSpecs() (TemplateSpec, TemplateSpec) {
	submit := TemplateSpec{
		Method: "POST", Path: "/videos/generations",
		// 空参数不下发：智谱对无关字段较敏感。
		OmitEmpty: true,
		Body: map[string]any{
			"model":      "{{upstream_model}}",
			"prompt":     "{{prompt}}",
			"image_url":  "{{image_url}}",
			"size":       "{{size}}",
			"duration":   "{{duration}}",
			"fps":        30,
			"with_audio": false,
		},
		Response: ResponseMap{
			TaskID: "id", Status: "task_status", VideoURL: "video_result[0].url",
			StatusMap: map[string]string{
				"processing": "running",
				"success":    "succeeded",
				"fail":       "failed",
			},
		},
	}
	query := TemplateSpec{
		Method: "GET", Path: "/async-result/{{task_id}}",
		Response: ResponseMap{
			TaskID:   "id",
			VideoURL: "video_result[0].url",
			Error:    "error.message",
		},
	}
	return submit, query
}

// ---------- 首次启动播种 ----------

// seedBuiltinPresets 首次启动时把内置的免费渠道写入数据库，
// 让用户部署完就能在面板里看到它们。模型不随播种创建：只有渠道配置完成
// 且连通测试通过后，才由面板「配置向导」把模型纳入对外列表；
// 没配好的平台只出现在「内置模型」目录里。
//
// 内置渠道默认不带 API Key，由面板首次进入时引导填写。
// 用「内置预设版本号」而不是布尔标记控制：版本升级时补种新增的平台，
// 已经存在或已被用户删除的渠道都不会被改动。
func (s *Store) seedBuiltinPresets() error {
	if v, _ := strconv.Atoi(s.GetSetting(SettingBuiltinSeeded, "0")); v >= BuiltinSeedVersion {
		return nil
	}
	presets := ModelPresets()
	if len(presets) == 0 {
		return nil
	}

	// 同一「渠道类型 + 渠道名」的预设共用一个渠道。
	type groupKey struct{ kind, name string }
	seen := map[groupKey]bool{}
	order := []groupKey{}
	// 记录每个渠道的内置入口地址，播种时一并写入，省得用户再手填 base_url。
	baseOf := map[groupKey]string{}
	noteOf := map[groupKey]string{}
	noVersionPathOf := map[groupKey]bool{}
	for _, p := range presets {
		k := groupKey{p.ProviderKind, p.ProviderName}
		if !seen[k] {
			seen[k] = true
			order = append(order, k)
			baseOf[k] = p.ProviderBaseURL
			noteOf[k] = p.ProviderNote
			noVersionPathOf[k] = p.NoVersionPath
		}
	}

	existing, err := s.ListProviders()
	if err != nil {
		return err
	}
	byName := map[string]Provider{}
	for _, p := range existing {
		byName[p.Name] = p
	}

	firstID := int64(0)
	for _, k := range order {
		if p, ok := byName[k.name]; ok {
			if firstID == 0 {
				firstID = p.ID
			}
			continue
		}
		remark := "内置免费模型渠道，填入 API Key 后即可使用"
		if note := noteOf[k]; note != "" {
			remark = note
		}
		p := Provider{
			Name:          k.name,
			Kind:          k.kind,
			Enabled:       true,
			Remark:        remark,
			NoVersionPath: noVersionPathOf[k],
		}
		// 平台自带入口地址时直接写入；否则留给协议层的官方默认地址。
		if base := baseOf[k]; base != "" {
			p.BaseURLs = []string{base}
		}
		saved, err := s.SaveProvider(p)
		if err != nil {
			return err
		}
		if firstID == 0 {
			firstID = saved.ID
		}
	}

	models, err := s.ListModels()
	if err != nil {
		return err
	}

	// v4 起播种不再直接创建对外模型：模型只由「配置向导」在渠道配置完成
	// 且连通测试通过后写入，没配好的平台只留在「内置模型」目录里。
	// 这里顺带清理 v3 及更早版本播种、但所属内置渠道至今没有密钥的模型——
	// 它们从来就调不通，留在对外模型列表里只会误导。
	presetName := map[string]bool{}
	for _, p := range presets {
		presetName[p.Name] = true
	}
	builtinProvider := map[int64]bool{}
	for _, p := range existing {
		if _, ok := byName[p.Name]; ok && len(p.APIKeys) == 0 {
			builtinProvider[p.ID] = true
		}
	}
	for _, m := range models {
		if !presetName[m.Name] {
			continue
		}
		pids := m.ProviderIDs
		if len(pids) == 0 && m.ProviderID > 0 {
			pids = []int64{m.ProviderID}
		}
		if len(pids) == 0 {
			continue
		}
		orphan := true
		for _, pid := range pids {
			if !builtinProvider[pid] {
				orphan = false
				break
			}
		}
		if orphan {
			_ = s.DeleteModel(m.ID)
		}
	}

	// 只在首次播种时记录「引导目标渠道」，补种时不要把引导指向新平台。
	if firstID > 0 && s.GetSetting(SettingBuiltinProviderID, "") == "" {
		if err := s.SetSetting(SettingBuiltinProviderID, strconv.FormatInt(firstID, 10)); err != nil {
			return err
		}
	}
	return s.SetSetting(SettingBuiltinSeeded, strconv.Itoa(BuiltinSeedVersion))
}
