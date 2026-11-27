# 22 · 部署指南

## 1. 部署形态对比

| 形态 | 适用 | 需要 root | 复杂度 |
|---|---|---|---|
| 裸机二进制 | 单机自用、调试 | 否 | 低 |
| systemd 服务 | 长期运行 | 是（装服务） | 中 |
| Docker | 隔离、多实例 | 是（装 docker） | 中 |
| Docker + 反代 | 对外暴露 | 是 | 高 |

---

## 2. 裸机部署

### 2.1 前置检查

```bash
# 微信在跑吗
pgrep -x wechat

# ptrace 允许吗（裸机同用户只需 ≤ 1）
cat /proc/sys/kernel/yama/ptrace_scope

# 能读写自己的进程内存吗
PID=$(pgrep -x wechat | head -1)
dd if=/proc/$PID/mem of=/dev/null bs=1 count=0 2>&1 | head -1
# 无输出 = 可读
```

### 2.2 编译

```bash
cd wechat-onebot
go build -trimpath -ldflags "-s -w" -o /usr/local/bin/wechat-onebot ./cmd/onebot
```

### 2.3 运行

```bash
export WXOB_TOKEN="$(head -c 32 /dev/urandom | base64)"
export WXOB_FILES_ROOT="/home/$USER/文档/xwechat_files"
export WXOB_DATA_DIR="/var/lib/wechat-onebot"
wechat-onebot -http 127.0.0.1:5700
```

首次启动日志里应看到：

```
[onebot] 登录账号已识别（wxid 脱敏: wxid_***22），可信时间下限=...
[onebot] 微信内存页扫描完成: map[contacts:3 messages:2 sessions:1 ...]
[onebot] ID 映射表=/var/lib/wechat-onebot（已载入 0 条）
[onebot] 微信扩展 API 已挂载
[onebot] HTTP API 监听 127.0.0.1:5700
```

---

## 3. systemd 服务

`/etc/systemd/system/wechat-onebot.service`：

```ini
[Unit]
Description=WeChat OneBot v11 Adapter
After=graphical-session.target
# 微信必须先在跑
Requires=
PartOf=graphical-session.target

[Service]
Type=simple
User=%i
Environment=WXOB_TOKEN=换成你的token
Environment=WXOB_FILES_ROOT=/home/%i/文档/xwechat_files
Environment=WXOB_DATA_DIR=/home/%i/.local/share/wechat-onebot
Environment=WXOB_SCAN_INTERVAL=15s
ExecStart=/usr/local/bin/wechat-onebot -http 127.0.0.1:5700
Restart=always
RestartSec=5s

# 加固
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=read-only
ReadWritePaths=/home/%i/.local/share/wechat-onebot
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
RestrictNamespaces=true
LockPersonality=true

[Install]
WantedBy=default.target
```

启用：

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now wechat-onebot@$USER
journalctl -u wechat-onebot@$USER -f
```

> `ProtectHome=read-only` + `ReadWritePaths` 是有意的：适配器只读微信数据，
> 只有 ID 映射目录需要写。

---

## 4. 反向 WebSocket 接入 bot 框架

OneBot v11 的常规用法是 adapter 主动连框架：

```bash
export WXOB_WS="ws://127.0.0.1:8080/onebot/v11/ws"
export WXOB_ROLE="universal"
```

框架侧需校验的请求头（规范要求）：

| Header | 值 |
|---|---|
| `X-Self-ID` | 本适配器的 `self_id` |
| `X-Client-Role` | `Universal` / `Api` / `Event` |
| `Authorization` | `Bearer <token>`（若配置了 token） |

NoneBot2 示例（`bot.py`）：

```python
from nonebot.adapters.onebot.v11 import Adapter

driver = nonebot.get_driver()
driver.register_adapter(Adapter)

# .env
# ONEBOT_ACCESS_TOKEN=你的token
# ONEBOT_REVERSE_WS_URLS=["ws://127.0.0.1:8080/onebot/v11/ws"]
```

---

## 5. 健康检查的 5 种状态

适配器区分这五种情况，不会混为一谈：

| 状态 | 判断依据 | 含义 |
|---|---|---|
| 1. 进程没跑 | `/proc/<pid>` 不存在 | 微信关了 |
| 2. 没登录 | 进程在但数据目录无登录记录 | 需要扫码 |
| 3. 登录了但数据没就绪 | `Ready()` 返回错误 | 刚启动，页还没加载 |
| 4. 数据就绪 | `scan_stats.messages >= 0` | 可读 |
| 5. 完全可用 | 4 + 发送通道接通 | 当前做不到（发侧未解） |

查询：

```bash
curl -H "Authorization: Bearer $TOKEN" 127.0.0.1:5700/wechat_get_client_status
```

关键字段：
- `running` — 状态 1 vs 2/3/4/5
- `logged_in` — 状态 2 vs 3/4/5
- `scan_stats` — 状态 3 vs 4
- （无 `send_ready` 字段 — 因为发送从未接通，不给出假信号）

---

## 6. 升级与回滚

```bash
# 升级
git pull && go build -o wechat-onebot.new ./cmd/onebot
systemctl stop wechat-onebot@$USER
mv wechat-onebot.new /usr/local/bin/wechat-onebot
systemctl start wechat-onebot@$USER

# ID 映射表在 WXOB_DATA_DIR，升级不影响
# 回滚：保留旧二进制即可
```

---

## 7. 部署前必查清单

- [ ] `kernel.yama.ptrace_scope` ≤ 1（或容器带 `CAP_SYS_PTRACE` + `--pid=host`）
- [ ] 微信版本 **4.1.1.7**（其它版本表结构可能不同）
- [ ] `WXOB_TOKEN` 已设为强随机串
- [ ] `WXOB_FILES_ROOT` 指向真实数据目录
- [ ] 端口只绑 `127.0.0.1`（除非前面有反代 + TLS）
- [ ] `WXOB_DATA_DIR` 属主正确、可写
- [ ] 微信登录的是**你打算用的账号**（换号后旧数据可能残留在内存里）

> 最后一条尤其重要：实测发现换号后，**上一个账号的会话数据可能仍残留在进程内存中**。
> 适配器用 `floorTime`（当前账号数据目录的最早 mtime）做时间下限过滤，
> 但这不是万无一失的。换号后建议**重启微信进程**。
