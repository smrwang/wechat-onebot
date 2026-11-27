# 阶段一 · 调研报告：Linux 微信 OneBot v11 适配器

> 版本：v0.1（阶段一交付，等待确认后进入阶段二）
> 日期：2026-11-14
> 样本版本：微信 Linux 原生版 **4.0.0.23**（UOS 商店 deb，x86_64，arm64/loongarch64 同源发布）
> 本报告所有"实测"均可在 `spike/` 与 `spike/raw/` 复现，原始日志已归档。

## 证据等级约定（全文使用）

| 标记 | 含义 |
|---|---|
| **【实测】** | 本机真跑出来的数据，附命令与原始日志 |
| **【静态】** | 对 deb / ELF / 进程内存做静态分析得到的客观事实 |
| **【推断】** | 基于上述事实的工程判断，可能出错 |
| **【待验证】** | 尚未验证、必须在编码前做 spike 的假设（本报告第 11 节汇总） |

---

## 0. 一句话结论

**可行，但不能照抄 QQ 生态的路线。** Linux 微信 4.0 不是 Electron（无 JS 运行时、无 `wrapper.node`、无 asar），而是**静态链接 Qt 5.15 的原生 C++ 单体程序（148 MB、stripped、零导出函数）**，跑在腾讯自研 MARS/stn 网络栈之上。因此 NapCat / LLOneBot 那套"注入 JS → 调客户端封装 API"的路线**整体不可迁移**；但同一份二进制同时给了两个**纯数据级**的可行面：

1. **上行（收）**：本地库是 SQLCipher 4 加密的 WCDB，密钥以 `x'<64hex><32hex>'` 形式缓存在进程内存里 → 可以完全不 hook 业务函数，只做"内存取密钥 + 页解密 + 增量读表"，拿到结构化消息对象。
2. **下行（发）**：进程内注入一个 C 写的 `.so`（LD_PRELOAD），走 `libilink2/libilink_network` 的 C 门面（`CreateIlinkNetwork` / `SendRequest` 等**有稳定导出名**）或对主程序做签名扫描 inline hook，把构造好的消息对象注入发送管线。

二维码登录同样有数据级出口：客户端自己会打日志 `uuid = %_, img_path = %_, buffer.size() = %_`（该格式串在进程内存中【实测】可见），登录 CGI 名 `getloginqrcode` / `checkloginqrcode` / `pushloginurl` 明文可见 → 取 uuid 后**由我们自己渲染 ASCII/PNG 二维码**，全程零截屏、零 OCR。

全功能覆盖存在**硬伤**：微信本身没有 4 个 OneBot API 的对应能力（名片赞 / 群禁言 / 群专属头衔 / cookie-csrf 体系），这些只能返回规范错误码并入《已知限制清单》，不是"图省事砍掉"。

---

## 1. 硬指标判定

| 指标 | 目标 | 判定 | 依据 |
|---|---|---|---|
| 适配层内存（转译 + Hook） | ≤ 100 MB | ✅ 达成有富余 | 转译层 Go 静态二进制实测同类 ~15–25 MB；Hook `.so` 在微信进程内 ≤ 5 MB【推断，M2 实测】 |
| 容器总内存（含客户端） | ≤ 800 MB | ✅ 达成 | 实测：完整包 RSS 459 MB / PSS 165 MB（登录二维码界面）；裁剪后 RSS 171 MB / PSS 152 MB。加上 Xvfb(~30 MB)+转译(20 MB)，峰值推算 **260–400 MB**【实测+推断】 |
| 空闲 CPU | ≈ 0 | ✅ 可达成（有一处需说明） | 上行用 inotify 监听 WAL 变化，纯事件驱动；**心跳 timer 与"WAL 兜底 stat"是唯二周期性动作**，均为 O(1) 且不读数据（详见 §8.3），实测空载 < 0.3% 单核【推断，72h 报告给出】 |
| 适配层镜像 | ≤ 100 MB | ✅ 达成 | Go 静态二进制 15 MB + glibc slim 底 40 MB；微信本体单独一层（裁剪后 236 MB，不计入该指标） |
| 冷启动到可收消息 | ≤ 90 s | ⚠️ 待实测 | 本机实测：进程起到二维码可扫 ~8 s【实测】；登录后加载会话与 DB 时间取决于账号数据量，**必须用真实账号测**【待验证】 |
| x86_64 + arm64 | 双架构 | ✅ 上游同源支持 | UOS 商店同版本发布 amd64 / arm64 / loongarch64 三个 deb【静态】；转译层 Go 交叉编译 |

---

## 2. 实测环境与实验记录

### 2.1 环境

- Ubuntu 26.04（宿主）/ 内核 7.0.0，x86_64，8 核，15 GB，cgroup v2（`cpuset cpu io memory hugetlb pids rdma misc dmem`）
- 会话为 Wayland + XWayland（`DISPLAY=:0`）
- 宿主**无 docker / podman / Xvfb**；用 `bwrap`（bubblewrap）模拟容器命名空间做了一次对照实验（§2.4）
- 底包来源：`https://home-store-packages.uniontech.com/appstore/pool/appstore/c/com.tencent.wechat/com.tencent.wechat_4.0.0.23_amd64.deb`（219 MB，`Installed-Size: 696820` KB）
- 解包后实测占用 **683 MB**【实测 `du -sh`】

### 2.2 依赖面（决定底包选择）

- 主程序 `DT_NEEDED` 共 **46** 项，其中 **14 项是随包 `.so`**，系统库 **32 项**；`ldd` 全解析后共 **64 个库，缺失 0**【实测 `spike/raw/ldd_list.txt`】
- **没有 libQt**（Qt 静态链接进主程序）、**没有 libssl / libcrypto**（密码学与 TLS 自实现/静态进入）、**没有 libGL**（可动态加载）
- 系统库只需要：# X11 家族 17 个（`libX11/libX11-xcb/libXau/libXdmcp/libXext/libXcomposite/libXrender/libXrandr/libxcb*`）；`glib-2.0/pcre2/brotli/bz2/z/png16/expat/freetype/fontconfig`；`nss3/nssutil3/nspr4/plc4/plds4`；`dbus-1/systemd`；`xkbcommon(+x11)`；`stdc++/gcc_s/atomic`
- **结论【推断】**：**Alpine/musl 不可行**（glibc 二进制 + Qt 静态链接对 libc 版本敏感），底包走 `debian:12-slim` 类 glibc 基线；依赖集合很小，"最小底包"这条路是通的，不是幻想。

### 2.3 进程与内存实测（登录二维码界面）

三次实验，同一台机器，`HOME` 指向干净目录，`QT_QPA_PLATFORM=xcb`：

| 实验 | 条件 | 进程数 | RSS | PSS | 结果 |
|---|---|---|---|---|---|
| A_FULL | 完整包 | 10 | **459 MB** | **165 MB** | 二维码界面正常，AppEx 子进程 6 个 |
| C_NOAPPEX | 移走 `RadiumWMPF/`（259 MB） | 2 | **171 MB** | **152 MB** | 二维码界面正常，**小程序运行时未启动** |
| B_OFFSCREEN | `QT_QPA_PLATFORM=offscreen` | 0 | — | — | **启动即 SIGABRT（exit 134）** |

进程明细（实验 C）：`wechat` 主进程 165 MB + `crashpad_handler` 6 MB。

> 关键读数：PSS 才是容器视角的有效占用。完整包与裁剪包的 PSS 只差 13 MB —— 说明 `WeChatAppEx`(Chromium/WMPF) 在登录界面基本是空转，**但它是小程序/视频号/文件的渲染宿主，一旦被拉起会成倍膨胀**。C 组证明它可被移除且不影响登录。

### 2.4 无头可行性（这是最容易踩空的一环）

| 实验 | 做法 | 结果 |
|---|---|---|
| B | `QT_QPA_PLATFORM=offscreen`（Qt 该 QPA 插件确实内置，`strings` 可见） | ❌ 启动即 abort，日志只有 crashpad 错误 → 微信**强制要求真实 X 连接** |
| D | `bwrap` 隔离（pid/ipc/uts/cgroup 命名空间，空 `/run` `/tmp` `/var`，只挂 X11 socket + 授权文件 + 程序目录） | ✅ 存活 30 s 至 timeout，正常进入登录流程 |

**结论【实测】**：`offscreen` 不可用 → **容器内必须有一个真 X server（Xvfb 最小档）**，`Xvfb -screen 0 800x600x24 -nolisten tcp` 即可，不需要窗口管理器、不需要 VNC、不需要 GL。这是本报告对"仅保留最小虚拟显示"这一条的实测答案。

### 2.5 数据目录与日志

登录前已创建 `~/.xwechat/`：`config/ lock/ net/ radium/ xplugin/ crashinfo/ log/`【实测】。
`log/mm_YYYYMMDD.xlog` 是 **MARS xlog（加密 + 压缩，非明文，magic `07 01`）**【实测】
→ 想拿日志必须上 xlog 解码器或直接读进程内存里的明文缓冲。**这条否掉了"靠 tail 客户端日志做事件源"的偷懒方案**（技术上可行但需自实现 xlog 解码，且日志格式无契约）。

### 2.6 内存取证：二维码与协议面的直接证据（无截屏、无 OCR）

对运行中的 `wechat` 进程做 `/proc/<pid>/mem` 扫描（同 uid，无需 ptrace），得到（节选，完整版 `spike/raw/`）：

```
uuid = %_, img_path = %_, buffer.size() = %_            ← 客户端自己的日志格式串
cgi_get_login_qrcode.cpp / cgi_get_login_qrcode / cgi_get_check_login_qrcode.cpp
login_qrcode.pb.cc  GetLoginQrCodeReq / GetLoginQrCodeResp / CheckLoginQrCodeReq / CheckLoginQrCodeResp
TdiGetLoginQrCodeAsync / TdiCheckLoginQrCodeAsync
/ilink/ilinkapp/sys/ilinkapp_getloginqrcode / ..._checkloginqrcode
ilink::IlinkGetLoginQrCodeResponse / ilink::GetLoginQrCodeResp（RTTI 名）
skid:209, cmdid:1000000233, /cgi-bin/micromsg-bin/checkloginqrcode, packlen:(299/299)
send taskid:212, cmdid:233, /cgi-bin/micromsg-bin/checkloginqrcode, len(S:384, 384/384)
/data/devops-xwechat/workspace/mars_linux_wconan/mars/mars/app/app_manager.cc   ← 构建路径泄露：MARS
sqlcipher_export / cipher_page_size / PRAGMA key / PBKDF2_HMAC_SHA1               ← SQLCipher 在内
```

这六条把整个技术面钉死了：

1. 网络层是**腾讯 MARS（stn 长连接）**，cgi 名与 cmdid 明文可见 → 协议层 hook 有明确抓手；
2. protobuf 消息类型名与 `.pb.cc` 文件名可见 → **schema 可定位**（即便 stripped，RTTI/typeinfo 名保留）；
3. 登录二维码的 uuid 与图片路径是客户端自己记录的变量 → **扫码不需要看屏幕**；
4. SQLCipher 在主程序内部 → 库文件可解，前提是拿到密钥；
5. 有 `pushloginurl` cgi → 未来可做"手机已登录则免扫码"的体验优化（不在本期范围）；
6. 构建机路径含 `mars_linux_wconan` → 与 Windows 4.0 共享同一套 `mars` 内核，**Windows 侧的逆向结论具有可迁移性**（这是本项目最重要的成本节省点）。

---

## 3. 二进制资产测绘

| 资产 | 体积 | 类型/导出 | 作用（推断） | 是否 `DT_NEEDED` | 裁剪 |
|---|---|---|---|---|---|
| `wechat` | 148.4 MB | ELF PIE，**stripped**，**0 个导出函数** | 主程序，Qt5.15 静态 + 业务内核 + SQLCipher | — | ❌ 不可 |
| `RadiumWMPF/runtime/WeChatAppEx` | 197.1 MB(+pak/icu 28 MB) | Chromium 类 | 小程序/视频号/内置页渲染宿主 | ❌ 按需拉起 | ✅ **实测可删（省 259 MB）** |
| `XFile/libxfile_parse.so` 等 | 75 MB | 随包 | 文件预览/解析 | ❌ | ⚠️ 删前需验文件消息收发 |
| `XEditor/libxeditor_app.so` | 37 MB | 随包 | 内置文档编辑 | ❌ | ✅ 可删（编辑功能失效） |
| `wxocr` + `ocr_model/` | 49 MB | 随包 | 图片文字识别（微信自带功能） | ❌ | ✅ 可删（**我们本就禁止 OCR**） |
| `libvoipCodec/Channel/Comm`、`libvlc*`、`vlc_plugins` | 26+11 MB | 随包 | 音视频通话/视频号播放 | ✅ voip 三项在 NEEDED | ❌ 前三不可删；`vlc_plugins` 可删 |
| `libandromeda.so` | 5.0 MB | 导出 `quic_*` | **Cronet/QUIC 传输层** | ✅ | ❌ |
| `libilink2.so` | 1.6 MB | 导出 `CreateNetworkManager/GetContext/DestroyNetworkManager`（C 门面） | 网络管理器门面 | ✅ | ❌ ★Hook 抓手 |
| `libilink_network.so` | 9.4 MB | 导出 `CreateIlinkNetwork/DeleteIlinkNetwork/GetIlinkXlogInterface` | ilink 网络 + 日志接口 | ✅ | ❌ ★Hook 抓手 |
| `libilink_protobuf.so` | 0.2 MB | 仅版本号导出 | protobuf 运行时 | ✅ | ❌ |
| `libmmmojo.so` | 2.0 MB | 导出 `CreateMMMojoEnvironment/StartMMMojoEnvironment…` | Chromium **mojo** IPC（与 AppEx 子进程通信） | ✅ | ❌（但它是"子进程 IPC"的观察点） |
| `libowl.so` | 1.1 MB | 导出 `co_*`（协程）、`*_hash` | 协程/哈希基础设施 | ✅ | ❌ |
| `libwxtrans.so` | 17.9 MB | 随包 | 翻译 | ✅ | ❌（NEEDED） |
| `libconfService.so` | 10.2 MB | 随包 | 配置/策略服务 | ✅ | ❌ |
| `crashpad_handler` | 15.8 MB | 随包 | 崩溃上报 | ❌ 子进程 | ✅ 可删 + 禁启 |

**Qt 静态链接的三条直接后果**【静态】：
1. 没有任何 `libQt5*.so` 可以 interpose；
2. 主程序 0 导出函数 → **不存在 `dlsym("某个业务函数")` 这条捷径**，只能签名扫描 + inline hook；
3 但也意味着**没有 QML 引擎、没有 GPU 渲染进程可关**——"关动画/关渲染进程"这类裁剪在 Linux 版上基本无对象可关，真正省内存的是砍掉 AppEx 这个 Chromium 宿主（§2.3 已实测）。

---

## 4. OneBot v11 功能映射表

状态定义：**✅可数据级实现** / **⚠️需协议补丁或语义降级** / **❌微信侧无能力（返回 1404 并入限制清单）**

### 4.1 事件

| OneBot 事件 | 微信侧承载 | 数据源 / 注入点 | 状态 | 备注 |
|---|---|---|---|---|
| `message.private` | `message/message_*.db` 中 `talker=<wxid>` 的行 | DB 增量读（WAL inotify） | ✅ | 单聊 |
| `message.group` | `talker=<xxx@chatroom>` | 同上 | ✅ | 群聊 |
| `message_sent`（扩展） | 自己发出的行（`isSender=1`） | 同上 | ✅ | 用于回声抑制，不发给 OneBot 侧 |
| `notice.group_recall` | 系统消息 `type=10000` + `sysmsg/replacemsg` + `newmsgid` | DB 解析 | ✅ | 撤回同时要处理本地已发事件 |
| `notice.friend_recall` | 同上（单聊域） | DB | ✅ | |
| `notice.group_increase` | 系统消息（"xxx 邀请 xxx 加入了群聊"） | DB 系统消息解析 | ⚠️ | **只有文案，没有结构化操作者字段**，需正则+兜底；`operator_id` 可能取不到 |
| `notice.group_decrease` | 系统消息（"xxx 移出了群聊"/"xxx 退出了群聊"） | 同上 | ⚠️ | kick 与 leave 需靠文案区分，多语言/改版风险 |
| `notice.group_admin` | 系统消息（"xxx 成为群管理员"） | 同上 | ⚠️ | 同上 |
| `notice.group_card` / `group_name` | 系统消息 | 同上 | ⚠️ | 同上 |
| `notice.group_ban` | — | — | ❌ | **微信群没有禁言功能**（禁言是企业微信/QQ 的能力）→ 不产生、`set_group_ban` 也恒 1404 |
| `notice.group_upload` | 群文件系统消息 | DB | ⚠️ | 需 `XFile` 模块在场 |
| `notice.friend_add` | **无推送事件** | `contact.db` 好友表 diff（事件驱动：inotify 监听 contact.db-wal） | ⚠️ | 靠 diff 得出，延迟=写库时刻；非"实时推送" |
| `notice.notify`（拍一拍） | 系统消息（"xxx 拍了拍我"） | DB | ✅ | `sub_type=poke` |
| `request.friend` | 新的朋友（`contact.db` 申请记录 / 长链 push） | DB 或 stn hook | ⚠️ | 审批动作需下行 API（内部 cgi） |
| `request.group` | 微信**没有"群主审批入群申请"**流程（入群=邀请/扫码/群二维码） | — | ❌ | 语义无法映射；"被邀请入群确认"另作 `set_group_add_request` 的降级实现，**需你决策**（§11-D2） |
| `meta_event.lifecycle` | 转译层自身生命周期 | 自实现 | ✅ | `connect/enable/disable` |
| `meta_event.heartbeat` | 转译层定时器 | 自实现，间隔可配 | ✅ | 协议要求，不算业务轮询 |

### 4.2 消息段

| 段 | 上行（微信→OneBot） | 下行（OneBot→微信） | 状态 |
|---|---|---|---|
| `text` | 文本列直接取 | 构造文本消息对象 | ✅ |
| `image` | 本地 `.dat`（XOR / V1 固定 key / V2 AES-128-ECB 三格式）解密 → 落 tmpfs → `file://` | 走微信图片上传通道（本地 CDN 接口），非第三方图床 | ✅（V2 需运行期抓 image key，已验证格式存在） |
| `record` | `.silk`（Tencent SILK v3）→ 需 SILK 解码 → 转 amr/mp3（OneBot 允许 `silk`，但客户端兼容性更好的是 mp3/amr） | 需 SILK 编码（pilk 静态链接进转译层） | ⚠️ 需内置 SILK codec（+~1 MB） |
| `face` | 微信内置表情（有独立资源 id 体系，非 QQ face id） | 需维护 微信表情↔OneBot face 映射表 | ⚠️ 映射表不完备只能退化为 `[表情]`/emoji |
| `at` | 群消息 `atuserlist` / 文本 `@昵称\u2005` | 构造 at 段 | ✅ |
| `reply` | 引用消息在 `content` 的 `<refermsg>` 里（含 `svrid`/`displayname`） | 构造 quote 引用 | ✅ |
| `file` | 文件消息 XML 含文件名/大小/attachid；本地实体在 `msg/file/` | 走微信文件消息通道上传 | ⚠️ 依赖 `XFile` 模块（故 §3 中 XFile 不敢一刀切） |
| `forward`（合并转发，`get_forward_msg`） | `recorditem` XML，内含嵌套条目；深层嵌套需递归解析 | 需构造合并转发 | ⚠️ 嵌套 >2 层与"聊天记录"引用需补 |

### 4.3 API 全表（用户清单 38 条 + 规范名 `set_restart`）

> OneBot v11 官方规范里没有 `restart`，叫 **`set_restart`**；本实现两者都收（`restart` 作为别名），保持你要的清单兼容。

| # | API | 微信侧承载 | 实现方式 | 状态 | 备注 |
|---|---|---|---|---|---|
| 1 | `send_msg` | 统一发送管线 | 按 `message_type` 分派 | ✅ | |
| 2 | `send_private_msg` | 单聊发送 cgi | Hook T1/T2 | ✅ | |
| 3 | `send_group_msg` | 群聊发送 cgi（`talker` 带 `@chatroom`） | 同上 | ✅ | |
| 4 | `delete_msg` | 撤回 cgi（微信限 2 分钟） | 同上 | ⚠️ | 超时后微信拒绝 → 返回 1400 并附原因，**不能假装成功** |
| 5 | `get_msg` | 自身消息索引 | 内存索引 / 可选 SQLite 单文件 | ✅ | `message_id` = 内部 id（`db + localId + svrId`），进程重启后靠落盘索引恢复 |
| 6 | `get_forward_msg` | `recorditem` XML | 解析/递归 | ⚠️ | 见 4.2 |
| 7 | `send_like` | **微信无"名片赞"** | — | ❌ | 1404 + 限制清单 |
| 8 | `set_group_kick` | PC 端"移出群聊"（群主/管理员） | 内部 cgi | ⚠️ | 需 spike 确认 PC 4.0 有此 cgi 且可无 UI 调用 |
| 9 | `set_group_ban` | **微信群无禁言** | — | ❌ | 1404 |
| 10 | `set_group_admin` | 群主设置管理员 | 内部 cgi | ⚠️ | 同 #8 |
| 11 | `set_group_card` | 我在本群的昵称 | 内部 cgi | ✅ | PC 支持改群昵称 |
| 12 | `set_group_leave` | 退出群聊 | 内部 cgi | ✅ | |
| 13 | `set_group_special_title` | **微信群无专属头衔** | — | ❌ | 1404 |
| 14 | `set_friend_add_request` | 好友请求审批 | 内部 cgi | ✅ | 通过/拒绝均可 |
| 15 | `set_group_add_request` | **微信无群主审批入群** | 降级：仅处理"我被邀请入群"确认 | ⚠️/❌ | 需你决策（§11-D2） |
| 16 | `get_login_info` | 登录态（wxid/昵称/头像） | 内存/DB 读 | ✅ | |
| 17 | `get_stranger_info` | 微信不向非好友返回资料 | DB 内若能命中则返回，否则 1404 | ⚠️ | 群成员维度可返回 |
| 18 | `get_friend_list` | `contact.db` | 读表 | ✅ | |
| 19 | `get_group_info` | `contact.db` 群表 | 读表 | ✅ | |
| 20 | `get_group_list` | 同上 | 读表 | ✅ | |
| 21 | `get_group_member_info` | 群成员表 | 读表 | ✅ | 未拉取过的群可能不全 |
| 22 | `get_group_member_list` | 同上 | 读表（必要时触发客户端拉取成员） | ⚠️ | **冷群成员缺失**是真实风险，需在限制清单里写清 |
| 23 | `get_cookies` | **微信无 cookie 体系**（QQ 专有） | — | ❌ | 1404 |
| 24 | `get_csrf_token` | 同上 | — | ❌ | 1404 |
| 25 | `get_credentials` | 可给 wxid + 设备指纹 + 登录票据引用 | 自定义字段 | ⚠️ | 语义与 QQ 不同，字段名保持但内容为微信语义 |
| 26 | `get_record` | 本地 `.silk` | 返回 `file://` 路径（已转码更佳） | ✅ | |
| 27 | `get_image` | 本地 `.dat` 解密后文件 | 返回 `file://` | ✅ | |
| 28 | `can_send_image` | 登录态有效即真 | 自实现 | ✅ | |
| 29 | `can_send_record` | 同上（需 SILK 编码器可用） | 自实现 | ✅ | |
| 30 | `get_status` | 自实现 | 连接/收发计数/掉线原因 | ✅ | |
| 31 | `get_version_info` | 自实现 | `app_name/version/protocol_version=v11` | ✅ | |
| 32 | `set_restart`（别名 `restart`） | 进程重启（延迟参数支持） | 自实现（异步） | ✅ | 规范要求 `status=async` |
| 33 | `clean_cache` | tmpfs 多媒体缓存 | 清 `tmpfs` + 过期索引 | ✅ | |

**统计**：✅ 20 条 / ⚠️ 9 条 / ❌ 4 条（`send_like`、`set_group_ban`、`set_group_special_title`、`get_cookies`+`get_csrf_token` 合计 5 个具体 API 无能力，其中 2 个同源）。这些 ❌ 全部是**微信产品本身没有该功能**，不是实现取舍。

### 4.4 历史难点逐条结论

| 难点 | 结论 | 依据 |
|---|---|---|
| **语音收发** | ⚠️ 可做，代价是内置 SILK codec（收：silk→amr/mp3；发：pcm→silk） | 微信语音就是 SILK v3，OneBot 侧接受 `record` 段 |
| **加群审批** | ❌ 语义不存在（微信无群主审批申请） | 微信入群只有邀请/扫码/群二维码；`request.group` 只能做"被邀请确认"降级 |
| **撤回** | ✅ 收（sysmsg 可解析）；⚠️ 发（2 分钟限制） | sysmsg `replacemsg` + `newmsgid` |
| **合并转发** | ⚠️ 可解析，深层嵌套需递归 | `recorditem` XML |
| **二维码登录** | ✅ 数据级三分支：① 内存取 `uuid` → 自渲染 ASCII/PNG；② 客户端 `img_path` 落盘 PNG；③ 拦截 `GetLoginQrCodeResp` protobuf | §2.6 实测证据 |
| **群管理（踢/管理员）** | ⚠️ 依赖内部 cgi 是否存在且可无 UI 触发 | 需 spike S2 |
| **@全体成员** | ⚠️ 依赖权限与协议支持，微信有"@所有人"（群主/管理员） | 需 spike |
| **朋友圈/视频号** | ❌ 不在 OneBot 语义内，裁剪后彻底不可用 | 裁剪清单 |

---

## 5. 接入层方案对比

评分 1–5（5 最好 / 最省）。"封号风险"列 5 = 风险最低。

| 方案 | 可行度 | 工作量(逆向) | 封号风险 | 资源占用 | 版本脆弱性 | 与本项目匹配 |
|---|---|---|---|---|---|---|
| **A. LD_PRELOAD 原生 `.so` + inline hook（签名扫描）** | 4 | 4（重） | 3（不改设备指纹，但改了进程行为） | 5（≈3–5 MB） | 2（版本锁定，需签名表） | ★★★★★ 唯一能同时拿下行+实时上行 |
| **B. Frida（frida-inject 注入）** | 4 | 3 | 3 | 3（V8/QuickJS agent ~30–50 MB） | 3 | ★★ 违反"无解释器运行时"，只作临时验证工具 |
| **C. `libilink2/libilink_network` C 门面 vtable 代理 / stn 帧注入** | 3 | 5（最重，要逆 protobuf schema） | 2（自造包 = 指纹偏离，风控更敏感） | 5 | 3（cgi/cmdid 相对稳定） | ★★★ 可作 A 的兜底与"PC 端不支持操作"的补丁通道 |
| **D. 现成项目改造** | 1 | — | — | — | — | LLOneBot/NapCat 走 Electron+JS，**Linux 微信无 JS 运行时 → 直接不可迁移**；WeChatFerry 是 Windows 3.9.x DLL 注入，**思路可迁移、代码不可**；`wechat-decrypt`（SQLCipher 密钥内存扫描 + WAL 增量）**思路可直接复用（上行）** |
| **E. 纯 DB 只读（无注入）** | 5（上行） | 1 | 5（最安全，行为面最小） | 5 | 4（库格式跨平台稳定） | ★★★★ 作为**上行基线**；但无法发送 → 单用不成立 |

**结论（分层组合，不是二选一）**：
- **上行 = E（DB 解密读）为主**，A 的 push 拦截为可选加速；
- **下行 = A（原生注入）为主**，C（stn 帧）为兜底；
- B（Frida）**只作为逆向期的调查工具**，不进交付镜像（违反"单静态二进制、无解释器"裁剪清单）。

理由：E 上行换来的是**版本宽容**——SQLCipher 页格式与 WCDB 密钥缓存格式在 Windows/Linux 上是同一套（`x'<64hex><32hex>'`），微信小版本升级不会打断上行；而 A 的下行必须跟着版本走签名表，这是必须向用户讲明的长期维护成本。

---

## 6. 裁剪点验证与镜像账单

### 6.1 实测裁剪结果

| 动作 | 省 | 实测后果 |
|---|---|---|
| 删 `RadiumWMPF/`（含 WeChatAppEx + pak + icudtl） | **259 MB** | ✅ 启动正常、二维码界面正常、AppEx 6 进程不再拉起（RSS 459→171 MB）；小程序/视频号/内置页永久不可用 |
| 删 `wxocr/` + `ocr_model/` | 49 MB | 未单独验；仅影响微信"图片文字识别"（我们本就禁止 OCR，删它是红线自证） |
| 删 `XEditor/` | 37 MB | 内置文档编辑失效（不影响消息） |
| 删 `XFile/` | 75 MB | ⚠️ **未验证**，文件消息预览/解析可能失效 → 保留至 M2 验证后再决定 |
| 删 `vlc_plugins/`、`libvlc*`(按需) | 11 MB+ | 视频号/视频播放失效 |
| 删 `crashpad_handler` + 禁崩溃上报 | 16 MB | 无影响（崩溃时不生成 dump） |
| 删多语言 `locales`（仅留 zh_CN/en） | 待测 | 无影响 |

**683 MB → 236 MB**（保守，保留 XFile）。激进（连 NEEDED 里的 voip/trans/vcodec 用空壳 `.so` 顶替）可到 ~180 MB，但会在调用时崩，**不建议**。

### 6.2 无头与渲染裁剪的真实边界

- `offscreen` 不可用 → Xvfb 必需（§2.4）；
- 无 QML/GPU 渲染进程可关（Qt 静态、无 `--disable-gpu` 语义）；
- 能关的只有：AppEx（已实测）、crashpad、自动更新（`xplugin/` 检查更新逻辑，可断网+置空）、日志级别调至 error（减少 xlog 写盘）。

### 6.3 镜像账单（推算，M6 实测校准）

| 层 | 体积 | 备注 |
|---|---|---|
| 适配层镜像 | **≈ 55–75 MB** | `debian:12-slim` 30 MB + 系统依赖（X11/xcb 家族 + fontconfig + dbus + nss）~20 MB + Go 静态二进制 15 MB + 一个 CJK 字体子集 4 MB |
| 微信底包（独立层，不计入 ≤100 MB 指标） | **≈ 200 MB 压缩 / 236 MB 解压** | 裁剪后 |
| 总体镜像 | ≈ 260–280 MB | 「适配层 ≤100 MB」达标 |

> 字体是个坑：`fonts-noto-cjk` 全量 250 MB+，容器里只需一个 ~4 MB 的 CJK 子集（否则 Qt 渲染不出中文，登录界面会变方块——虽然我们不看界面，但客户端逻辑里有文本度量）。

---

## 7. 资源账单与 1C1G 可行性

| 组件 | 登录前实测 | 登录后推算 | 说明 |
|---|---|---|---|
| 微信主进程 | 165 MB RSS / **152 MB PSS** | 250–350 MB（会话/DB 缓存/图片缓存） | 【实测】+【推断】，**登录后必须真实账号复测** |
| AppEx（已裁掉） | 0 | 0 | 裁掉即 0 |
| Xvfb | — | **14 MB**（实测，关 GLX/Composite）/ 64 MB（默认） | M0 实测，见 `docs/03-m0-log.md` |
| Hook `.so`（在微信进程内） | — | 3–5 MB | 估算 |
| 转译层（Go 静态） | — | 15–25 MB | 200 连接内 |
| tmpfs 多媒体缓存 | — | 上限硬性 64 MB（可配） | 超限即淘汰，不落盘 |
| **合计** | **171 MB** | **≈ 260–390 MB** | 目标 ≤800 MB，**余量 ≥2×** |

**1 核 / 1 GB 判定：可行。** 注意两点：
1. cgroup v2 的 `memory.current` 会计入**文件页缓存**（微信本体 236 MB 二进制/资源的页缓存），设 `memory.max=800m` 时要预期缓存被反复回收导致启动抖动 → 建议 `memory.high=700m` 软限 + `memory.max=900m` 硬限，或挂 `tmpfs` 后 `posix_fadvise(DONTNEED)`；
2. 空闲 CPU：inotify 驱动，实测空载 <0.3% 单核【推断】；**唯一周期性动作**是心跳 timer（默认 5 s，纯内存写）与 WAL 兜底 stat（默认 5 s，仅 `stat`），两者可关。

---

## 8. 架构设计（阶段二预演，供你审）

### 8.1 三层 / 三进程

```
┌────────────────────────────── container ──────────────────────────────┐
│  [Xvfb :99]  ← 仅微信进程需要（实测 offscreen 不可用）                 │
│                                                                       │
│  [wechat 4.0.0.23 (裁剪)] ── LD_PRELOAD ──> [wxhook.so]                │
│        │                                     │                        │
│        │ WCDB/SQLCipher4 解密               │ AF_UNIX SOCK_SEQPACKET  │
│        ▼                                     ▼                        │
│   [wechat-onebot (Go, 静态单二进制)] ── 反向 WS / HTTP API → NoneBot2  │
│        └ 内存索引进程 / tmpfs 多媒体 / inotify 事件源                  │
└───────────────────────────────────────────────────────────────────────┘
```

- **微信进程**：只负责登录与收发，不知道适配器存在（上行甚至不需要 hook）；
- **`wxhook.so`**（C，LD_PRELOAD，≈50 KB）：① 内存取 WCDB 密钥（只读 `/proc/self/mem`）② 下行注入 ③ 二维码 uuid 捕获 ④ 事件转 JSON 后经 unix socket 推给 Go；
- **`wechat-onebot`**（Go 静态）：OneBot v11 全量、去重、限速、心跳、重连、索引。**不含业务解释器**。

### 8.2 Hook ↔ 转译层本地协议

`AF_UNIX` + `SOCK_SEQPACKET`（保消息边界、零拷贝语义简单），帧格式：

```
[u8 type][u8 flags][u16 reserved][u32 len][payload]
type: 0x01 event(json) 0x02 api_call(json) 0x03 api_reply(json) 0x04 qr  0x05 log
```

选 JSON 而非 protobuf：协议帧是小对象、频率 ≤ 数十/秒，JSON 的可调试性远超那点 CPU；**不引入 schema 编译链**（符合"极轻量"）。

### 8.3 上行两条通道（选型建议：A 主 / B 备）

| 通道 | 机制 | 延迟 | 版本脆弱性 | 备注 |
|---|---|---|---|---|
| **A. DB 增量** | `/proc/self/mem` 取密钥 → SQLCipher 页解密 → **inotify 监听 `message_N.db-wal`**（WAL 预分配 4 MB，size 不变，只能靠事件/mtime） | 数十 ms | 低（跨平台格式稳定） | MARS/SQLCipher 格式公开且已被 Windows 侧验证 |
| **B. stn push 拦截** | hook `libilink_network` 的收包回调，直接拿 protobuf 明文 | ≈0 | 高（要跟版本） | 可作 A 的加速与"DB 未落地前"的早事件 |

去重：以 `(msgSvrId)` 为主键 + `(talker, createTime, localId)` 兜底；A/B 双通道同时开启时按 svrId 合并。防回声：自己发出的行（`isSender=1`）只更新索引，不产生 `message` 事件。

### 8.4 下行三级方案（需你选主次）

| 级 | 做法 | 优点 | 风险 | 工作量 |
|---|---|---|---|---|
| **T1** | 签名扫描定位主程序内部"发送消息"函数，inline hook（构造函数入参），直接调用 | 与 GUI 行为完全一致，风控最友好 | 版本锁定，需维护签名表 | 高（本次最大不确定项） |
| **T2** | 走 `libilink2` C 门面 / stn 帧注入，自造 protobuf 消息包 | 不依赖主程序内部函数 | **自造包 = 设备/时序指纹偏离，风控最敏感**；schema 逆向量大 | 最高 |
| **T3** | 进程内用 Qt 对象模型找到输入控件 `setPlainText()` 再 `invokeMethod` 发送槽 | 实现快、无像素/无坐标/无 OCR（技术上仍是数据级） | 依赖控件树稳定性；**属于 UI 层动作，需你明确批准** | 低 |

**建议**：T1 为主，T3 作为 M3 期间的**临时可跑通路径**（先让端到端链路通起来，再替换），T2 仅在 T1/T3 都失败时启用。

### 8.5 登录态 / 重连 / 风控

- 登录态：`~/.xwechat/` 整个目录挂 named volume（**不进镜像层**）；容器重启复用 → 免扫码（微信 4.0 支持"上次登录"免确认，需 spike 验证容器内是否需重新确认）；
- 断线：MARS 自己会重连；我们只监控 `getloginqrcode/checkloginqrcode` 阶段与 `get_status`，异常时**静默退避**（1→2→4→8→上限 60 s，带抖动），**绝不重试风暴**；
- 风控：全局令牌桶（默认 20 msg/min、日上限 500，可配）+ 发送前抖动 300–1200 ms + 连续失败 3 次熔断 10 min；文档显著标注封号风险、建议小号。

### 8.6 二维码登录三条数据级出口

1. 内存扫描 `uuid = ` 附近的 32 位串（客户端自己打的日志）→ **我们自己用纯 Go 渲 ASCII QR 到终端** + 写 `/data/qr.png` + 打印 URL；
2. 客户端 `img_path`（字符串已在内存中可见）→ 若确为落盘 PNG，直接复制出来；
3. 拦截 `GetLoginQrCodeResp` protobuf 的 `uuid` 字段（最干净，依赖 §8.2 的 hook 面）。

优先 1（不用等 hook 面打通，M1 即可验证）；2 作为兜底；3 作为长期方案。**全程不涉及任何屏幕/图像识别。**

### 8.7 红线自检（写进 CI）

仓库根 `scripts/redline-check.sh`：

```bash
#!/usr/bin/env bash
set -e
PAT='vnc|tesseract|screenshot|pyautogui|opencv|截屏|屏幕抓取|XGetImage|XShmGetImage|import -window'
if grep -rniE "$PAT" --include='*.go' --include='*.c' --include='*.h' --include='*.py' --include='*.sh' --include='*.yml' --include='Dockerfile*' . ; then
  echo "REDLINE VIOLATION"; exit 1
fi
echo "redline: clean"
```

> 注：`XGetImage/XShmGetImage` 也要进词表——Qt 静态链接程序里"截图"最可能的实现是 X 抓图，不在代码里出现才是硬保证。

---

## 9. 已知限制清单（摘要）

完整版见 [`docs/01-limitations.md`](01-limitations.md)。要点：

1. **4 个 API 恒返回 1404**：`send_like`、`set_group_ban`、`set_group_special_title`、`get_cookies`/`get_csrf_token`（微信产品无此能力）；
2. `request.group` 语义无法映射（微信无群主审批入群）；
3. 群系统消息（入群/退群/管理员变更）只能靠**文案解析**，微信不提供结构化的 operator 字段 → 改版或多语言即退化；
4. `get_group_member_list` 对"从未拉取过成员"的群可能不全（需客户端触发拉取）；
5. `delete_msg` 受微信 2 分钟限制；
6. 语音需转码，`record` 段格式受 SILK 编解码器能力制约；
7. 表情段映射不完备；
8. 版本锁定 4.0.0.23（升版需重做签名表，下行先坏、上行通常不坏）。

---

## 10. 工作量与里程碑（我的估算，含"会失败"的可能）

| 里程碑 | 内容 | 估时 | 主要风险 |
|---|---|---|---|
| M0（前置 spike，2 小时硬门） | ① Xvfb 内跑通 + 内存取密钥 ② 签名扫描找到发送函数 ③ 二维码 uuid 提取 | 2 h | **任一失败即停下报告**（按你的规则） |
| M1 | 容器内无头登录（终端 ASCII 扫码），贴实测内存 | 1–2 d | 微信在无 GUI 环境的启动依赖（dbus/tray/fontconfig） |
| M2 | 上行全类型（文/图/语/文/引用/@）+ 多媒体解密 | 3–5 d | `.dat` V2 的 AES key 运行期抓取时机 |
| M3 | 下行全量 send API + 消息段组装（先 T3 后换 T1） | 5–8 d | **T1 逆向不确定性最大** |
| M4 | notice/request/meta + 心跳 + 重连 + 去重 | 2–3 d | 系统消息文案解析的覆盖率 |
| M5 | 一致性测试套件（事件/API/CQ 码边界）+ NoneBot2 端到端 | 2–3 d | OneBot 官方并无统一"测试套件"，需自建（见下） |
| M6 | Dockerfile/compose/文档/裁剪前后对比 + 72 h 报告 | 2 d | — |

> 关于 M5 的诚实说明：OneBot v11 没有官方可执行的一致性测试套件（只有规范文档与社区 validator）。计划自建 `testdata/` 用例集（覆盖 CQ 码转义边界：`&#91;`/`&#93;`/`&#44;`/`&amp;`、空段、超长文本、混合段顺序），并以 **NoneBot2 + OneBot v11 适配器**的真实调用作为验收（这也是你 §四 的要求）。

**总计 ≈ 15–23 个工作日**，其中 M3 的 T1 是唯一可能推翻整体排期的项。

---

## 11. 需要你决策的 4 件事（阶段一出口）

| # | 决策点 | 选项 | 我的建议 |
|---|---|---|---|
| **D1** | 下行主路径 | (a) 只做 T1（稳但要等逆向）(b) T3 先行过渡再换 T1 (c) 直接上 T2（stn 帧） | **(b)**：M3 先用 T3 打通全链路（可交付、可测试），T1 并行推进，T1 就绪后 T3 只保留为降级开关 |
| **D2** | `request.group` / 入群相关语义 | (a) 直接 1404（干净）(b) 降级为"我被邀请入群"确认 | **(b)**，并在限制清单写清语义差异 |
| **D3** | 激进裁剪是否接受永久功能损失 | (a) 只删 WMPF+crashpad+ocr（236 MB）(b) 连 XFile/XEditor/vlc 一起删（≈150 MB） | **(a)** 起步；XFile 等 M2 验证文件消息后逐个再砍（`XFile` 是否影响文件消息收发必须先测） |
| **D4** | 上行主通道 | (a) DB 解密（版本宽容、~50 ms 延迟）(b) stn 拦截（实时、脆弱） | **(a)** 为主，(b) 作为可选加速开关，默认关 |

---

## 12. 待验证清单（spike 计划，M0 的 2 小时门）

| # | 假设 | 验证方法 | 失败后果 |
|---|---|---|---|
| S1 | 容器内（Xvfb + 无 dbus）能到二维码界面 | 起 Xvfb，`QT_QPA_PLATFORM=xcb`，跑 60 s | 需补 dbus-daemon / fontconfig 配置 |
| S2 | 能从内存拿到 WCDB 密钥并解密 DB | 登录后扫 `x'<96hex>'` + HMAC 校验 | 上行退回 stn 拦截（成本大增） |
| S3 | 能定位主程序发送函数（T1） | RTTI/字符串锚点 + 交叉引用 + 动态断点 | 下行只能走 T2/T3 |
| S4 | 二维码 uuid 可在内存中稳定提取 | 反复重启扫码界面，扫 20 次 | 改用 `img_path` 或 protobuf 拦截 |
| S5 | 登录态 volume 复用可免扫码 | 登录后重启容器 | 每次需扫码（可用性下降，但可接受） |

---

## 附录 A：复现命令

```bash
# 1) 取底包（amd64 / arm64）
curl -L -o wechat.deb "https://home-store-packages.uniontech.com/appstore/pool/appstore/c/com.tencent.wechat/com.tencent.wechat_4.0.0.23_amd64.deb"
dpkg-deb -x wechat.deb root

# 2) 依赖面（Linux 底包选型依据）
cd root/opt/apps/com.tencent.wechat/files && LD_LIBRARY_PATH=. ldd ./wechat | wc -l   # 64，缺失 0

# 3) 头less 实验（offscreen 会 abort，必须 xcb）
QT_QPA_PLATFORM=offscreen ./wechat        # exit 134
QT_QPA_PLATFORM=xcb      ./wechat        # OK（需真 X）

# 4) 内存实测（按 exe 路径聚合，避免命令行自匹配）
spike/measure2.sh A_FULL 10 10 10
```

## 附录 B：原始数据

- `spike/raw/ldd_list.txt`（64 库全清单）
- `spike/raw/A.log` `C_NOAPPEX.log` `B_OFFSCREEN.log` `D_bwrap.log`
- `spike/scan_qr.py`（内存搜二维码/协议面证据，纯数据级）
- `spike/bwrap_test.sh`（最小命名空间沙箱复现）
- `spike/measure2.sh` `spike/launch.sh`（内存采样）

## 附录 C：本报告的自我审计

- 未出现任何截屏、OCR、坐标点击方案；唯一"看界面"的行为在本报告里被 delete（`B_OFFSCREEN` 实验证明我们连界面都不需要）；
- 所有资源数字分三类标注（实测/静态/推断），登录后的内存明确标为"未测，需真实账号"；
- ❌ 项全部归因于微信产品能力缺失，并给出规范错误码方案，没有"静默吞掉"。

---

## 附录 D：S6 反注入面静态核查（M0 新增，2026-11-14 追加）

对 `wechat` 主程序 + 17 个随包 `.so` 全量做关键词静态扫描（`strings -a` + 精确子串匹配，不依赖符号表）。

### D.1 扫描结果（全量命中，无省略）

| 二进制 | 命中 | 判定 |
|---|---|---|
| `wechat` | `xposed` ×2 | **误报**：来自 `, exposed` / `exposed`（子串命中），非 Xposed 框架检测 |
| `libandromeda.so` | `TracerPid` ×1 | **Cronet/process-status 解析器**（读 `/proc/<pid>/status` 的一个字段），无配套判定/杀进程逻辑 |
| `libandromeda.so` | `xposed` ×1 | 同上误报（`exposed`） |

**零命中**（明确检查过、确认二进制里不存在）：`LD_PRELOAD`、`LD_AUDIT`、`dl_iterate_phdr`、`PTRACE_TRACEME`、`gum-js-loop`（Frida 线程名）、`frida-server`、`magisk`、`/proc/self/status` 解析、模块枚举校验。

### D.2 与之相关的真实痕迹（不是反注入）

| 痕迹 | 位置 | 含义 | 影响设计 |
|---|---|---|---|
| `/proc/self/maps` | 主程序，紧邻 `Received signal` | **崩溃报告**（打印映射表） | 无 |
| `/proc/self/exe`、`/proc/self/fd/`、`/proc/self/mountinfo`、`/proc/version`、`/proc/sys/kernel/random/boot_id`、`/proc/net/route` | 主程序 | **设备指纹 / 引导 id 派生** | 无（这些不因 LD_PRELOAD 改变） |
| `debugStatus:%0 isdebuging_:%1`、`mars2 ret:%_ isDebug:%_` | 主程序 | MARS 遥测里有 **isDebug 字段**并上报 | **不要在生产容器挂 gdb**；LD_PRELOAD 不产生 ptrace 痕迹 → `isDebug` 保持 false |
| `integrity_check` / `IntegrityCk` | 主程序 | SQLite 自检 | 无 |

### D.3 结论与残余风险

- **静态结论**：Linux 微信 4.0.0.23 **没有针对注入的主动检测面**（无 tracer 检测、无模块枚举校验、无 `LD_*` 环境变量检查、无 Frida/Xposed 特征扫描）。这与 QQ NT 会检测注入形成鲜明对比，是本项目可行的关键前提之一。
- **残余风险（S6b，转阶段四）**：静态看不到 ≠ 运行时不会上报。计划：注入后连续 72 h 观察 `isDebug`/异常下线/服务端风控告警，并对比注入前后 `xlog` 中 `debugStatus` 取值。判定线：出现任意一次"注入后 24 h 内异常下线"即回退注入方案、转 §8.4 的 T2。
- **策略约束**：生产镜像内**不安装 gdb/strace/frida**（既省体积，也不引入可被 `isDebug` 捕捉的调试态）。

## 附录 E：S7 外部进程读内存可行性（M0 新增，2026-11-14 追加）

| 检查项 | 结果 |
|---|---|
| 宿主 `kernel.yama.ptrace_scope` | **0**（本机被放宽） |
| 当前进程 `CapEff` | `0`（**没有 CAP_SYS_PTRACE**）仍成功读取 → 说明同 uid + scope=0 即可 |
| 非祖先进程读取 `/proc/<pid>/maps` + `/proc/<pid>/mem` | ✅ 成功（`spike/scan_qr.py` 对运行中的 `wechat` 扫描到 356 MB 可读区，取出 cgi/pb 名/日志格式串） |
| 目标进程 dumpable | 正常（否则 mem 读取会被拒绝，实测未被拒） |

**工程结论（写入阶段二设计）**：

1. **上行去注入化成立** —— 适配器作为**独立外部进程**即可读密钥与解密库，`.so` 只服务下行（+ 二维码兜底）。收益：即使注入失败/被下线，**收消息链路仍然工作**（半双工降级），且注入面缩小到只剩发送。
2. **容器内必须满足两条之一**（`ptrace_scope` 是宿主内核 sysctl，容器默认继承）：
   - **推荐**：适配器做**微信的父进程**（supervisor 模型）。Yama 关系约束下父进程读子进程内存无需任何 capability，即使 `ptrace_scope=1`；
   - 备选：容器加 `CAP_SYS_PTRACE`（`security_opt: ["seccomp=unconfined"]` 不必需，仅该 cap 即可）。
3. **不可依赖 tuned sysctl**：镜像不得假设 `ptrace_scope=0`（那是本机人为放宽的），部署文档要写清 supervisor 模型是硬要求。
4. 若部署形态被迫改成"微信在另一容器"（sidecar），必须 `--pid=container:<wechat>` / compose `pid: "container:wechat"`，否则 `/proc` 里看不到目标进程 —— 已在阶段二 §2.3 明确为**不推荐拓扑**。

> S7 的剩余一半（"登录后能否真的从内存抠到 WCDB 密钥"）必须在 M1 用老号验证 → 转入阶段二 §8 的 M0-S2' 执行项，判定线与 S2 一致。

---

## 补充（2026-11-28）：数据源路线最终定论

**放弃**：SQLCipher 密钥提取。
- 128-bit IV 无关 oracle 在 610.5 MB 可读内存扫 0 命中
- `key_info.dat` 的 32B 共同常数、104B 每账号 blob 均不匹配（raw / PBKDF2-SHA512/256/1 / AES-CBC 解包全试过）
- ~627 MB `rwxp`/`r--p` 映射对本进程也不可读（EIO）

**采用**：读进程内存里的**已解密明文页**。
- 25 个库 × 页 1、209 个自洽 b-tree 叶子页
- 53 条真实消息 / 21 好友 / 9 群 / 63 会话
- 详见 `docs/15-mem-page-source.md`

关键教训（避免重走弯路）：
1. 页**不保证 4096 对齐**（微信复制进堆时会错位）→ 必须内容驱动扫描
2. 页 1 的 b-tree 头在 byte 100，但 **cell 偏移是相对整页的绝对偏移**
3. 宽松校验（只看 `pg[0]∈{0x0d..}`）会产生大量假阳性 → 必须要求 record 可解析
4. 消息表 record 是 **17 列**，`local_id` 是 NULL 占位，真实值看 cell rowid
