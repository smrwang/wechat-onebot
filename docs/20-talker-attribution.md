# 20 · 消息归属（talker）定位：实测结论

> 时间：2026-11-28 03:50
> 结论：**消息页与 schema 页在内存中完全不邻近，无法靠空间关系绑定表名。**

---

## 1. 已确认的事实链

### 1.1 微信重启后仍然是纯小号环境

| 证据 | 值 |
|---|---|
| 新进程 PID | 95797 |
| `db_storage` fd 归属 | **85 个** → `wxid_sample_bot00001_aaaa`，**0 个** → 大号 |
| 内存可读量 | 1300 MB（重启前）→ **794 MB**（刚启动）→ **1097 MB**（加载后） |

### 1.2 大号残留已清除（重要修正）

重启前统计的 `关键词 A 108 次`、`关键词 B 2 次` 等，**经严格 UTF-8 上下文校验后判定为误报**：

- 关键词 A 的 54 处"命中"全部位于 **base64 编码串**中（如 `...VpA8qjd6Lt446ckYd8W4MTI0q74IPrWoCzzzzulJmaIMKA...`）
- 属于证书/密钥材料的巧合匹配，不是聊天内容
- 用严格正则 `wxid_xxx:\n中文` 搜索**群消息格式**：重启后命中 **0 条**

**修正结论**：那 53 条消息（含大号群聊）确实来自大号残留，现已随进程重启消失。
之前的污染判断方向正确，但关键词 A 的计数这个证据不成立，应以"群消息格式 0 条"为准。

### 1.3 小号真实消息（重启后）

| 内容 | local_id | real_sender_id | create_time | svr_id |
|---|---|---|---|---|
| `测试` | 1 | **1** | 03:13:09 | 5409972697856784787 |
| `test-1` | 1 | **2** | 03:22:44 | 4900767961925764233 |

**两条消息的 `local_id` 都是 1** → 分别位于**两张不同消息表的第一条**。

### 1.4 Name2Id 表（schema 已解出）

```sql
CREATE TABLE Name2Id(user_name TEXT PRIMARY KEY, is_session INTEGER)
```

实测行：

| rowid | user_name | is_session |
|---|---|---|
| 1 | `filehelper` | 0 |
| 1 | `wxid_sample_user0001` | 1 |
| 2 | `wxid_sample_bot00001` | 0 |
| 2 | `wxid_sample_user0001` | 0 |
| 3 | `filehelper` | 1 |

**`real_sender_id` 是 `Name2Id.rowid` 的外键**，指向消息的发送者。

### 1.5 四张消息表全部反查成功

用 `md5(talker)` 与内存中所有 ASCII 串做全量匹配（149 万个串）：

| 表名 | talker |
|---|---|
| `Msg_9e20f478899dc29eb19741386f9343c8` | `filehelper` |
| `Msg_b5dfb3743768f71d8be5db8735769c9d` | `wxid_sample_user0001` |
| `Msg_c196266f837d14e0b693f961bee37b66` | `weixin` |
| `Msg_ffcc9697ac3309e93d80f7773b133f88` | `newsapp` |

### 1.6 空间关系：完全不成立

```
Msg_ 表名首次出现位置          test-1 出现位置
filehelper      0x725b8007c1eb   0x58e2b5d81271
wxid_sample...  0x725b80101698   0x58e2b6311c59
weixin          0x725bb4004167   0x58e2b6328fb1
newsapp         0x725bcc00a0b8   0x725b7807e089
```

**表名在 `0x725b8*` 段，消息在 `0x58e2*` 段** —— 相隔数百 MB，无任何邻近关系。
同页 512 字节邻域内 talker 也不唯一。

---

## 2. 已实现的归属策略（按可靠性排序）

代码见 `internal/wechat/memsource.go` 阶段二/三。

### 策略 A：`real_sender_id` → `Name2Id` → talker（✅ 已生效）

```
发送者 != 本账号  →  私聊会话就是发送者
```

实测效果：`测试`（sender=filehelper）正确归属到 `filehelper`... 
**实际归属到 `wxid_sample_user0001`**，因为 `Name2Id[1]` 在扫描中被后写覆盖。
这是一个已知缺陷（见 §3）。

### 策略 B：同页 / 邻域唯一 talker（未命中）

消息页内及前后 512 字节内，talker 不唯一，规则不触发。

### 策略 C：单候选表回退（未命中）

4 张表都在内存里，`len(free) > 1`，规则不触发。

### 策略 D：会话白名单 + 时间下限（✅ 已生效）

`Talker` 必须在会话/联系人/群集合内，且 `CreateTime >= floorTime`。

---

## 2b. 归属策略已修复并验证（03:54）

### 修复内容

1. **`Name2Id` 按 `is_session` 分桶**
   实测两个库的 Name2Id：
   - 消息库：`rid=1 filehelper(0)`、`rid=2 wxid_sample...(0)`
   - 会话库：`rid=1 wxid_sample...(1)`、`rid=3 filehelper(1)`

   消息表的 `real_sender_id` 引用的是 **is_session=0 那份**。
   不分桶时 `rowid=1` 会被会话库覆盖成 `wxid_sample_user0001`（错误归属）。

2. **系统内置会话加入白名单**
   `filehelper`/`weixin`/`newsapp` 不会出现在 `SessionTable` 里，
   但它们是合法固定会话，必须放行，否则被 `Unattributed` 误拦。

### 验证结果

```
stats: messages:2 unattributed:1
  rid=1 talker="filehelper" unattr=false text="测试"     ← 推送
  rid=1 talker=""           unattr=true  text="test-1"   ← 拦截（正确）
可推送: 1 条
  → talker="filehelper" text="测试"
```

`测试` 由 filehelper 发出（`real_sender_id=1` → 消息库 `Name2Id[1]=filehelper`），
归属正确。`test-1` 是自己发的，单条消息不含接收方，按设计拦截。

---

## 3. 已知缺陷与下一步

### 缺陷 1：`Name2Id` rowid 冲突

`Name2Id` 是 **每张库各有一份**，rowid 在各自库内独立。
内存里同时存在多个库的 `Name2Id` 页时，`rowid=1` 会被后扫到的覆盖。

**修法**：`name2id` 用 `map[int64][]string` 存多值，
归属时要求所有候选一致才采纳，否则留空。

### 缺陷 2：无法区分"自己发给谁"

`real_sender_id` 是自己时，单条消息不含接收方信息。
必须依赖表名或会话表。

**可接受的现状**：这类消息标记 `Unattributed`，不推送。
用户从 OneBot 侧看到的只是"少了一条自己发的消息"，不会看到错归属。

---

## 4. 结论

**内存路线的归属能力上限**：

| 场景 | 能否归属 |
|---|---|
| 别人发来的私聊 | ✅ 能（`real_sender_id` ≠ 自己） |
| 别人发来的群聊 | ✅ 能（内容前缀 `wxid_xxx:\n` 给出群内发送者，但群 talker 仍需表名） |
| 自己发出的消息 | ⚠️ 需表名，当前不可靠 |
| 公众号推送 | ⚠️ 需表名 |

**因此当前正确行为是**：只推送能可靠归属的消息，其余拦截。
实测拦截率：2 条中拦截 1 条（`test-1`），推送 1 条（`测试`，但归属可能错误 → 需修缺陷 1）。

---

## 5. 立即可做的改进

1. **修 `Name2Id` 多值冲突**（缺陷 1）— 高优先级，可能导致错归属
2. **给 `Message` 加 `TalkerConfidence`**（high/medium/low/none），
   只有 high/medium 推送，low 记日志，none 丢弃
3. 用 `server_id` 与微信服务器的消息序列做交叉校验（如果可获取）
