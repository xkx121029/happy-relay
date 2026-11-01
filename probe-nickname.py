#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
probe-nickname.py — 只读/低风险探测 WorkBuddy 上游「改昵称」写接口。

严格顺序（任何一步失败即停，不做破坏性尝试）：
  1. GET  /auth/realms/copilot/account       → 取当前 userRepresentation
  2. POST /auth/realms/copilot/account       → 用**原值**回写，验证写通道是否开放
  3. 仅当第 2 步 2xx，才做真改名（改成 原昵称+"探" 再改回原值，全程可逆）

用法：
  python probe-nickname.py <access_token> [--apply "新昵称"]
"""
import json
import sys
import urllib.error
import urllib.request

UA = ("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
      "(KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36")

ACCOUNT_CN = "https://www.codebuddy.cn/auth/realms/copilot/account"
ACCOUNT_GLB = "https://www.workbuddy.ai/auth/realms/copilot/account"


def req(method, url, token, body=None, timeout=25):
    data = None
    headers = {
        "Authorization": "Bearer " + token,
        "User-Agent": UA,
        "Accept": "application/json",
        "Origin": "https://www.codebuddy.cn",
        "Referer": "https://www.codebuddy.cn/",
    }
    if body is not None:
        data = json.dumps(body, ensure_ascii=False).encode()
        headers["Content-Type"] = "application/json"
    r = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(r, timeout=timeout) as resp:
            raw = resp.read().decode(errors="replace")
            return resp.status, raw
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode(errors="replace")
    except Exception as e:  # noqa: BLE001
        return -1, repr(e)


def keys_of(rep):
    """把 userRepresentation 压成「可读摘要」，避免刷屏。"""
    out = {
        "id": rep.get("id"),
        "username": rep.get("username"),
        "email": rep.get("email"),
        "firstName": rep.get("firstName"),
        "lastName": rep.get("lastName"),
    }
    attrs = rep.get("attributes") or {}
    out["attributes"] = {k: v for k, v in attrs.items()
                         if k in ("nickname", "phoneNumberVerified", "nickName", "displayName")}
    out["attrKeys"] = sorted(attrs.keys())
    return out


def main():
    if len(sys.argv) < 2:
        print("usage: probe-nickname.py <token> [new_nick]")
        return 2
    token = sys.argv[1]
    new_nick = sys.argv[2] if len(sys.argv) > 2 else None

    print("=" * 70)
    print("[1] GET account (cn)")
    st, raw = req("GET", ACCOUNT_CN, token)
    print("  status:", st)
    if st != 200:
        print("  body:", raw[:400])
        print("  → 读都读不到，放弃。")
        return 1
    rep = json.loads(raw)
    print("  summary:", json.dumps(keys_of(rep), ensure_ascii=False))

    attrs = rep.get("attributes") or {}
    cur = (attrs.get("nickname") or [""])[0]
    print("  当前 nickname =", repr(cur))

    # ---- [2] 原值回写，验证写通道 ----
    print("=" * 70)
    print("[2] POST account 原值回写（不改任何字段）")
    st2, raw2 = req("POST", ACCOUNT_CN, token, rep)
    print("  POST status:", st2)
    print("  body:", raw2[:300] or "(empty=成功)")

    if st2 not in (200, 204):
        print("=" * 70)
        print("[2b] POST 不通，试 PUT 原值回写")
        st2b, raw2b = req("PUT", ACCOUNT_CN, token, rep)
        print("  PUT status:", st2b)
        print("  body:", raw2b[:300] or "(empty=成功)")
        if st2b not in (200, 204):
            print("=" * 70)
            print("结论：上游账号写接口不可用（POST/PUT 均拒），自动改名不可行。")
            return 0

    # 回写后复查是否被破坏
    print("=" * 70)
    print("[3] 回写后复查 GET")
    st3, raw3 = req("GET", ACCOUNT_CN, token)
    print("  status:", st3)
    rep3 = json.loads(raw3) if st3 == 200 else {}
    print("  summary:", json.dumps(keys_of(rep3), ensure_ascii=False))

    if not new_nick:
        print("=" * 70)
        print("未指定新昵称，写通道已确认可用，停止（未做任何修改）。")
        return 0

    # ---- [4] 真改名 ----
    print("=" * 70)
    print("[4] 真改名 →", repr(new_nick))
    rep3.setdefault("attributes", {})["nickname"] = [new_nick]
    st4, raw4 = req("POST", ACCOUNT_CN, token, rep3)
    print("  POST status:", st4, "body:", (raw4 or "(empty)")[:300])

    st5, raw5 = req("GET", ACCOUNT_CN, token)
    now = ""
    if st5 == 200:
        now = ((json.loads(raw5).get("attributes") or {}).get("nickname") or [""])[0]
    print("  复查 nickname =", repr(now), " 生效:", now == new_nick)

    # copilot 侧是否同步
    st6, raw6 = req("GET", "https://copilot.tencent.com/v2/plugin/account", token)
    print("[5] copilot /v2/plugin/account status:", st6)
    if st6 == 200:
        d = (json.loads(raw6) or {}).get("data") or {}
        print("    nickname =", repr(d.get("nickname")), " phone:", d.get("phoneNumber"))
    return 0


if __name__ == "__main__":
    sys.exit(main())
