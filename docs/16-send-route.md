# 16 · 消息发送路线（主线 2）

> 状态：**未打通**。本文如实记录现状、已排除的路线、剩余可行路线与验证方法。

---

## 1. 当前实现状态

| 项 | 状态 |
|---|---|
| `Sender` 接口 | 已定义（`internal/wechat/source.go`） |
| `MMojoSender` 骨架 | 已实现（`internal/wechat/sender_mojo.go`），`transport == nil` |
| `send_private_msg` / `send_group_msg` | 返回 **retcode 1404**（无此能力），**不会假成功** |
| `can_send_image` / `can_send_record` | 返回 `false` |
| `delete_msg`（撤回） | 返回 1404 |

**验证命令**：

```bash
curl -s -H "Authorization: Bearer t" -H "Content-Type: application/json" \
  -d '{"user_id":123,"message":"test"}' 127.0.0.1:5700/send_private_msg
# {"status":"failed","retcode":1404,...,"message":"no ability on wechat side"}
```

---

## 2. 为什么这条路难（技术事实）

微信 4.x Linux 版的架构是**多进程 + MMojo IPC**：

```
wechat (主进程, pid 15328)
 ├─ 持有全部 db_storage fd（~90 个）
 ├─ 持有登录态、db key
 └─ WeChatAppEx (15397, 及 zygote 15413/15414, network 15472, gpu 68533)
      └─ 通过 libmmmojo.so 的 SendMMMojoWriteInfo 与主进程通信
```

发送消息**不是**本地写库，而是：
1. 主进程构造发送请求 → 2. MMojo IPC 投递给网络子进程 → 3. 子进程走服务器协议 → 4. 回执

`nm -D /opt/wechat/libmmmojo.so` 只导出 `SendMMMojoWriteInfo` 一个入口，
请求体是内部 protobuf，字段编号未公开、未在本机解码。

**结论**：发送必须逆向 MMojo 协议，工作量显著大于读取。

---

## 3. 已排除的路线（不要再试）

| 路线 | 为什么不行 | 证据 |
|---|---|---|
| `XSendEvent` 模拟键鼠 | 项目规则明确禁止用它替代真实发送验证；且只能"看起来发了" | docs/01 |
| `XTEST` 注入 | mutter（Wayland）直接丢弃 | 实测 |
| `uinput` 虚拟设备 | 设备注册成功，但 libinput 忽略 | 实测 |
| 截图 + OCR 定位 | 项目规则禁止；且是像素级脆弱方案 | docs/01 |
| 直接写 `message_*.db` | 数据库加密 + 微信内存里有自己的页缓存会覆盖 | SQLCipher 密钥不在可读内存 |
| 复用 `key_info.dat` 常数 | 实测 32B 常数 / 后续 blob 都不匹配 SQLCipher oracle | docs/15 §1 |

---

## 4. 剩余可行路线（按可行性排序）

### 路线 A：MMojo 协议逆向（最有希望）

```
1. 在 wechat 主进程上 attach（ptrace_scope=0 已确认可 attach）
2. hook SendMMMojoWriteInfo，抓一次「用户手动发消息」的完整请求体
3. 对抓到的 protobuf 做字段比对：改一个字重发，看哪个字段对应 talker / 正文
4. 用同一 transport 构造自己的请求
```

需要的**人工前提**：手动在微信里发几条测试消息（用于抓样本）。
不需要 root，不需要改微信文件。

**风险**：MMMojo 可能带 seq/签名校验；需要实测才能确定。

### 路线 B：hook 内部发送函数（与 A 同源，粒度更细）

找到主进程里「构造消息并提交发送」的函数（如 `SendTextMessage` 一类），
直接调用它而不是走 IPC。优点是不用解析 IPC 帧，缺点是需要定位内部符号 + 处理 C++ ABI。

### 路线 C：数据库注入 + 触发同步（不推荐）

往 `message_*.db` 写"待发"记录让微信自己发出去。
问题：数据库加密、微信页缓存会覆盖、容易损坏原始数据。
**违反「不得损坏现有微信数据」**，不采用。

---

## 5. 一旦打通的接线点（代码已就绪）

`MMojoSender.Attach(transport)` 是唯一入口：

```go
type mojoTransport interface {
	IsConnected() bool
	SendText(talker, text string) (int32, error)
	SendImage(talker, path string) (int32, error)
	Recall(svrID int64) error
}
```

实现 `mojoTransport` 后：

```go
snd := wechat.NewMMojoSender()
snd.Attach(myTransport{})   // ← 只需这一行
backend := wechat.NewBackend(src, snd)
```

其余（协议层、限速、幂等、错误码映射）**不用改**。

---

## 6. 必须遵守的发送纪律（无论走哪条路）

1. **不假成功**：拿不到真实 message_id 就必须报错
2. **限速**：20 条/分钟、500 条/天、带抖动 —— 内置实现不可关闭
3. **幂等**：同一请求重复投递要能识别（用 client_msg_id）
4. **超时**：单条发送必须有超时；超时不能当成功
5. **熔断**：连续失败要断开，避免把账号打死
6. **不记录正文**：日志里不写消息内容、token、密钥
7. **撤回窗口**：微信撤回仅 2 分钟内有效，超过要返回 1400 而不是假装成功

---

## 7. 当前诚实结论

- 读取：**已实测可用**（docs/15）
- 发送：**未打通**，协议层已准备好，只差 MMojo transport
- OneBot 端到端：接收链路可跑；发送链路返回 1404

下一步若是打通发送，最小可行动作是：
**在主进程 hook `SendMMMojoWriteInfo`，手动发一条消息抓请求体**。
这需要人在微信窗口里手动操作一次（见人工清单）。
