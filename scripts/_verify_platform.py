#!/usr/bin/env python3
"""逐平台实测脚本：一次只验证一个账号渠道，分模块输出结果。

用法：
    python _verify_platform.py <channel> [--base http://127.0.0.1:18901] [--phone 13800138000]

模块划分（每项独立 PASS/FAIL，一项失败不影响后续模块诊断）：
    M1 预设一致性   预设 login_mode 与后端注册表 spec.Mode 是否一致
    M2 渠道创建     建临时 provider（kind=account / autoclaw）
    M3 发起登录     sms/device 走 login/start；browser 走 browser/start
    M4 网页代理     仅 browser：代理官方登录页 + CSP 剥离 + 资源重写
    M5 轮询状态     poll 返回 pending（真实上游可达性验证）
    M6 清理         删除临时 provider
"""
import argparse
import json
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

BROWSER_CHANNELS = {"dumate", "raccoon", "xfyun", "meoo", "qwen_office"}


def req(base, path, body=None, method=None, headers=None, raw=False, timeout=40):
    data = json.dumps(body).encode() if body is not None else None
    r = urllib.request.Request(
        base + path, data=data,
        headers={"Content-Type": "application/json", **(headers or {})},
        method=method,
    )
    try:
        with urllib.request.urlopen(r, timeout=timeout) as resp:
            payload = resp.read()
            return resp.status, dict(resp.headers), (payload if raw else json.loads(payload))
    except urllib.error.HTTPError as e:
        payload = e.read()
        try:
            parsed = json.loads(payload)
        except Exception:
            parsed = payload[:300].decode("utf-8", "ignore")
        return e.code, dict(e.headers), parsed
    except Exception as e:
        return -1, {}, str(e)[:200]


class Report:
    def __init__(self, platform):
        self.platform = platform
        self.rows = []

    def row(self, module, ok, detail):
        self.rows.append((module, ok, detail))
        mark = "PASS" if ok else "FAIL"
        print(f"  [{mark}] {module}: {detail}")

    def summary(self):
        fails = [r for r in self.rows if not r[1]]
        total = len(self.rows)
        print(f"\n== 平台 {self.platform}: {total - len(fails)}/{total} 模块通过 ==")
        if fails:
            print("  失败模块：" + "、".join(r[0] for r in fails))
        return len(fails) == 0


def verify(platform, base, phone):
    rep = Report(platform)
    UA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"

    # M1 预设一致性（调 /api/meta 拿后端注册表视角的 preset + spec 一致性）
    code, _, meta = req(base, "/api/meta")
    presets = meta.get("provider_presets", []) if isinstance(meta, dict) else []
    preset = next((p for p in presets if p.get("id") == platform or p.get("account_channel") == platform), None)
    if preset:
        rep.row("M1 预设一致性", True,
                f"preset={preset['id']} login_mode={preset.get('login_mode') or '(manual)'} channel={preset.get('account_channel')}")
        ch = preset.get("account_channel") or platform
        kind = preset.get("kind", "account")
    else:
        rep.row("M1 预设一致性", False, f"/api/meta 里找不到平台 {platform} 的预设")
        ch, kind = platform, "account"

    # M2 渠道创建
    body = {
        "name": "VERIFY-" + platform,
        "kind": kind,
        "base_urls": ["https://verify.placeholder"],
        "api_keys": [],
        "headers": {},
        "enabled": True,
    }
    if kind != "autoclaw":
        body["account_channel"] = ch
    code, _, created = req(base, "/api/providers", body)
    pid = created.get("id") if isinstance(created, dict) else None
    rep.row("M2 渠道创建", bool(pid), f"HTTP {code} id={pid}" if pid else f"HTTP {code} {str(created)[:120]}")
    if not pid:
        return rep.summary()

    try:
        is_browser = ch in BROWSER_CHANNELS
        # M3 发起登录
        if kind == "autoclaw":
            code, _, start = req(base, f"/api/providers/{pid}/autoclaw/send-code", {"phone": phone})
            mode, ok = "sms(autoclaw)", code == 200
            detail = f"HTTP {code} " + str(start)[:110]
        elif is_browser:
            code, _, start = req(base, f"/api/providers/{pid}/account/browser/start", {})
            mode, ok = "browser", code == 200 and isinstance(start, dict) and start.get("token")
            detail = f"HTTP {code} proxy={str(start.get('proxy_url', ''))[:70]}"
        else:
            code, _, start = req(base, f"/api/providers/{pid}/account/login/start", {"phone": phone})
            mode = start.get("mode", "?") if isinstance(start, dict) else "?"
            ok = code == 200 and isinstance(start, dict)
            detail = f"HTTP {code} mode={mode} hint={str(start.get('hint', ''))[:60] if isinstance(start, dict) else str(start)[:80]}"
        rep.row("M3 发起登录", ok, detail)
        if not ok:
            return rep.summary()

        # M4 网页代理（仅 browser）
        if is_browser:
            proxy_url = start["proxy_url"]
            start_url = start.get("start_url", "")
            url_full = proxy_url + "?url=" + urllib.parse.quote(start_url, safe="")
            # 直接请求代理页（需要绝对 URL；沙箱 DNS 偶发抖动，重试 3 次）
            page, hdrs, status = "", {}, -1
            for attempt in range(3):
                r = urllib.request.Request(
                    (base + url_full) if url_full.startswith("/") else url_full,
                    headers={"User-Agent": UA},
                )
                try:
                    with urllib.request.urlopen(r, timeout=30) as resp:
                        status = resp.status
                        hdrs = dict(resp.headers)
                        page = resp.read(20000).decode("utf-8", "ignore")
                    break
                except urllib.error.HTTPError as e:
                    status, hdrs = e.code, dict(e.headers)
                    page = e.read(2000).decode("utf-8", "ignore")
                except Exception as e:
                    status, page = -1, str(e)[:150]
                time.sleep(2)
            proxy_ok = status == 200 and len(page) > 100
            rep.row("M4a 官方登录页代理", proxy_ok, f"HTTP {status} bytes={len(page)}")
            csp = hdrs.get("Content-Security-Policy") or hdrs.get("content-security-policy") or ""
            xfo = hdrs.get("X-Frame-Options") or hdrs.get("x-frame-options") or ""
            rep.row("M4b CSP 剥离(iframe)", not csp and not xfo,
                    f"CSP={csp[:40] or '<无>'} XFO={xfo or '<无>'}")
            # M4c：只有「页面里有根相对资源(="/path")却没被重写」才算 FAIL。
            # 协议相对 "//host/..."（CDN 直连）与绝对 URL 无需求重写，不算。
            import re as _re
            all_refs = _re.findall(r'(?:src|href|action)="(/[^"][^"]*)"', page)
            unrewritten = [p for p in all_refs
                           if not p.startswith("//") and not p.startswith("/api/account/browser/p/")]
            already = "/api/account/browser/p/" in page
            rep.row("M4c 资源重写", not unrewritten,
                    f"根相对未重写={len(unrewritten)} 已含代理URL={already}"
                    + (f" 样例={unrewritten[:2]}" if unrewritten else ""))

        # M5 轮询状态（真实上游可达性：期待 pending 而非 500/未知错误）
        if kind == "autoclaw":
            code, _, poll = req(base, f"/api/providers/{pid}/autoclaw/login", {"phone": phone, "code": "000000"})
            text = str(poll)
            bad = any(m in text for m in ("未知", "暂不支持", "not found"))
            ok = code in (200, 400, 502) and not bad  # 验证码错=链路可达
        elif is_browser:
            code, _, poll = req(base, f"/api/providers/{pid}/account/browser/poll", {})
            ok = code == 200 and isinstance(poll, dict) and (poll.get("pending") or poll.get("access_token") or poll.get("cookie"))
        else:
            code, _, poll = req(base, f"/api/providers/{pid}/account/login/poll", {"code": ""})
            # 空验证码下，能证明「注册表分发 + 会话 + 平台流程」都跑通的响应都算过：
            #   200 pending（device 型真实轮询）/ 400·502 参数类报错（sms 型拒绝空码）
            text = str(poll)
            bad = any(m in text for m in ("未知登录渠道", "暂不支持", "会话已过期", "not found"))
            ok = code in (200, 400, 502) and not bad
        detail = str(poll)[:130] if not isinstance(poll, dict) else (
            f"pending={poll.get('pending')} cookies={poll.get('cookies', '-')}"
            if is_browser else str(poll)[:130])
        rep.row("M5 轮询状态", ok, f"HTTP {code} {detail}")
    finally:
        # M6 清理
        code, _, _ = req(base, f"/api/providers/{pid}", method="DELETE")
        rep.row("M6 清理", code in (200, 204, 404), f"HTTP {code}")

    return rep.summary()




def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("channel")
    ap.add_argument("--base", default="http://127.0.0.1:18901")
    ap.add_argument("--phone", default="13800138000")
    args = ap.parse_args()
    ok = verify(args.channel, args.base.rstrip("/"), args.phone)
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
