# 交接文档：当前状态 / 剩余工作 / 精确下一步

> 生成时间：2026-11-14 · 目标驱动模式阶段性收口
> 原则：**已完成的说完成，没完成的写清楚卡在哪**。

## 一、总体状态

| 交付项 | 状态 | 说明 |
|---|---|---|
| 调研报告 | ✅ 完成 | `docs/00-stage1-research.md`（含全量功能映射表） |
| 架构设计 | ✅ 完成 | `docs/02-stage2-architecture.md`（v1.1） |
| 已知限制清单 | ✅ 完成 | `docs/01-limitations.md` |
| OneBot v11 协议层 | ✅ 可用 | HTTP API + 反向 WS + 35 action 覆盖矩阵，42 用例 race 全绿 |
| 微信接入层骨架 | ✅ 完成（未接真实数据） | Source/Sender/Backend/去重/游标/规范化 |
| Dockerfile / Compose | ✅ 文件完成，**未构建** | 缺 Docker（H2） |
| 真实登录 / 收发 / 多媒体 | ⏸ 未验证 | 缺 H1（扫码） |
| 资源 / 稳定性测试 | ⏸ 未验证 | 缺 H1+H2 |
| A1 二维码 payload | 🟡 部分 | 见下节 |

## 二、A1 已确证的事实（都有实测证据）

1. 二维码轮询：**1.0s 周期、318–321 字节、帧头 `17 F1 04 01`**（strace 实测，34 个配对）
2. 接收缓冲区：**固定池地址**，被消费方**逐 8 字节清零**；密文 **<30ms** 消失（200µs 采样实测）
3. 收包调用链（运行期解析，非猜地址）：
   - `recv@plt` 返回点 `0x796671f`
   - `obj = *(r15+0x8c8)` → `vtable[4]` = **转发桩 `0x79709b0`**
   - 桩内 `inner = *(obj+0x78)` → `vtable2[5]` = **`0x7976260`**（真实函数，标准 prologue + 栈保护）
   - 三次独立运行 VA 恒定，差值 `0x58b0` 一致
4. 关键修正：`gate608 = *(r15+0x608)` 实测为 **0**，走 `je 0x7967c30` 惰性初始化分支后再回到 `0x7966730` 调用 → 之前"Hook 零调用"的解释在此，**不是 hook 装错了**

## 三、A1 未完成的部分（卡点明确）

**目标**：拿到 `getloginqrcode` 响应里的 uuid/payload。

**已实现但未验证通过**：`hook/inlinehook.h`（内联 Hook 工具）+ `hook/selftest_hook.c`（自测）。

自测当前结果：**FAIL（stack smashing）**。已定位并修复的三个真实缺陷：
1. rel32 跳转跨 >2GB 会截断 → 改 `movabs+jmp *rax`（12 字节）
2. 只偷固定字节会切断指令 → 加最小指令长度解码，按**整条指令**搬运
3. trampoline 缺 `endbr64` → CET/IBT 下间接跳转失败

**剩余未解决**：trampoline 执行后 `target` 的栈保护校验失败（`__stack_chk_fail`），
说明 rsp 与未 hook 时相差 8 字节。下一步应：
- 在 `hooked` 入口用 `mov %rsp,%rXX` 记录并比对 trampoline 入口的 rsp；
- 或改用"压栈保存全部 caller-saved + `sub $8,%rsp` 对齐"的标准 detour 模板。

> 这条不解决，就不能安全地取 payload —— 按规则**不安装、不取数据**。

## 四、需要人工完成的事（阻塞项）

| # | 事项 | 阻塞什么 | 怎么配合 |
|---|---|---|---|
| **H1** | 微信小号扫码一次 | S2 密钥/解密、S3 发送函数、S4 真扫、S5 免扫码、真实收发、多媒体 | 我把二维码渲成 ASCII/PNG 给你，你扫 |
| **H2** | 安装 Docker（需 root） | 容器构建、隔离验证、1C/1GB 压测、Compose 交付 | `sudo apt install docker.io docker-compose-v2` |
| H3 | 部署机 `cat /proc/sys/kernel/yama/ptrace_scope` | ≥2 时需 `cap_add: SYS_PTRACE` | 一条命令 |

## 五、拿到 H1 后能立刻推进的事（按顺序）

1. **S2**：`spike/keydump.py` + `wcdb_decrypt.py` 已自检通过（合成库字节精确往返）→ 直接对真实库跑
2. **S3**：登录后真发一条消息，用探针 + gdb 定位发送函数
3. **S4**：A1 解决后取 uuid → `qr_render.js` 渲染 → 真扫 → 20 次命中率统计
4. **S5**：备份 `~/.xwechat` → 重启 → 观察是否免扫码

## 六、拿到 H2 后能立刻推进的事

1. `docker compose -f docker/docker-compose.yml up -d --build`（需先放 `docker/wechat-root/`）
2. 六项验证：隔离 / 无头 / 二维码输出 / 卷持久化 / 内存 CPU 限制 / 重启恢复
3. `scripts/monitor.sh` 采样 72h + 1C/1GB 压测（报告须标注"cgroup 模拟"）

## 七、当前可独立验证的部分（不需要人工）

```bash
export PATH=$HOME/tools/go/bin:$PATH
go vet ./... && go test ./... -race -count=1     # 42 用例全绿
./scripts/redline-check.sh                        # 红线 clean
go build -o /tmp/wxob ./cmd/onebot && WXOB_TOKEN=t /tmp/wxob   # 协议层可跑
curl -H "Authorization: Bearer t" 127.0.0.1:5700/get_login_info  # → 1403（stub 如实返回）
```

## 八、诚实声明

- 协议层是**真实可用**的（不是 demo），但**微信接入层未接通**，所有微信数据类 API 返回 1403；
- 没有完成"真实登录/收发/多媒体/持久化/容器/资源/稳定性"这 7 项最终验收；
- 因此**项目尚未完成**，不能宣布交付。

---

# 交接补充（2026-11-28 02:15）

## 本轮完成

1. **数据源从 0 到 1 打通**（`internal/wechat/memsource.go`）
   - 新增 `MemPageSource`：读微信进程内存中的解密后 SQLite 页
   - 新增 `DetectLogin()`：从 `xwechat_files/<wxid>_<hex>/` 推断登录账号
   - 实测：53 消息 / 21 好友 / 9 群 / 63 会话 / 登录 `bot测试`

2. **发送能力如实化**（`internal/wechat/sender_mojo.go`）
   - `MMojoSender` 骨架 + `mojoTransport` 接口，`Attach()` 是唯一接线点
   - 未接通时所有发送 API 返回 **1404**，不假成功
   - 修复错误码映射链：`wechat.ErrNoAbility` → `mapErr` → `onebot.ErrNoAbility` → 1404

3. **文档**：`docs/15-mem-page-source.md`（含完整表结构与解析纪律）、`docs/16-send-route.md`

## 直接可用的命令

```bash
# 编译
export PATH=$HOME/tools/go/bin:$PATH
go build -o /tmp/wxob ./cmd/onebot

# 启动（真实微信数据）
WXOB_BACKEND=wechat \
WXOB_FILES_ROOT="$HOME/文档/xwechat_files" \
WXOB_TOKEN=<你的token> \
/tmp/wxob -http 127.0.0.1:5700

# 探针（不开 HTTP，直接打印数据）
go build -o /tmp/probe ./cmd/probe && /tmp/probe
```

## 未完成（下一步优先级）

1. **发送**：hook 主进程 `SendMMMojoWriteInfo` 抓请求体（需人工手动发一条消息配合）
2. **群成员列表**：`GroupMember*` 表命中率不稳定，需要更完整的页收集
3. **历史消息**：只能读到已加载的；未加载需要触发微信加载
4. **媒体**：`MessageResourceInfo` / `image_hardlink_info_v4` 已在内存命中，但未接线
5. **Docker**：`docker/` 目录内容未随新后端更新（需要 `--pid` 挂载与 `CAP_SYS_PTRACE`）
6. **测试**：`MemPageSource` 尚无单元测试（需要构造合成页 fixture）

## 人工清单（累积）

| ID | 事项 | 为什么需要人 |
|---|---|---|
| H1 | 在微信窗口手动发 2~3 条测试消息 | 抓 MMojo 发送请求体做协议比对 |
| H2 | 安装 Docker（需 root） | 容器化验证 |
| H3 | 确认部署目标机 `kernel.yama.ptrace_scope` | 读内存 + attach 的前提 |

## 红线（继续遵守）

- 不修改 `db_storage` 原始文件
- 不把登录态/密钥/完整聊天记录写进日志或上传
- 不用 XSendEvent/XTEST/uinput/OCR 替代真实发送验证
- 不把"模拟成功"当作"已实现"
- 页面布局/表结构无实测依据时不下结论
