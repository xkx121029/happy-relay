#!/usr/bin/env python3
# 为 catalog 中没有官方 logo 的上游抓取站点 favicon，存到 web/public/logos/fav/<id>.<ext>。
# 抓取顺序：/favicon.ico → 解析首页 <link rel=icon> → icon.horse → api.iowen.cn。
# 幂等：已有文件的 id 跳过（--force 重抓）。
# 最后生成 web/src/logo_fav.ts（id → 文件名映射，logo.ts 消费）。
import gzip
import json
import re
import sys
import time
import urllib.parse
import urllib.request
from concurrent.futures import ThreadPoolExecutor, as_completed
from pathlib import Path

ROOT = Path(__file__).parent
sys.path.insert(0, str(ROOT))
import _gen_catalog_presets as gen  # 复用 resolve_icon / project_ids / CAT

FAV_DIR = ROOT / 'web' / 'public' / 'logos' / 'fav'
OUT_TS = ROOT / 'web' / 'src' / 'logo_fav.ts'
MAX_BYTES = 300_000
UA = {
    'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36',
    'Accept': 'image/*,*/*;q=0.8',
    'Accept-Language': 'zh-CN,zh;q=0.9',
}

FORCE = '--force' in sys.argv


def http_get(url, timeout=12):
    req = urllib.request.Request(url, headers=UA)
    with urllib.request.urlopen(req, timeout=timeout) as r:
        ct = (r.headers.get('Content-Type') or '').split(';')[0].strip().lower()
        data = r.read(MAX_BYTES + 1)
        return ct, data, r.geturl()


def ext_of(ct, url, data):
    head = data[:512]
    if b'<svg' in head or head.lstrip().startswith(b'<?xml') or ct == 'image/svg+xml' or url.endswith('.svg'):
        return '.svg'
    if data[:4] == b'\x00\x00\x01\x00' or ct in ('image/x-icon', 'image/vnd.microsoft.icon'):
        return '.ico'
    if data[:8] == b'\x89PNG\r\n\x1a\n' or ct == 'image/png':
        return '.png'
    if data[:3] == b'\xff\xd8\xff' or ct in ('image/jpeg', 'image/jpg'):
        return '.jpg'
    if data[:4] == b'RIFF' and data[8:12] == b'WEBP':
        return '.webp'
    if data[:6] in (b'GIF87a', b'GIF89a'):
        return '.gif'
    return ''


def origin_of(entry, prefer_doc=False):
    keys = ('doc', 'api') if prefer_doc else ('api', 'doc')
    for k in keys:
        u = gen.strip_aff(entry.get(k, '') or '')
        if u and u.startswith('http'):
            m = re.match(r'(https?://[^/]+)', u)
            if m and not re.search(r'127\.0\.0\.1|localhost|\$\{', m.group(1)):
                return m.group(1)
    return ''


LINK_RE = re.compile(
    r'<link[^>]+rel=["\'][^"\']*(?:icon|apple-touch-icon[^"\']*)["\'][^>]*>', re.I)
HREF_RE = re.compile(r'href=["\']([^"\']+)["\']', re.I)


def link_icons(html, base):
    out = []
    for tag in LINK_RE.findall(html):
        m = HREF_RE.search(tag)
        if m and m.group(1) and not m.group(1).startswith('data:'):
            out.append(urllib.parse.urljoin(base, m.group(1)))
    return out


_host_cache = {}


def fetch_host_favicon(origin):
    """一个 host 只抓一次，返回 (bytes, ext) 或 None。"""
    if origin in _host_cache:
        return _host_cache[origin]
    result = None
    try:
        ct, data, final = http_get(origin + '/favicon.ico')
        ext = ext_of(ct, final, data)
        if ext and 0 < len(data) <= MAX_BYTES:
            result = (data, ext)
    except Exception:
        pass
    if not result:
        try:
            ct, html, _ = http_get(origin + '/', timeout=10)
            if 'html' in ct or b'<link' in html[:8000]:
                for u in link_icons(html.decode('utf-8', 'ignore'), origin + '/')[:4]:
                    try:
                        ct2, data2, final2 = http_get(u, timeout=10)
                        ext2 = ext_of(ct2, final2, data2)
                        if ext2 and 0 < len(data2) <= MAX_BYTES:
                            result = (data2, ext2)
                            break
                    except Exception:
                        continue
        except Exception:
            pass
    if not result:
        host = origin.split('//', 1)[1]
        for svc in (f'https://icons.duckduckgo.com/ip3/{host}.ico',
                    f'https://icon.horse/icon/{host}',
                    f'https://api.iowen.cn/favicon/{host}.png'):
            try:
                ct, data, final = http_get(svc, timeout=10)
                ext = ext_of(ct, final, data)
                if ext and 0 < len(data) <= MAX_BYTES:
                    result = (data, ext)
                    break
            except Exception:
                continue
    _host_cache[origin] = result
    return result


def main():
    FAV_DIR.mkdir(parents=True, exist_ok=True)
    cat = json.loads(gzip.open(gen.CAT, 'rb').read())
    existing = gen.project_ids()

    targets = []
    for cid, entry in sorted(cat.items()):
        if cid in existing or gen.ALIAS.get(cid) in existing:
            continue
        if gen.resolve_icon(cid, entry.get('name') or cid):
            continue  # 有官方 logo，不抓 favicon
        if not origin_of(entry):
            continue
        targets.append(cid)

    print(f'待抓取 {len(targets)} 个上游 favicon')
    ok = fail = skip = 0
    errors = []

    def work(cid):
        entry = cat[cid]
        # 幂等：任何扩展名已存在即跳过
        if not FORCE and any(FAV_DIR.glob(f'{cid}.*')):
            return (cid, 'skip', '')
        origin = origin_of(entry)
        r = fetch_host_favicon(origin) if origin else None
        if not r:
            # api 域名死了/屏蔽时，用 doc（官网）域名再试
            doc_origin = origin_of(entry, prefer_doc=True)
            if doc_origin and doc_origin != origin:
                r = fetch_host_favicon(doc_origin)
        if not r:
            return (cid, 'fail', origin)
        data, ext = r
        (FAV_DIR / f'{cid}{ext}').write_bytes(data)
        return (cid, 'ok', ext)

    t0 = time.time()
    with ThreadPoolExecutor(max_workers=16) as ex:
        futs = {ex.submit(work, cid): cid for cid in targets}
        done = 0
        for fut in as_completed(futs):
            cid, status, info = fut.result()
            done += 1
            if status == 'ok':
                ok += 1
            elif status == 'fail':
                fail += 1
                errors.append(f'{cid} ({info})')
            else:
                skip += 1
            if done % 40 == 0:
                print(f'  进度 {done}/{len(targets)}  ok={ok} fail={fail} skip={skip}  {time.time()-t0:.0f}s')

    print(f'完成：ok={ok} fail={fail} skip={skip}  耗时 {time.time()-t0:.0f}s')
    if errors:
        print('失败清单：')
        for e in errors:
            print(' ', e)

    # 生成 logo_fav.ts（同 id 多扩展名时按 svg>png>webp>jpg>gif>ico 去重）
    prio = {'.svg': 0, '.png': 1, '.webp': 2, '.jpg': 3, '.gif': 4, '.ico': 5}
    best = {}
    for p in FAV_DIR.iterdir():
        if not p.is_file():
            continue
        cur = best.get(p.stem)
        if cur is None or prio.get(p.suffix, 9) < prio.get(cur.suffix, 9):
            best[p.stem] = p
    files = sorted(best.values(), key=lambda p: p.stem)
    lines = [
        '// 自动生成：python _fetch_favicons.py —— catalog 长尾上游的站点 favicon。',
        '// 构建期抓取、随 go:embed 打包（离线可用）。请勿手改。',
        'export const FAV_FILES: Record<string, string> = {',
    ]
    for f in files:
        # 键与预设 Icon 字段一致（fav/<id>），值为相对 /logos/ 的完整文件路径
        lines.append(f"  'fav/{f.stem}': 'fav/{f.name}',")
    lines.append('}')
    OUT_TS.write_text('\n'.join(lines) + '\n', encoding='utf-8', newline='\n')
    print(f'生成 {OUT_TS}（{len(files)} 条）')


if __name__ == '__main__':
    main()
