# 15 · 真实数据源：微信进程内存明文页（MemPageSource）

> 状态：**已实测可用**（本机微信 4.1.1.7 / build 4067692807，pid 15328）
> 结论：这是当前唯一**不破解 SQLCipher 密钥**就能拿到真实消息/联系人/会话的路线。

---

## 1. 为什么这条路成立（实测依据）

前一轮工作得到的关键负面结论：

| 尝试 | 结果 |
|---|---|
| SQLCipher 4 128-bit oracle 扫全进程内存（610.5 MB） | **0 命中** ⇒ 主密钥不在可读内存 |
| `key_info.dat` 32B 常数当 passphrase/master key | 全部 oracle 未命中 |
| `key_info.dat` 后续 104B 每账号独有 blob 当 raw key | 未命中 |
| 直接读 `db_storage/*.db` | 全部加密（无 `SQLite format 3` 魔数） |

**但**：微信运行时会把**解密后的页**留在自己的进程内存里（SQLCipher 页缓存 / WCDB 页池）。
这些副本是进程真实数据的权威投影，读它们等价于读已解密的数据库，且完全不需要密钥。

实测抓到：
- **25 个不同的数据库**页 1（按 `change_counter`/`page_count` 区分）
- **209 个自洽 b-tree 叶子页**
- **53 条真实消息**、**21 个好友**、**9 个群**、**63 个会话**

---

## 2. 页识别：内容驱动，不依赖 4096 对齐

**重要教训**：微信把页复制进堆时会错位，**不能假设页起点 4096 对齐**。
一开始按对齐扫描只得到 0～1 个页，改为内容驱动后得到 209 个。

判定一个 4096 字节窗口是否为自洽 b-tree 页：

```
pg[0]   ∈ {0x0D 表叶子, 0x0A 索引叶子, 0x05 表内部, 0x02 索引内部}
ncell   = BE16(pg[3:5])        必须 0 < ncell < 600
cs      = BE16(pg[5:7])        0 视为 65536（SQLite 惯例）
约束    : 8 + ncell*2 <= cs <= 4096
每个 cell 指针 off = BE16(pg[8+2c : 10+2c])  必须 cs <= off < 4096
```

只做这些检查仍会有假阳性（`0d 00 0d 00` 之类填充数据）。
**必须再要求 payload 能被 `sqlRecord()` 成功解析**，并把「至少 2 条可解析」作为接受门槛。

### 页 1 的特殊处理

页 1 前 100 字节是 SQLite 文件头，b-tree 页头从 **byte 100** 开始：

```
bt_offset(pg) = 100 if pg[:16] == b"SQLite format 3\x00" else 0
```

**cell pointer array 里的偏移是相对整页起始（pg[0]）的绝对偏移**
（页 1 也一样，不是相对 byte 100）。这一条踩过坑：按相对 byte 100 解析会读出 `hash INTEGER, md5 TEXT...` 这类 payload 中间片段。

---

## 3. 实测表结构

### 3.1 消息表 `Msg_<md5(talker)>`

```sql
CREATE TABLE Msg_ffcc9697ac3309e93d80f7773b133f88(
  local_id INTEGER PRIMARY KEY AUTOINCREMENT,
  server_id INTEGER, local_type INTEGER, sort_seq INTEGER,
  real_sender_id INTEGER, create_time INTEGER,
  status INTEGER, upload_status INTEGER, download_status INTEGER,
  server_seq INTEGER, origin_source INTEGER, source TEXT,
  message_content TEXT, compress_content TEXT, packed_info_data BLOB,
  WCDB_CT_message_content INTEGER DEFAULT NULL,
  WCDB_CT_source INTEGER DEFAULT NULL)
```

**实测 record 是 17 列（local_id 在 record 里是 NULL 占位，真实值看 cell rowid）**：

| 索引 | 字段 | 示例 |
|---|---|---|
| 0 | local_id | `None`（用 cell rowid 代替） |
| 1 | server_id | `3240667799491243476` |
| 2 | local_type | `1`(文本) `3`(图片) `47`(表情) |
| 3 | sort_seq | `1790766311000`（毫秒） |
| 4 | real_sender_id | `9` |
| 5 | create_time | `1790766311`（秒） |
| 11 | source | 发送者标识 |
| 12 | message_content | `wxid_xxx:\n内容`（群）/ `内容`（私聊） |
| 16 | WCDB_CT_message_content | `4`（zstd 压缩标志） |

群消息格式：`wxid_发送者:\n正文`；`@提及` 用 `\u2005`（四分之一 em）分隔。

### 3.2 联系人/群资料表（22 列）

| 索引 | 字段 |
|---|---|
| 1 | user_name（`wxid_*` / `*@chatroom` / `gh_*`） |
| 2 | 类型（1=好友，8=其他） |
| 3 | 备注名 |
| 11 | **昵称** |
| 14/15 | 头像 URL（`https://wx.qlogo.cn/mmhead/...`） |

**本账号（登录者）就是 `[1] == 登录 wxid` 的那一行** → 由此拿到自身昵称（实测 `bot测试`）。

### 3.3 会话表 `SessionTable`（19 列）

| 索引 | 字段 |
|---|---|
| 0 | username |
| 7 | 摘要文本 |
| 10 | sort_timestamp |
| 13 | 未读数 |
| 14 | last_msg_local_type（`1`=文本，`10000`=系统） |

### 3.4 其他已确认表

- `Name2Id(user_name TEXT PRIMARY KEY, is_session INTEGER)` —— wxid 索引表
- `ChatName2Id` / `SenderName2Id` —— 会话/发送者 id 映射
- `SessionUnreadListTable_1` / `SessionUnreadStatTable_1`
- `MessageResourceInfo` / `MessageResourceDetail` —— 媒体资源
- `LoginKeyInfoTable` —— 登录密钥信息
- 朋友圈库：`SnsTimeLine` / `SnsMessage_tmp3` / `SnsDraft` 等
- 收藏库：`fav_db_item` / `fav_fts_v1*`
- 表情库：`kStoreEmoticonPackageTable` 等
- 媒体硬链接库：`image_hardlink_info_v4` / `file_hardlink_info_v4` / `video_hardlink_info_v4`

---

## 4. `/proc/<pid>/mem` 读取纪律

```
按真正的 memory-map 边界分块读（4 MB/块）
├─ 成功 → 交给扫描回调
└─ EIO  → 按 64 KB 细分重试
          ├─ 成功 → 交给扫描回调
          └─ EIO  → 计入 skipped，**必须记录，绝不静默丢弃**
```

本机实测：`skipped_bytes ≈ 5.3 MB`（25 段不可读，多为 `rwxp`/`r--p` 特殊映射）。
读取失败是**预期内的正常现象**，不是错误，但必须暴露出来让运维看得见。

---

## 5. Go 实现

`internal/wechat/memsource.go` —— `MemPageSource` 实现 `wechat.Source`：

```go
src := wechat.NewMemPageSource(pid)
src.SetLogin(wxid, "")        // 或 wechat.DetectLogin("~/文档/xwechat_files")
err := src.Scan()             // 一次完整扫描
msgs, cur, err := src.ReadNew(wechat.Cursor{}, 0)
```

- `FindWeChatPID()` —— 从 `/proc/*/cmdline` 找 `/usr/bin/wechat` 主进程
- `DetectLogin(filesRoot)` —— 从 `xwechat_files/<wxid>_<4位hex>/` 取最近写入者
- `Stats()` —— 扫描统计（scans / messages / contacts / groups / sessions / skipped_bytes）

启动：

```bash
WXOB_BACKEND=wechat \
WXOB_FILES_ROOT="$HOME/文档/xwechat_files" \
./wxob -http 127.0.0.1:5700
```

---

## 6. 已实测结果（本机真实数据）

```
[login]  nickname=bot测试  user_id=1166563133483038316  wxid=wxid_1y2ow8bync4r22
[stats]  messages=53  contacts=21  groups=9  sessions=63  skipped_bytes=5332992
[group]  出去玩的群 / 杂交放养三班 / 皮揣子Chuai手指滑板 …
[friend] CH守丶门 …
[msg]    2026-09-30 19:05  "wxid_dr05avur904122:\n得让两个新人知道KFC聚会的神秘👿"
         2026-09-30 19:05  "@开朗的，网友(反mc。)\u2005我求你了我在吃KFC我反胃。"
```

---

## 7. 能力边界（诚实声明）

| 能力 | 状态 | 说明 |
|---|---|---|
| 读已加载的消息 | **可用** | 内存里有页就有 |
| 读未加载的历史消息 | **不可用** | 需要微信主动从库里加载（GUI 滚动才会触发） |
| 读联系人/群/会话 | **可用** | 启动后常驻内存 |
| 读群成员列表 | **部分** | 依赖 `GroupMember*` 表是否在内存命中；未命中时如实返回 `1403` |
| UIN | **不可用** | 内存中未定位；用 wxid FNV 派生稳定 user_id 代替 |
| **发送消息** | **未实现** | 需要独立路线（见 docs/16） |

### 不能做的事（不要尝试）

- 不要声称读过未加载的历史
- 不要把 wxid 派生 id 当成真实 QQ/UIN
- 不要因为 `skipped_bytes > 0` 就认为扫描失败
- 不要假设页 4096 对齐
- 不要用宽松校验（`pg[0]∈{0x0d..}`）而不校验 record 可解析性

---

## 8. 复现命令

```bash
# Python 侧验证（不依赖 Go）
python3 scripts/extract_msgs.py 15328      # 提取消息
python3 scripts/mempages.py 15328          # 列出所有库页 1

# Go 侧
export PATH=$HOME/tools/go/bin:$PATH
go build -o /tmp/probe ./cmd/probe && /tmp/probe 15328
```
