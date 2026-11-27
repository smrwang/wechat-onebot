# wechat-onebot

Linux 微信 ↔ OneBot v11 适配器（容器化 · 单账号 · 数据级接入 · 无图像管线）

> **当前状态：阶段三 M0 进行中（小号口径）。S1/S6/S7 已通过；S2/S3/S4/S5 卡在"需要一次扫码登录"。**
> 账号口径已调整：**小号即可收口 M0**，老号/大数据量降为 Tier-B 补充测试，不阻塞开发。
> 仓库现在只有文档与实验脚本，**还没有可运行的适配器代码**。

## 阶段进度

| 阶段 | 内容 | 状态 |
|---|---|---|
| 一 | 调研：功能映射表 / 接入层选型 / 裁剪验证 / 资源实测 | ✅ **已批准** → [`docs/00-stage1-research.md`](docs/00-stage1-research.md) |
| 二 | 架构设计：进程模型 / 上行去注入化 / 分片+inotify 全集 / 签名表版本化 / M0 分级判定 | ✅ **已批准** → [`docs/02-stage2-architecture.md`](docs/02-stage2-architecture.md) |
| 三 | 实现：**OneBot 协议层可用**（HTTP + 反向 WS + 动作路由，41 用例 race 全绿）；微信接入层骨架完成（Source/Sender/Backend/去重/游标），真实 DB/Hook 待 H1 |（S1 ✅ / S6 ✅ / S7 ✅ / S2·S3·S4·S5 ⏸ 待账号）→ M1…M6 | 🟡 → [`docs/03-m0-log.md`](docs/03-m0-log.md) |
| 四 | 验证（红线核查 / NoneBot2 端到端 / 72 h / 1 GB 压测） | ⏳ |

## 开发/测试环境（本机 Ubuntu，**无远程依赖**）

本项目**不使用任何远程服务器**：开发、调试、登录、DB 解密、容器化验证全部在用户本机完成。原远程 Debian 机器已废弃，相关引用已从全部文档删除。

| 项 | 实测 |
|---|---|
| 系统 | **Ubuntu 26.04.1 LTS**（Resolute），内核 `7.0.0-38-generic`，x86_64 |
| 硬件 | 8 核 / 15 GiB / 155 GB 可用 |
| cgroup | **v2 统一层级**（`memory.current/peak/events` 可用） |
| `kernel.yama.ptrace_scope` | **0**（详见下方"部署前必查"，scope=0 不等于 scope=1 已验证） |
| 会话 | Wayland + XWayland（`DISPLAY=:0`） |
| 已具备 | `bwrap` `unshare` `gdb` `strace` `objdump` `readelf` `nm` `python3` `gcc` `node` |
| **缺失（阻塞项）** | **`docker` / `docker compose`（M1 容器验证）**、**`go` 工具链（阶段三实现）**、`qemu`（scope=2/3 VM 验证）、系统级 `Xvfb`（已有就地解包版可代用） |
| sudo | 需交互密码 → 所有验证流程**都不依赖 sudo** |

> 详细快照与 ptrace 专项记录见 [`docs/03-m0-log.md`](docs/03-m0-log.md)。

## Ubuntu 本地部署指南（目标形态）

**适用**：Ubuntu 22.04 / 24.04 / 26.04（x86_64；arm64 同一套 Dockerfile 交叉构建，但本项目仅在 x86_64 实机验证）。

### 1. 系统依赖

```bash
# 仅用户态工具，不装图形桌面、不装 VNC
sudo apt update
sudo apt install -y docker.io docker-compose-v2    # 容器运行时（必须由你本人执行）
# 校验
docker --version && docker compose version
stat -fc %T /sys/fs/cgroup        # 期望 cgroup2fs
cat /proc/sys/kernel/yama/ptrace_scope   # 期望 0 或 1；≥2 见下方
```

> 镜像内部自带 Xvfb 与全部 X/xcb 依赖（`debian:12-slim` 基线），**宿主机不需要装 Xvfb、不需要桌面、不需要 VNC**。

### 2. 启动

```bash
git clone <repo> wechat-onebot && cd wechat-onebot
cp config.example.yaml config.yaml      # 填 access_token（必填）、限速、反向 WS 地址
docker compose -f docker/docker-compose.yml up -d --build
docker compose logs -f                  # 首次启动：终端会打印 ASCII 二维码 + /data/qr.png + 登录 URL
```

### 3. 扫码与登录态

- 二维码三种数据级出口：① 终端 ASCII（纯 Go 渲染）② `/data/qr.png` ③ 登录 URL；
- 登录态落在 `./data`（挂载卷），**不进镜像层、不进 Git**；
- 重启容器复用 `./data` → 免扫码（S5 验证项）。

### 4. 资源要求

| 项 | 最低 | 建议 |
|---|---|---|
| CPU | 1 核 | 1 核（纯事件驱动，空闲 ≈0） |
| 内存 | 900 MB 硬限（目标 ≤800 MB） | 1 GB |
| 磁盘 | 2 GB（镜像 ~280 MB + 登录态与消息缓存） | 5 GB |
| 端口 | 5700（HTTP API，仅 127.0.0.1） | 同左 |

### 5. 反代/框架对接

NoneBot2 等框架以**反向 WebSocket 连出**到本服务（`ws://127.0.0.1:5700/onebot/v11/ws`，带 `access_token`）；HTTP API 同样只监听回环，**默认不对外暴露**。

## M0 实测摘要

| 项 | 结果 |
|---|---|
| S1 无头到二维码界面 | ✅ **通过**：bwrap（无 dbus、空 `/run`/`/var`、独立命名空间）+ 真 Xvfb，微信存活，内存中 `checkloginqrcode`×10 证明登录轮询已启动；启动到进程就绪 **17 s** |
| 内存 | wechat **RSS 173 MB / PSS 155 MB**（本地复跑）；Xvfb **14 MB**（`-extension GLX -extension Composite`，默认配置 64 MB → **省 50 MB**） |
| S7 外部读内存 | ✅ 外部进程可读 wechat **527 段 / 359 MB**（本机 `CapEff=0`、无 CAP_SYS_PTRACE）→ 上行去注入化成立 |
| S4 修正 | 二维码**不落盘**（无 png，全是 Qt 内嵌资源）→ 出口收敛为「uuid 内存扫描」为主、「hook `GetLoginQrCodeResp`」兜底 |

## ⚠️ 部署前必查：`kernel.yama.ptrace_scope`

supervisor 豁免只覆盖 `ptrace_scope` **0 或 1**：

```bash
cat /proc/sys/kernel/yama/ptrace_scope
```

- `0/1` → 正常（适配器是微信父进程即可读内存）
- `≥2` → 适配器启动即报错退出（exit 78），两条出路：
 - **A**：compose 加 `cap_add: ["SYS_PTRACE"]`
 - **B**：宿主 root `sysctl -w kernel.yama.ptrace_scope=1`，容器继承后重启
- 绝不允许静默降级（除非显式 `--allow-degraded`，此时上行标 `no_key`、healthcheck 报错）

## 已落盘的 4 项决策

| # | 决策 | 采用 |
|---|---|---|
| D1 | 下行主路径 | T3（Qt 对象模型）过渡 → T1（签名扫描）为目标，T3 保留降级开关（`downlink.mode=auto`） |
| D2 | `request.group` | 降级为"我被邀请入群"确认，语义差异写入限制清单 |
| D3 | 裁剪 | 删 WMPF/crashpad/OCR；**`XFile/` 去留 = M2 显式退出标准** |
| D4 | 上行主通道 | DB 解密为主；stn 拦截实现但 `upstream.stn_enabled=false` |

## M0 新增核查（已完成）

- **S6 反注入面**：主程序 + 17 个 `.so` 全量静态扫描 → **无主动检测面**（无 `TracerPid` 校验、无模块枚举、无 `LD_*` 检查、无 Frida/Xposed 特征）；仅有 MARS 遥测的 `isDebug` 字段 → 生产镜像不装 gdb/strace。见调研报告附录 D。
- **S7 外部读内存**：非祖先进程读 `/proc/<pid>/maps|mem` 实测成功（356 MB 可读区）→ **上行去注入化成立**，`.so` 只服务下行 + QR 兜底。见附录 E。

## 一句话技术结论

微信 Linux 版 **4.0.0.23 是静态链接 Qt 5.15 的原生 C++ 程序**（148 MB、stripped、零导出函数），**不是 Electron**——所以 NapCat / LLOneBot 那套"注入 JS 调客户端 API"的路线不适用。可行路线是：

- **上行（收）**：SQLCipher 4 本地库解密（密钥从进程内存取），inotify 驱动增量读 → 结构化消息对象
- **下行（发）**：进程内 `LD_PRELOAD` 原生 `.so` 注入发送管线（`libilink2` C 门面 / 签名扫描 inline hook）
- **扫码登录**：内存取登录 `uuid` → 自己渲染 ASCII/PNG 二维码，**零截屏零 OCR**

## 实测资源（登录二维码界面，x86_64，Ubuntu 26.04 宿主）

| 组合 | 进程数 | RSS | PSS |
|---|---|---|---|
| 完整底包 | 10 | 459 MB | 165 MB |
| 删除 `RadiumWMPF/`（小程序运行时，-259 MB） | 2 | **171 MB** | **152 MB** |

裁剪后底包 683 MB → 236 MB；适配层镜像目标 ≈ 60–75 MB。1 核 1 GB 判定：**可行，余量 ≥2×**。

## 本地验证状态（M0，2026-11-14）

| 项 | 状态 |
|---|---|
| S1 无头启动（bwrap + Xvfb） | ✅ 通过 |
| S6 反注入面静态核查 | ✅ 通过 |
| S7 外部进程读内存 | ✅ 通过（另含 ptrace 专项：祖先/非祖先用例） |
| S2 密钥+解密 / S3 T1 / S4 二维码 / S5 免扫码 | ⏸ **缺一次扫码登录**（工具已就绪并自检，见 `docs/04-m0-runbook.md`） |
| 二维码方案 | ⚠️ B（xlog 解码）**证伪**、B2（内存找 tea_key_）**也关闭**：公钥可定位但密钥邻域不可得 → 转 **路线 A 内联 hook**，见 `docs/05` / `docs/06` / `docs/07` |
| Docker 容器五项验证（隔离/无头/二维码/卷持久化/内存CPU限制/重启恢复） | ⏸ **本机未装 Docker** |
| 1C/1GB 资源压测 | ⏸ 依赖 Docker；且报告须标注"cgroup 模拟≠实机" |

## 目录

```
docs/00-stage1-research.md   阶段一调研（含全量功能映射表、附录 D/E）
docs/01-limitations.md       已知限制清单
docs/02-stage2-architecture.md  阶段二架构设计（v1.1，四条修订已并入）
docs/03-m0-log.md            M0 执行日志（含本地环境快照与 ptrace 专项）
docs/04-m0-runbook.md        M0 小号版执行手册（逐项判据 + 三档结果规范）
docs/05-hook-feasibility.md  Hook 可行性验证（符号/调用路径/替代路线，S4 前置）
docs/06-xlog-decode-report.md  方案 B 结论：❌ 正文 ECDH/TEA 加密，缺服务端私钥
docs/07-b2-report.md         B2 结论：❌ 公钥可定位，但 tea_key_ 邻域不可得 → 转方案 A
docs/08-a1-report.md         A1 阶段报告：未定位到可信函数（搜索空间已收敛到 writev/recvfrom）
docs/09-a1-dynamic-progress.md  A1 v2：动态调用链打通，拿到首批可信主程序 VA
docs/10-a1-v3-report.md      A1 v3：轮询时序/协议特征实测 + 策略调整
docs/11-a1-v4-buffer-lifecycle.md  A1 v4：接收缓冲区生命周期实测（明文不在缓冲上）
docs/12-test-report.md       测试报告（42 用例 / race 全绿 / 修复清单）
docs/13-a1-v5-dispatch-chain.md  A1 v5：收包分发链运行期解析成功（真实处理函数 VA 0x7976260）
docs/14-handover.md          交接文档：当前状态 / 卡点 / 人工事项 / 精确下一步
scripts/redline-check.sh     红线检查（CI 阻塞项）
scripts/monitor.sh           cgroup v2 资源采样（memory.current/peak/events + RSS/PSS）
docker/{Dockerfile,docker-compose.yml,entrypoint.sh}   容器化脚手架（未构建，需 H2）
scripts/ptrace-selftest.sh   ptrace 权限专项自检（只读，不改 sysctl）
spike/                       验证工具（keydump / wcdb_decrypt / qr_probe / qr_render / shard_probe …）
spike/raw/                   原始日志与依赖清单
```

## 明确不做（裁剪清单）

内置 Web 管理面板 / 插件系统 / 多账号 / 正向 WebSocket / Webhook / VNC / Xvfb 之外的完整桌面 / 解释器运行时（适配层为单静态二进制）。

## ⚠️ 风险声明

第三方客户端改造，不符合微信官方使用条款，**账号有被封风险，请用小号**。内置发送限速（20 msg/min、日上限 500）、发送抖动与失败熔断；接口异常静默退避，不做重试风暴。

## 红线自检

```bash
scripts/redline-check.sh     # 代码/配置里出现任何图像管线依赖即失败
```

