# happy-relay 部署手册

> 面向执行者（人或 Agent）。按顺序照抄命令即可完成发版，不需要额外判断。
> 所有路径均为实际使用路径，最后核对时间：2026-12-10。

---

## 0. 环境事实（先读，别猜）

| 项 | 值 |
|---|---|
| 代码根目录 | `D:/xkx/xkx_appproj/happy_中转站` |
| 目标机 | 群晖 NAS `192.168.2.16`，型号 DH4300PLUS-xkx（arm64） |
| SSH | `ssh -p 2233 xkx@192.168.2.16`，**已配置免密公钥，可直接登录** |
| 凭据兜底 | 密码认证参数写在 `scripts/deploy_nas.py` 头部，勿再抄到别处 |
| 容器名 | `happy-relay` |
| 镜像名 | `happy-relay:arm64`（**在跑的就是这个 tag**） |
| 编排文件 | `/volume1/docker/happy-relay/docker-compose.yaml`（是 `.yaml`，不是 `.yml`） |
| 数据目录 | `/volume1/docker/happy-relay/data` → 容器内 `/data` |
| 网络模式 | `network_mode: host`，**没有端口映射**，NAS 的 8787 就是服务端口 |
| 对外地址 | `https://model.iepose.cn`（节点小宝穿透，见 §5） |
| 本机工具链 | Go 1.26.2、Node v22.23.4、Docker 29.2.1（Windows，git bash） |

**NAS 上没有 Dockerfile**，`docker compose build` 会失败。镜像是在本机交叉编译好二进制、传到 NAS `/tmp`、再用一个两行的临时 Dockerfile 叠层构建出来的（见 §2 第 4 步）。

---

## 1. 选哪条路线

| 路线 | 什么时候用 | 停机 | 命令出处 |
|---|---|---|---|
| A 本机直跑 | 本地调试，不碰 NAS | — | §3.1 |
| B 热替换二进制 | **只改 Go 代码**，最小改动上线 | 容器重启 ~5s | `scripts/deploy_nas.py` |
| C **二进制 + 叠层镜像** | 改了前端、或想固化一个回滚点 | 重建 ~30s | §2 全流程（**默认走这条**） |
| D 全新机器 / fresh 镜像 | 换机器、镜像体积失控要 squash | 重建 ~1min | §4 |

> 判据：**本次改动是否包含 `web/`**。包含就必须走 C（前端产物 embed 在二进制里，且要先 `npm run build`）。只改 `internal/` 或 `cmd/` 可以走 B。

---

## 2. 标准发版流程（改代码 → 上线）

### Step 0 预检（30 秒，别跳过）

```bash
cd "D:/xkx/xkx_appproj/happy_中转站"
git status --short          # 确认改动范围，有没有误改 web/vite.config.ts
git log --oneline -3
curl -s -m 5 https://model.iepose.cn/healthz   # 线上当前是否健康，不健康先查再发
```

### Step 1 前端构建

```bash
cd web && npm install && npm run build && cd ..
```

- `npm run build` 实际是 `vite build && node scripts/prune-dist.mjs`，**两步缺一不可**。`prune-dist.mjs` 负责删掉死 chunk，不删的话废弃代码会被打进二进制。
- 产物落在 `internal/api/webdist/`，由 `//go:embed all:webdist` 内嵌。
- **不要改 `web/vite.config.ts` 里的 `emptyOutDir: false`**：改成 true 会触发沙箱 safe-delete 超时，构建直接卡死。残留文件交给 `prune-dist.mjs`。
- 只改后端时可跳过本步，但确认 `internal/api/webdist/` 非空（里面有占位 `index.html` 保证 embed 能过）。

### Step 2 交叉编译 arm64

```bash
export GOCACHE=/tmp/gocache GOPATH=/tmp/gopath
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -ldflags "-s -w" -o relay-linux-arm64 ./cmd/relay
sha256sum relay-linux-arm64    # 记下这个值，Step 6 要用
```

⚠️ **`CGO_ENABLED=0` 绝对不能漏**。SQLite 走 `modernc.org/sqlite` 纯 Go 实现，开 CGO 编出来的产物在容器里报 `exec format error` 或找不到动态库。
⚠️ `GOOS`/`GOARCH` 也不能漏，本机是 windows/amd64。

### Step 3 上传到 NAS 并校验

NAS 未启用 SFTP 子系统，**必须走 SSH exec 管道**（scp/sftp 会失败）：

```bash
cd "D:/xkx/xkx_appproj/happy_中转站"
ssh -p 2233 xkx@192.168.2.16 'cat > /tmp/relay-new' < relay-linux-arm64
ssh -p 2233 xkx@192.168.2.16 'chmod 755 /tmp/relay-new; sha256sum /tmp/relay-new; wc -c < /tmp/relay-new'
```

**本地与远端 sha256 必须一致**。不一致说明传输被截断，重传，不要带着继续往下做（NAS 侧静默丢字节是发生过的）。

### Step 4 建回滚点 + 叠层构建镜像

```bash
TS=$(date +%Y%m%d-%H%M)
ssh -p 2233 xkx@192.168.2.16 "
  docker tag happy-relay:arm64 happy-relay:rollback-$TS &&
  cat > /tmp/Dockerfile.relaynew <<'EOF'
# syntax=docker/dockerfile:1
FROM happy-relay:arm64
COPY --chmod=755 relay-new /usr/local/bin/relay
COPY --chmod=755 relay-new /app/relay
EOF
  cd /tmp && docker build -f Dockerfile.relaynew -t happy-relay:arm64 . &&
  docker images happy-relay:arm64 --format '{{.ID}} {{.Size}}'
"
```

- `docker tag` 是**唯一**的回滚保险，先 tag 再 build，顺序不能反。
- 构建上下文是 `/tmp`，所以 `relay-new` 必须已经在 `/tmp`（Step 3 已放）。
- ⚠️ **必须用 `COPY --chmod=755`，不能写 `RUN chmod 755`**。群晖 Docker 在 userns 下拒绝 `RUN chmod`，报 `Operation not permitted`，构建直接失败；`--chmod` 由 BuildKit 在拷贝阶段设权限位，不受该限制。首行 `# syntax=docker/dockerfile:1` 用来确保走 BuildKit。
- 两个 `COPY` 目标都要写：`/usr/local/bin/relay` 是 ENTRYPOINT，`/app/relay` 是历史遗留路径，漏了会出现「镜像更新了但跑的还是旧二进制」的错觉。
- 叠层方式会让镜像每发一次大 ~2MB，见 §6 体积治理。

### Step 5 上线

```bash
ssh -p 2233 xkx@192.168.2.16 "
  cd /volume1/docker/happy-relay &&
  docker compose -f docker-compose.yaml up -d --force-recreate
"
```

必须带 `--force-recreate`：镜像 tag 没变（还是 `arm64`），不加这个参数 compose 可能判定「无变化」而跳过重建容器。

### Step 6 验证（四项全过才算成功）

```bash
# 1 容器在跑，不是 Restarting
ssh -p 2233 xkx@192.168.2.16 "docker ps --filter name=happy-relay --format '{{.Status}}'"

# 2 健康探针（必须打 /healthz，见下方警告）
ssh -p 2233 xkx@192.168.2.16 "curl -s -m 5 http://127.0.0.1:8787/healthz"
# 期望：{"status":"ok","time":"..."}

# 3 二进制确实换了 —— sha256 与 Step 2 记下的值一致
ssh -p 2233 xkx@192.168.2.16 "docker exec happy-relay sha256sum /usr/local/bin/relay"

# 4 真实链路：取一个秘钥打一次最小对话
#    面板 /api/* 需 X-Admin-Password，/open/v1/* 需 hk_ token
#    curl -s -X POST http://127.0.0.1:8787/open/v1/keys?reveal=1  -> 拿 sk-
#    curl -s http://127.0.0.1:8787/v1/chat/completions \
#      -H 'Authorization: Bearer sk-xxx' -H 'Content-Type: application/json' \
#      -d '{"model":"<已有模型>","messages":[{"role":"user","content":"hi"}],"max_tokens":16}'
```

> ⚠️ **探针只能打 `/healthz`**。`/health` 会被 SPA 兜底返回 `index.html` + 200，看着通了实际什么都没验。
> ⚠️ `/api/*` 和 `/open/v1/*` 未授权统一 401，**不能用 401/404 判断路由是否注册成功**。

### Step 7 收尾

- 记一笔：本次 tag 名（`rollback-$TS`）、sha256、验证结果。
- 失败的 `rollback-*` 镜像不要立刻全删，保留最近 3 个即可（见 §6）。

---

## 3. 其他两条路线

### 3.1 本机直跑（调试用）

```bash
cd web && npm install && npm run build && cd ..
go build -o relay.exe ./cmd/relay
./relay.exe            # 默认 :8787，数据在 ./data
```

### 3.2 只改后端时的热替换（最小停机）

```bash
python scripts/deploy_nas.py
```
脚本做的事：发现容器 → `docker cp` 备份旧二进制到 `/tmp/relay.bak.<ts>` → SSH exec 上传 → `chmod 755` → `docker cp` 进容器 → `docker restart` → 校验。
**前置**：把新二进制改名为 `relay-arm64-new` 放在仓库根目录（脚本里 `LOCAL_BIN` 是硬编码路径）。
注意它不走镜像，所以**不会产生回滚 tag**，回滚只能靠它自己留的 `/tmp/relay.bak.*`。

---

## 4. 全新机器 / fresh 镜像（体积失控时用）

从零到能用的最短路径：

```bash
# 本机：交叉编译 arm64 镜像包（需要 buildx，Docker Desktop 自带）
./deploy/build-arm64.sh            # 产物 happy-relay-arm64.tar
scp -P 2233 happy-relay-arm64.tar xkx@192.168.2.16:/tmp/     # 大文件可用 ssh cat 管道
ssh -p 2233 xkx@192.168.2.16 "docker load -i /tmp/happy-relay-arm64.tar"

# NAS：写 compose（照抄 §7 的内容），启动
ssh -p 2233 xkx@192.168.2.16 "mkdir -p /volume1/docker/happy-relay/data"
ssh -p 2233 xkx@192.168.2.16 "cd /volume1/docker/happy-relay && docker compose -f docker-compose.yaml up -d"
```

`build-arm64.sh` 的构建阶段跑在 `BUILDPLATFORM`（不模拟），只有运行镜像是 arm64，速度接近原生；`--push` 可直推仓库，`IMAGE=`/`TAG=` 覆盖命名。

**squash 现有 852MB 镜像**（会丢掉 `FROM` 链）——NAS 上已有干净模板 `/tmp/Dockerfile.fresh`：

```bash
ssh -p 2233 xkx@192.168.2.16 "
  docker tag happy-relay:arm64 happy-relay:rollback-\$(date +%Y%m%d)-squash &&
  docker build -f /tmp/Dockerfile.fresh -t happy-relay:arm64 /tmp &&
  cd /volume1/docker/happy-relay && docker compose -f docker-compose.yaml up -d --force-recreate
"
```
它基于 `alpine:3.21.8` 重建，需要 `/tmp/relay-sslcerts`（ca 证书目录）和 `/tmp/relay-new` 同时存在。**执行前务必确认 `docker run --rm happy-relay:arm64 ...` 能起，否则先别 squash**——镜像缩小后体积会回到 ~25MB。

---

## 5. 运行时配置

NAS 上实际生效的 `docker-compose.yaml`（照抄即可）：

```yaml
services:
  relay:
    image: happy-relay:arm64
    container_name: happy-relay
    restart: unless-stopped
    network_mode: host
    environment:
      RELAY_ADDR: ":8787"
      RELAY_DATA_DIR: "/data"
      RELAY_DB: "/data/relay.db"
      RELAY_PUBLIC_URL: "https://model.iepose.cn"
      RELAY_TIMEOUT: "600"
      RELAY_VIDEO_POLL: "10"
      RELAY_MAX_LOG_ROWS: "20000"
      RELAY_DISABLE_LOG_BODY: "0"
      TZ: "Asia/Shanghai"
    volumes:
      - /volume1/docker/happy-relay/data:/data
```

| 变量 | 默认 | 说明 |
|---|---|---|
| `RELAY_ADDR` | `:8787` | 监听地址 |
| `RELAY_DATA_DIR` / `RELAY_DB` | `/data` / `/data/relay.db` | 数据目录，必须挂卷，删容器不丢数据 |
| `RELAY_PUBLIC_URL` | 空=按 Host 推断 | **生产必配**，账号渠道 OAuth 回调要拼绝对地址 |
| `RELAY_ADMIN_PASSWORD` | 空 | 忘记面板密码时的兜底通道，设置页里配的优先 |
| `RELAY_TIMEOUT` | `600` | 单次上游请求兜底超时（秒） |
| `RELAY_MAX_LOG_ROWS` | `20000` | 明细日志上限，超出部分归档进 `usage_daily` |
| `RELAY_BREAKER_FAILS` / `RELAY_BREAKER_COOLDOWN` | 内置 | 渠道级熔断阈值 / 冷却秒数 |
| `RELAY_TLS_CERT` / `RELAY_TLS_KEY` | 空 | 配了才启 HTTPS（自动 HTTP/2） |
| `RELAY_H2C` | `0` | **保持关闭**，穿透边缘协商不上，开了纯属多一层 |
| `RELAY_ALERT_WEBHOOK` | 空 | 告警推送地址 |
| `RELAY_ANTIBAN` | 内置 | 反风控/防连坐开关 |

`deploy/docker-compose.yml` 是仓库里的参考版（`ports` 映射 + `build.context`），**NAS 上不用它**，两者不要混。

---

## 6. 公网暴露与镜像治理

**链路**：`model.iepose.cn` → 节点小宝边缘 `8.148.23.60` → NAS:8787。Cloudflare 不在这条链路上（NAS 上那个 cloudflared 是别的用途，别被误导）。

- **API 流量走异地组网（raw TCP）**：内网穿透模式有 300s 硬顶，且会扣住流式首帧和 15s 心跳直到上游真出字，不适合 API。
- 内网穿透（HTTP）只留给「人看面板」。
- 细节与三类坑见 `docs/TUNNEL.md`。

**镜像体积**：每次叠层 build 都会新增一层（当前已从 25MB 涨到 852MB）。规则：
- 每 10 次发版或超过 1GB，用 §4 的 squash 重建一次。
- `docker image prune -f` 只清 dangling，`rollback-*` 是 tag 不会被清，需手动 `docker rmi`，**保留最近 3 个**。

---

## 7. 回滚（1 分钟内）

```bash
# 列出回滚点
ssh -p 2233 xkx@192.168.2.16 "docker images happy-relay --format '{{.Tag}} {{.CreatedSince}}' | head -5"

# 回滚到指定 tag
ssh -p 2233 xkx@192.168.2.16 "
  docker tag happy-relay:rollback-20261210-1842 happy-relay:arm64 &&
  cd /volume1/docker/happy-relay && docker compose -f docker-compose.yaml up -d --force-recreate &&
  curl -s -m 5 http://127.0.0.1:8787/healthz
"
```

热替换路线（§3.2）的回滚：
```bash
ssh -p 2233 xkx@192.168.2.16 "docker cp /tmp/relay.bak.<ts> happy-relay:/usr/local/bin/relay && docker restart happy-relay"
```

**数据不受影响**：回滚只换镜像/二进制，`/volume1/docker/happy-relay/data` 不动。但**不要**跨大版本回滚数据库 schema（新版本可能已迁移表结构），不确定时先备份：
```bash
ssh -p 2233 xkx@192.168.2.16 "cd /volume1/docker/happy-relay/data && sudo tar czf /tmp/data-\$(date +%Y%m%d).tgz ."
```

---

## 8. 故障排查

| 现象 | 根因 | 处理 |
|---|---|---|
| 容器 `Restarting` 循环 | 漏 `CGO_ENABLED=0`，或编成 amd64 | 重编，`docker logs happy-relay` 里会有 `exec format error` |
| 面板还是旧界面 | 只编了 Go 没跑 `npm run build` | 补 Step 1 后整条重走 |
| 镜像建不起来 | 在 NAS 上跑 `compose build`，它没 Dockerfile | 用 §2 Step 4 的临时 Dockerfile，上下文 `/tmp` |
| 构建报 `RUN chmod: Operation not permitted` | 群晖 userns 限制 | 改用 `COPY --chmod=755`，见 §2 Step 4 |
| 镜像更新了但跑的还是旧程序 | 只覆盖了 `/usr/local/bin/relay`，漏了 `/app/relay` | 两个路径都 `COPY`，或直接 `docker exec happy-relay sha256sum` 比对 |
| `compose up -d` 没生效 | tag 没变，compose 判定无变化 | 加 `--force-recreate` |
| `/health` 返回 200 但服务挂的 | SPA 兜底返回 index.html | 一律用 `/healthz` |
| `/api/*` 全 401 | 缺 `X-Admin-Password` / `hk_` token，不是路由错 | 带对凭据重试，别据此判断接口不存在 |
| 大文件上传后二进制残缺 | SSH 管道部分写 | Step 3 的 sha256 比对必须做 |
| 数据目录读写报权限 | 属主 `uid 10001`、`mode 600` | **不要 chown/改权限**，查库用 `sudo cp` 出主库+wal+shm 到 `/tmp` 再读，读完删 |
| 前端本地构建卡死 | 有人把 `emptyOutDir` 改成 true | 改回 `false` |
| Windows 下 ssh 传文件失败 | 用 cmd.exe 或路径含中文 | 全程在 git bash 里跑，路径加引号 |

---

## 9. 铁律（自动化 Agent 必读）

1. **`CGO_ENABLED=0` + `GOOS=linux` + `GOARCH=arm64`**，三个都不能漏。
2. **先 tag 回滚点再 build**，顺序反了就没有退路。
3. **前端改动必须先 `npm run build`**，embed 的是构建产物不是源码。
4. **上传后必须比 sha256**，NAS 没 SFTP，静默截断发生过。
5. **探针只认 `/healthz`**；`/health` 是假的。
6. **401 不代表路由不存在**，别拿它判断注册成功。
7. **别在 NAS 上跑 `compose build`**，那儿没有 Dockerfile。
8. **Dockerfile 里只许 `COPY --chmod=755`，禁止 `RUN chmod`**，群晖会拒。
9. **别动 `web/vite.config.ts` 的 `emptyOutDir: false`**。
10. **别动 data 目录的属主和权限**。
11. **`RELAY_PUBLIC_URL` 必须有值**，否则账号渠道的 OAuth 回调会拼错地址。
12. **对外调用的接口变更要同步 `docs/API.md` 和 `docs/OPEN_API.md`**。
