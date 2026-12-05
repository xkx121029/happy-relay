#!/usr/bin/env python3
# 从 magpie 源码提取全部上游厂商预设，生成 internal/store/presets_magpie.go。
#
# 用法：python _gen_magpie_presets.py
# 数据源：E:\magpie\internal\provider\presets.go（magpie 的上游预设表）
# 运行时无需其他中间文件，直接读源码解析后写 Go。
import re
import os

SRC = r'E:\magpie\internal\provider\presets.go'
OUT = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'internal', 'store', 'presets_magpie.go')

# PresetDef 的 ID 字段里有几个用包级常量；手工映射到真实字符串。
CONSTS = {
    'VertexPreset': 'google-vertex',
    'AzurePreset': 'azure',
    'OMLXPreset': 'omlx',
    'GPUStackPreset': 'gpustack',
    'MLXServePreset': 'mlx-serve',
    'RemoteMagpiePreset': 'remote-magpie',
    'MiMoID': 'mimo-app',
    'WorkBuddyAIID': 'workbuddy-ai',
}
KINDS = {'KindVendor': 'vendor', 'KindRelay': 'relay', 'KindLocal': 'local', 'KindRemote': 'remote'}
# 与现有办公客户端预设撞名的，加 -official 后缀
ID_FIX = {'minimax': 'minimax-official', 'minimax-cn': 'minimax-cn-official'}
# 决策模型：只有 decide 端点，无对话/生成端点
DECISION = {'typesafe', 'vercel-jev', 'cloudflare-jev', 'bailian-decision', 'qwen-decision', 'volcengine-decision'}


def parse_entries(src):
    start = src.index('var presets = []PresetDef')
    body = src[start:]
    idx = body.index('{')
    body = body[idx + 1:]
    entries = []
    depth = 0
    cur = ''
    in_str = False
    esc = False
    started = False
    for ch in body:
        if in_str:
            cur += ch
            if esc:
                esc = False
            elif ch == '\\':
                esc = True
            elif ch == '"':
                in_str = False
            continue
        if ch == '"':
            in_str = True
            cur += ch
            continue
        if ch == '{':
            depth += 1
            if depth == 1:
                cur = '{'
                started = True
            else:
                cur += ch
            continue
        if ch == '}':
            depth -= 1
            if depth == 0:
                entries.append(cur + '}')
                cur = ''
                started = False
            elif depth < 0:
                break
            else:
                cur += ch
            continue
        if started:
            cur += ch
    return entries


def sval(block, name):
    m = re.search(r'\b' + name + r':\s*((?:"(?:[^"\\]|\\.)*"\s*\+?\s*)+)', block)
    if not m:
        return ''
    return ''.join(re.findall(r'"((?:[^"\\]|\\.)*)"', m.group(1))).replace('\\"', '"')


def bval(block, name):
    m = re.search(r'\b' + name + r':\s*(true|false)', block)
    return m.group(1) == 'true' if m else False


def kkind(block):
    m = re.search(r'\bKind:\s*([A-Za-z0-9_]+)', block)
    return KINDS.get(m.group(1), m.group(1)) if m else ''


def idval(block):
    m = re.search(r'\bID:\s*("(?:[^"\\]|\\.)*"|[A-Za-z0-9_]+)', block)
    if not m:
        return ''
    v = m.group(1)
    return v[1:-1] if v.startswith('"') else CONSTS.get(v, v)


def goq(s):
    if not s:
        return '""'
    return '"' + s.replace('\\', '\\\\').replace('"', '\\"') + '"'


def strip_aff(u):
    if not u:
        return u
    u = re.sub(r'[?&]aff=magpie\b', '', u)
    return u.replace('?&', '?').rstrip('?&')


def build(rows):
    items = []
    for r in rows:
        mid = r['id']
        pid = ID_FIX.get(mid, mid)
        vendorkind = r['kind'] or 'vendor'
        chat = strip_aff(r['chat'])
        anth = strip_aff(r['anthropic'])
        resp = strip_aff(r['responses'])
        keysurl = strip_aff(r['keysUrl'])
        website = strip_aff(r['website'])

        unsupported = False
        reason = ''
        if mid in DECISION:
            unsupported, reason, kind = True, '决策模型：仅供路由分组选择模型，无对话 / 生成端点', 'KindOpenAI'
        elif mid == 'remote-magpie':
            unsupported, reason, kind = True, '远程 magpie 节点：需另一台机器运行 magpie 并开启共享', 'KindOpenAI'
        elif chat:
            kind = 'KindOpenAI'
        elif anth:
            kind = 'KindAnthropic'
            # magpie 的 Anthropic 端点是 <host> 或 <host>/anthropic，本项目的
            # AnthropicAdapter 只拼 /messages，所以 BaseURL 必须补到 /v1。
            if not anth.rstrip('/').endswith('/v1'):
                anth = anth.rstrip('/') + '/v1'
        else:
            unsupported, reason, kind = True, '该上游需要专属客户端协议（如签名 / 特殊鉴权），暂不支持直接接入', 'KindOpenAI'

        base = chat or anth
        if r['noKey']:
            cred = '本地模型服务，无需密钥（可留空或填任意占位）'
        elif mid in DECISION:
            cred = 'API Key（决策模型，仅供分组路由）'
        elif mid == 'remote-magpie':
            cred = '远程 magpie 的访问令牌'
        else:
            cred = 'API Key（在厂商控制台创建）'

        fields = [('ID', goq(pid)), ('Name', goq(r['name']))]
        if r['short']:
            fields.append(('Short', goq(r['short'])))
        fields.append(('VendorKind', goq(vendorkind)))
        if r['icon']:
            fields.append(('Icon', goq(r['icon'])))
        fields.append(('Kind', kind))
        fields.append(('BaseURL', goq(base)))
        if kind == 'KindAnthropic':
            # Anthropic Messages 要求 anthropic-version 头；面板预设测试也强制校验。
            fields.append(('Headers', 'map[string]string{"anthropic-version": "2023-06-01"}'))
        if anth and anth != base:
            fields.append(('AnthropicURL', goq(anth)))
        if resp:
            fields.append(('ResponsesURL', goq(resp)))
        if keysurl:
            fields.append(('SignupURL', goq(keysurl)))
        if website:
            fields.append(('Website', goq(website)))
        fields.append(('Credential', goq(cred)))
        if r['noKey']:
            fields.append(('NoKey', 'true'))
        note = r['note'] or r['short']
        if note:
            fields.append(('Note', goq(note)))
        if unsupported:
            fields.append(('Unsupported', 'true'))
            fields.append(('UnsupportedReason', goq(reason)))

        body = ',\n\t\t\t'.join(f'{k}: {v}' for k, v in fields)
        items.append('\t\t{\n\t\t\t' + body + ',\n\t\t},')
    return items


def main():
    src = open(SRC, encoding='utf-8').read()
    rows = []
    for e in parse_entries(src):
        r = {
            'id': idval(e), 'name': sval(e, 'Name'), 'short': sval(e, 'Short'), 'kind': kkind(e),
            'chat': sval(e, 'Chat'), 'anthropic': sval(e, 'Anthropic'), 'responses': sval(e, 'Responses'),
            'keysUrl': sval(e, 'KeysURL'), 'website': sval(e, 'Website'), 'note': sval(e, 'Note'),
            'icon': sval(e, 'Icon'), 'noKey': bval(e, 'NoKey'),
        }
        if r['name']:
            rows.append(r)
    items = build(rows)
    header = '''package store

// 本文件由脚本从 magpie 的上游预设生成，请勿手改：
//   python _gen_magpie_presets.py
//
// 数据来源：https://github.com/yetone/magpie（internal/provider/presets.go）
// 共 %d 个标准化上游厂商预设。
//
// 每条对应一个「填 Key 即用」的上游：BaseURL 取 magpie 的 Chat 端点
// （OpenAI 兼容）；AnthropicURL 是其原生的 Messages 端点（若同厂商也支持）。
// 这些模板与 ProviderPresets() 里的办公客户端逆向模板合并，供「新建渠道」选择。

// magpiePresets 返回从 magpie 搬运的标准化上游厂商模板。
func magpiePresets() []ProviderPreset {
	return []ProviderPreset{
%s
	}
}
''' % (len(items), '\n'.join(items))
    open(OUT, 'w', encoding='utf-8', newline='\n').write(header)
    print('生成', len(items), '条 ->', OUT)


if __name__ == '__main__':
    main()
