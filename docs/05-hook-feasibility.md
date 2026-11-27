# Hook 可行性验证报告（S4 前置 · 2026-11-14）

> 结论先行：**LD_PRELOAD 符号级拦截拿不到二维码 payload —— 不是"还没调对"，是结构上不存在可拦的符号。**
> 按你的要求：不假装成功、不猜地址、不硬凑代码。下面是实测证据、原因、以及 ≥2 条数据级替代路线。

## 一、目标函数的实际符号情况（readelf / nm / objdump 实测）

```
wechat 主程序
  导出 FUNC 符号        0        ← 没有任何可被 dlsym 命中的内部函数
  导入 FUNC 符号        1329
  R_X86_64_JUMP_SLOT    1310     ← 只有这些走 PLT，才可能被 LD_PRELOAD shadow
  R_X86_64_RELATIVE     252930
```

**RTTI 类型名 ≠ 函数名**（你提醒得对）：`ilink::GetLoginQrCodeResp`、`TdiGetLoginQrCodeAsync`、
`cgi_get_login_qrcode.cpp` 这些字符串属于类型信息/日志/源文件名，**不是可调用符号**。
它们只能作为定位锚点，不能作为 hook 目标。

主程序 PLT 里与本话题相关的**唯一两个**边界符号（有 JUMP_SLOT 重定位，理论上可 shadow）：

```
0x94576d0  R_X86_64_JUMP_SLOT  GetLogManagerNoSTL
0x94576d8  R_X86_64_JUMP_SLOT  GetContextNoSTL
```

`GetContextNoSTL` 反汇编（libilink2，245 B）：`void* GetContextNoSTL(void)` —— 无参、RAX 返回单例指针。
ABI 干净，可安全包装。**问题在于它并不在登录路径上被调用**（见下）。

## 二、实际调用路径（LD_DEBUG=bindings 实测）

在二维码界面跑 15 s，`LD_DEBUG=bindings` 记录 **5925 条**符号绑定，统计如下：

| 绑定关系 | 条数 |
|---|---|
| main → `libilink2.so` | **0** |
| main → `libilink_network.so` | **0** |
| main → `libilink_protobuf.so` | **0** |
| `GetContextNoSTL` / `GetLogManagerNoSTL` 被任何对象绑定 | **0** |
| libilink_protobuf → 自身（其内部 C++ 调用） | 48 |

**含义**：登录（二维码）阶段**根本没有经过随包的三个 ilink 库**。登录链路的网络实现是
**静态编进主程序的**（strings 里同时存在 `mars/mars/app/app_manager.cc`、
`/ilink/ilinkapp/sys/ilinkapp_getloginqrcode`、`cgi_get_login_qrcode.cpp`）。

同时证明 **LD_PRELOAD 机制本身没问题**：

```
binding file libnspr4.so   → /hook/wxp.so : dlopen/dlsym      ← 我们的 interpose 生效
binding file libsystemd.so → /hook/wxp.so : dlopen/dlsym
binding file libfreetype   → /hook/wxp.so : dlopen/dlsym
探针日志实际捕获：dlsym(RTLD_NEXT, localtime/localtime64/localtime_r/localtime64_r)
```

即：机制有效、符号不存在。

## 三、为什么拦不到（三条独立证据）

1. **无符号**：目标处理函数是主程序内部静态函数，导出表 0 条 → 无法按名字拦。
2. **边界不在路径上**：唯一存在的库边界（libilink*）在登录阶段调用次数为 **0**（实测绑定表）。
3. **载荷也不是 URL 字符串**：连续 10 轮（约 20 s）扫描 359 MB 内存，
   `login.weixin.qq.com` / `weixin.qq.com/l/` / `wxp://` **全部 0 命中**。

→ 所以"内存扫 URL"和"libilink 边界拦截"两条都在实测层面被否掉，**不是没调对**。

## 四、数据级替代路线（≥2，含成本/兼容性）

| 路线 | 做法 | 可行性 | 首次成本 | 升版维护 | 风险 |
|---|---|---|---|---|---|
| **A. 内联 hook（pattern scan）** | 在 main `.text` 定位登录响应处理后 patch 入口（trampoline），读 protobuf 明文 | **高**（唯一能拿实时字段的路线） | 8–16 h | 0.5–1 人日/次（签名表） | 中：改代码页；S6 已排除自校验，仍有崩溃面 |
| **B. mars xlog 离线解码（零注入）** | 解 `~/.xwechat/log/mm_*.xlog`（帧头 + 单字节异或 + zstd），取 `uuid = ...` 行 | **中**（取决于客户端是否真打这行、日志级别是否包含） | 0.5–1 人日 | 低（mars 格式多年稳定） | **极低**（不注入、不改进程、不改文件） |
| C. shadow `ilink::protobuf::MessageLite` 方法 | 导出同名 mangled 符号做包装，截获所有 pb 解析 | 低：实测 main 在登录阶段绑定这些符号 = **0** | — | — | 高（语义必须完全一致，否则整库崩） |
| D. 包装 `GetContextNoSTL` 拿 vtable | 由 context 反推响应回调注册点 | 低：该符号登录阶段调用 = **0** | — | — | 中 |

**建议：先 B 后 A。** B 若能解出 uuid → S4 全链路零注入完成，维护成本最低；
B 若日志里没有 → 直接上 A（内联 hook），并把签名表纳入版本化管理（设计 §4.4 已有 SOP）。

> 关于 B 的一个现实检查：本机 `mm_20261114.xlog` 72 KB（二维码阶段已写入），
> 文件头 `06 00 00 0b 0b 1a …`，**没有可见的 zstd frame magic**（说明先做了异或）。
> 因此 B 需要实现：① mars xlog 的单字节异或表 ② zstd 解帧。本机有 `zstd` CLI，缺 Python zstd 模块。
> 判定 B 是否成立的最快方式：先把现有这个 72 KB 文件解开 grep `uuid`——**半小时内能出结论**。

## 五、已交付的最小 Hook（阶段 0 / 0b）

`hook/wxhook.c`（16 KB，`gcc -shared -fPIC`）：

| 能力 | 状态 |
|---|---|
| `.so` 被微信正常加载 | ✅ `/proc/<pid>/maps` 可见 `/hook/wxp.so` r-xp 段 |
| constructor 打点 | ✅ 日志首行 `[wxhook] loaded pid=2 uid=1000` |
| `dlsym`/`dlopen` interpose | ✅ 生效（被 libnspr4/systemd/freetype 绑定） |
| `GetContextNoSTL` 边界探针（dump vtable） | ✅ 已实现；实测**未被调用**（说明该边界不在登录路径） |
| 输出安全 | ✅ 走 `0600` 文件；**不写任何 payload/凭据**；只记符号名 |
| 行为保持 | ✅ 全部 pass-through，未替换任何返回值 |

## 六、fail-closed 承诺（写进实现约束）

- 内联 hook 启用条件（三者同时满足，否则**不安装**）：唯一 pattern 命中 + 指令长度校验 + 调用点上下文验证；
- 任何一步失败 → 记录 `hook_disabled(reason)`，上行/登录照常（不阻断微信本身）；
- 绝不使用硬编码地址跨版本套用。

## 七、需要你决策

| 选项 | 内容 | 时间 |
|---|---|---|
| **B（推荐先做）** | 写 mars xlog 解码器，先验证现有 72 KB 日志里有没有 uuid | 0.5–1 天，**零注入** |
| A | 直接做内联 hook 签名定位 | 8–16 h，能拿实时字段 |
| B+A 并行 | B 先出结论，A 同步推进签名定位 | 1–2 天 |

> 若 B 成功，S4 的 20 次命中率测试与"真扫一次"验收都可以在**完全不注入**的前提下完成。
