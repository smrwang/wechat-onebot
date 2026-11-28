# 发送链路研究结论（第五次迭代）

## 一句话结论

**当前 Linux 微信客户端的发送链路无法通过 LD_PRELOAD 获取明文协议。**
所有系统调用层与 IPC 层的 hook 点均已被实测排除。

## 逐层排除记录

| 版本 | Hook 点 | 结果 | 否证证据 |
|---|---|---|---|
| v1 | `writev` | 不可能成功 | `strace -e trace=network -c`：`sendmsg` 54 次，`writev` **0 次** |
| v2 | `SendMMMojoWriteInfo` | 捕获到无关调用 | 捕获的 2 次来自 `wxplayer`（视频播放器），主进程零调用 |
| v3 | `writev`+`sendmsg` | 只拿到密文 | `[net]` 749 次、`[netmsg]` 72 次全部捕获成功，但内容是 mmtls 密文 |
| v4 | MMMojo 全链路 | 主进程仍零调用 | `Create`/`Get`/`Send`/`Remove` 全部只来自 `wxplayer` |
| v5 | `gquic_send` | 零调用 | 符号存在（`libandromeda.so` 导出 148 个），但主程序 `gquic_send@plt` **0 处** |

## 关键事实

### 1. 消息确实发出去了

用户手动发送 `WXOB-SEND-TEST-001` / `-002` 后：

- `message_0.db` 与 `-wal` 的 mtime 在发送时刻被更新（13:14、13:24）
- 数据库是加密的（主库头 `0b 37 0e 71`，非 `SQLite format 3`），所以 grep 不到明文字符串
- 但**文件被写入**证明微信接收并持久化了这条消息

### 2. 加密在用户态完成，且无独立库

- 主进程加载的库中**没有** `libssl.so` / `libcrypto.so`
- `/opt/wechat/` 下也没有独立的 ssl/crypto 库
- `ldd /opt/wechat/wechat` 只链接 `libk5crypto`（Kerberos，与业务无关）
- 结论：mmtls / TLS 1.3 **静态链接进二进制**，符号已剥离

### 3. 发送路径实测

```
业务逻辑 → mmtls 加密（用户态，静态链接）→ sendmsg/writev → TLS socket
```

在 `sendmsg` 之前，数据已经是密文。

## 为什么 v4（MMMojo 重放）不可行

MMMojo 是微信的多进程 IPC 框架，`SendMMMojoWriteInfo` 确实是它的请求出口。
但实测表明：

- 主进程加载了 `libmmmojo.so`（4 段）
- 主程序有 `SendMMMojoWriteInfo@plt` 2 处引用
- **但从未实际调用**（GOT 项停留在未解析的 PLT stub）

这些符号是框架初始化时注册的通用能力，当前版本的消息发送不走它。
捕获到的 `[SEND]` 全部来自 `wxplayer`（视频播放器自己的 IPC）。

## 附：微信业务协议的真实接口清单（本轮新增发现）

从 `wechat` 二进制提取出 **153 个** `/cgi-bin/micromsg-bin/*` 接口，
其中发送类共 12 个：

| CGI | 用途 |
|---|---|
| `newsendmsg` | 文本消息（主发送接口） |
| `sendappmsg` | 应用消息（链接/文件/小程序卡片） |
| `sendemoji` | 表情 |
| `sendpat` | 拍一拍 |
| `sendfileuploadmsg` | 文件上传消息 |
| `sendopenimverifyrequest` | 开放 IM 好友验证 |
| `newsync` / `openimsync` / `mmsnssync` / `voipsync` / `favsync` | 各类同步 |
| `syncsimplechatroomdata` | 群数据同步 |

**重要**：`CoCgiSendRequest` / `CoCgiSendCommonRequest` 只作为**字符串**存在，
不在符号表里 —— 那是日志/调试用的名字，实际实现已剥离，无法直接 hook。

这些 CGI 是通过长连接传输的**二进制协议**（protobuf 风格），
不是明文 HTTP：实测 80 端口的连接也只有二进制数据，`strace` 里
搜不到 `GET` / `POST` / `/cgi-bin` 任何明文端点。

## 剩余可行方向（按代价排序）

### A. 逆向 mmtls 加密边界（工作量最大）

在 `libilink2.so` 内部找加密前函数。该库只导出 13 个符号，全部是 `Create/Destroy/Get` 风格的工厂函数，
加密逻辑在内部且符号剥离。需要 IDA/Ghidra 级别的控制流分析。

**风险**：定位错误 + hook 时机错误会破坏发送，甚至导致微信崩溃。

### B. 从数据库反推（已具备基础）

已有一条**可用的读取链路**（`/proc/<pid>/mem` 读解密页）。
发送成功后消息会入库，因此可以：

1. 用现有 Backend 发送请求（当前返回 1404）
2. 若将来打通发送，用读链路确认入库 → 实现"真实确认"

但这条路解决的是"确认"，不是"发送"。

### C. 官方协议替代（推荐评估）

Linux 微信是否提供官方插件/接口？`RadiumWMPF` 是微信的小程序运行时，
`WeChatAppEx` 是它的子进程。若存在官方 IPC 接口，比逆向加密层安全得多。

**待调查**：`libmmmojo.so` 的完整 IPC 方法表 —— 也许消息发送用的是**另一组** Mojo 方法，
只是不在 `SendMMMojoWriteInfo` 这个名字下。

## 当前工程状态

- 读取链路：**完整可用**（真实内存页，`unattr=0`）
- 事件游标：**已持久化**（容器重启验证通过）
- 发送链路：**未打通**，所有发送类 API 返回 1404
- Hook 环境：**已建成**（5 个版本，全部可安全回滚，不影响微信启动）

## 教训

**"符号存在"不等于"路径被使用"。**
v2/v4/v5 三次都是在"找到符号"后以为找到了入口，
实际都要靠"调用计数 = 0"才能否证。这个否定信号是唯一可靠的。

**"捕获到调用"也要看来源进程。**
v2 的 `[SEND]` 曾让人误以为成功，实际是播放器进程的无关 IPC。
必须核对 `pid` 与 `comm`。
