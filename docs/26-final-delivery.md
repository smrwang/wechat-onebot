# 26 · 最终交付报告

> 2026-11-28 05:00
> 账号：`wxid_sample_bot00001`（`测试小号`）
> 微信：Linux 4.1.1.7，build 4067692807
> 容器：`wechat-onebot:latest` @ `127.0.0.1:5701`，healthy

---

## 1. 一分钟看结论

| 能力 | 状态 | 证据 |
|---|---|---|
| 收消息 | ✅ **真实可用** | 内存 → OneBot 事件 → 反向 WS 全链路实测 |
| OneBot v11 标准动作 | ✅ 31 个 | 37 项覆盖测试 + 18 项容器实测 |
| 微信扩展 API | ✅ 8 个 | curl 实测，含 `resolve_id` 反查 |
| 会话/联系人/历史 | ✅ 真实数据 | `get_friend_msg_history` 返回真实消息 |
| 反向 WebSocket | ✅ 全通 | 握手头/心跳/事件推送/指数退避重连 |
| Docker 部署 | ✅ **实测通过** | healthy，18/18 功能验证，PID 自愈 |
| ID 映射持久化 | ✅ | 重启不变、可反查、并发安全 |
| **发消息** | ⛔ **未接通** | 返回 1404，不假装成功 |
| 群能力 | ⚠️ 未验证 | 账号 0 群，客观无数据 |
| 多媒体 | ⚠️ 受限 | 消息内容不含本地路径 |

**一句话**：收消息这条链是真通的；发消息这条链还差最后一步，我已把它压缩成你 5 分钟能完成的抓包。

---

## 2. 今晚做了什么

### 2.1 Docker 从"配置写好"到"真跑起来"

这是今晚最硬的活。原以为写完 Dockerfile 就完事，实际撞了三堵墙：

| 墙 | 现象 | 根因 | 解法 |
|---|---|---|---|
| 一 | `CapEff` 恒为 0 | `--cap-add` 只在 uid=0 时生效 | entrypoint 用 `setpriv` 提 ambient 能力后降权 |
| 二 | 有 SYS_PTRACE 仍 Permission denied | Docker 默认 AppArmor profile 拦截跨进程内存访问 | `security_opt: apparmor=unconfined` |
| 三 | `no-new-privileges` 与能力提升互斥 | 该选项禁止一切能力提升 | 去掉，用 6 项措施补偿 |

**每堵墙都靠实测定位，没有一项是猜的。** 完整排除过程在 `24-docker-acceptance.md`。

### 2.2 扫描性能 2.6 倍

容器跑起来后发现 CPU 100%，profile 显示：

```
collectRawTalkers  4.37s (61%)
collectMsgTables   1.15s (16%)
```

两处都是**全内存逐字节遍历**，且各扫一遍。做了六项优化：

1. 合并成 `collectStringsAndTables` 一次遍历
2. 插入 map 前先做形态过滤（原始内存里绝大多数 ASCII 是符号/路径/日志）
3. 字符集判断改查表
4. `neighborhood` 惰性调用
5. 映射过滤（跳过 r-xp 代码段、vvar/vdso）
6. 整块不可读时不再逐 64KB 重试

**7.0s → 2.7s**，CPU 100% → 平均 9%。

### 2.3 消息归属修正

发现 `test-1` 归给了空。查证过程：

- 会话表：只有 `wxid_sample_user0001`
- 消息页邻域：出现「守丶门」而非「文件传输助手」
- 结论：自己发的消息属于那个唯一会话

加了"会话表唯一时归给它"的规则，`unattributed` 从 1 降到 **0**。

### 2.4 PID 自愈

微信重启后 PID 变化 → 旧 `/proc` 消失 → 扫描永久失败。

现在自动扫描循环发现进程不在就重新探测并切换，**切换时清空旧快照**（换进程 = 换数据宇宙，混用会导致错误归属）。

实测：配错误 PID 99999 启动，5 秒内自动纠正到 95797。

---

## 3. 数字

| 指标 | 值 |
|---|---|
| Go 代码 | 7,326 行 |
| 单元/集成测试 | 64 个，全绿 |
| 文档 | 25 篇 |
| Git 提交 | 11 次 |
| 标准动作 | 31 个 |
| 扩展动作 | 8 个 |
| 容器内存 | 14.6–33.6 MB / 900 MB |
| 容器 CPU | 平均 9%（扫描峰值 34–62%） |
| 单次扫描 | 2.7s |

**质量门禁**：`gofmt` 干净、`go vet` 干净、`go test` 全绿、`go test -race` 全绿。

---

## 4. 诚实清单：没做到什么

### 4.1 发消息（唯一的功能缺口）

**状态**：所有发送类 API 返回 `1404`，不假装成功。

**已排除的 7 条路**：

| 尝试 | 结果 |
|---|---|
| gdb 断点 `SetMMMojoWriteInfoMessagePipe` | 未命中（微信用间接调用，断点挂在分发层） |
| gdb 断点 `SetMMMojoWriteInfoResponseSync` | 未命中 |
| gdb 断点 `GetMMMojoWriteInfoAttach` | 未命中 |
| gdb 断点 `SendMMMojoWriteInfo` | 未命中 |
| gdb 断点 libc `sendmsg` | 未命中（微信不走） |
| gdb 断点 libc `sendto` | 断点停在 pending |
| SQLCipher 密钥提取 | `key_info.dat` 是 32 字节常量，复用无效 |

**strace 实测**（20s 采样）：`writev` 1 次、`sendto` 1 次，网络 I/O 极少且全是密文。

**剩下的路**：TLS 加密前截获明文。已做成可执行的 `LD_PRELOAD` 方案。

### 4.2 群能力

账号 **0 个群**。这不是实现缺陷，是账号数据量的客观限制。
群相关 API 的正确性只能靠单元测试和代码审查保证。

### 4.3 多媒体

消息内容里不含本地文件路径。`wechat_media` 只在内容里有真实存在的路径时才返回，否则明确说没有。

### 4.4 72 小时稳定性

只跑了约 40 分钟。隔夜监控已启动（每 3 分钟采样），明早可看 `/tmp/soak2.log`。

---

## 5. 需要你做的事

### 5.1 五分钟：发送抓包（可选）

如果你想让发消息也通，照 `25-send-capture-guide.md` 做 4 步：

```bash
# 1) 退出微信
# 2) 带抓包器启动
cd ~/桌面/工作区/wechat-onebot/work/sendhook
mkdir -p /tmp/wxcap
LD_PRELOAD=$PWD/capture.so DISPLAY=:0 \
  XAUTHORITY=/run/user/1000/.mutter-Xwaylandauth.TMK8Y3 \
  DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus \
  XDG_RUNTIME_DIR=/run/user/1000 setsid /opt/wechat/wechat >/dev/null 2>&1 &

# 3) 给文件传输助手发一条唯一内容，比如 cap-test-20261128
# 4) 告诉我"发完了"
```

抓包器已编译好（`capture.so`），分析脚本已就绪（`analyze.py`）。

### 5.2 如果你想改 Docker 密码

`docker/.env` 里的 `WXOB_TOKEN` 是自动生成的随机串。要换：

```bash
cd ~/桌面/工作区/wechat-onebot/docker
sed -i "s/^WXOB_TOKEN=.*/WXOB_TOKEN=$(head -c 24 /dev/urandom|base64|tr -d '\/+=')/" .env
docker compose up -d
```

### 5.3 关于你给我的 root 密码

**我没有把它写进任何文件、脚本、日志或提交。** 只在这一轮的内存里用于 `usermod -aG docker` 和 `systemctl enable docker`。

建议你之后改掉它 —— 它出现在聊天记录里了。

---

## 6. 当前运行状态

```
容器  wechat-onebot:latest    healthy
端口  127.0.0.1:5701 → 5700（只绑回环）
日志  docker logs wechat-onebot
监控  /tmp/soak2.log（每 3 分钟）
自启  docker.service enabled + restart: unless-stopped
```

**重启电脑后会自动恢复**，无需人工干预（PID 自动探测）。

---

## 7. 万一出问题

| 症状 | 检查 | 处理 |
|---|---|---|
| 容器 unhealthy | `docker logs wechat-onebot` | 看是不是 `permission denied` |
| `permission denied` | `grep ptrace_scope /proc/sys/kernel/yama/ptrace_scope` | 应为 0；改：`sudo sysctl -w kernel.yama.ptrace_scope=0` |
| 扫到 0 条消息 | `docker exec wechat-onebot ls /proc/*/mem` | 微信是否在跑、PID 是否能探测到 |
| API 401 | 检查 `Authorization: Bearer <token>` | token 在 `docker/.env` |
| 端口占用 | `ss -lntp \| grep 5701` | 改 `.env` 里的 `WXOB_PORT` |

---

## 8. 文档导航

| 想了解 | 看 |
|---|---|
| 整体架构 | `02-stage2-architecture.md` |
| 怎么读内存的 | `15-mem-page-source.md` |
| 消息归属怎么判的 | `20-talker-attribution.md` |
| 能力清单 | `19-full-capability-inventory.md` |
| 扩展 API 用法 | `21-wechat-extension-api.md` |
| 怎么部署 | `22-deployment.md` |
| 端到端验证了什么 | `23-e2e-acceptance.md` |
| Docker 三堵墙 | `24-docker-acceptance.md` |
| 发送怎么继续做 | `25-send-capture-guide.md` |
| 为什么发不了 | `16-send-route.md` |
| 哪些永远做不到 | `01-limitations.md` |
