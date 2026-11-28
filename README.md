# wechat-onebot

Linux 微信 ↔ **OneBot v11** 适配器。

旁路读取微信进程内存中的已解密 SQLite 页，对外提供标准 OneBot v11 API 与事件推送，
并额外提供一组 `wechat_*` 扩展 API 暴露微信特有能力。

```
微信 Linux 4.1.1.7  ──/proc/<pid>/mem──▶  本适配器  ──HTTP/WS──▶  你的 bot 框架
```

> **示例中的 `wxid_sample_*`、`示例用户甲/乙`、`示例群聊` 均为占位符。**
> 真实账号标识、昵称与聊天内容在公开前已全部脱敏，仓库不含任何真实用户数据。

---

## 当前状态（诚实口径）

| 能力 | 状态 | 说明 |
|---|---|---|
| 收消息 | ✅ **真实可用** | 从内存页读出真实消息，实测推送到 OneBot |
| 消息归属 | ✅ **真实可用** | 能判定"谁发的"；判不出的**拦截不推** |
| HTTP API | ✅ 完整 | 41 个动作，全部走标准 `retcode` |
| 反向 WebSocket | ✅ 完整 | `X-Self-ID` / `X-Client-Role` / echo / 心跳 / 退避重连 |
| `wechat_*` 扩展 API | ✅ 8 个 | 与标准动作命名空间隔离 |
| ID 映射持久化 | ✅ | wxid ↔ int64，重启不变、可反查 |
| **发消息** | ⛔ **未接通** | 发送类 API 返回 `1404`，见下文 |
| 群能力 | ⚠️ 未验证 | 测试账号无群，无法实测 |
| 多媒体 | ⚠️ 受限 | 见"已知限制" |

**这不是"能用的产品"，是"收侧打通、发侧待解"的中间状态。** 所有做不到的地方都返回明确错误码，不返回假数据。

---

## 快速开始

### 前置

- Linux 微信 **4.1.1.7** 已在本机登录（`/opt/wechat/wechat`）
- Go **1.22+**
- 读内存需要：`kernel.yama.ptrace_scope` 允许，或容器带 `CAP_SYS_PTRACE` + `--pid=host`

### 编译运行

```bash
go build -o wxob ./cmd/onebot

# 最小启动（自动探测微信进程）
WXOB_TOKEN=你的token ./wxob -http 127.0.0.1:5700
```

### 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `WXOB_TOKEN` | — | **必填**，access_token |
| `WXOB_HTTP` | `127.0.0.1:5700` | HTTP 监听地址 |
| `WXOB_WS` | 空 | 反向 WS 地址，逗号分隔多个 |
| `WXOB_ROLE` | `universal` | `api` / `event` / `universal` |
| `WXOB_BACKEND` | `wechat` | `wechat` 真实内存 / `mem` 测试源 / `stub` 未接通 |
| `WXOB_WX_PID` | 自动探测 | 微信 PID |
| `WXOB_FILES_ROOT` | — | 微信数据根目录，用于识别登录账号与时间下限 |
| `WXOB_DATA_DIR` | `data` | ID 映射表落盘目录 |
| `WXOB_SCAN_INTERVAL` | `15s` | 内存页重扫间隔 |
| `WXOB_HEARTBEAT_MS` | `5000` | WS 心跳间隔 |

### 验证

```bash
curl -H "Authorization: Bearer 你的token" 127.0.0.1:5700/get_login_info
curl -H "Authorization: Bearer 你的token" 127.0.0.1:5700/wechat_get_client_status
curl -H "Authorization: Bearer 你的token" 127.0.0.1:5700/get_extended_actions
```

---

## 关键设计决策

### 1. 为什么读内存，不用 SQLCipher 密钥

微信 4.x 用 WCDB + SQLCipher 4 加密。读内存页拿到的是**已解密明文**，
不需要密钥、不需要逆向密钥派生。

代价：**只能读到微信加载过的那部分数据**。没渲染过的历史不在内存里，读不到。
这不是 bug，是路线的固有限制，已如实反映在 API 返回的 `coverage` 字段里。

### 2. 为什么消息归属会"少推"

内存里**消息页本身不含所属会话信息**（实测：表名页与消息页相隔数百 MB，
无任何邻近关系）。归属靠三级回退：

1. `real_sender_id` → `Name2Id` 表反查 → 发送者
2. 同页/邻域唯一 talker
3. 单候选消息表

**判不出来的一律标记 `Unattributed` 并拦截，不推送。**

原则：**宁可少推，不可错推。** 少一条消息用户能发现；错归属会让 bot 把话发给错误的人。

### 3. 为什么 `Name2Id` 要按 `is_session` 分桶

实测内存里有两个库各一份 `Name2Id`：

| 库 | rid=1 | rid=2 | rid=3 |
|---|---|---|---|
| 消息库（`is_session=0`） | `filehelper` | `wxid_xxx` | — |
| 会话库（`is_session=1`） | `wxid_xxx` | — | `filehelper` |

消息表的 `real_sender_id` 引用的是 **`is_session=0`** 那份。
不分桶时 `rowid=1` 会被会话库覆盖，导致把 `filehelper` 错认成别人 —— 这是真实发生过的 bug。

### 4. 为什么扩展 API 用 `wechat_` 前缀

OneBot v11 定义了动作的语义。把微信能力塞进标准名字会让客户端误解析。
所以标准动作**一个字不改**，微信能力全部走独立命名空间，返回值再套一层
`{wechat:true, action, data}` 外壳。有测试保证标准动作表里不存在 `wechat_` 前缀的键。

---

## 已知限制

### 硬限制（改不了）

| 限制 | 原因 |
|---|---|
| 发消息未接通 | MMojo IPC 请求体是内部 protobuf，尚未解出；系统调用层只看到 TLS 密文 |
| 读不到未加载的历史 | 内存路线的固有边界 |
| 无 `send_like` / 群禁言 / 群头衔 | 微信 Linux 客户端本身没有这些接口 |
| 无 cookies / csrf | 不是 Web 协议 |
| 撤回限 2 分钟内 | 微信服务端限制 |

### 软限制（当前实现边界）

| 限制 | 现状 |
|---|---|
| 群能力未验证 | 测试账号无群 |
| 多媒体基本不可用 | 消息内容只存 md5/xml，不含本地路径 |
| `user_id` 是哈希值 | 微信 UIN 不在内存可读范围；哈希确定且可反查 |

### 排除路线（不要重试）

- SQLCipher 密钥提取（`key_info.dat` 是 32 字节常量，复用无效）
- 按 4096 对齐扫描页（实测页不总对齐）
- `/proc/<pid>/mem` 跨 4 MB 边界读（返回 `EIO`，必须按 mapping 切分）
- gdb 断点挂 `libc sendmsg`/`sendto`（微信不走这两个）
- gdb 断点挂 `libmmmojo` 三个导出函数（真实发送时全部未命中）

---

## 项目结构

```
cmd/onebot/         主程序（HTTP 服务 + 反向 WS + 后台扫描）
cmd/probe/          探测工具（打印扫描统计）
internal/onebot/    OneBot v11 协议层（不知道微信的存在）
  server.go         Server / Backend 接口
  actions.go        动作路由与 retcode 映射
  extensions.go     wechat_* 扩展动作
  ws.go / wsclient.go   正反向 WebSocket
internal/wechat/    微信接入层
  memsource.go      内存页扫描（核心）
  idmap.go          wxid ↔ int64 持久化映射
  backend.go        Backend 实现（事件转译）
  extensions.go     扩展能力实现
docker/             容器化（旁路读取模式）
docs/               设计与实测记录
```

### 分层原则

```
internal/onebot   ← 只认 OneBot v11，编译期看不到 internal/wechat
internal/wechat   ← 只认微信内部结构，对上层暴露 Source / Sender
```

协议层可以独立测试（`go test ./internal/onebot` 不需要微信）。

---

## 文档索引

| 文档 | 内容 |
|---|---|
| [`docs/01-limitations.md`](docs/01-limitations.md) | 限制清单（权威） |
| [`docs/02-stage2-architecture.md`](docs/02-stage2-architecture.md) | 架构设计 |
| [`docs/15-mem-page-source.md`](docs/15-mem-page-source.md) | 内存页读取实现 |
| [`docs/16-send-route.md`](docs/16-send-route.md) | 发送路线调研 |
| [`docs/17-capability-matrix.md`](docs/17-capability-matrix.md) | 能力矩阵 |
| [`docs/19-full-capability-inventory.md`](docs/19-full-capability-inventory.md) | 完整能力清单 |
| [`docs/20-talker-attribution.md`](docs/20-talker-attribution.md) | 消息归属实测结论 |
| [`docs/21-wechat-extension-api.md`](docs/21-wechat-extension-api.md) | 扩展 API |
| [`docs/22-deployment.md`](docs/22-deployment.md) | 部署手册 |
| [`docs/23-e2e-acceptance.md`](docs/23-e2e-acceptance.md) | 端到端验收记录 |
| [`docs/24-docker-acceptance.md`](docs/24-docker-acceptance.md) | Docker 验收记录 |
| [`docs/25-send-capture-guide.md`](docs/25-send-capture-guide.md) | 发送抓包操作指引 |
| [`docs/26-final-delivery.md`](docs/26-final-delivery.md) | 最终交付报告 |
| [`docs/27-message-decoding.md`](docs/27-message-decoding.md) | **消息解码：Zstd/类型拆包/群归属** |
| [`docs/28-concurrency-fix.md`](docs/28-concurrency-fix.md) | **并发模型：数据竞争与重入死锁修复** |
| [`docs/29-audit-round.md`](docs/29-audit-round.md) | **三方独立审计与修复记录** |
| [`docs/30-final-status.md`](docs/30-final-status.md) | **最终交付状态（含未完成项）** |

---

## 测试

```bash
go test ./... -count=1       # 单元测试
go test ./... -race          # 竞态检测
go vet ./...                 # 静态检查
gofmt -l .                   # 格式检查（应无输出）
```

---

## 许可与合规

本项目不包含任何腾讯二进制。运行前提是用户本机已合法安装并登录微信。
数据读取发生在用户自己的机器、自己的账号上。

---

## ⚠️ 使用须知

本项目是**第三方客户端改造**，不符合微信官方使用条款，**账号存在被封禁的风险**。

- 请务必使用**小号**测试。
- 内置的发送限流（20 条/分钟、500 条/天、抖动、熔断）**不要关掉**。
- 本项目不做"自动化养号 / 群发 / 批量加好友"相关的任何加速。
- 登录态、密钥、二维码**一律不入库**（见 `.gitignore`）。

## 隐私

仓库内所有 `wxid_sample_*`、`示例用户甲/乙`、`示例群聊` 均为**占位符**。
真实账号标识、昵称与聊天内容在公开前已全部脱敏，不含任何真实用户数据。

## 开发约定

每次改动收尾跑 `work/sync.sh "提交说明"`：

```
gofmt 检查 → go vet → go test → 提交 → 推送 origin/master
```

任一门禁不过就不提交，推送失败自动重试 3 次。
另有 `.git/hooks/pre-push` 守门，拦截 `.env`/`data/`/`*.db`/凭据模式。
