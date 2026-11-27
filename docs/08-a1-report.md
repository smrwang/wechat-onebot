# A1 报告：二维码响应处理函数定位（阶段结果：**未定位**，但搜索空间已收敛）

> 结论先说：**没有拿到可信的函数地址，因此没有安装任何 Hook，也没有写完整 hook 代码。**
> 下面是全部实测证据、被排除的错误路径、以及下一步 3 个具体实验。

## 一、已确认的事实（全部实测，可复现）

### 1.1 代码归属：QR 相关类型名不在主程序里

| 二进制 | QR 相关符号/字符串 | 判定 |
|---|---|---|
| `wechat`（主程序） | 只有 cgi 策略 XML 片段：`<cgi reqid="232" respid="1000000232" …>getloginqrcode</cgi>`（@0x17649a6）、`checkloginqrcode`(233)、`pushloginurl`(247) | 只有**策略表**，无 pb 类型名 |
| `libilink2.so` | `cgi_check_login_qrcode.cpp`、`CheckLoginQrCodeResp`、`TdiCheckLoginQrCodeAsync`、`/ilink/ilinkapp/sys/ilinkapp_checkloginqrcode`、`login_qrcode.pb.cc` | **QR 的 cgi 实现与 pb 在此库** |
| `libconfService.so` | `IlinkGetLoginQrCodeRequest/Response`、`IlinkCheckLoginQrCodeResponse` | 另一层封装 |

> 纠正一个早期误判：内存里看到的 `GetLoginQrCodeResp`/`cgi_get_login_qrcode.cpp` 来自**已映射的 libilink2.so 的 .rodata**，不是主程序 = 不是"主程序里的处理函数"。

### 1.2 主程序实际只用到 libilink2 的 2 个符号（符号交集实测）

```
main UND 符号 1422 个；与 libilink2.so 导出符号的交集 =
  GetContextNoSTL
  GetLogManagerNoSTL
```

而这两个符号在**登录（二维码）阶段调用次数为 0**（上一轮 LD_DEBUG=bindings 实测，5925 条绑定中 0 条）。

### 1.3 静态交叉引用：没有可信 handler，且避开了"字符串邻近"陷阱

对 4 个可疑锚点做全量 `.text` 交叉引用扫描（97 MB）：

| 锚点 | VA | 引用情况 |
|---|---|---|
| `CheckLoginQRCode` | 0x66cd90 | 12 处引用，**全部是 `movaps xmm0,[rip+…]` 16 字节常量加载** |
| `OnCheckQRCode` | 0x671aa0 | 8 处引用，同上 |

→ 这些是 **SIMD 常量表**（拿字符串字节当 128 位比较/哈希常量），**不是**"函数引用字符串"。
若按"字符串附近就有 handler"去下断，会得到 20 个假地址——这正是你提醒要避免的。

另外扫描了 127,463 条 `R_X86_64_RELATIVE` 重定位的 addend：**没有**任何数据表引用这些字符串。

### 1.4 运行期形态

| 观测 | 结果 |
|---|---|
| `libilink2.so` 是否映射 | ✅ 已映射（`r-xp` 段在 /proc/pid/maps 中） |
| 10 s 内网络 syscall 统计 | `writev` ×11、`recvfrom` ×11、`read` ×46 → **长链走 UDP/QUIC（recvfrom）**，`sendto`/`sendmsg` **0 次** |
| gdb 全线程栈采样（12 次） | 主程序 `.text` 内帧 **0** —— 空闲期采样抓不到轮询线程 |
| 断点 `recvfrom`（45 s 窗口） | **0 命中**（strace 同一进程同阶段确实有 recvfrom，说明是**时序/间歇**问题，不是断点无效） |

## 二、由此得到的判断（不是猜测，是由上面推出的）

1. **QR 响应处理大概率不在 libilink2 里被 main 调用**——main 只用了 2 个符号且登录期调用次数为 0；pb 类型名在库里存在，只能说明"该库包含这段代码"，不能说明"登录流程执行了它"。
2. **主程序也没有可用的字符串锚点**：唯一与 QR 有关的字符串是 cgi 策略 XML，它是**数据**（解析后得到 cmdid 232/233 的映射），不是函数名。
3. 因此"A1 目标函数"目前**没有可信地址**。按你的规则：**不写 hook、不猜地址、不跨版本套偏移**。

## 三、下一步（3 个实验，按性价比排序）

| # | 实验 | 预期产出 | 成本 |
|---|---|---|---|
| **E1** | `gdb --args` **从进程启动**就下断（不是 attach），断点用 `catch syscall recvfrom` + `catch syscall writev`，命中即 `bt 20`，抓 8 次 | 轮询时刻的**完整调用栈**（含主程序帧）；用 `/proc/pid/maps` 的基址换算成 VA | ~30 min |
| **E2** | 用 E1 得到的 VA 回推函数边界（prologue 扫描），检查该函数是否引用 cgi XML / cmdid 232 | 候选处理函数 1–3 个 | ~30 min |
| **E3** | 若 E1 显示栈里**没有**主程序帧（即真在 libilink2 内执行），则改从 `GetContextNoSTL()` 返回的 context 对象 vtable 入手（需要先拿到实例） | 决定后续是"hook 主程序"还是"hook 库" | ~1 h |

> E1 的关键改进：**从启动就下断**，而不是先跑 22 s 再 attach —— 现在的失败正是出在"attach 时机 vs 间歇轮询"的错配上。

## 四、明确没做的事（避免越界）

- 没有安装任何内联 hook；
- 没有修改微信内存/文件；
- 没有为了"看起来有进展"而给未验证的地址命名；
- 未使用 VNC/OCR/截图/帧缓冲；未装系统软件；未改 sysctl。

## 五、当前 S4 状态

仍然是 **⏸ 尚未验证**。B（xlog）与 B2（内存找密钥）已关闭；A1 尚在函数定位阶段，未进入实现。
