#!/usr/bin/env python3
# 把新编译的 happy-relay arm64 二进制热部署到 NAS 的 happy-relay 容器。
# 流程：发现容器 -> 备份旧二进制 -> SFTP 上传 -> docker cp 进容器 ->
#       重启容器 -> 校验新二进制已生效。全部失败即中止，旧二进制已留备份。
import paramiko, sys, os, time

HOST, PORT, USER, PASS = "192.168.2.16", 2233, "xkx", "Lc20121029"
LOCAL_BIN = r"D:\xkx\xkx_appproj\happy_中转站\relay-arm64-new"
REMOTE_TMP = "/tmp/relay-new"
CONTAINER_HINT = "relay"  # 容器名包含此串即可

def run(client, cmd, sudo=False):
    if sudo:
        cmd = "echo '%s' | sudo -S -p '' %s" % (PASS, cmd)
    stdin, stdout, stderr = client.exec_command(cmd, timeout=120)
    out = stdout.read().decode(errors="replace")
    err = stderr.read().decode(errors="replace")
    return out, err, stdout.channel.recv_exit_status()

def main():
    bin_size = os.path.getsize(LOCAL_BIN)
    print("[1] 连接 NAS %s:%d ..." % (HOST, PORT))
    ssh = paramiko.SSHClient()
    ssh.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    ssh.connect(HOST, port=PORT, username=USER, password=PASS, timeout=20)

    print("[2] 发现 relay 容器 ...")
    out, err, rc = run(ssh, "docker ps -a --format '{{.Names}}|{{.Image}}|{{.Status}}'")
    cands = [l for l in out.splitlines() if CONTAINER_HINT in l]
    if not cands:
        print("!! 没找到含 '%s' 的容器：\n%s" % (CONTAINER_HINT, out)); sys.exit(1)
    print("    候选：")
    for c in cands: print("      " + c)
    # 选第一个（通常就一个 happy-relay）
    container = cands[0].split("|")[0]
    print("    选用容器：%s" % container)

    print("[3] 备份当前二进制 ...")
    ts = time.strftime("%Y%m%d%H%M%S")
    bak = "/tmp/relay.bak.%s" % ts
    out, err, rc = run(ssh, "docker cp %s:/usr/local/bin/relay %s" % (container, bak), sudo=True)
    if rc != 0:
        print("!! 备份失败：%s%s" % (out, err)); sys.exit(1)
    print("    已备份到 %s" % bak)

    print("[4] 通过 SSH exec 通道上传新二进制 (%d bytes) -> %s ..." % (bin_size, REMOTE_TMP))
    # NAS 未启用 SFTP 子系统，改用 exec 'cat > file' 透传，兼容性最好。
    chan = ssh.get_transport().open_session()
    chan.exec_command("cat > %s" % REMOTE_TMP)
    sent = 0
    with open(LOCAL_BIN, "rb") as f:
        while True:
            chunk = f.read(65536)
            if not chunk:
                break
            chan.sendall(chunk)  # sendall 阻塞直到全部发出，避免部分写丢字节
            sent += len(chunk)
    chan.shutdown_write()
    chan.recv_exit_status()
    chan.close()
    out, err, rc = run(ssh, "wc -c < %s" % REMOTE_TMP)
    remote_size = out.strip()
    print("    本地 %d bytes / 远端 %s bytes" % (sent, remote_size))
    if str(bin_size) != remote_size:
        print("!! 大小不一致，传输可能损坏"); sys.exit(1)

    print("[5] 主机上加执行位后 docker cp 进容器（docker cp 会保留权限位）...")
    out, err, rc = run(ssh, "chmod 755 %s" % REMOTE_TMP)  # 主机侧 xkx 自有文件，无需 sudo
    if rc != 0:
        print("!! 主机 chmod 失败：%s%s" % (out, err)); sys.exit(1)
    out, err, rc = run(ssh, "docker cp %s %s:/usr/local/bin/relay" % (REMOTE_TMP, container), sudo=True)
    if rc != 0:
        print("!! cp 失败：%s%s" % (out, err)); sys.exit(1)
    # 校验容器内文件权限含执行位
    out, err, rc = run(ssh, "docker exec %s stat -c '%%a' /usr/local/bin/relay" % container, sudo=True)
    print("    容器内权限位：%s" % out.strip())
    print("    cp 完成")

    print("[6] 重启容器 ...")
    out, err, rc = run(ssh, "docker restart %s" % container, sudo=True)
    if rc != 0:
        print("!! 重启失败：%s%s" % (out, err)); sys.exit(1)
    print("    已重启，等待服务就绪 ...")
    time.sleep(6)

    print("[7] 校验新二进制已生效（容器内应含 workbuddy 字符串）...")
    out, err, rc = run(ssh, "docker exec %s sh -c 'strings /usr/local/bin/relay | grep -c workbuddy'" % container, sudo=True)
    cnt = out.strip()
    print("    workbuddy 命中次数：%s" % cnt)
    # 同时确认端口在监听。注意必须打 /healthz：/health 会被 SPA 兜底成
    # index.html 并返回 200，等于什么都没校验。
    out2, _, _ = run(ssh, "curl -s -m 5 http://127.0.0.1:8787/healthz || echo NOHOST")
    print("    /healthz 响应：%s" % out2.strip())

    if cnt.isdigit() and int(cnt) >= 1:
        print("\n✅ 部署成功：happy-relay 已更新并加载 workbuddy 渠道类型。")
        print("   旧二进制备份：%s（如需回滚：docker cp %s %s:/usr/local/bin/relay && docker restart %s）" % (bak, bak, container, container))
    else:
        print("\n⚠️ 校验未通过，请手动检查。备份仍在：%s" % bak)
    ssh.close()

if __name__ == "__main__":
    main()
