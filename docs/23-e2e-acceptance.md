# 23 · 端到端验收报告（小号口径）

> 时间：2026-11-28 04:16
> 账号：`wxid_sample_bot00001`（昵称 `测试小号`）
> 微信：Linux 4.1.1.7，PID 95797
> 适配器：`127.0.0.1:5799`

---

## 1. 链路总览

```
微信进程内存
  └─ /proc/95797/mem（已解密 SQLite 页）
       └─ MemPageSource 扫描（15s 一次）
            └─ Message{talker, content, is_sender, ...}
                 └─ Backend.ToEvent() 转译
                      └─ 反向 WebSocket
                           └─ ws://127.0.0.1:8099/onebot/v11/ws
```

---

## 2. 实测结果

### 2.1 反向 WebSocket 握手 ✅

```
x-self-id:     1166563133483038316
x-client-role: universal
authorization: Bearer t
Sec-WebSocket-Accept: 正确（RFC 6455）
```

三个规范要求的头全部正确。

### 2.2 心跳 ✅

```
post_type=meta_event  meta_event_type=heartbeat
```

3 秒间隔（`WXOB_HEARTBEAT_MS=3000`）稳定发出。

### 2.3 真实消息推送 ✅

```json
{
  "post_type": "message",
  "message_type": "private",
  "user_id": 2540299903568569125,
  "raw_message": "测试"
}
```

**这是本次验收最关键的证据**：一条真实存在于微信内存里的消息，
经完整链路推送到外部 WebSocket 客户端。

### 2.4 HTTP API ✅

| 动作 | 结果 |
|---|---|
| `get_login_info` | `{nickname:"测试小号", user_id:1166563133483038316}` |
| `wechat_get_client_status` | pid/running/logged_in/scan_stats 全真 |
| `get_extended_actions` | 8 个扩展动作 |
| `wechat_resolve_id` | `1166563133483038316 → wxid_sample_bot00001` |
| `wechat_get_chat_history` | 返回真实消息 + `coverage` 声明 |
| `get_friend_msg_history` | 返回真实消息，`self_id` 正确 |
| `get_group_msg_history`（传好友 id） | 正确返回 1404（类型校验） |
| `wechat_get_group_announcement` | 正确返回 1404 |

---

## 3. 数据准确性交叉验证

### 3.1 消息归属

| 消息 | real_sender_id | 消息库 Name2Id | 归属 | 判定 |
|---|---|---|---|---|
| `测试` | 1 | `filehelper` | `filehelper` | ✅ |
| `test-1` | 2 | `wxid_sample_user0001` | 空（拦截） | ✅ 按设计 |

`test-1` 是自己发的，单条消息不含接收方信息 → 拦截不推。
**宁可少推，不可错推。**

### 3.2 空间关系证伪

| | 地址 |
|---|---|
| `Msg_` 表名首次出现 | `0x725b8007c1eb` ~ `0x725bcc00a0b8` |
| 消息内容出现 | `0x58e2b5d81271` 等 |

相隔数百 MB，**同页/邻域绑定不可行**。已记录，不再重复尝试。

---

## 4. 小号环境的客观边界

| 项 | 值 | 影响 |
|---|---|---|
| 会话数 | 1（+ `filehelper`/`newsapp` 系统会话） | 无法验证多会话并发 |
| 联系人 | 3 | `get_friend_list` 数据量极小 |
| 群 | **0** | **群能力完全无法实测** |
| 消息 | 2 | 无法验证批量、分页、去重压力 |

**这不是实现缺陷，是账号数据量的客观限制。** 群相关 API 的正确性只能靠单元测试和代码审查保证。

---

## 5. 待人工验证项

| 项 | 为什么需要人工 |
|---|---|
| 小号扫码登录 | 需要手机确认 |
| 发送测试消息 | 需要在微信客户端手动操作 |
| sudo 密码（装 Docker） | 密码不能进脚本/日志 |
| 真实群管理测试 | 需要账号先进群 |
| 账号/设备授权 | 需要手机确认 |

---

## 6. 未完成项（诚实清单）

| 项 | 状态 | 阻塞原因 |
|---|---|---|
| **发消息** | ⛔ 未接通 | MMojo 请求体是内部 protobuf，未解出 |
| 群能力 | ⚠️ 未验证 | 账号无群 |
| 多媒体收发 | ⚠️ 基本不可用 | 消息内容不含本地路径 |
| Docker 实测 | ⏸ 待安装 | Docker 未安装，需 sudo |
| 72h 稳定性 | ⏸ 未开始 | 需长跑 |

---

## 7. 发送路线的调研结论（供后续接手）

### 已排除

| 尝试 | 结果 |
|---|---|
| gdb 断点挂 `SendMMMojoWriteInfo` | 真实发送时**未命中** |
| gdb 断点挂 `CreateMMMojoWriteInfo` | 未命中 |
| gdb 断点挂 `GetMMMojoWriteInfoRequest` | 未命中 |
| gdb 断点挂 libc `sendmsg` | 未命中（微信不走它） |
| gdb 断点挂 libc `sendto` | 断点停在 pending |
| SQLCipher 密钥提取 | `key_info.dat` 是 32 字节常量，复用无效 |
| 直接写 SQLite | 破坏性，已排除 |

### strace 实测（12s / 20s 两次采样）

```
% time     seconds  usecs/call     calls    errors syscall
 43.46    0.058148        3876        15         9 restart_syscall
 35.29    0.047211          75       622       237 futex
 11.15    0.014914         745        20           epoll_wait
  5.77    0.007720          35       218           ppoll
  0.05    0.000061          61         1             writev
  0.01    0.000012          10        10             write
  0.01    0.000011          11         1             sendto
```

**网络 I/O 量极小**（`writev` 1 次、`sendto` 1 次 / 20s），且内容全是加密二进制。
发送请求不走 `sendmsg`。

### 下一步方向

1. **LD_PRELOAD 拦截 `writev`** — 在 TLS 加密前拿明文（需重启微信一次）
2. **bpftrace 跟 `sys_enter_writev`** — 需 root，且当前 `perf_event_paranoid=4`、tracefs 未挂载
3. **在 wechat 主二进制找发送函数** — 需先定位字符串 `"SendMsg"` 等锚点

方案 1 最可行，代价是需要重启微信一次（当前消息会丢，但消息本就在服务端）。

---

## 8. 验收结论

| 维度 | 结论 |
|---|---|
| 收消息 | ✅ **真实可用**，端到端验证 |
| OneBot 协议层 | ✅ 31 个标准动作 + 8 个扩展动作，37 项覆盖测试通过 |
| 反向 WS | ✅ 握手/头/心跳/事件推送全验证 |
| 数据层 | ✅ 内存页读取、归属判定、ID 映射持久化 |
| 发消息 | ⛔ 未接通 |
| 群能力 | ⚠️ 无账号数据，未验证 |
| 容器化 | ⏸ 配置就绪，未实测 |
