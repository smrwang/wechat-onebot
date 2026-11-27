# M0 执行日志（阶段三 · 前置 spike）

> 判定线见 [`02-stage2-architecture.md` §8](02-stage2-architecture.md)。
> 时间盒：S1+S2 ≤45 min、S3 ≤45 min、S4/S5 各 ≤15 min，超时即按分级判定处置。
> 本文件按"实际跑了什么"记录，**没跑的不写成已跑**。

## 状态总览

| # | 验证项 | 状态 | 结论 |
|---|---|---|---|
| S1 | 容器内无头到二维码界面（Xvfb + 无 dbus） | ✅ **通过** | bwrap 隔离（无 dbus、空 `/run`/`/var`、独立 pid/ipc/uts/cgroup 命名空间）+ 真 Xvfb `:99`，微信存活、登录流程启动 |
| S2 | 外部进程取 WCDB 密钥 + 解密库 | ⏸ **待账号** | 需登录后才有 `db_storage`；前置条件 S7 已通过 |
| S3 | T1 定位发送函数 | 🟡 **静态准备完成 / 动态待账号** | 工具链就绪（gdb 15/strace/objdump），RTTI 与 protobuf 类名可提取；触发一次真实发送需要登录 |
| S4 | 二维码可提取**且可扫** | ⏸ **待账号**（判据已加码） | 出口 3（`img_path` 落盘 PNG）经实测**大概率不存在**，主路径收敛到出口 1（uuid 内存扫描） |
| S5 | 登录态卷复用免扫码 | ⏸ **待账号** | — |
| S6 | 反注入面静态核查 | ✅ **通过** | 无主动检测面（阶段一报告附录 D） |
| S7 | 外部读 `/proc/<pid>/mem` | ✅ **通过** | 非祖先进程可读 356 MB 可读区（附录 E） |

---

## S1：无头到二维码界面（✅ 通过）

### 方法

宿主无 docker、无 sudo（`sudo` 需交互式认证，拿不到），因此用 `bubblewrap` 造等价隔离面：

```bash
bwrap --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 --ro-bind /bin /bin \
      --ro-bind /etc /etc --ro-bind <wechat-files> /opt \
      --dev-bind /dev /dev --proc /proc \
      --tmpfs /run --tmpfs /tmp --tmpfs /var \
      --ro-bind /tmp/.X11-unix/X99 /tmp/.X11-unix/X99 \
      --bind <HOME> <HOME> \
      --unshare-pid --unshare-ipc --unshare-uts --unshare-cgroup --die-with-parent \
      --setenv HOME <HOME> --setenv QT_QPA_PLATFORM xcb --setenv DISPLAY :99 \
      --setenv LD_LIBRARY_PATH /opt/apps/com.tencent.wechat/files \
      --chdir /opt/apps/com.tencent.wechat/files -- <wechat>
```

关键点：**`/run`、`/tmp`、`/var` 全空、没有任何 dbus socket**，只放行 X socket。

Xvfb 是按需下载 + `dpkg-deb -x` 就地解包运行（`~/wxspike/xvfb/root`），无需 root：

```bash
apt-get download xvfb xserver-common libxcvt0 libpixman-1-0 libxfont2 libunwind8
Xvfb :99 -screen 0 800x600x24 -nolisten tcp -extension GLX -extension Composite
```

### 结果

| 项 | 数值 |
|---|---|
| 微信进程存活 | ✅ 60 s 内稳定 |
| 内存（wechat + crashpad） | **RSS 174 MB / PSS 156 MB** |
| `~/.xwechat/` 生成 | ✅ `config crashinfo lock log net xplugin` |
| **登录流程启动（数据级证据）** | 内存中 `checkloginqrcode` ×8～12、`getloginqrcode` ×6 → 客户端已在轮询扫码结果，即"二维码已显示并等待扫码" |
| Xvfb RSS | **14 MB**（关 GLX/Composite；默认配置为 64 MB） |
| 无 dbus | ✅ 不需要 |

> 为什么用内存扫描而不是截图来证明"到了二维码界面"：这就是本项目的红线在执行层面的体现——**证明界面状态的证据也必须来自数据层**。

### 附带产出（已回写设计文档 §7.1）

`-extension GLX -extension Composite` 让 Xvfb 从 64 MB 降到 14 MB，微信行为无任何变化 → 直接省 50 MB，写进 entrypoint 默认参数。

---

## S7：外部进程读内存（✅ 通过，详见阶段一报告附录 E）

补充本轮确认：

| 项 | 值 |
|---|---|
| `kernel.yama.ptrace_scope` | `0`（本机被人为放宽；**不能假设生产如此**） |
| 本进程 `CapEff` | `0x0`（**无 CAP_SYS_PTRACE**）仍读成功 |
| 读取对象 | 运行中的 `wechat`，可读区 ~356 MB |
| 结论 | 上行去注入化成立；生产靠 supervisor（祖先关系）覆盖 `ptrace_scope=0/1`，`≥2` 按 §2.2 报错退出 |

---

## S3：静态准备（🟡 动态部分待账号）

### 已就绪

| 项 | 状态 |
|---|---|
| 工具链 | `gdb` 15、`strace`、`objdump`、`readelf`、`nm` 均可用（`radare2`/`ghidra` 无） |
| ptrace 权限 | `ptrace_scope=0` + 同 uid → 可直接 attach 调试（**逆向期用，不进镜像**） |
| RTTI / 类型名可提取 | ✅ 二进制保留了 mangled 类型名，`c++filt` 可直接还原，例如 `micromsg::SpeedTestReq`、`ilink::GetLoginQrCodeResp`、`TdiGetLoginQrCodeAsync` |
| protobuf 类名 | ✅ 可见（`login_qrcode.pb.cc` 等源文件名 + `micromsg::*` 类名），说明 pb 生成代码未剥离类型信息 → 可作为定位发送链路的锚点 |

### 下一步（S3 动态，需登录）

1. 登录后触发一次文本发送，`gdb -p <pid>` 在候选区下断点（RTTI 锚点交叉引用 → `.text` 地址）；
2. 用 `strace -f -e trace=write,sendmsg` 先看发送时机对齐的时间窗，缩小 `.text` 搜索范围；
3. 命中后导出 pattern → 写入 `signatures/wechat-4.0.0.23-x86_64.json`（`status: verified`）；
4. **判定**：唯一命中且可无 UI 调用 = 通过；命中 0/N = 按 §8.2 降级 T3 并重估工期。

---

## S4：二维码可提取**且可扫**（⏸ 待账号，判据已加码）

### 本轮实测修正（重要）

在二维码界面停留 12 s，全量扫描磁盘与内存：

| 检查 | 结果 |
|---|---|
| `~/.xwechat/` 下 `*.png` / `*qr*` | ❌ 无 |
| 内存中的 `.png` 路径 | 全部是 Qt 内嵌资源 `:/gui/imgs/...`（头像、文件图标、样式图） |
| 结论 | 日志格式串 `uuid = %_, img_path = %_` 是**跨平台通用分支**，Linux 上二维码并非落盘 PNG → **出口 3 降级/删除**，主路径 = 出口 1（uuid 内存扫描），兜底 = 出口 2（hook `GetLoginQrCodeResp`） |

### 新判据（你加码后的口径）

通过需**同时**满足：

1. 提取命中率 **≥18/20**（反复重启扫码界面 ×20）；
2. 用**我们自己渲染**的二维码**实际扫码登录成功 ≥1 次**——因为"拿到 uuid"不等于"渲染出来的码能被微信认"，payload 形态可能是 `https://login.weixin.qq.com/l/<uuid>` / 裸 uuid / base64 / `wxp://`，必须真扫一次验证；
3. 记录 payload 形态快照，作为升版比对基线（形变即告警）。

### 阻塞点

需要你的手机扫一次码。前 20 次重启我可以自动化，但"扫成功"这一步只能你来做。

---

## 待你配合的两件事

| # | 事项 | 为什么必须你来做 | 影响 |
|---|---|---|---|
| 1 | 提供**多记录老号**在容器/沙箱内登录一次（扫码） | 我没有微信账号，S2/S3-dynamic/S4/S5 全卡在登录态 | 决定 M0 能否收口 |
| 2 | 确认部署机的 `kernel.yama.ptrace_scope` 值（`cat /proc/sys/kernel/yama/ptrace_scope`） | 若是 `≥2`，需按 §2.2 选 A（`cap_add: SYS_PTRACE`）或 B（宿主 `sysctl -w`） | 若 ≥2 且不处置，上行直接不可用 |

> 另外：本机 **未安装 Docker Engine / Compose**（见 §环境检查），M1 的"容器内"验证需要先具备 docker。本轮 bwrap 只是等价隔离面，**不能替代真实容器验证**。
>
> 测试环境说明：本项目**不使用任何远程服务器**。开发、调试、登录、DB 解密、容器化验证全部在用户本地 Ubuntu 电脑上进行（原远程 Debian 机器已废弃，相关引用已从全部文档移除）。

---

## 复现命令

```bash
# Xvfb（无需 root）
apt-get download xvfb xserver-common libxcvt0 libpixman-1-0 libxfont2 libunwind8
for d in *.deb; do dpkg-deb -x "$d" root; done
LD_LIBRARY_PATH=$PWD/root/usr/lib/x86_64-linux-gnu root/usr/bin/Xvfb :99 \
  -screen 0 800x600x24 -nolisten tcp -extension GLX -extension Composite &

# 无头 + 无 dbus 跑微信（脚本见 spike/s1_test.sh）
spike/s1_test.sh &
spike/measure2.sh S1 0 5          # 内存
# 数据级证据：内存里数 checkloginqrcode（脚本见 spike/scan_qr.py）
```

---

# 本地 Ubuntu 环境检查与复跑（2026-11-14，测试环境切换后）

> 背景：原远程 Debian 服务器已废弃，全部测试迁到用户本地 Ubuntu。本节是切换后的第一份实测快照。

## 一、环境检查（只读，未做任何系统修改）

| 项 | 实测值 |
|---|---|
| 发行版 | **Ubuntu 26.04.1 LTS (Resolute Raccoon)** |
| 内核 | `7.0.0-38-generic`，x86_64 |
| 架构 | `x86_64`（本机；arm64 只能交叉编译，无实机） |
| CPU | 8 核 |
| 内存 | 15 GiB（可用 9 GiB），swap 9.5 GiB |
| `kernel.yama.ptrace_scope` | **0** |
| cgroup | **cgroup2fs**（v2 统一层级，`memory.current/peak/events` 全可用） |
| 会话 | Wayland + XWayland（`DISPLAY=:0`） |
| 当前进程 `CapEff` | `0x0`（**无 CAP_SYS_PTRACE**；`CapBnd` 全量） |
| sudo | **需交互式密码** → 本文所有结论都不依赖 sudo |
| 磁盘 | `/` 155 GB 可用 |

### 工具可用性

| 类别 | 已具备 | 缺失（且需要才能继续的已标注） |
|---|---|---|
| 隔离 | `bwrap` `unshare` `nsenter` | `podman` `lxc` |
| 调试/逆向 | `gdb` `strace` `objdump` `readelf` `nm` `python3` `gcc` | `ltrace` `radare2` `ghidra` |
| 容器 | — | **`docker` / `docker compose` 均未安装** ← M1 容器验证的前置 |
| 语言工具链 | `node` `gcc` | **`go` 缺失** ← 阶段三实现（Go 单静态二进制）的前置；`cargo` 缺失 |
| 虚拟化 | `/dev/kvm` 存在 | **`qemu-system-x86_64` / `virt-install` 缺失** ← scope=2/3 独立 VM 验证的前置 |
| X | — | 系统未装 `Xvfb`（已有 `~/wxspike/xvfb/root` 就地解包版可用） |

**未做的事（遵守你的要求）**：没有安装任何系统包、没有改任何 sysctl、没有动 Docker 相关权限、没有连任何远程机器。

## 二、ptrace 权限专项（scope=0，结论不冒充 scope=1）

新增可复用自检脚本：[`scripts/ptrace-selftest.sh`](../scripts/ptrace-selftest.sh)（只读、不改 sysctl）。

```
kernel.yama.ptrace_scope = 0    CapEff = 0x0 (CAP_SYS_PTRACE: no)    内核 7.0.0-38

用例 A：祖先读取子进程（生产模型的真实关系）
  parent -> child  /proc/mem 读: PASS  (16B @0x5ea270f5b000)
  parent -> child  PTRACE_ATTACH: PASS
用例 B：非祖先读取（scope>=1 时应被拒）
  unrelated -> target /proc/mem 读: PASS
  unrelated -> target PTRACE_ATTACH: PASS
```

**判定（按你的口径）**：

- `scope=0` 下 A/B 全 PASS 属预期，**不构成 `scope=1` 通过的证据**；
- 生产验收必须在 `scope=1` 的机器上重跑，通过判据是 **A=PASS 且 B=FAIL**；
- `scope=2/3` 必须用独立 VM 验，本机缺 qemu 且**禁止改宿主 sysctl**（尤其禁止设 3）→ 本轮**未验证**，如实标注。

**顺带挖到一个真实实现坑（已写进设计 §3.1）**：`/proc/<pid>/mem` 的 offset 必须是**合法映射地址**，偏移 0 不在任何映射内 → 必然返回 `EIO`。第一版自检脚本就栽在这里，看起来像"权限不足"，实际是"读错地址"。适配器必须先解析 `maps` 再按段 `pread`，且遇到 `EIO` 应重试而不是判定权限失败——否则会把可用的环境误判成 `no_key`。

## 三、S1 / S7 本地复跑（同一台机器，GLX 关闭的 Xvfb）

| 项 | 本轮实测 |
|---|---|
| S1 结果 | ✅ 通过（bwrap：空 `/run` `/var`、无 dbus；Xvfb `:99`） |
| 内存 | wechat **RSS 173 MB / PSS 155 MB**（2 进程：wechat + crashpad） |
| 启动到进程就绪 | **17 s** |
| Xvfb | 14 MB（`-extension GLX -extension Composite`） |
| S7 结果 | ✅ 通过：外部进程读 wechat，**527 段 / 359 MB 可读** |
| 关键串命中 | `checkloginqrcode` ×10、`sqlcipher` ×1、`PBKDF2` ×2 → 登录轮询与 SQLCipher 均在主程序内存中可见 |

> `sqlcipher`/`PBKDF2` 命中位置说明密钥派生逻辑确实在主程序内（§3.2 的页解密参数有据可依）；`checkloginqrcode` 命中说明登录流程已起。

## 四、被环境阻塞的项（不是跳过验收，是缺前置）

| 项 | 状态 | 缺什么 | 解除条件 |
|---|---|---|---|
| S2 密钥解密 | ⏸ | 登录态（需真实账号扫码） | 你扫码一次 |
| S3 T1 定位 | ⏸ 动态部分 | 同上（要真发一条消息） | 同上 |
| S4 扫码登录 | ⏸ | 同上 + 手机确认 | 同上 |
| S5 免扫码 | ⏸ | 同上（要先登进去） | 同上 |
| M1 Docker 容器验证 | ⏸ | **本机无 Docker Engine/Compose** | 你安装 docker（或授权我用 rootless 方案） |
| 1C/1GB 资源压测 | ⏸ | 同上 | 同上；且报告须标注"cgroup 模拟"，不得冒充实机 |
| 阶段三代码 | ⏸ | **本机无 Go 工具链** | 见下 |

**两个需要你一句话授权的选项（都不改系统配置）**：

1. **Go 工具链**：下载官方 tarball 解包到 `~/go-toolchain`（纯用户目录，不动 `/usr`、不用 sudo）——用于阶段三写适配器；
2. **Docker**：需要 root 安装（`apt install docker.io docker-compose-v2` 或官方源），**这一步必须你来**，我不擅自动权限；装好后我立刻做容器隔离/无头/卷持久化/内存 CPU 限制/重启恢复五项验证。

---

# 账号口径调整后（小号版，2026-11-14）

> 你只能提供小号 → 原"多记录老号"从 M0 硬前置改为 **Tier-B 补充测试**（不阻塞 M0 收口与阶段三开发）。
> 详见 [`04-m0-runbook.md`](04-m0-runbook.md)；设计文档 §9.1 已同步改为两层验收。

## 结果三档（当前）

| 项 | 结果 | 依据 |
|---|---|---|
| S1 无头启动 | ✅ **已通过** | bwrap（无 dbus）+ Xvfb；173 MB RSS / 155 MB PSS |
| S6 反注入面 | ✅ **已通过** | 静态全量扫描，无主动检测面 |
| S7 外部读内存 | ✅ **已通过** | 527 段 / 359 MB；`EIO` 语义已厘清（读错地址 ≠ 没权限） |
| ptrace 权限矩阵 | ⚠️ | scope=0 下 A/B 均 PASS；**不构成 scope=1 结论**；2/3 未验（无 qemu，禁止改宿主） |
| S2 密钥+解密 | ⏸ **尚未验证** | 工具已就绪并自检（见下），缺登录态 |
| S3 T1 定位 | ⏸ **尚未验证** | 静态准备完成，缺"真发一条消息" |
| S4 二维码 | ⏸ **尚未验证**（方案 B 已证伪，转方案 A） | [`05-hook-feasibility.md`](05-hook-feasibility.md) / [`06-xlog-decode-report.md`](06-xlog-decode-report.md) |
| S5 免扫码 | ⏸ **尚未验证** | 依赖 S2/S4 |
| 多媒体/分片/资源 | ⏸ | 依赖登录与数据产生 |

## 二维码三轮实测（把"内存直取"和"libilink 边界拦截"都否掉了）

| 轮次 | 手段 | 结果 |
|---|---|---|
| 1 | 扫盘 + 扫内存找 png | ❌ 不落盘（全是 Qt 内嵌资源） |
| 2 | 扫 359 MB 内存找登录 URL | ❌ 350 候选全是静态 `weixin://resourceid/...` |
| 3 | **LD_PRELOAD 探针 + LD_DEBUG=bindings** | ❌ main 导出 FUNC = 0；登录阶段对 libilink2/network/protobuf 的绑定 **0** 条；`GetContextNoSTL`/`GetLogManagerNoSTL` 调用 **0** 次 → 符号级拦截无着力点 |
| 4 | 连续 10 轮扫描（~20 s）找 `login.weixin.qq.com` | ❌ 0 命中 |

结论与替代路线见 [`05-hook-feasibility.md`](05-hook-feasibility.md)。

| 轮次 | 做法 | 结果 |
|---|---|---|
| 1 | 扫盘 + 扫内存找 `.png` / `img_path` | ❌ 无落盘：二维码图像全是 Qt 内嵌资源 `:/gui/imgs/...` |
| 2 | 扫 359 MB 内存找 `https://login.weixin.qq.com/l/...` | ❌ 350 个候选全是 `weixin://resourceid/...` 静态资源；**登录 payload 不是 URL 形态** |

→ 设计文档 §6.1 已改：**主路径 = 注入层拦 `GetLoginQrCodeResp.uuid`**（与 T3/T1 共用同一个 `.so`），
  内存启发式仅作辅助，判据仍是"真扫成功 ≥1 次"。

## 本轮交付的小号工具链（均已自检）

| 工具 | 自检结果 |
|---|---|
| `sqlcipher4.py` | 布局用「明文 magic + HMAC」双 oracle 现场判定（不靠记忆） |
| `keydump.py` | 合成样本：布局判定 PASS、HMAC PASS、错误密钥被拒 PASS |
| `wcdb_decrypt.py` | 5 页加密库**字节精确往返**、`bad_hmac=0` |
| `qr_probe.py` | 已对真实进程跑通（结论见上） |
| `qr_render.js` | 已渲出 62 字符 payload 的 ASCII + PNG（用 npm `qrcode`，不手搓 ECC） |
| `shard_probe.py` | 合成库：2 库 / 5 行 / 去重 0 / inotify 监视路径全集正确 |

> 遗留的唯一未自证项：**页 1 的 16 字节余量语义**——只能在真实库上用 `PRAGMA integrity_check` 一句话定论；
> 工具会如实打印结果，不会假装成功。

## 待你操作（一次即可解锁 S2/S3/S4/S5）

1. 起 Xvfb + `spike/s1_test.sh` 到二维码界面；
2. （S4 主路径需要 `.so`，可先用辅助路径试）你手机扫码登录小号；
3. 登录后我立刻跑 `keydump.py` + `wcdb_decrypt.py` 出表结构与真实行；
4. 你用另一账号给小号发一条、小号回一条 → 我跑 S3 定位。

---

# 方案 B（xlog 零注入解码）结论：❌（2026-11-14）

| 项 | 结果 |
|---|---|
| 格式判定 | ✅ 完全匹配 Mars 规范（8/8 块 header 73B + tail 0x00 校验通过） |
| 明文部分 | 仅 164 B 的 mmap 标记，**无业务字段** |
| 密文部分 | 4 块共 **71,429 B**，熵 7.97–7.99，非 zlib/zstd，TEA 四组候选密钥均失败 |
| 失败类别 | **加密无法解开（ECDH/TEA，需服务端私钥）**，非格式/非损坏 |
| 旁路验证 | `per_*.xlog` 同样加密；`mm.mmap3` 无任何明文残留（uuid/qrcode/login 全 0 命中） |
| 结论 | 对当前版本 **B 关闭**，按预定转 A |

详见 [`06-xlog-decode-report.md`](06-xlog-decode-report.md)。工具：[`spike/xlog_probe.py`](../spike/xlog_probe.py)。

---

# B2 验证（从进程内存找回 TEA 密钥）结论：❌（2026-11-14）

| 阶段 | 结果 |
|---|---|
| 1 静态确认 | ✅ `LogCrypt` 类存在（RTTI）；TEA 常量 `0x9e3779b9` 命中 5 处；`LogZstdBuffer` 存在；**4/4 个加密块的 64B 字段都是合法 secp256k1 点**（密码学证明它就是 client pubkey） |
| 2 内存定位 | ⚠️ 公钥在内存中命中 3 处（假设成立），但 ±4096 窗口内**没有任何 16B 候选**能解出内容 |
| 3 密钥有效性 | ❌ 解密/解压/日志结构三项全未达成；TEA 实现已用官方 `__TeaEncrypt` 做 3/3 互逆校验（非实现问题） |
| 4 失败原因 | 同一文件有 **3 种不同公钥**（多实例）；命中点更像写缓冲而非对象；上游 Mars **只有加密函数、无解密函数** |
| 结论 | **B2 关闭**，按规则转方案 A |

详见 [`07-b2-report.md`](07-b2-report.md)；工具 [`spike/b2_probe.py`](../spike/b2_probe.py)。

---

# A1（QR 响应处理函数定位）阶段结果：**未定位**（2026-11-14）

| 检查 | 实测结论 |
|---|---|
| 代码归属 | QR 的 pb 类型名（`CheckLoginQrCodeResp`/`TdiCheckLoginQrCodeAsync`/`cgi_check_login_qrcode.cpp`）在 **libilink2.so**；主程序只有 cgi 策略 XML（reqid 232/233/247） |
| 主程序↔libilink2 符号交集 | 只有 `GetContextNoSTL`、`GetLogManagerNoSTL` 两个，且登录阶段调用 **0 次** |
| 静态 xref | 对 `CheckLoginQRCode`/`OnCheckQRCode` 的 20 处引用**全是 `movaps` 常量加载**（SIMD 常量表），不是 handler |
| 重定位表 | 127,463 条 RELATIVE 中**无**数据表引用这些字符串 |
| 运行期 syscall | 长链走 `writev` + `recvfrom`（UDP/QUIC），`sendto/sendmsg` = 0 |
| 动态栈采样 | 空闲期采样主程序帧 = 0；`recvfrom` 断点 45 s 未命中（时序问题） |
| 结论 | **无可信函数地址 → 未装 hook**；下一步 E1（从进程启动下 catch syscall 断点） |

详见 [`08-a1-report.md`](08-a1-report.md)。

---

# A1 阶段 v2：动态调用链打通（2026-11-14）

| 项 | 结果 |
|---|---|
| 方法 | `gdb --args` 从启动跑 + `catch syscall recvfrom`，40 次命中，PIE 基址 0x555555554000 换算 VA |
| fd 分布 | 79(QUIC,14) / 80(8) / 81(主程序 recv 循环,12) / 72(6) |
| 拿到的主程序 VA | fd81: `0x7567b35,0x782e196,0x7828211,0x70ccd93`；fd72: `0x796671f,0x7964891,0x7960eb0,0x7964837,0x757f6b0,0x757df5e,0x757a87a` |
| 反汇编核对 | `0x7567b35` = `recv@plt` 的**返回点**，属带缓冲读取循环（fd 在 r12d） |
| 断点验证 | 5 处下断，10 次命中，参数形态已记录 |
| 未达成 | 尚未确认 QR 响应处理函数；未安装 Hook |

详见 [`09-a1-dynamic-progress.md`](09-a1-dynamic-progress.md)。

---

# A1 v3 + 并行模块启动（2026-11-14）

## A1 实测

| 项 | 结果 |
|---|---|
| 轮询时序 | **严格 1.000 s 周期**：writev(383–386B) → +61 ms → recvfrom(318–321B)，35 s 内 34 对 |
| 协议特征 | 请求/响应帧同构，4 字节前缀 `17 F1 04 01` → **应用层加密**，socket 层无明文 |
| fd 修正 | fd 号（77/79/81/72）是**每次运行的偶然值**，不能当"链路分类" |
| 内存差分 | 3 轮 ×1.05 s：变化页 40–60/轮，跨轮重复串 679 条**全是配置/证书类**，无二维码 payload |
| 帧魔数静态扫描 | `.text` 4 处命中**均为假阳性**（`mov ... disp32` 的位移字节） |

## 并行模块（OneBot 层）已落地并测试

| 模块 | 状态 |
|---|---|
| `internal/onebot/message.go` | 消息段模型 + CQ 码双向编解码 |
| `internal/onebot/types.go` | 事件/响应/错误码（含 1404/1403/1405 约定） |
| `internal/onebot/ws.go` | RFC6455 客户端（握手/掩码/分片/ping-pong，零依赖） |
| 单元测试 | `go test ./internal/onebot/` **ok**；`go vet` **clean** |
| 测试抓到的真 bug | 文本与 CQ 参数必须用**不同转义集**（正文不转义逗号），且 `Split` 需反转义正文 |

工具链：Go 1.22.12 已装在 `~/tools/go`（用户目录，无 root、无系统改动）。

---

# OneBot 协议层落地 + 部署脚手架（2026-11-14）

## 已实测（可复现：`go test ./... -count=1` / `go vet ./...`）

| 模块 | 内容 | 验证 |
|---|---|---|
| `internal/onebot/message.go` | 消息段 + CQ 码双向编解码（正文/参数分离转义） | ✅ 8 用例 |
| `internal/onebot/types.go` | 事件/响应/错误码（1400/1403/1404 + **1405 标注为项目扩展**） | ✅ |
| `internal/onebot/ws.go` | RFC6455 **客户端**（握手/掩码/分片/ping-pong），零依赖 | ✅ 帧级用例 |
| `internal/onebot/http.go` | HTTP API：GET/POST、query/urlencoded/JSON 三形态、Bearer/Token/?access_token 鉴权 | ✅ 用例覆盖四种参数形态 |
| `internal/onebot/actions.go` | 动作路由 + 能力分档（ok / no-ability / todo），未实现一律 1404 不静默 | ✅ 用例 |
| `internal/onebot/wsclient.go` | 反向 WS：`X-Self-ID`/`X-Client-Role`、api/event/universal 三角色、echo 关联、心跳、指数退避重连、非法帧容错 | ✅ **真实 TCP 握手 + 集成测试通过** |
| `cmd/onebot` | 入口：环境变量/flag、`health` 子命令、优雅退出 | ✅ 构建通过 |

## 集成测试实证（mock 服务端，真实握手/真实帧/真实 JSON）

- 握手头校验：`X-Self-ID: 10086`、`X-Client-Role: universal`、`Authorization: Bearer secret` ✅
- action 请求 → 响应 `retcode=0` 且 **echo 正确回传** ✅
- 心跳 `meta_event.heartbeat` 推送 ✅
- 断线 → **1s 退避后重连成功**（mock 收到第二次握手）✅
- 非法 JSON 帧后连接仍可用 ✅

测试期间修掉两个真实缺陷：① 文本/参数转义集混用；② 集成测试里重连断言串行读导致死锁（属测试代码缺陷，已修正并保留注释）。

## 部署脚手架（只写文件，未构建——Docker 未安装，属 H2）

| 文件 | 内容 |
|---|---|
| `docker/Dockerfile` | 三阶段：Go 静态构建 → 微信底包（裁剪依赖）→ 运行时（非 root、healthcheck） |
| `docker/docker-compose.yml` | `deploy.resources.limits.memory: 900m` / `reservations: 700m`、`cpus: "1.0"`、tmpfs、127.0.0.1 端口、no-new-privileges |
| `docker/entrypoint.sh` | 固定顺序 Xvfb → 微信 → 适配器；`WXOB_TOKEN` 缺失即 exit 78；信号转发与优雅退出 |
| `scripts/monitor.sh` | cgroup v2 + 进程树采样（`memory.current/peak/events`、CPU、RSS/PSS），已跑通一行 CSV |

## 未验证（如实记录）

- Dockerfile **未构建**（无 docker）、compose 仅做 YAML 语法校验；
- 微信接入层为 `StubBackend`：所有需要微信数据的调用返回 **1403**，`/health` 显示 `degraded`；
- A1 仍未定位 QR 响应处理函数（未装 Hook）。

---

# A1 v4 + Backend + 协议加固 + Docker 文档（2026-11-14 第四轮）

## A1：接收缓冲区生命周期（实测）

| 观测 | 数据 |
|---|---|
| 帧特征 | 18 帧/12s，**1.0s 周期**，长度 [318,319,320,321]，帧头 `17 F1 04 01` |
| 线程模型 | 栈指纹只有 1 组 → **单线程串行轮询** |
| 缓冲地址 | 同一进程内恒定（固定池），每次运行不同 |
| **消费方式** | 采样线程 200µs 粒度实测：`17f10401 3b6dbe4f…` → **前 8 字节被清零**，逐段消费 |
| 密文存活 | **<30ms**（每帧到达后立刻全量扫可写区，3/3 帧均为 0 副本） |
| 缓冲复用 | 5ms 轮询实测：101ms 内容变化 → 497ms 归零 → 602ms 出现 `NMJKK1760H10`（别的用途） |

**结论**：明文不在接收缓冲区上；解密+解析在下一层、生命周期微秒级 → **外部观察无法拿到 payload，必须 hook 解密/解析函数**。未安装 Hook。

## 方法学修正（三次迭代）

| 方案 | 结果 | 原因 |
|---|---|---|
| gdb `catch syscall` + Python | ❌ | 每停点跑解释器，1s 轮询被拖慢数十倍 |
| gdb 断 `recvfrom@plt` | ❌ 0 条 | PLT 桩 rax≠`-ENOSYS`，入口/出口判据失效 |
| **LD_PRELOAD 只读探针 + 进程内 200µs 采样** | ✅ | 见上表 |

## Backend（微信接入层骨架，与协议层解耦）

| 组件 | 内容 |
|---|---|
| `Source` 接口 | Ready/ReadNew/Login/Friends/Groups/GroupMembers/Sessions |
| `Sender` 接口 | SendText/Recall/CanSendImage/CanSendRecord |
| `Backend` | 实现 `onebot.Backend`；错误映射（ErrNoKey→1403）；Status 分 `db/degraded/none` |
| `Deduper` | svrID 去重（LRU 20k） |
| `Cursor` | WAL salt + localId，salt 变化即作废（防重放） |
| `Normalize` | 6 类消息 + 系统消息 6 种模式，**解析失败保留原文** |
| `MemSource` | 测试/联调数据源（**明确标注非真实微信**） |

## 协议层加固（`-race` 全绿）

| 新增用例 | 结果 |
|---|---|
| HTTP 50 并发 | ✅ 无丢写、无串包 |
| 慢 backend 50ms | ✅ 不阻塞 |
| 5 类异常报文 | ✅ 全部返回预期错误码 |
| 200KB 消息 | ✅ 不崩 |
| 关闭后推送 | ✅ 不 panic |

**修掉 1 个生产代码并发缺陷**：`WSConn` 写操作无锁 → 心跳与响应并发写同一 `bufio.Writer`，`-race` 报 DATA RACE。已加 `wmu` 互斥 + `closed` 标记。

## 部署

新增 `docker/README.md`（一条命令、微信放置、依赖清单、持久化权限、生命周期、**degraded 与死亡的区别**）、`.env.example`、compose 增 `WXOB_BACKEND`。
二进制冒烟实测：`/health` → `{"backend":"stub","ok":false}`；`get_login_info` → **1403**；无 token → **401**。

## 未验证

Docker 构建/容器运行（H2）、真实微信登录与收发（H1）、SQLCipher 真实库解密（H1）、72h 与压测（H1+H2）。

---

# A1 v5（分发链解析成功）+ 协议全覆盖（2026-11-14 第五轮）

## A1：首次拿到**运行期验证**的收包处理函数

| 层 | VA | 依据 |
|---|---|---|
| recv 调用点 | `0x796671a` `call recv@plt` | 反汇编 + 探针 backtrace 返回点 `0x796671f` |
| 槽位 4 目标 | `0x79709b0` | 运行期 `obj=*(r15+0x8c8)` → `vt=*(obj)` → `*(vt+0x20)`；反汇编证实是**转发桩** `mov 0x78(%rdi),%rdi; jmp *0x28(%rax)` |
| **真实处理函数** | **`0x7976260`** | 运行期再追一层 `inner=*(obj+0x78)` → `vt2` → `*(vt2+0x28)`；反汇编证实标准 prologue + 栈保护，签名 `(rdi=this, rsi=0, rdx=len)→eax` |

**Hook 五条前置条件**：① 唯一命中 ✅ ② 指令边界 ✅ ③ 调用上下文 ✅ ④ 调用约定 ✅ ⑤ **trampoline 行为等价 ⚠️ 未验证** → **未安装 Hook**。

## 协议层：35 个 action 全覆盖矩阵（可执行）

| 分类 | 数量 | 说明 |
|---|---|---|
| 已实现 | 23 | send_*/delete_msg/get_msg/登录/好友/群/群成员/群信息/成员信息/credentials/can_send_*/status/version/clean_cache/set_group_card/set_group_leave/set_friend_add_request/set_group_add_request/set_restart(async) |
| 微信无能力（1404） | 12 | send_like / set_group_ban / set_group_special_title / get_cookies / get_csrf_token / get_stranger_info / get_forward_msg / get_image / get_record / set_group_kick / set_group_admin |
| 未知 | 1 | 102 |

新增 `TestActionCoverageMatrix`（35 条断言）作为**能力覆盖率的可执行清单**，改代码必须同步。

## 测试

- 用例总数 **42**；`go test ./... -race` 全绿；`go vet` clean。
- 本轮修复：接口扩展后 fake/stub/backend 三处实现同步（编译期强制，不会漏）。

## 未验证

Docker 构建/容器运行（H2）、真实微信登录与收发（H1）、SQLCipher 真实库解密（H1）、
`0x7976260` 内 cmdid 分派与 QR 分支（A1 剩余）、trampoline 行为等价（A1 剩余）。
