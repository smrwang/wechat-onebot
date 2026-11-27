# M0 执行手册（小号版 · 可执行 runbook）

> 账号口径已调整：**小号可完成 M0 主线**。老号/大数据量只作为 Tier-B 补充压力测试，**不阻塞** M0 收口，也不阻塞阶段三开发。
> 安全红线：你本人扫码，我不需要也不接受微信密码/验证码；登录态与密钥不入 Git；聊天记录不上传任何第三方；不群发、不高频自动化造数据；不改账号安全机制。
> 判定只有三档：**✅ 已通过** / **⚠️ 小号条件下通过、尚缺老号压力验证** / **⏸ 尚未验证**。

## 0. 前置条件

| 项 | 要求 | 本机现状 |
|---|---|---|
| 微信样本 | 4.0.0.23 deb + 解包（裁剪版） | ✅ `~/wxspike/root/opt/apps/com.tencent.wechat/files` |
| Xvfb | 就地解包版即可，无需系统包 | ✅ `~/wxspike/xvfb/root` |
| 小号 | 能扫码登录，且**至少有一个你控制的第二账号**（S3 要互发） | ⏳ 待你操作 |
| 沙箱 | `bwrap`（等价隔离面，替代容器做无头测试） | ✅ |
| Docker | 容器内复验（M1） | ❌ 未安装，需你装 |
| 工具脚本 | `spike/keydump.py` `wcdb_decrypt.py` `qr_probe.py` `qr_render.js` `shard_probe.py` | ✅ 已写好并自检通过（见 §5） |

## 1. 一轮跑完的顺序（约 15 分钟）

```bash
# 0) 起 Xvfb（关 GLX，省 50 MB）
export LD_LIBRARY_PATH=$HOME/wxspike/xvfb/root/usr/lib/x86_64-linux-gnu
$HOME/wxspike/xvfb/root/usr/bin/Xvfb :99 -screen 0 800x600x24 -nolisten tcp \
    -extension GLX -extension Composite &

# 1) 无头启动微信（bwrap：无 dbus、空 /run /var）
spike/s1_test.sh > ~/wxspike/S1.log 2>&1 &

# 2) 【S4-a】提取二维码 uuid 并本地渲染 ASCII（不截屏、不联网）
python3 spike/qr_probe.py --pid $(pgrep -f 'files/wechat$' | head -1) --ascii --png /tmp/qr.png
#    → 终端出现二维码 + 打印 login URL；用**你的手机**扫

# 3) 【S2】登录后（微信主界面就绪）提取 WCDB 密钥并解密库
python3 spike/keydump.py --pid $(pgrep -f 'files/wechat$' | head -1) --out /tmp/keys.json
python3 spike/wcdb_decrypt.py --dbdir ~/wxspike/home3/.xwechat --keys /tmp/keys.json \
        --out /tmp/wxdb --schema --sample 5

# 4) 【S3】在微信里手发一条文本给你控制的第二账号 → 抓发送函数（需 gdb）
spike/s3_locate.sh

# 5) 【S5】保存登录态目录快照 → 重启微信 → 观察是否要求重新扫码
```

> 每一步的判据、记录模板、失败处置见下文逐节。

## 2. 逐项测试与判据

### S2 · 密钥提取与库解密（小号即可）

| 步骤 | 命令 | 通过判据 |
|---|---|---|
| 2.1 定位数据目录 | `ls ~/wxspike/home3/.xwechat/xwechat_files/` | 出现 `<wxid>/db_storage/` |
| 2.2 扫密钥 | `keydump.py` | 至少命中 `message_*.db`、`contact.db`、`session.db` 的 key；**HMAC 校验通过**（不是猜的） |
| 2.3 解密 | `wcdb_decrypt.py --schema` | 解密后文件头 = `SQLite format 3`；`PRAGMA integrity_check` = `ok` |
| 2.4 表结构 | `--schema` 输出 | 打印出 `Msg_*`、`Name2Id`、`contact`、`session` 等表与列 |
| 2.5 消息记录 | `--sample 5` | 能读出真实行：`talker`、`localId`、`type`、`createTime`、`content` 片段 |

记录表：

| 指标 | 值 |
|---|---|
| 库文件数 / 分片数 | ___ |
| `message_*.db` 总大小 | ___ MB（**小号数据量，如实记录**） |
| 表数量（含 `Msg_*`） | ___ |
| 解密总耗时 | ___ s |
| 密钥扫描耗时 | ___ s |

### S3 · T1 发送函数定位（小号 + 受控第二账号）

1. 用手机/另一账号给小号发一条消息（保证有**收**的记录）；
2. 在小号窗口里**手动**发一条纯文本给第二账号（不脚本化、不群发）；
3. `spike/s3_locate.sh` 在发送瞬间抓调用栈（gdb，逆向期使用，不进镜像）。

| 判据 | 通过线 |
|---|---|
| 候选函数唯一命中 | ✅ |
| 能在不发 UI 操作的情况下调用成功（T1） | ✅；失败则按 §8.2 降级 T3 |
| 签名写入 `signatures/wechat-4.0.0.23-x86_64.json` | `status: verified` |

### S4 · 二维码提取 + 渲染 + 真扫（判据不变，仍 20 次）

**本轮实测修正（重要）**：在二维码界面扫了 359 MB 内存，**没有**任何 `https://login.weixin.qq.com/l/...` 形态的串，
只有静态的 `weixin://resourceid/...` 资源 URI（350 个候选全是这类）。
→ **payload 不是"URL 字符串"形态**，出口 1（内存扫 URL）不能直接用，需要按真实形态校正。

因此 S4 调整为两条并行路径：

| 路径 | 做法 | 状态 |
|---|---|---|
| **S4-P（主）** | 用 `wxhook.so` 拦 `GetLoginQrCodeResp.uuid`（protobuf 字段，类型名已在内存中确认）→ 拿到权威 payload | 依赖注入层，M3 前可先做最小版 |
| S4-S（辅） | 内存启发式：在可写堆里找 base64url 稀有串（已在堆里看到 64 字符候选），**必须用"真扫成功"来反向确认哪个是 payload** | 不确定，需实验 |

| 步骤 | 判据 |
|---|---|
| 4.1 payload 提取 | 20 次重启扫码界面，**命中 ≥18/20**（两条路径任一） |
| 4.2 本地渲染 | `qr_render.js` 出 ASCII + `/tmp/qr.png`；**不联网、不调用第三方** |
| 4.3 **真扫登录 ≥1 次** | 手机扫我们自己渲染的码，登录成功（**这是唯一权威判据**） |
| 4.4 payload 形态记录 | 记录真实形态（URL / 裸 token / base64 / 其它），作为升版基线 |

> 4.3 是硬判据：能提取 payload 不代表渲染的码能被微信认。若 4.3 失败：先换 ECC/版本/掩码，再回退到 S4-P。
> **诚实说明**：本轮已确认"内存里没有 URL 形态"，所以 S4 目前是 ⏸，不假装已解决。

### S5 · 登录态持久化

| 步骤 | 判据 |
|---|---|
| 5.1 备份 `~/.xwechat` 快照 | 记录大小与文件数 |
| 5.2 杀微信进程 → 重起 | 若出现二维码则记 ✅ 需扫码 / ❌ 免扫码（二选一，如实记） |
| 5.3 `docker compose restart`（待 Docker） | 同上 |

### S6 · 多媒体与消息类型（受控账号逐步产生）

**只做人工少量消息，不刷量**。每类 3–5 条即可：

| 类型 | 触发方式 | 判据 |
|---|---|---|
| 文本 | 手发 | `text` 段正确 |
| 图片 | 手发一张 | `.dat` 解密成功 → `image` 段（`file://` 可打开） |
| 语音 | 手发 2–3 秒 | `record` 段（silk 转码或原样） |
| 文件 | 手发一个小文件 | `file` 段（名/大小正确） |
| 引用回复 | 长按引用 | `reply` 段指向正确 `id` |
| @ | 测试群（自己和第二账号） | `at` 段 `qq` 字段正确 |
| 撤回 | 发完 2 分钟内撤回 | `notice.*_recall` |

### S7 · 多分库与去重

| 步骤 | 判据 |
|---|---|
| 7.1 枚举 | `shard_probe.py` 列出所有 `message_*.db` 与 `Msg_*` 表 |
| 7.2 监听 | 在新会话里发消息 → 对应分片 `-wal` 触发（inotify 计数 >0） |
| 7.3 去重 | 同一条消息不产生两个事件（按 `svrId` 校验） |

> 小号通常只有 `message_0.db`（甚至空库）。**分片轮转只有在数据量上来才会发生 → 这一条属于 ⚠️**：能验证"枚举与监听逻辑正确"，不能验证"多分片轮转"。

## 3. 结果归档格式（写进 M0 日志）

| 项 | 结果 | 备注 |
|---|---|---|
| S1 | ✅ | bwrap + Xvfb，173 MB RSS |
| S2 | ✅ / ⚠️ / ⏸ | 小号数据量（<10 MB）只能证明链路通，不代表大数据量性能 |
| S3 | ✅ / ⚠️ | 单条发送验证签名；高频/批量未测（也不该测） |
| S4 | ✅ / ⏸ | 20 次命中率 + 真扫 1 次 |
| S5 | ✅ / ⏸ | 重启免扫码 |
| S6 多媒体 | ✅ / ⚠️ | 每类 3–5 条 |
| S7 分片 | ⚠️ | 小号基本单分片，轮转未触发 |
| 资源 | ⚠️ | 小号内存/库规模如实记录，**不得冒充实机 1C1G 或老号压力数据** |

## 4. Tier-B（老号压力测试，后续补充，不阻塞）

| 项 | 为什么必须老号 | 待补充内容 |
|---|---|---|
| 大数据量首扫性能 | 小号库 <10 MB，看不出 O(n) 行为 | ≥500 MB 库的首扫耗时、分片数、表数 |
| 多分片轮转 | 小号不产生新分片 | `message_1.db` 起的枚举/监听/去重 |
| 登录后内存曲线 | 小号会话少 | ≥50 会话下的 RSS/PSS 曲线 |
| 群成员列表完整性 | 小号群少 | 大群 `get_group_member_list` 覆盖度 |

> 这些**不进 M0 收口条件**；等你有大号时单独跑一次，结果补进本文档"Tier-B 实测"小节。


## 5. 本轮交付的工具与自检结果

| 工具 | 作用 | 自检 |
|---|---|---|
| `spike/sqlcipher4.py` | SQLCipher4 页解密/校验；页布局用「明文 magic + HMAC」双 oracle 现场判定 | — |
| `spike/keydump.py` | 外部进程扫 `x'<96hex>'` → 按 salt 匹配库文件 → HMAC 校验 | ✅ 合成样本 PASS、错误密钥被拒 |
| `spike/wcdb_decrypt.py` | 整库解密 + `integrity_check` + 表结构/样例行 | ✅ 5 页加密库**字节精确往返**、bad_hmac=0 |
| `spike/qr_probe.py` | 内存提取二维码 payload 候选（含去重/打分） | ✅ 已跑真实进程（结论见 S4 修正） |
| `spike/qr_render.js` | 本地渲染 ASCII/PNG（npm `qrcode`，成熟实现，不手搓 ECC） | ✅ 已渲出 62 字符 payload 的 ASCII+PNG |
| `spike/shard_probe.py` | 分片枚举 / `Msg_*` 表 / 行数 / 跨分片 svrId 去重 / inotify 监视路径全集 | ✅ 合成库 PASS（2 库 5 行，去重 0，watch 全集正确） |

> 唯一无法离线自证的一环：**页 1 的 16 字节余量语义**。它在真实微信库上由 `PRAGMA integrity_check` 一句话判定；
> 若失败，工具会打印 `bad_hmac`/完整性结果而不是假装成功，届时按提示切 `--page1-full` 变体再验。
