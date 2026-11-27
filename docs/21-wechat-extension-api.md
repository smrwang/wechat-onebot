# 21 · 微信扩展 API（非 OneBot v11 标准）

> 命名空间：`wechat_*`
> 与标准动作**永不冲突**：标准动作表里不存在任何 `wechat_` 前缀的键（有测试保证）。

---

## 1. 为什么必须分离

OneBot v11 定义了动作的**语义**。把微信特有能力塞进标准名字会带来两个问题：

1. 客户端按标准语义解析 → 误解返回值
2. 标准演进时与扩展打架 → 破坏兼容

因此：**标准动作一个字不改；微信能力全部走独立命名空间。**

---

## 2. 统一返回外壳

所有扩展动作成功时返回：

```json
{
  "status": "ok",
  "retcode": 0,
  "data": {
    "wechat": true,
    "action": "wechat_get_client_status",
    "data": { ... 实际数据 ... }
  }
}
```

三个字段的作用：

| 字段 | 作用 |
|---|---|
| `wechat: true` | 调用方一眼分辨"这是扩展" |
| `action` | 回显动作名，便于多路复用与日志关联 |
| `data` | 内层是实际数据，与标准动作的 `data` 结构不混 |

失败时走标准错误码（`retcode` ≠ 0），`data` 为 null。

---

## 3. 动作清单

| 动作 | 参数 | 说明 | 当前状态 |
|---|---|---|---|
| `wechat_get_client_status` | — | 微信进程/登录/扫描统计 | ✅ 已实现 |
| `wechat_get_contact_profile` | `user_id` | 联系人完整资料 | ✅ 已实现 |
| `wechat_resolve_id` | `id` | 数字 ID → wxid 反查 | ✅ 已实现 |
| `wechat_get_chat_history` | `chat_id` `limit` `offset` | 按会话拉历史 | 🟡 受限（见 §5） |
| `wechat_get_media` | `message_id` | 媒体本地路径 | 🟡 受限（见 §5） |
| `wechat_get_group_announcement` | `group_id` | 群公告 | ⛔ 1404 |
| `wechat_set_group_announcement` | `group_id` `content` | 设群公告 | ⛔ 1404 |
| `wechat_create_group` | `user_ids` `name` | 建群 | ⛔ 1404 |

自描述：`get_extended_actions` 返回全部扩展动作及其参数。

---

## 4. 错误码

沿用 OneBot v11 的错误码语义：

| retcode | 含义 | 本实现何时使用 |
|---|---|---|
| `0` | 成功 | — |
| `100` | 参数错误 | 缺 `user_id`、`content` 为空、`user_ids` 少于 2 个 |
| `102` | 不支持的动作 | `wechat_` 前缀但未登记；或扩展后端未注入 |
| `1403` | 未登录 | 数据源不可用 |
| `1404` | 无此能力 | 微信侧没有该能力，或需要发送通道而通道未接通 |

**区分 102 与 1404 很重要**：
- `102` = 动作名不存在（拼错/版本不匹配）
- `1404` = 动作存在但当前环境做不到（微信版本限制 / 未登录 / 通道未通）

后者措辞会写明具体原因，例如 `wechat extension unavailable: backend not connected`。

---

## 5. 受限能力的诚实说明

### 5.1 `wechat_get_chat_history`

**能返回**：内存中已经加载的消息页。

**不能返回**：微信没有渲染过的历史消息。

原因：本实现读的是 `/proc/<pid>/mem` 里**已解密的 SQLite 页**。微信按需把页从磁盘读进内存；没读过的页不在内存里，本实现无法凭空造出来。

返回体里带 `coverage` 字段明说这一点：

```json
"coverage": "仅内存中已加载的消息页；未渲染的历史不在内存里"
```

这不是 bug，是内存路线的固有限制。要突破它需要 SQLCipher 密钥走磁盘直读，而密钥方案已排除（见 `docs/16`）。

### 5.2 `wechat_get_media`

**能返回**：消息内容里带绝对路径且文件存在时。

**不能返回**：绝大多数情况。

原因：微信的图片/语音以加密 `.dat` 存在 `msg/attach` 下，消息表内容只存 md5/xml，不含本地路径。要取真实媒体需要走解密逻辑，当前未实现。

### 5.3 群公告 / 建群

`1404`。原因：
- 群公告不在本地 SQLite 的常规表里（实测未命中 announcement 相关 schema）
- 建群是纯服务端操作，需要发送通道；发送通道当前未接通

**不会返回空对象或假数据。**

---

## 6. 实现要点

### 6.1 接口分离

```go
// 标准协议层（不认识微信概念）
type Backend interface { ... }

// 微信扩展能力（单独注入）
type ExtensionBackend interface {
    ClientStatus() (map[string]any, error)
    ContactProfile(userID int64) (map[string]any, error)
    GroupAnnouncement(groupID int64) (map[string]any, error)
    SetGroupAnnouncement(groupID int64, content string) error
    CreateGroup(userIDs []int64, name string) (map[string]any, error)
    ChatHistory(chatID int64, limit int, offset int64) (map[string]any, error)
    Media(messageID int32) (map[string]any, error)
    ResolveID(id int64) (map[string]any, error)
}
```

`Server.SetExtensionBackend()` 注入。未注入时所有 `wechat_*` 返回 1404 并注明 `backend not connected`。

### 6.2 ID 反查

`wechat_resolve_id` 依赖 `IDMap`（见 `docs/22`）。映射表持久化后，
即便进程重启，同一个 wxid 仍得到同一个数字 ID，反查也不会失效。

---

## 7. 测试覆盖

| 测试 | 验证点 |
|---|---|
| `TestExtensionDispatch` | 路由正确 + 三层外壳完整 |
| `TestExtensionMissingBackend` | 未接后端时 1404 且措辞明确 |
| `TestExtensionUnknown` | 未知扩展动作返回 102 |
| `TestExtensionBadParam` | 缺参数不返回成功 |
| `TestListExtensions` | 8 个动作齐全且全部 `wechat_` 前缀 |
| `TestExtensionNoStandardCollision` | **标准动作表里没有 `wechat_` 前缀的键** |
