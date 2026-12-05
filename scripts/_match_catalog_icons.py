#!/usr/bin/env python3
# catalog id → lobehub 官方图标匹配报告
import gzip, json, re
from pathlib import Path

CAT = r'E:\magpie\internal\catalog\bundled\api.json.gz'
FLAT = Path(__file__).parent / 'lobehub_flat.json'

j = json.loads(FLAT.read_text(encoding='utf-8'))
files = [f['name'].replace('/icons/', '') for f in j['files'] if f['name'].endswith('.svg')]
# 去掉 -text/-brand 变体，保留基础名与 -color
base = sorted({f[:-4] for f in files})

def norm(s):
    s = s.lower()
    s = re.sub(r'[^a-z0-9]', '', s)
    return s

# catalog id / name → 图标的手工映射（lobehub 命名差异大的）
MANUAL = {
    'moonshotai': 'kimi', 'moonshot': 'kimi',
    'zhipuai': 'zhipu-color', 'zhipuai-coding-plan': 'zhipu-color', 'bigmodel': 'zhipu-color',
    'alibaba': 'bailian-color', 'alibaba-cn': 'bailian-color',
    'alibaba-coding-plan': 'bailian-color', 'alibaba-coding-plan-cn': 'bailian-color', 'alibaba-token-plan-cn': 'bailian-color',
    'qwen': 'qwen-color', 'tongyi': 'qwen-color', 'dashscope': 'bailian-color',
    'meta-llama': 'meta-color', 'meta': 'meta-color', 'llama': 'meta-color',
    'mistralai': 'mistral-color', 'mistral': 'mistral-color',
    'minimax-cn': 'minimax-color', 'minimax': 'minimax-color',
    'togetherai': 'together-color', 'together': 'together-color',
    'xai': 'xai', 'grok': 'grok',
    'amazon-bedrock': 'bedrock-color', 'bedrock': 'bedrock-color',
    'google-vertex-anthropic': 'vertexai-color', 'vertex': 'vertexai-color',
    'google': 'gemini-color',
    'azure-cognitive-services': 'azure-color', 'azure': 'azure-color',
    'poe': 'poe-color',
    'lmstudio': 'lmstudio',
    'github-copilot': 'github-color',
    'openai': 'openai',
    'anthropic': 'claude-color',
    'deepseek': 'deepseek-color',
    'siliconflow-cn': 'siliconcloud-color', 'siliconflow': 'siliconcloud-color',
    'modelscope-cn': 'modelscope-color', 'modelscope': 'modelscope-color',
    'nvidia': 'nvidia-color', 'nvidia-nim': 'nvidia-color',
    'volcengine': 'volcengine-color', 'doubao': 'volcengine-color',
    'hunyuan': 'hunyuan', 'tencent': 'tencentcloud-color',
    'baidu': 'baiducloud-color', 'ernie': 'baiducloud-color',
    'iflytek': 'spark', 'spark': 'spark',
    '01ai': '', 'zerocoding': '',
    'openrouter': 'openrouter',
    'groq': 'groq',
    'cohere': 'cohere-color',
    'perplexity': 'perplexity-color',
    'cerebras': 'cerebras-color',
    'fireworks': 'fireworks-color', 'fireworksai': 'fireworks-color',
    'deepinfra': 'deepinfra-color',
    'nebius': 'nebius',
    'hyperbolic': 'hyperbolic-color',
    'novita': 'novita-color',
    'lambda': 'lambda-color',
    'leonardoai': 'leonardo-color',
    'chatglm': 'zhipu-color',
    'pwufpke': '',
    'anannas': '',
    'burn': '',
    'love': '',
}

d = json.load(gzip.open(CAT, 'rt', encoding='utf-8'))
norm_base = {norm(b): b for b in base}

matched, unmatched = {}, []
for cid, item in d.items():
    name = item.get('name', '') or cid
    icon = None
    if cid in MANUAL:
        icon = MANUAL[cid] or None
    if not icon:
        for probe in (cid, name):
            n = norm(probe)
            if n in norm_base:
                icon = norm_base[n]
                break
    if icon:
        matched[cid] = icon
    else:
        unmatched.append(f'{cid} ({name})')

print(f'catalog 总数: {len(d)}, 匹配: {len(matched)}, 未匹配: {len(unmatched)}')
need = sorted({v for v in matched.values()})
have = {p.stem for p in Path(r'D:\xkx\xkx_appproj\happy_中转站\web\public\logos').glob('*.svg')}
missing = [n for n in need if n not in have]
print(f'需要下载: {len(missing)} -> {missing}')
print('--- 未匹配的 catalog id ---')
for u in unmatched:
    print(' ', u)
