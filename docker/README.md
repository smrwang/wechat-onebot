# Docker 部署

## 架构前提（先读这一节）

本适配器是**旁路读取方**，不是微信容器。

```
┌────────────────────── 宿主机 ──────────────────────┐
│                                                     │
│   /opt/wechat/wechat  ← 微信在这里跑，正常登录      │
│          │                                          │
│          │ /proc/<pid>/mem（已解密 SQLite 页）       │
│          ▼                                          │
│   ┌──────────────┐                                  │
│   │ 容器          │  pid: host + CAP_SYS_PTRACE     │
│   │ wechat-onebot │  只读读内存，不写任何微信数据     │
│   └──────────────┘                                  │
│          │ 127.0.0.1:5700                           │
└──────────┼──────────────────────────────────────────┘
           ▼
      你的 bot 框架
```

**容器里没有微信，也不需要 X 服务器。** 镜像只有 ~80 MB（Debian slim + Go 二进制）。

---

## 为什么需要 `pid: host` + `CAP_SYS_PTRACE`

读数据的方式是 `pread(/proc/<微信pid>/mem, ...)`。这要求：

1. **能看到微信进程** → 与微信共享 PID 命名空间（`pid: host`）
2. **有权限读它的内存** → `CAP_SYS_PTRACE`

这不是"多加权限图方便"，是数据源的唯一通路。少了任何一个，适配器会正常运行但拿不到数据（如实报 `1403`）。

**宿主的 `kernel.yama.ptrace_scope` 必须是 0 或 1。** 检查：

```bash
cat /proc/sys/kernel/yama/ptrace_scope   # 期望 0
```

如果是 2/3，需要（二选一）：
```bash
# 临时
sudo sysctl -w kernel.yama.ptrace_scope=0
# 永久
echo 'kernel.yama.ptrace_scope=0' | sudo tee /etc/sysctl.d/99-ptrace.conf
```

---

## 部署步骤

### 1. 安装 Docker

```bash
# Ubuntu / Debian
sudo apt-get update
sudo apt-get install -y docker.io docker-compose-v2
sudo systemctl enable --now docker
# 可选：当前用户加入 docker 组（免 sudo）
sudo usermod -aG docker $USER && newgrp docker
```

### 2. 准备环境变量

在 `docker/` 目录下建 `.env`：

```bash
WXOB_TOKEN=换成你自己的强随机串
WXOB_WX_PID=          # 留空自动探测
WXOB_FILES_HOST=/home/你的用户名/文档/xwechat_files
WXOB_DATA_HOST=./data
WXOB_PORT=5700
```

> `WXOB_TOKEN` 必须显式设置。compose 里写的是 `${WXOB_TOKEN:?...}`，缺失会直接启动失败——这是故意的，避免无鉴权裸奔。

### 3. 构建并启动

```bash
cd docker
docker compose build
docker compose up -d
docker compose logs -f
```

### 4. 验证

```bash
# 健康检查
docker inspect --format '{{.State.Health.Status}}' wechat-onebot

# 功能验证
TOKEN=$(grep WXOB_TOKEN .env | cut -d= -f2)
curl -H "Authorization: Bearer $TOKEN" 127.0.0.1:5700/get_login_info
curl -H "Authorization: Bearer $TOKEN" 127.0.0.1:5700/wechat_get_client_status
```

`wechat_get_client_status` 返回的 `running` / `logged_in` / `scan_stats` 是判断是否真的接通的最直接依据。

---

## 资源基线

compose 里固定了这些值，实测适配器稳定态内存约 130–260 MB：

| 项 | 值 | 说明 |
|---|---|---|
| `mem_limit` | `900m` | 硬上限 |
| `mem_reservation` | `700m` | 软预留 |
| `cpus` | `1.0` | 单核足够（扫描是 15s 一次的批量读） |
| `pids_limit` | `256` | 防 fork 炸弹 |

> 注意：读的是**微信**的内存，适配器自己并不持有数据副本，所以它的 RSS 与微信数据量无关。

---

## 安全加固

| 措施 | 配置 |
|---|---|
| 端口只绑回环 | `127.0.0.1:5700:5700` |
| 非 root | 镜像内 `USER 10001:10001` |
| 禁止提权 | `no-new-privileges:true` |
| 只读根文件系统 | `read_only: true` |
| 可写目录最小化 | 只有 `/data`（ID 映射）和 `/tmp`（32 MB tmpfs） |
| 微信数据只读挂载 | `/wechat_files:ro` |
| 日志轮转 | `max-size: 10m` / `max-file: 3` |

**唯一的高权限项是 `CAP_SYS_PTRACE`**，且只在容器内有效，不涉及宿主其他进程。如果宿主的 ptrace_scope=1，该能力也只能附加到**同用户**的进程。

---

## 常见问题

### 容器健康但 `logged_in: false`

三个原因，逐个排查：

1. `WXOB_WX_PID` 指向的进程不存在（微信重启后 PID 变了）
   → 留空让它自动探测，或 `docker compose up -d` 前先 `pgrep -x wechat`
2. 没有共享 PID 命名空间
   → 检查 compose 里 `pid: host` 是否生效：`docker inspect wechat-onebot | grep -i pid`
3. ptrace 权限不足
   → 容器日志里会有 `operation not permitted`；检查 `ptrace_scope`

### `skipped_bytes` 一直涨

正常。`/proc/<pid>/mem` 有约 23 个不可读 mapping（跨 4 MB 边界返回 `EIO`），
约 5 MB 被跳过。这是内核行为，不是缺陷。该指标在 `scan_stats` 里可见是有意设计的——
出问题时它是第一手线索。

### 微信重启后数据断了

微信 PID 变了。适配器会在下次扫描时报"数据源不可用"。
设 `WXOB_WX_PID` 为空（自动探测），或重启容器：

```bash
docker compose restart wechat-onebot
```

---

## 不使用 Docker 的部署

`docs/04-m0-runbook.md` 有裸机部署说明。
裸机部署**不需要** `CAP_SYS_PTRACE`（同用户直接可读，只要 ptrace_scope ≤ 1）。
