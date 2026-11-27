# 17 · 能力矩阵（三桶口径，2026-11-28 实测）

> 口径：**已实现且实测** / **微信侧无此能力** / **未实现**
> 任何一项都必须有实测证据或明确的二进制证据，不允许"应该可以"。

---

## 一桶：已实现 + 已实测（真实微信数据）

| 能力 | OneBot action | 实测结果 |
|---|---|---|
| 登录信息 | `get_login_info` | `nickname=bot测试`，`user_id` 由 wxid 派生（UIN 拿不到） |
| 运行状态 | `get_status` | `online=true, good=true` |
| 好友列表 | `get_friend_list` | **47** 个，含昵称（如 `CH守丶门`） |
| 群列表 | `get_group_list` | **15** 个，含群名（`出去玩的群`/`杂交放养三班`/`皮揣子Chuai手指滑板`） |
| 消息读取 | （内部 `Source.ReadNew`） | **53** 条真实消息，含文本/图片/表情/系统消息 |
| 会话列表 | （内部 `Source.Sessions`） | **63** 个会话，含摘要/未读数 |
| 凭证查询 | `get_credentials` | 返回 wxid（**不返回密码/token/密钥**） |
| 版本信息 | `get_version_info` | `wechat-onebot / v11` |
| 图片/语音能力探测 | `can_send_image` / `can_send_record` | 均 `false`（如实） |
| 反向 WS | （事件推送通道） | 单元 + 集成测试通过 |

数据来源：`MemPageSource` 读微信进程内存中的解密后 SQLite 页（docs/15）。

---

## 二桶：微信侧确实没有（返回 1404）

| 能力 | OneBot action | 证据 |
|---|---|---|
| 点赞 | `send_like` | 微信 Linux 无此接口 |
| 群禁言 | `set_group_ban` | 微信群不支持禁言（客户端无入口） |
| 群头衔 | `set_group_special_title` | 微信群不支持 |
| Cookie | `get_cookies` | 微信不是 Web 协议，无 cookie |
| CSRF | `get_csrf_token` | 同上 |
| 陌生人资料 | `get_stranger_info` | 微信不向非好友返回资料 |
| 转发消息解析 | `get_forward_msg` | 内部 protobuf 未解码 |
| 合并转发 | `send_group_forward_msg` 等 | 同上 |
| 加群请求审批 | `set_group_add_request` | 微信无此流程 |

---

## 三桶：未实现（有能力但没做完，返回 1404 + 明确原因）

| 能力 | 状态 | 卡在哪 |
|---|---|---|
| **发送文本消息** | **1404** | 微信 4.x 走 MMojo IPC，`SendMMMojoWriteInfo` 的 protobuf 未解码（docs/16） |
| 发送图片/语音/文件 | 1404 | 同上 + 文件上传子协议 |
| 撤回消息 | 1404 | 依赖发送通道 |
| 群成员列表 | 1404（部分命中） | `GroupMember*` 表在内存命中不稳定 |
| 获取单条消息 | 1404 | 需要 `local_id → 页` 反查索引 |
| 媒体获取 | 1404 | `MessageResourceInfo` 已命中但未接线 |
| 入群/退群/踢人 | 1404 | 依赖发送通道 |
| 修改群名片 | 1404 | 同上 |

---

## 健康检查分级（已实现）

必须能区分下面 5 种状态，不允许"含糊地 ok"：

| 状态 | 判定 |
|---|---|
| 进程未运行 | `/proc/<pid>` 不存在 → `online=false` |
| 微信未登录 | 内存无消息页 → `good=false` + `reason` |
| 已登录但 Backend 未就绪 | `Source.Ready()` 返回错误 |
| Backend 就绪 | `online=true, good=true` |
| 完全可用（含发送） | 额外要求 `sender.Connected()==true` |

当前本机处于第 4 级：**读写分离，读可用、写不可用**。

---

## 诚实声明

1. `user_id` 是 wxid 派生值，**不是**真实 QQ/UIN
2. 只能读到**已被微信加载**的消息；未加载的历史需要触发加载
3. `skipped_bytes ≈ 5.3 MB` 是预期内的（不可读内存映射），不代表扫描失败
4. 发送能力为 0，且**没有任何替代实现**（不模拟键鼠、不做 OCR）
