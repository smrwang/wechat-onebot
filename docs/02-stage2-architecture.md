# 阶段二 · 架构设计（v1.0）

> 输入：阶段一调研报告（已批准）+ 你的 4 项决策 + 6 条附加条件
> 本文是阶段三的施工图。**不含实现代码**，但所有接口、数据格式、判定线、目录结构到此冻结；阶段三只按此实现，偏离须回评审。
> 日期：2026-11-14

## 0. 决策落盘（可追溯）

| 编号 | 决策 | 采用 | 落地点 |
|---|---|---|---|
| D1 | 下行主路径 | **(b)** T3（Qt 对象模型触发）过渡打通全链路 → T1（签名扫描内部发送函数）为目标实现，T3 保留为运行期降级开关 | §4.2 / §4.3 |
| D2 | `request.group` | **(b)** 降级为"我被邀请入群"的确认/忽略，语义差异写入限制清单 | §5.4 / 限制清单 B 表 |
| D3 | 裁剪力度 | **(a)** 只删 `RadiumWMPF`+`crashpad`+OCR；**`XFile/` 删不删作为 M2 显式退出标准** | §7.2 / §9.2 |
| D4 | 上行主通道 | **(a)** DB 解密为主；stn 拦截实现但**默认关**（`upstream.stn_enabled=false`） | §3 / §5.5 |
| 条件1 | S6 反注入面静态核查 | ✅ 已完成，写入阶段一报告 **附录 D** | 附录 D |
| 条件2 | S7 外部进程读内存 → 上行去注入化 | ✅ 静态+半动态验证通过，**架构已按"上行零注入"重构** | §2 / §3.1 / 附录 E |
| 条件3 | M0 分级判定 | S1/S2 失败=停；S3 失败=降级 T3 继续但重估工期 | §8.2 |
| 条件4 | M1 用多记录老号复测 | 已定义口径（≥3 月历史、≥50 会话、≥5 活跃群、≥500 MB 消息库），新号数据不入报告 | §9.1 |
| 条件5 | 分片枚举 + inotify 全集 | 完整算法与监视清单 | §3.3 |
| 条件6 | 签名表独立版本化 + 升版流程 | `signatures/*.json` + 6 步 SOP + fail-closed 匹配 | §4.4 |

## 1. 不变量（任何改动不得破坏）

1. **无图像管线**：不截屏、不 OCR、不做像素坐标/模板匹配；`scripts/redline-check.sh` 在 CI 里阻塞合并。
2. **上行零注入**：收消息不依赖 `.so`（S7 结论）→ 注入失败时降级为"只收不发"，而不是整体不可用。
3. **无业务轮询**：事件源只有 inotify 与 unix socket；唯二周期动作是心跳 timer 与可关闭的 WAL 兜底 `stat`。
4. **单二进制 + 单注入体**：转译层一个 Go 静态二进制；注入体一个 `.so`（C，无解释器）。
5. **默认安全**：HTTP/WS 只听 `127.0.0.1`，`access_token` 必填（无 token 拒绝启动）；登录态只落挂载卷，不进镜像层。
6. **不静默**：任何能力缺失 → 规范错误码 + 限制清单条目 + 日志一行 `capability_missing`。

## 2. 进程模型

### 2.1 拓扑（单容器，PID 1 = 适配器）

```
PID 1  wechat-onebot (Go, 静态)
        ├─ 子进程  Xvfb :99                     （-screen 0 800x600x24 -nolisten tcp）
        └─ 子进程  wechat  ── LD_PRELOAD=wxhook.so  （仅下行/QR 兜底需要）
                     └─ 孙进程 WeChatAppEx × N     （裁剪后不存在）

数据面：
  /proc/<wechat_pid>/mem   ← 适配器直读（父进程，Yama 关系内，无需 CAP_SYS_PTRACE）
  AF_UNIX SOCK_SEQPACKET  ← 适配器 ↔ wxhook.so（下行命令 / QR / 错误回传）
  动态反向 WebSocket + HTTP API ← 外部框架（NoneBot2）
```

### 2.2 为什么适配器必须是微信的父进程（硬约束）

`kernel.yama.ptrace_scope` 是**宿主内核 sysctl，容器只能继承、非特权容器改不了**（`/proc/sys` 在新版内核里对非特权 user namespace 也是只读）。

**supervisor 豁免的适用范围要说准：只覆盖 `ptrace_scope` 为 0 或 1 的情况。**

| `ptrace_scope` | 语义 | 父进程读子进程 `/proc/<pid>/mem` |
|---|---|---|
| `0` | 经典模式：同 uid 即可 | ✅ 可读 |
| `1` | restricted（多数发行版默认）：仅**祖先**或被 `PR_SET_PTRACER` 授权的进程 | ✅ 可读（supervisor 正是祖先） |
| `2` | admin-only：仅 `CAP_SYS_PTRACE` | ❌ 不可读 |
| `3` | no attach：完全禁止 | ❌ 不可读 |

**启动时必须检测并作明确处置**（不能"跑起来再说"）：

```
1. 读 /proc/sys/kernel/yama/ptrace_scope（文件不存在 = 无 Yama，按 0 处理）
2. 值 ∈ {0,1} → 正常继续
3. 值 ≥ 2 → stderr 打印：
     FATAL: kernel.yama.ptrace_scope=<N> 禁止非 CAP_SYS_PTRACE 进程读取微信内存，
            上行 DB 通道不可用（S2 前置条件不满足）。
     出路 A（改容器）：docker-compose 里 cap_add: ["SYS_PTRACE"]
     出路 B（改宿主）：宿主 root 执行 sysctl -w kernel.yama.ptrace_scope=1，
                       容器继承该值后重启
   然后 exit 78（EX_CONFIG）
4. --allow-degraded 显式开启时：不退出，但上行标记 no_key、get_status 返回 degraded、
   healthcheck 失败（让编排层看见），绝不静默降级
```

- supervisor 模型下，适配器是微信的祖先 → 0/1 两档都天然满足，**不需要任何 capability**；
- 备选仍保留 `CAP_SYS_PTRACE`（覆盖 2 档；3 档无解，必须改宿主）；
- 该检测结果写入启动日志一行 `yama_scope=<N>`，并进 `/metrics`，便于远程排障。

**不推荐拓扑**：微信与适配器分属两个容器 → 必须 `pid: "container:wechat"`（共享 PID 命名空间），运维复杂度×，且失去生命周期统一管理。若你后续需要，我再补该形态。

### 2.3 进程职责

| 进程 | 职责 | 崩溃后果 |
|---|---|---|
| `wechat-onebot` (PID 1) | 启动/监控子进程、reap 僵尸、内存读密钥、DB 解密、事件规范化、OneBot 协议、限速、索引、健康检查 | 容器退出 → `restart: unless-stopped` 拉起；登录态在卷上，免扫码 |
| `Xvfb` | 提供最小 X | 微信会 abort → supervisor 检测到 wechat 退出即**先重启 Xvfb 再重启微信**（顺序固定） |
| `wechat` | 登录、收发、落库 | 重启；若 30 s 内连续崩 3 次 → 熔断 10 min 并告警（防重启风暴） |
| `wxhook.so` | 下行注入、QR 兜底、发送结果回传 | **上行不受影响**；下行进入 `hook_unavailable` 状态，API 返回 1403 并带原因 |

## 3. 上行链路（去注入化）

### 3.1 密钥获取（纯外部读，S7）

```
1. 枚举 /proc/<pid>/maps 中可读的匿名 RW 区（跳过 >512 MB 的单段）
2. 逐段读入，正则/字节扫描 x'<96 hex>   （SQLCipher raw key = 64 hex enc_key + 32 hex salt）
3. 对每个候选：用 salt 计算 HMAC-SHA512 校验 db 第 1 页 → 命中即该库的密钥
4. 结果缓存到内存：{db_path -> key}；WCDB 换 key（重新登录）时失效重扫
```

- 扫描成本：356 MB 可读区全扫 ~1–3 s【实测同类操作】，**只在启动与"密钥失效"时执行**，不是周期任务；
- **必须按 `maps` 分段 `pread`**：`/proc/<pid>/mem` 的 offset 必须是合法映射地址，**偏移 0 必然 `EIO`**（M0 实测踩过：看起来像权限失败，实际是读错地址）。适配器先解析 `maps` 取可读段，再逐段 `pread`；
- `EIO` 一律视为"读到洞"而不是"没权限"：跳过该段继续；只有 `open()` 返回 `EPERM` 才判定权限不足并走 §2.2 的分级处置；
- 不写盘、不打印明文密钥（日志只打 `key_id=sha256(key)[:8]`）；
- 失败重试策略：3 次退避（2/5/10 s）后进入 `no_key` 状态并告警，此时 DB 通道不可用 → 若 `stn_enabled=true` 则切 stn，否则上行停摆（**这正是 S2 判定为"停"的原因**）。

### 3.2 SQLCipher 页解密参数（跨平台一致）

| 参数 | 值 | 来源 |
|---|---|---|
| 算法 | AES-256-CBC + HMAC-SHA512 | 社区已验证（Windows 4.0 同源） |
| KDF | PBKDF2-HMAC-SHA512，256000 轮 | 同上 |
| page_size | 4096 | 同上 |
| reserve | 80（IV 16 + HMAC 64） | 同上 |
| 密钥形式 | raw key `x'<enc_key><salt>'`，跳过 KDF | 同上 |

实现：纯 Go（`crypto/aes` + `crypto/hmac` + `crypto/sha512`），**不引入 SQLCipher C 库**（保持静态单二进制）。解密页后交给纯 Go SQLite 读取器（`modernc.org/sqlite` 或自研只读 B-tree 遍历，M0 定夺：优先自研只读遍历，省 8 MB 依赖，且我们只需要顺序读）。

### 3.3 分片枚举与 inotify 监视全集（条件 5）

#### 3.3.1 库目录结构（Windows 4.0 已知，Linux 同源，**M0 校验**）

```
~/.xwechat/xwechat_files/<wxid>/db_storage/
  message/  message_0.db … message_N.db      ← 消息分片（+ -wal / -shm）
            biz_message_0.db …               ← 公众号/服务通知（默认不处理）
  session/  session.db                        ← 会话列表/未读
  contact/  contact.db                        ← 联系人/群/成员
  media/    media_0.db …                      ← 媒体索引
  favorite/ head_image/ emoticon/ sns/ …      ← 不在本期范围
```

#### 3.3.2 分片枚举算法

```
syncShards():
  files ← glob(db_storage/message/message_*.db)  # 排除 *-wal/*-shm/biz_*
  for f in files: if f ∉ shards then addShard(f)

addShard(f):
  key ← keys[f] 或 keys[bySalt(f)]      # 密钥按 salt 匹配（每个库独立 salt）
  db  ← openReadOnly(f, key)
  # talker 反查：Name2Id(user_name, is_session) → 建 md5(talker) 索引缓存
  map ← load Name2Id(db)
  for t in tables like 'Msg_%':
      if t ∉ cursors:  cursors[t] ← firstRunLookback(t)   # 默认 now-15min，可配 LOOKBACK
  inotify.add(f)          # 目录/文件本体：IN_MOVE_SELF|IN_DELETE_SELF
  inotify.add(f + "-wal") # IN_MODIFY|IN_MOVE_SELF|IN_DELETE_SELF
```

**为什么必须枚举而不是写死 `message_0.db`**：分片数量随消息量增长（新的 `message_N.db` 会在写满时出现），写死等于上线三个月后开始丢新消息。这是条件 5 的核心。

#### 3.3.3 监视清单（全集，无遗漏）

| # | 监视目标 | 事件掩码 | 触发动作 | 必要性 |
|---|---|---|---|---|
| W1 | `db_storage/message/`（目录） | `IN_CREATE \| IN_MOVED_TO` | 发现**新分片** → `addShard()` | 必需（分片轮转） |
| W2 | 每个 `message_N.db-wal` | `IN_MODIFY` | 增量解析（唯一高频事件源） | 必需 |
| W3 | 每个 `message_N.db-wal` | `IN_MOVE_SELF \| IN_DELETE_SELF \| IN_IGNORED` | WAL 轮转/checkpoint → **重建 watch + 补偿扫描** | 必需 |
| W4 | 每个 `message_N.db` | `IN_MOVE_SELF \| IN_DELETE_SELF` | 分片被清理/轮转 → 摘除 watch、释放游标 | 必需 |
| W5 | `db_storage/session/session.db-wal` | `IN_MODIFY` | 会话变更 → 未读数/新会话（`notice.friend_add` 的 diff 源） | 必需 |
| W6 | `db_storage/contact/contact.db-wal` | `IN_MODIFY` | 好友/群/成员变更 diff → `notice.*` | 必需 |
| W7 | `db_storage/`（目录） | `IN_CREATE` | 出现新库目录（升版新增模块）→ 记日志 + 告警，不自动接管 | 建议 |
| W8 | `db_storage/message/biz_message_*.db-wal` | `IN_MODIFY` | 公众号消息（**默认关**，`config.upstream.biz=false`） | 可选 |
| W9 | `~/.xwechat/log/`（目录） | `IN_CREATE` | 仅诊断（默认关） | 可选 |

**实现要点**
- 单 inotify 实例 + 单 fd + `epoll`；预计 watch 数 = 1(W1) + 1(W7) + 2×分片数(≤20) + 2 + 1 ≈ **≤50**，远低于默认 `max_user_watches=8192`，**不需要调 sysctl**（余量写进 README）。
- `IN_MODIFY` 是"写事件"而非"改变大小"：WAL 预分配 4 MB、size 恒定，**只能**靠 `IN_MODIFY`；`stat` 兜底仅在 `inotify_probe_fail=true` 时启用（默认 5 s，可关）。
- WAL 复用周期判定：读 WAL header 的 salt 与当前游标 salt 比较，**变化即新周期**（旧 frame 全部作废），避免 checkpoint 后把历史 frame 重放一遍（这是"消息重复"最常见的根因）。
- **WAL frame 必须校验通过才消费（硬规则）**：每个 frame = 24 B header（`pgno`、`dbsize`、`salt1`、`salt2`、`cksum1`、`cksum2`）+ 4096 B page。校验链：以 WAL header 的 cumulative checksum 为起点，对每帧 header 前 24 B 递推计算（含 salt），与本帧 `cksum1/2` 比对。
 - 校验失败 = **撕裂读**（我们读的时候微信正在写这一帧）→ **丢弃该帧、不推进游标**，等下一次 `IN_MODIFY` 再来；
 - 允许字节序试探：先按本机序计算，不通过再按另一字节序计算一次（WAL 由本机写，正常只需一次）；
 - 未见到 commit 帧（`dbsize != 0` 的那一帧）的整个事务一律不提交消费——半个事务比丢一条消息更糟；
 - 连续 3 次校验失败 → 记 `wal_torn` 指标并触发一次"全量重扫该分片尾部 8 帧"，仍失败则抑制该分片 30 s（防同一区域打死循环）。

### 3.4 游标与一致性

- 双游标：`walSalt` + `localId`；解析只接受 `localId > cursor && walSalt == cursorSalt` 的 frame；
- **先校验、后解析、再推进**：`checksum 通过 → 解密 page → 解析行 → 提交后才推进游标`（§3.3 的 frame 校验是前置门，任何一环失败都不推进游标，宁可下次重读也不能"跳读"）；
- 顺序：同一 talker 内按 `createTime` 单调（个别乱序以 `localId` 为准，事件按 localId 升序发出）；
- 首次启动回溯：`LOOKBACK=15m`（可配）——**不重放全史**，避免把三年前的 5 万条消息灌进 OneBot 框架；
- 崩溃恢复：游标默认在内存；`--state-sqlite=/data/state.db` 时落盘（可选，非默认，遵循裁剪清单"不内置数据库"）；
- 对账：每 10 分钟（可关）抽样比对 `max(localId)` 与已发事件数，差异 > 0 时补发并记 `consistency_gap`。

### 3.5 规范化流水线（DB 行 → OneBot 事件）

```
raw row → 类型判定(type/subtype) → content 解包(text/XML) → 段构造 →
  ├ message.private / message.group（含 sender、time、message_id 映射）
  ├ notice.*（系统消息 10000 + sysmsg replacemsg）
  └ 丢弃/仅入索引（自己发的：isSender=1 → 只更新 message_id 索引，不发事件）
```

| 微信消息类型 | 处理 |
|---|---|
| 1 文本 | 直接 → `text` 段（顺带解析引用 `<refermsg>`、`atuserlist`） |
| 3 图片 | `<img md5=… length=…>` → 定位 `msg/attach/**/*.dat` → 解密 → tmpfs → `image` 段（`file://`） |
| 34 语音 | `.silk` → SILK 解码 → amr/mp3 → `record` 段（失败降级 `file` 段） |
| 43 视频 | `file` 段（不转码） |
| 47 表情 | 微信表情资源 id → 映射表 → `face` 段 / 退化 emoji |
| 49 分享/文件/引用/合并转发 | 按 `appmsg` 子类型分派（`file` / `reply` / `forward`） |
| 10000 系统消息 | 正则 + `sysmsg` → `notice.group_*` / `friend_recall` / `poke` |
| 10002 系统（撤回） | `replacemsg` + `newmsgid` → `group_recall` / `friend_recall` |

> 系统消息解析器**必须带兜底**：解析失败 → 记 `unparsed_sysmsg` 日志 + 原始文本作为 `notice` 的 `raw_message` 字段（不丢事件），并在指标里计数。文案改版时能第一时间看到。

### 3.6 多媒体链路

| 类型 | 上行 | 下行 | 存储 |
|---|---|---|---|
| 图片 | `.dat` 三格式（XOR / V1 固定 key / V2 AES-128-ECB）解密 → tmpfs | 微信图片上传通道（CDN 接口）→ 构造消息 | tmpfs，LRU 64 MB 上限，TTL 30 min |
| 语音 | SILK v3 解码（纯 Go 或 cgo 静态链接 pilk） | PCM → SILK 编码 | 同上 |
| 文件 | 本地实体路径直读 | 微信文件通道上传 | **不落 tmpfs**（大文件），只给 `file://` 直读原路径 |
| V2 图片 key | 运行期从内存抓（未抓到时该图降级 1404 + 原因） | — | 内存缓存 |

## 4. 下行链路（Hook 层）

### 4.1 `.so` 职责边界（因 S7 而收缩）

| 职责 | 保留 | 说明 |
|---|---|---|
| 上行收消息 | ❌ **移除** | 改由外部进程读 DB（§3） |
| 下行发送 | ✅ | T3 / T1 |
| QR uuid 兜底 | ✅ | 仅当 §6.1 的出口 1 失效时启用 |
| 发送结果回传（成功/风控/失败） | ✅ | 通过 unix socket 回 `api_reply` |
| 日志 | ✅ | 仅 error 级，走 socket，不落盘 |

接口（`afx` 帧，与 §5.1 同格式）：

```
→ CMD_SEND_TEXT {talker, text, at_list?, reply_to?}
→ CMD_SEND_IMAGE {talker, file_path}
→ CMD_SEND_FILE {talker, file_path, name}
→ CMD_SEND_RECORD {talker, file_path, duration}
→ CMD_RECALL {svr_id}
→ CMD_QR_FALLBACK {}
← REPLY {ok, svr_id?, err_code?, err_msg?}
← EVENT {kind:"qr", uuid}
```

### 4.2 T3 过渡通道（D1=b）

**做法**：进程内用 Qt 对象模型定位输入控件与发送动作，`setPlainText()` 后 `QMetaObject::invokeMethod` 触发发送槽。**不涉及像素、坐标、截图、OCR**，属数据级操作，但确实落在 UI 层。

```
1. 定位主窗口：QApplication::topLevelWidgets() → 按 objectName/类名/RTTI 过滤
2. 定位输入框：QTextEdit/QLineEdit 子对象（多行优先）
3. 定位发送动作：QAction 文本/快捷键（Enter 绑定）→ invokeMethod("trigger")
4. 图片/文件：走"粘贴板+发送"不可用（属 UI 操作）→ 改用附件按钮对应的 QAction 或直接调用内部预览对象
```

**风险与开关**：
- 配置 `downlink.mode: "t3" | "t1" | "auto"`（默认 `auto`：T1 自检通过用 T1，否则 T3）；
- T3 明确标注"UI 变更即失效"，且在 `get_status` 里暴露 `downlink_backend`；
- T3 只保证 text / at / reply / image（经附件动作）；**file / record 允许在 T3 下返回 1404**（等 T1）；
- 降级链：`T1 失败(签名不匹配) → T3 → hook_unavailable`，每级都写日志与指标。

### 4.3 T1 目标（签名扫描）

- 目标函数：内部"发送消息"入口（构造 msg 对象后入队），形参含 talker/内容/type；
- 定位手段（按优先级）：① 内存/RTTI 名（如 `ilink::*`、`*SendMsg*` 残留 typeinfo）② 字符串锚点（错误文案）交叉引用 ③ 行为差分（T3 触发一次发送，在 `.text` 上做指令级 trace 找热点）④ 与 Windows 4.0 已公开的签名做跨平台特征匹配（同源 mars 内核）；
- 命中要求：**唯一命中**才启用，多命中即视为失败（fail-closed，绝不猜）。

### 4.4 签名表版本化（条件 6）

#### 4.4.1 格式 `signatures/wechat-<ver>-<arch>.json`

```json
{
  "schema": 1,
  "wechat_version": "4.0.0.23",
  "arch": "x86_64",
  "binary_sha256": "<主程序 wechat 的 sha256>",
  "built_at": "2026-11-14T00:00:00Z",
  "verified": { "date": "2026-11-14", "evidence": "spike/raw/s3-send-trace.log", "by": "self" },
  "targets": {
    "send_text": {
      "pattern": "48 8B 05 ?? ?? ?? ?? 48 8B 88 ?? ?? ?? ?? 48 85 C9 74 ??",
      "section": ".text",
      "match_mode": "unique",
      "resolve": { "mode": "rip_rel32", "disp_offset": 3, "expect": "data_ref" },
      "abi": { "args": ["this", "talker", "content", "type"], "ret": "int32" },
      "status": "verified"
    },
    "recall":     { "...": "...", "status": "unverified" },
    "send_file":  { "...": "...", "status": "unverified" }
  }
}
```

- `status`: `verified`（本机实测通过）/ `carry-over`（上版本命中唯一、仅静态校验）/ `unverified`（未验证，运行时跳过）；
- 加载策略：`binary_sha256` 精确匹配 → 直接用；不匹配 → 找同 `wechat_version`；再不行 → 找**版本号最接近**的表，逐 pattern 扫描，**只启用 `verified` 且唯一命中的项**；
- `SIG_TABLE_AUTO_UPDATE=false`（默认）：**不联网取表**（供应链风险 + 网络不确定）。

#### 4.4.2 升版维护 SOP（6 步）

| 步 | 动作 | 产出 |
|---|---|---|
| 1 | `scripts/sigdiff.sh <新deb>`：对每个 pattern 在新 `.text` 上统计命中数（0 / 1 / N） | `sigdiff.txt` |
| 2 | 命中唯一者标 `carry-over`；命中 0/N 者进人工 | 差异表 |
| 3 | 对失败项用 RTTI/字符串锚点 + 交叉引用重新定位（`scripts/siglocate.sh`） | 新候选 pattern |
| 4 | 生成 `signatures/wechat-<newver>-<arch>.json`，跑 `scripts/sigtest.sh`（离线回放样本） | 通过/失败 |
| 5 | 容器以 `downlink.mode=auto` 启动：签名自检失败自动落 T3，**不会把新版本打死** | 运行日志 |
| 6 | 发布：签名表与镜像 tag 绑定；README 更新"支持版本"表 | Release |

> 维护成本诚实估计：每次微信小版本升级 **0.5–1 人日**（若 pattern 命中即 0.5 h）。上行 DB 通道**不受影响**——这是 D4 选 (a) 的核心收益。

### 4.5 T2（stn 帧注入，默认关）

保留实现骨架但不启用（`downlink.t2_enabled=false`，默认 false）。启用条件：T1 与 T3 双双失败，且你书面确认接受更高风控暴露。schema 逆向工作量大，**不在本期排期内**。

## 5. 转译层（Go，静态单二进制）

### 5.1 Hook ↔ 适配器协议帧

```
[u8 type][u8 flags][u16 ver][u32 len][payload=utf8 json]
type: 0x01 EVENT / 0x02 CMD / 0x03 REPLY / 0x04 QR / 0x05 LOG
ver : 1
```
- `AF_UNIX` + `SOCK_SEQPACKET`（保边界，免分帧代码）；socket 路径 `/run/wxonebot/hook.sock`（tmpfs，0600）；
- 单连接、双向、请求带自增 `seq`；适配器侧超时 8 s，超时即判 `hook_timeout`（不重试，避免风暴）。

### 5.2 消息 ID 方案

- 内部主键：`svrId`（int64）+ `localId`（int64）+ `shard`（string）；
- 对外 `message_id`：int32 = `hash32(svrId, shard)`，冲突时线性探测进内存表；表上限 20 万条 LRU（约 30–60 天）；
- 反向解析：`message_id → idx` 直接 O(1)；`get_msg` 未命中 → 1404 + "索引已淘汰/未持久化"。

### 5.3 去重与回声抑制

| 场景 | 机制 |
|---|---|
| DB 通道与 stn 通道都开 | 以 `svrId` 去重（stn 优先，DB 命中即丢弃） |
| 自己发送 | `isSender=1` → 只更新索引，不产生 `message` 事件（避免机器人对自己说话） |
| WAL 周期复用 | `walSalt` 游标（§3.4） |
| 重复扫码/重登 | 会话代次 `session_epoch` + 重扫游标 |

### 5.4 `request.group` 降级实现（D2=b）

- 事件：本地库出现"你被邀请加入群聊"类系统消息 → `request.group{sub_type:"invite", group_id, user_id=邀请人, comment="微信不支持群主审批入群"}`；
- API `set_group_add_request(approve=true)` → 下行"同意入群"；`approve=false` → "拒绝邀请"（若微信侧无拒绝入口，返回 1404 并在 message 写明"只能忽略"）；
- 限制清单同步更新（已写入 `docs/01-limitations.md` B 表）。

### 5.5 stn 拦截（D4：实现但默认关）

- 代码保留 `internal/upstream/stn`（hook `libilink_network` 收包回调），配置 `upstream.stn_enabled=false`；
- 开启后仅作"加速/抢占"，与 DB 通道共享去重表；
- 关闭时的行为与开启时**完全一致**（除延迟），保证可随时切。

### 5.6 OneBot 面

| 项 | 规格 |
|---|---|
| 反向 WebSocket | `ws://<fw>/onebot/v11/ws`，客户端连出；`Authorization: Bearer <token>` 或 `?access_token=`；30 s ping，3 次无 pong 重连（1/2/4/8/…/30 s 上限带抖动） |
| HTTP API | `POST http://127.0.0.1:5700/<action>`，JSON body，`Authorization` 同上；默认仅回环 |
| 事件格式 | OneBot v11 标准 JSON（`post_type` 分派），`self_id/时间戳`齐全 |
| 错误码 | `0` ok / `1` async / `100` 参数错 / `102` 不支持 / `1400` 参数或状态不满足 / `1403` 未登录或 hook 不可用 / `1404` 微信无此能力 / `1405` 触发限速 |
| 心跳 | `meta_event.heartbeat`，`interval` 可配（默认 5000 ms） |

### 5.7 限速与退避（默认值，全部可配）

```
ratelimit: { per_minute: 20, per_day: 500, jitter_ms: [300,1200] }
circuit:   { consecutive_fail: 3, cooldown_s: 600 }
reconnect: { backoff: [1,2,4,8,16,30], jitter: 0.2 }
```
- 命中限速 → `1405`（**不排队不重试**，避免"看着成功实际堆积"）；
- 连续失败 → 熔断 10 min，期间所有下行直接 `1405` 并带 `cooldown_remaining`。

## 6. 登录态与生命周期

### 6.1 二维码三路出口（数据级，永不截屏）

| 优先级 | 出口 | 实现 | 实测状态 |
|---|---|---|---|
| **1（主）** | 拦截 `GetLoginQrCodeResp.uuid`（`wxhook.so`） | hook protobuf 字段（类型名已在内存中确认） | 待 M3 最小版；**唯一权威来源** |
| 2（辅） | 内存启发式找稀有 base64url 串 | 外部读 mem + 打分 | 有候选，**但无法离线确认哪个是 payload** |
| 3（弃） | 内存扫 `https://login.weixin.qq.com/l/...` | 正则 | ❌ **实测证伪**：359 MB 内存里没有任何登录 URL 串 |
| 4（弃） | 客户端 `img_path` 指向的落盘 PNG | 文件拷贝 | ❌ **实测证伪**：无 png，二维码相关图像全是 Qt 内嵌资源 `:/gui/imgs/...` |

> **M0 两轮实测把"内存就能拿到二维码"这条路否掉了**：
> ① 二维码图像不落盘；② 二维码 payload 不是 URL 字符串形态（扫了 359 MB，350 个候选全是 `weixin://resourceid/...` 静态资源）。
> 结论：**S4 的主路径变成"注入层拦 protobuf"**，与 D1 的 T3/T1 下行注入共用同一个 `.so`。
> 这也意味着 S4 与 M3 的注入层有耦合——先把 `.so` 的最小加载 + 单函数 hook 打通，是 S4 的前置。
> 判据不变：**必须真扫成功 ≥1 次**（能拿到 payload ≠ 渲染出的码能被微信认）。

输出：终端 ASCII 二维码（纯 Go 渲染）+ `/data/qr.png` + 打印 `https://login.weixin.qq.com/l/<uuid>`，三选一即可扫。**刷新判断**：uuid 变化即重绘（事件驱动，不轮询界面）。

### 6.2 启动时序（supervisor）

```
t0  读配置 → 校验 token（缺失即退出）
t1  起 Xvfb（:99，等 socket 出现，≤5 s）
t2  起 wechat（LD_PRELOAD=wxhook.so）→ 等 ~/.xwechat/ 出现（≤30 s）
t3  【登录检查】是否已有可用登录态（卷内 `~/.xwechat` 非空 + 无二维码流程）
     ├ 有 → 等 DB 出现（≤40 s）
     └ 无 → 走 §6.1 输出二维码，等扫码（无超时，心跳保活）
t4  扫密钥 → 枚举分片 → 建游标 → 起 inotify → 起 OneBot 服务（WS/HTTP）
t5  ready（写 /run/wxonebot/ready，healthcheck 通过）
```
- 目标：**冷启动到可收消息 ≤90 s**（t4 的 DB 枚举与首扫是大头，M1 实测）；
- 登录态失效判定：DB 目录 10 min 无更新 + hook 报 `logged_out` → 回到 t3 输出新二维码。

### 6.3 容错与重启

| 事件 | 处理 |
|---|---|
| wechat 退出 | 3 次/30 s 内 → 熔断 10 min；否则重启（先确保 Xvfb 活着） |
| Xvfb 退出 | 重启 Xvfb → 重启 wechat |
| hook socket 断 | 标记 `downlink=unavailable`，30 s 后尝试重连（不重启 wechat） |
| 密钥失效 | 重扫 3 次退避 → 失败则上行停摆 + 告警（S2 判定线） |
| 磁盘/内存告警 | cgroup `memory.high` 触发时清理 tmpfs 缓存（先删最旧），不重启 |

## 7. 容器与裁剪落地

### 7.1 镜像分层

```
FROM debian:12-slim AS base            # glibc 基线（Alpine 不可行，见阶段一 §2.2）
  apt-get install --no-install-recommends \
    xvfb libx11-6 libx11-xcb1 libxcb1 libxcb-*（17 件）libxkbcommon0 libxkbcommon-x11-0 \
    libglib2.0-0 libnss3 libnspr4 libdbus-1-3 libfontconfig1 libfreetype6 libpng16-16 \
    libbz2-1.0 libbrotli1 libexpat1 libpcre2-8-0 libstdc++6 libatomic1
  fonts: 仅装一个 CJK 子集（≤4 MB）
FROM base AS wechat                    # 微信层（裁剪后 236 MB，不占 ≤100 MB 指标）
  COPY --from=pkg wechat-trimmed /opt/wechat
FROM base AS app                       # 适配层
  COPY wechat-onebot /usr/local/bin/   # Go 静态二进制 ~15 MB
  COPY wxhook.so /opt/hook/
  ENTRYPOINT ["/usr/local/bin/wechat-onebot"]
```

**Xvfb 启动参数（M0 实测优化，必带）**

```
Xvfb :99 -screen 0 800x600x24 -nolisten tcp -extension GLX -extension Composite
```

| 配置 | Xvfb RSS | 微信能否起 |
|---|---|---|
| 默认（含 GLX/Composite） | **64 MB** | ✅ |
| `-extension GLX -extension Composite` | **14 MB** | ✅（实测存活、登录流程正常） |

关掉 GLX 直接省 50 MB，且微信在纯软件 xcb 下毫无异常 → 写进 entrypoint 默认值。

体积目标：`app` ≈ 55–75 MB；`wechat` ≈ 200 MB 压缩。

### 7.2 裁剪执行清单（D3=a）

| 动作 | 省 | 状态 |
|---|---|---|
| 删 `RadiumWMPF/` | 259 MB | ✅ 已实测可删（登录界面正常） |
| 删 `crashpad_handler` + 禁崩溃上报 | 16 MB | ✅ |
| 删 `wxocr/` + `ocr_model/` | 49 MB | ✅（红线自证：我们不识别图像） |
| 删 `locales`（留 zh_CN/en） | 待测 | M1 验 |
| 删 `XEditor/` | 37 MB | M1 验（不影响消息） |
| `XFile/`（75 MB） | — | ⏳ **M2 显式退出标准**（§9.2） |
| `vlc_plugins/`、`libvlc*` | 11 MB | M2 后（视频消息降级 `file`） |
| NEEDED 里的 voip/trans/vcodec | 53 MB | ❌ 不删（空壳 `.so` 会在调用时崩） |

### 7.3 运行期资源约束（compose）

```yaml
services:
  wechat-onebot:
    build: { context: ., dockerfile: docker/Dockerfile }
    restart: unless-stopped
    ports: ["127.0.0.1:5700:5700"]        # 只回环；对外由框架侧连出（反向 WS）
    tmpfs: ["/tmp:size=96m", "/run/wxonebot:size=1m"]
    volumes: ["./data:/data"]              # 登录态 + 可选 state.db；不进镜像
    pids_limit: 256
    deploy:                                # ← 用 deploy.resources，不用 v1 的 mem_limit
      resources:
        limits:
          memory: 900m                     # 硬限：cgroup v2 memory.max
        reservations:
          memory: 700m                     # 软限：memory.high（缓存回收的起压点）
    healthcheck: { test: ["CMD","/usr/local/bin/wechat-onebot","health"], interval: 30s }
```

> **语法说明**：`mem_limit` / `mem_reservation` 是 compose v1 字段，Compose v2 起会提示 "unknown field / deprecated"，且在部分版本里被忽略；统一用 `deploy.resources.limits.memory` + `deploy.resources.reservations.memory`（Compose v2 会分别映射到 `--memory` / `--memory-reservation`，非 swarm 模式同样生效）。README 与示例文件同步这一写法。
>
> 内存口径提醒：cgroup v2 `memory.current` 含文件页缓存（微信本体 236 MB）→ 硬限要预留缓存余量，别按 PSS 数字直接卡死；软限 700m 用于提前触发页回收而不是直接 OOM kill。

## 8. M0 执行计划与分级判定（条件 3）

### 8.1 任务表（2 小时硬门，逐项可复现）

> **账号口径**：全部用例**用小号即可**（Tier-A）。S2/S3/S4/S5 的判据只要求"能登录 + 能产生少量真实消息"，不要求历史数据量；大数据量项见 §9.1 Tier-B，不阻塞 M0。

| # | 验证项 | 方法 | 通过判据 |
|---|---|---|---|
| S1 | 容器内无头到二维码界面（Xvfb + 无 dbus） | Xvfb + `QT_QPA_PLATFORM=xcb`，60 s | 进程存活且 `~/.xwechat/` 生成 |
| S2 | 外部进程取 WCDB 密钥 + 解密库 | 登录后扫 `x'<96hex>'` + HMAC 校验 + 读出一条真实行 | 密钥命中且能解出明文行 |
| S3 | T1 定位发送函数 | RTTI/字符串锚点 + 交叉引用 + 指令 trace | 唯一命中并可调用 |
| S4 | 二维码可提取**且可扫** | 反复重启扫码界面 ×20 提取 uuid，并**实际用手机扫码登录 ≥1 次** | **双条件**：① 命中率 ≥18/20；② 用我们自己渲染的二维码**成功登录 ≥1 次**。能提取 uuid ≠ 渲染出来的码能被微信认——payload 形态（`https://login.weixin.qq.com/l/<uuid>` / 裸 uuid / base64 / `wxp://`）可能变，必须真扫一次才算通过。同时记录 payload 形态以备升版比对 |
| S5 | 登录态卷复用免扫码 | 登录后重启容器 | 无需重新扫码 |
| S6 | 反注入面静态核查 | ✅ 已完成（附录 D） | 无主动检测面 |
| S7 | 外部读 mem 可行性 | ✅ 已完成（附录 E） | 同 uid / 父进程关系可读 |

### 8.2 判定分档（按你的要求）

| 结果 | 判定 | 动作 |
|---|---|---|
| **S1 失败** | 🛑 **停** | 无头不成立 → 整个容器方案不成立，回到方案评审（备选：宿主直跑 + 外挂 Xvfb，需你重新决策） |
| **S2 失败** | 🛑 **停** | 上行失去版本宽容路径（只剩 stn 拦截）→ 工期与风险翻倍，需你决策是否继续 |
| **S3 失败** | ⚠️ **降级继续** | 按 D1 走 T3，**重估工期 +3～5 天**，"版本升级脆弱性"升级为首要风险；T1 转入长线 |
| S4 失败 | ▶️ 不阻断 | 走出口 2/3 |
| S5 失败 | ▶️ 不阻断 | 每次扫码，可用性下降，写入限制清单 |
| S6 出现主动检测面 | ⚠️ 战术调整 | 弃 LD_PRELOAD，改 `ptrace` 注入或 T2；工期 +2 天 |
| S7 失败（容器内不可读） | ⚠️ 战术调整 | 加 `CAP_SYS_PTRACE`；仍失败则回到"注入式上行"（.so 承担上行） |

### 8.3 时间盒

S1/S2 合计 ≤45 min，S3 ≤45 min，S4 ≤15 min，S5 ≤15 min。**超时即按上表判定**，不硬撑（你的"2 小时卡点"规则）。

## 9. 验收口径

### 9.1 登录后复测：**分两层，小号即可收口 M0**（原"多记录老号"降级为 Tier-B）

> 修订说明（2026-11-14）：原方案把"多记录老号"设为 M0 硬前置，实际不可得（用户只有小号）。改为：
> **Tier-A 小号基线 = M0 收口条件**；**Tier-B 老号数据量 = 后续补充测试，不阻塞 M0 与阶段三开发**。

#### Tier-A（小号，必做，M0 收口依据）

| 项 | 阈值 | 说明 |
|---|---|---|
| 能登录 | 扫码成功 ≥1 次 | 判据同 S4 |
| 数据库 | 有 `db_storage/` 且能解密 ≥1 个库 | 大小不限，如实记录 |
| 消息类型 | 文本/图片/语音/文件/引用/@ 各 ≥3 条 | 由受控第二账号与测试群**人工少量**产生，不刷量 |
| 分片 | 能枚举并监听当前存在的 `message_*.db` | 小号可能只有 `message_0.db` |
| 测量项 | 启动到可收消息、RSS/PSS 分进程、密钥扫描耗时、首扫耗时 | 记录模板见 `docs/04-m0-runbook.md` §2 |

**Tier-A 通过的表述规范**：只能说"小号条件下通过"，**不得**据此声称"大数据量/1C1G 场景通过"。对应结果标记 **⚠️**。

#### Tier-B（老号，后续补充，不阻塞）

| 项 | 为什么必须大数据量 | 待补内容 |
|---|---|---|
| 首扫性能 | 小号库太小，看不出 O(n) 行为 | ≥500 MB 库的首扫耗时/分片数/表数 |
| 多分片轮转 | 小号不产生 `message_1.db` 之后的轮转 | 枚举/监听/去重跨分片 |
| 登录后内存曲线 | 会话数少 | ≥50 会话的 RSS/PSS 曲线 |
| 群成员完整性 | 群少 | 大群 `get_group_member_list` 覆盖度 |

> 结论规则：Mock/Tier-B 未完成的项目，在报告里一律标 **⏸ 尚未验证** 或 **⚠️ 小号条件下通过**，**永不**标 ✅。

### 9.2 M2：`XFile/` 退出标准（D3）

**判定问题**：删除 `XFile/`（75 MB）是否影响 ① 接收文件消息 ② 发送文件消息 ③ 文件元数据（名/大小）解析。

| 用例 | 通过判据 |
|---|---|
| 收 1 KB 文本文件 | 收到 `file` 段，`name/size` 正确，`file://` 可下载 |
| 收 5 MB 压缩包 | 同上，且不 OOM |
| 发 1 KB / 100 MB 文件 | 对端收到，`retcode=0` |
| 群文件系统消息 | `notice.group_upload` 正常 |

**任一失败 → 保留 `XFile/`**（放弃 75 MB 收益），并更新限制清单。

## 10. 仓库结构（阶段三落地）

```
wechat-onebot/
├── cmd/onebot/main.go            # supervisor + 装配
├── internal/
│   ├── supervisor/               # Xvfb/wechat 生命周期、reap、熔断
│   ├── memscan/                  # /proc/<pid>/mem 读取与密钥扫描
│   ├── wcdb/                     # SQLCipher4 页解密 + WAL 解析 + 只读 B-tree
│   ├── shards/                   # 分片枚举 + inotify 全集（§3.3）
│   ├── normalize/                # 行→事件、XML 解析、系统消息解析
│   ├── media/                    # .dat 解密、silk、tmpfs LRU
│   ├── hookclient/               # unix socket 帧协议
│   ├── onebot/                   # 事件/API/WS/HTTP/auth/ratelimit
│   ├── state/                    # 去重、msgid 索引、游标
│   └── config/                   # 配置与校验（YAML）
├── hook/wxhook.c                 # 下行 + QR 兜底（唯一 C 代码）
├── signatures/                   # 版本化签名表（§4.4）
├── docker/{Dockerfile,docker-compose.yml,entrypoint.sh}
├── scripts/{redline-check.sh,ptrace-selftest.sh,sigdiff.sh,siglocate.sh,sigtest.sh,build-static.sh}
├── testdata/                     # 脱敏样本 + CQ 码边界用例
├── docs/{00-stage1-research.md,01-limitations.md,02-stage2-architecture.md}
└── spike/                        # 阶段一实验脚本（保留可复现）
```

## 11. 测试策略（阶段三/四执行）

| 层 | 内容 | 工具 |
|---|---|---|
| 单元 | CQ 码转义（`&#91;`/`&#93;`/`&#44;`/`&amp;`）、段解析、XML、系统消息正则 | `go test` |
| 回放 | 脱敏 DB 页样本 → 断言事件 JSON（回归基线） | `testdata/replay/` |
| 一致性 | 自建 OneBot v11 JSON Schema 校验器（事件/响应/错误码） | `scripts/validate-event.sh` |
| 端到端 | NoneBot2 + v11 适配器：私聊/群/@/引用/图/语/撤回/入群审批 | 手工脚本 + 录屏日志 |
| 72 h | 内存曲线（5 min）、CPU（1 min）、掉线次数、丢消息率（DB 行数 vs 事件数对账） | supervisor 指标导出 |
| 压测 1C1G | 上行：**页回放注入**（不依赖第二个账号）；下行：mock hook 后端；目标 10 msg/s 不 OOM 不丢 | `scripts/bench/` |

> 诚实说明：10 msg/s 的"真实对端压测"需要两个微信号互刷，属于不可控外部依赖 → 采用"上行页回放 + 下行 mock"两段式验证链路吞吐与内存，不假装跑过真实群刷屏。

## 12. 风险登记册

| # | 风险 | 影响 | 缓解 | 触发信号 |
|---|---|---|---|---|
| R1 | S3 失败（T1 定位不了发送函数） | 下行长期依赖 T3，UI 改版即坏 | T3 保底 + T1 长线；文档标注 | M0-S3 超时 |
| R2 | 微信升版改 schema | 上行解析失败 | 版本表 + 校验和告警 + 老版本镜像保留 | `unparsed` 指标飙升 |
| R3 | 风控/封号 | 账号损失 | 限速/抖动/熔断；建议小号；异常自动静默 | 发送失败率 >20% |
| R4 | 注入被运行时检测（S6b） | 下行中断、可能封号 | 72 h 观察；弃注入改 T2 | 24 h 内异常下线 |
| R5 | `ptrace_scope=1` 且非父进程 | 密钥读不到 | supervisor 模型（硬要求） | `no_key` 状态 |
| R6 | `.dat` V2 图片 key 抓不到 | 图片降级 | 抓取重试 + 1404 明确报错 | `img_key_miss` 计数 |
| R7 | 群成员列表不全 | `get_group_member_list` 残缺 | `truncated` 标记 + 限制清单 | 用户报障 |
| R8 | 内存超限（老号） | OOM kill | cgroup 软硬限 + tmpfs 上限 | `memory.high` 事件 |

## 13. 阶段三入口条件（Definition of Ready）

- [x] 决策 D1–D4 落盘
- [x] S6/S7 完成并写入报告
- [x] 分片枚举与 inotify 全集冻结（§3.3）
- [x] 签名表格式与升版 SOP 冻结（§4.4）
- [x] M0 分级判定线与时间盒冻结（§8）
- [ ] **M0 的 S1/S2/S3/S4/S5 实跑**（需要真实账号扫码，须你配合）
- [ ] 你确认本设计

> 阶段三从 M0 起跑；M0 全部通过后按 M1→M6 推进，每个里程碑结束汇报并等确认。
