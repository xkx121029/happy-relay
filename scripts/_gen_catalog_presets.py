#!/usr/bin/env python3
# 从 magpie 的 catalog（api.json.gz）生成增量预设 internal/store/presets_catalog.go。
#
# 与 _gen_magpie_presets.py 的区别：
#   - 那个脚本读 E:\magpie\internal\provider\presets.go 的 71 条「精挑预设」
#   - 本脚本读 catalog 的 326 个上游，剔除已在项目里的，补齐剩余（约 294 条）
#   - catalog 的 api 字段是 OpenAI 兼容端点，填 Key 即用
#
# 用法：python _gen_catalog_presets.py
import gzip
import json
import os
import re
from pathlib import Path

CAT = r'E:\magpie\internal\catalog\bundled\api.json.gz'
ROOT = Path(os.path.dirname(os.path.abspath(__file__)))
OUT = ROOT / 'internal' / 'store' / 'presets_catalog.go'

# 已覆盖的别名（catalog ID -> 项目预设 ID）
ALIAS = {
    'minimax': 'minimax-official',
    'minimax-cn': 'minimax-cn-official',
    'commandcode': 'commandcode-plan',
}

# 需专属协议/签名的渠道，标记 Unsupported（普通 BaseURL + Key 接不了）
SPECIAL = {
    'amazon-bedrock': 'AWS SigV4 请求签名 + Bedrock InvokeModel 协议，需专属适配器',
    'cloudflare-ai-gateway': '需 Cloudflare Account ID / Gateway ID 拼路径 + CF API Token，非标准 OpenAI 端点',
    'gitlab': 'GitLab Duo 走私有 AI Gateway 协议（gitlab-ai-provider），非标准 OpenAI 端点',
    'google-vertex-anthropic': 'GCP OAuth2 + Vertex 原生协议，需服务账号凭据与专属适配器',
    'sap-ai-core': 'SAP AI Core 需 OAuth service key 换 token + 资源路径映射，非标准端点',
    'watsonx': 'IBM watsonx.ai 需 IAM API Key 换 token + project ID，非标准端点',
    'azure-cognitive-services': 'Azure OpenAI 端点含 resource 名与 deployment 路径，需在渠道 BaseURL 里按账号填写',
}

# 官方 SDK 型、catalog 未写 api 端点 —— 补标准 OpenAI 兼容端点
# 备注：这些是各厂商公开文档里的 OpenAI 兼容入口，仅作预设默认值，
#       实际可用模型以「探测」拉取为准。
DEFAULT_ENDPOINTS = {
    'cerebras': 'https://api.cerebras.ai/v1',
    'cohere': 'https://api.cohere.ai/compatibility/v1',
    'deepinfra': 'https://api.deepinfra.com/v1/openai',
    'perplexity': 'https://api.perplexity.ai',
    'qvac': 'https://api.qvac.ai/v1',
    'salad-cloud': 'https://api.salad.com/api/public/v1',
    'togetherai': 'https://api.together.xyz/v1',
    'venice': 'https://api.venice.ai/api/v1',
}

# 订阅令牌型：本质是填订阅 token 即用，仍按 OpenAI 兼容接入，
# Note 里说明凭据来自官方订阅账号（可能的网页授权入口见 doc）。
SUBSCRIPTION_TOKEN = {
    'cloudcode',
    'github-copilot',
    'kimi-code-plan-global',
    'umans-ai-coding-plan',
}

# 这些 catalog ID 走 Anthropic Messages 协议（npm 是 @ai-sdk/anthropic）
ANTHROPIC_NPM = {
    '@ai-sdk/anthropic',
}


def goq(s):
    if not s:
        return '""'
    return '"' + s.replace('\\', '\\\\').replace('"', '\\"').replace('\n', ' ') + '"'


def strip_aff(u):
    if not u:
        return u
    u = re.sub(r'[?&]aff=magpie\b', '', u)
    return u.replace('?&', '?').rstrip('?&')


def project_ids():
    ids = set()
    for f in ['presets.go', 'presets_magpie.go', 'presets_subs.go']:
        s = (ROOT / 'internal' / 'store' / f).read_text(encoding='utf-8')
        for seg in s.split('ID:')[1:]:
            v = seg.split(',')[0].strip().strip('"').strip("'")
            if v and not v.startswith('//'):
                ids.add(v)
    return ids


def classify(npm):
    """把 npm 协议映射到前端分组用的 VendorKind。"""
    if not npm:
        return 'vendor'
    n = npm.lower()
    if 'openai-compatible' in n or 'openai' in n:
        return 'relay'  # 通用兼容协议，多数是中转/聚合平台
    if 'anthropic' in n:
        return 'vendor'
    if 'local' in n or 'ollama' in n:
        return 'local'
    return 'vendor'


def env_name(entry):
    env = entry.get('env') or []
    if not env:
        return ''
    # 取第一个含 KEY/TOKEN 的变量名做提示
    for e in env:
        if 'KEY' in e.upper() or 'TOKEN' in e.upper():
            return e
    return env[0]


# ---------------------------------------------------------------------------
# 图标解析：catalog id → web/public/logos 下的官方 SVG 文件名（不含 .svg）。
# 三级策略：手工映射 → 规范化精确匹配 → 剥订阅后缀 / 最长前缀匹配。
# 只输出本地真实存在的文件名，缺失的先跑 _match_catalog_icons.py 补下载。
# ---------------------------------------------------------------------------
LOBEHUB_FLAT = ROOT / 'lobehub_flat.json'
LOGOS_DIR = ROOT / 'web' / 'public' / 'logos'
FAV_DIR = LOGOS_DIR / 'fav'

MANUAL_ICONS = {
    'moonshotai': 'kimi', 'moonshot': 'kimi', 'kimi-code-plan-global': 'kimi',
    'zhipuai': 'zhipu-color', 'zhipuai-coding-plan': 'zhipu-color', 'bigmodel': 'zhipu-color',
    'alibaba': 'bailian-color', 'alibaba-cn': 'bailian-color',
    'alibaba-coding-plan': 'bailian-color', 'alibaba-coding-plan-cn': 'bailian-color',
    'alibaba-token-plan-cn': 'bailian-color',
    'qwen': 'qwen-color', 'tongyi': 'qwen-color', 'dashscope': 'bailian-color',
    'meta-llama': 'meta-color', 'meta': 'meta-color', 'llama': 'meta-color',
    'mistralai': 'mistral-color', 'minimax-cn': 'minimax-color',
    'togetherai': 'together-color', 'xai': 'xai', 'grok': 'grok',
    'amazon-bedrock': 'bedrock-color', 'google': 'gemini-color',
    'google-vertex-anthropic': 'vertexai-color',
    'azure-cognitive-services': 'azure-color',
    'siliconflow-cn': 'siliconcloud-color', 'modelscope-cn': 'modelscope-color',
    'nvidia-nim': 'nvidia-color', 'volcengine': 'volcengine-color',
    'doubao': 'volcengine-color', 'byteplus': 'volcengine-color',
    'volcengine-coding-plan': 'volcengine-color',
    'baidu': 'baiducloud-color', 'iflytek': 'spark', 'spark': 'spark',
    'perplexity-agent': 'perplexity-color', 'novita-ai': 'novita-color',
    'github-copilot': 'github', 'ollama-cloud': 'ollama', 'cline-pass': 'cline',
    'xiaomi-token-plan-sgp': 'xiaomimimo', 'xiaomi-token-plan-ams': 'xiaomimimo',
    'kimi-code-plan-cn': 'kimi',
}

_ICON_POOL = None


def icon_pool():
    global _ICON_POOL
    if _ICON_POOL is None:
        j = json.loads(LOBEHUB_FLAT.read_text(encoding='utf-8'))
        # -text / -brand 是文字标和底板变体，不适合当渠道图标
        _ICON_POOL = sorted({f['name'].replace('/icons/', '')[:-4]
                             for f in j['files'] if f['name'].endswith('.svg')
                             and '-text' not in f['name'] and '-brand' not in f['name']})
    return _ICON_POOL


def icon_norm(s):
    return re.sub(r'[^a-z0-9]', '', (s or '').lower())


# 订阅套餐类 id 的包装后缀，逐级剥掉再匹配
ICON_STRIP = re.compile(r'-(token-plan-\w+|token-plan|coding-plan|coding-plan-cn|plan|cn|global|agent|pass|cloud)$')


def resolve_icon(cid, name):
    # 手工映射最优先（lobehub 命名差异大的厂商）
    for probe in (cid, name):
        if probe in MANUAL_ICONS:
            return MANUAL_ICONS[probe]
    pool = icon_pool()
    bynorm = {icon_norm(b): b for b in pool}
    for probe in (cid, name):
        n = icon_norm(probe)
        if not n:
            continue
        if n in bynorm:
            return bynorm[n]
        s = n
        while True:
            m = ICON_STRIP.search(s)
            if not m:
                break
            s = s[:m.start()]
            if s in bynorm:
                return bynorm[s]
        # 最长前缀匹配（双方 ≥5 字符，防误配）
        best = ''
        for bn, orig in bynorm.items():
            if len(bn) >= 5 and len(n) >= 5 and (n.startswith(bn) or bn.startswith(n)):
                if len(bn) > len(best):
                    best = bn
        if best:
            return bynorm[best]
    return ''


def icon_file_exists(icon):
    if not icon:
        return False
    # 基础版缺失时回退到 -color 品牌色版（本地多半只下了 color 变体）
    if (LOGOS_DIR / f'{icon}.svg').exists():
        return True
    return (LOGOS_DIR / f'{icon}-color.svg').exists()


def main():
    cat = json.loads(gzip.open(CAT, 'rb').read())
    existing = project_ids()

    rows = []
    for cid, entry in sorted(cat.items()):
        # 已被项目预设覆盖（含别名）则跳过
        if cid in existing or ALIAS.get(cid) in existing:
            continue

        name = entry.get('name') or cid
        doc = strip_aff(entry.get('doc', ''))
        api = strip_aff(entry.get('api', ''))
        npm = entry.get('npm', '')
        env = env_name(entry)
        models = list((entry.get('models') or {}).keys())[:8]

        unsupported = False
        reason = ''
        if cid in SPECIAL:
            api = ''
            unsupported = True
            reason = SPECIAL[cid]
        elif not api:
            api = DEFAULT_ENDPOINTS.get(cid, '')
            if not api:
                unsupported = True
                reason = '官方 SDK 型上游，catalog 未提供 OpenAI 兼容端点，暂无法填 Key 直连'

        # Anthropic 协议：BaseURL 补到 /v1（本项目的 AnthropicAdapter 只拼 /messages）
        kind = 'KindOpenAI'
        headers = ''
        if npm in ANTHROPIC_NPM and api:
            kind = 'KindAnthropic'
            api = api.rstrip('/')
            if not api.endswith('/v1'):
                api += '/v1'
            headers = 'map[string]string{"anthropic-version": "2023-06-01"}'

        if unsupported:
            kind = 'KindOpenAI'
            api = api or ''

        vendorkind = classify(npm)
        if cid in SUBSCRIPTION_TOKEN:
            vendorkind = 'subscription'

        cred = 'API Key（在厂商控制台创建）'
        if env:
            cred = f'API Key（环境变量 {env}）'
        if cid in SUBSCRIPTION_TOKEN:
            cred = '订阅账号的访问令牌（登录官方客户端/网站获取）'

        notes = []
        if cid in SUBSCRIPTION_TOKEN:
            notes.append('订阅制：需要先购买该服务，凭据来自官方客户端或网页账户，不是公开注册的 API Key')
        if cid in DEFAULT_ENDPOINTS:
            notes.append('端点按厂商 OpenAI 兼容文档补默认值，实际可用模型以探测结果为准')
        if unsupported:
            notes.append(reason)
        if models:
            # 只在 Note 里带少量示例，避免预设文件膨胀；真实列表以探测为准
            notes.append('示例模型：' + ', '.join(models[:4]))
        note = '；'.join(notes)

        fields = [
            ('ID', goq(cid)),
            ('Name', goq(name)),
            ('VendorKind', goq(vendorkind)),
            ('Kind', kind),
            ('BaseURL', goq(api)),
        ]
        icon = resolve_icon(cid, name)
        if icon and not (LOGOS_DIR / f'{icon}.svg').exists():
            # 基础版缺失时回退到 -color 品牌色版（本地多半只下了 color 变体）
            icon = f'{icon}-color' if (LOGOS_DIR / f'{icon}-color.svg').exists() else ''
        if not icon:
            # 无官方 logo 的长尾上游：用 _fetch_favicons.py 抓到的站点 favicon 兜底
            fav = FAV_DIR / f'{cid}'
            for f in sorted(FAV_DIR.glob(f'{cid}.*')):
                fav = f
                break
            if fav.is_file():
                icon = f'fav/{cid}'
        if icon:
            fields.append(('Icon', goq(icon)))
        if headers:
            fields.append(('Headers', headers))
        if doc:
            fields.append(('SignupURL', goq(doc)))
            fields.append(('Website', goq(doc)))
        fields.append(('Credential', goq(cred)))
        if note:
            fields.append(('Note', goq(note)))
        if unsupported:
            fields.append(('Unsupported', 'true'))
            fields.append(('UnsupportedReason', goq(reason)))

        body = ',\n\t\t\t'.join(f'{k}: {v}' for k, v in fields)
        rows.append('\t\t{\n\t\t\t' + body + ',\n\t\t},')

    header = '''package store

// 本文件由脚本从 magpie catalog 生成，请勿手改：
//   python _gen_catalog_presets.py
//
// 数据来源：E:\\magpie\\internal\\catalog\\bundled\\api.json.gz（%d 个上游）
// 剔除项目已有的 %d 个预设后，补齐剩余 %d 条。
//
// 每条对应一个上游：api 字段是 OpenAI 兼容端点时填 Key 即用；
// 需专属协议/签名的标记 Unsupported 并写明原因，前端会灰显。
// 官方 SDK 型（catalog 未写 api）按公开文档补默认兼容端点。

// catalogPresets 返回 magpie catalog 的增量预设。
func catalogPresets() []ProviderPreset {
\treturn []ProviderPreset{
%s
\t}
}
''' % (len(cat), len(existing), len(rows), '\n'.join(rows))

    OUT.write_text(header, encoding='utf-8', newline='\n')
    print(f'生成 {len(rows)} 条 -> {OUT}')


if __name__ == '__main__':
    main()
