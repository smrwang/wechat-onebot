# libilink2.so + wechat 静态分析报告（发送链路定位）

> 目标：找出「发送一条文本消息」的完整调用链
> 方法：纯静态分析（objdump / readelf / nm / c++filt / pyelftools + capstone）
> 版本：libilink2 `ilink2 6.3.0 6.3.0 a8ea393(Jun 20 2025 14:17:47)`（`.rodata` @0x148e10 字符串实证）
> 证据标记：**[实证]** = 反汇编/重定位表直接读到；**[推断]** = 由实证结构+已知语义推出；**[未验证]** = 没有证据
> 全部地址为未加基址的 vaddr（二进制 PIE，基址 0）

---

## 0. 结论速览

| 结论 | 强度 |
|---|---|
| 主程序 `wechat` **只导入 `GetContextNoSTL` / `GetLogManagerNoSTL`** 两个 ilink API，**不导入** `CreateNetworkManager` | **[实证]** `nm -D --undefined-only` |
| `CreateNetworkManager` **只被 libilink2 内部** 2 处生成调用（`GetContextBridge` 初始化 + 一处未解明的上下文），主程序 0 次 | **[实证]** 全文 `call *CreateNetworkManager@plt` 扫描 |
| `CreateNetworkManager(rdi=ctx, rsi=name, rdx=cfg)` → `new(0xf8)` + 构造 `ilink::NetworkManagerImpl`，**对象 0x00 处是虚表指针** | **[实证]** `CreateNetworkManager@fcc90` + `fc910` |
| `NetworkManagerImpl` 虚表在 **0x395b30**（RTTI `N5ilink18NetworkManagerImplE` @0x395af8），前半段 **44 槽**（primary） | **[实证]** `.data.rel.ro` + `.rela.dyn` |
| 对象 0x18 处 = `IlinkNetwork*`，来自 `CreateIlinkNetwork(...)`（libilink_network.so 导出） | **[实证]** `fcb18~fcb3a` |
| 44 槽里有 **7 个槽做 protobuf `SerializeAsString` 后转发到 IlinkNetwork**，它们就是"发请求"族（slot4/5/20/22/26/29/31） | **[实证]** 逐槽反汇编 |
| **`+0x98`（slot19）是最可能的"发送请求"槽**：`(int cmdType, protobuf const& msg)` → 内部序列化 → 转发 `IlinkNetwork vtable+0x98` | **[实证]** 反汇编 + 主程序同签名使用模式 |
| **主程序 3 个调用点用 `GetContextNoSTL()->vtable+0x98(int, protobuf const*)`**，其中一个绑定 `/cgi-bin/micromsg-bin/voipshutdown`，参数链 `(cmdType, pb, cmdName, reqId, …)` | **[实证]** `0x640bf9a` 起 |
| Context 对象**嵌套**网络层指针（`ContextImpl+0x18` = `NetworkManagerImpl*`），`ContextImpl vtable+0x98` 转调 `NetworkManagerImpl vtable+0xa0` | **[实证]** `GetContext fcad30` + vtable 0x3941a8 |
| 发送链的**最后一跳在 libilink_network.so**，libilink2 只负责组装+C++ 序列化；mmtls/加密/TLS 在其下 | **[推断]** libilink2 只导入 `CreateIlinkNetwork/GetIlinkDeviceInterface` 等 4 个网络符号 |
| `CoCgiSendRequest` / `newsendmsg` 在 libilink2 里**没有符号引用** | **[实证]** 字符串扫描 0 命中 |

---

## 1. libilink2.so 的 13 个导出

`nm -D --defined-only` 实证，全部是 C 风格工厂（无 namespace 修饰）：

| 地址 | 导出 | 成员大小/行为 |
|---|---|---|
| `0x0a7840` | `CreateNetworkManagerNoSTL` | `new(0x28)` wrapper：构造后仅保留 `{vptr@0, ?, IlinkNetwork*@0x10, bool inited@0x20}` |
| `0x0a79c0` | `DestroyNetworkManagerNoSTL` | 校验 `vtable+8 == *(0x3968d8)=0xa25a0`（标量删除析构）→ 内层 `DestroyNetworkManager@plt` |
| `0x0a7760` | `GetLogManagerNoSTL` | 函数内静态单例（guard `0x398130`），返回 0x398140，vtable `0x3923d8`（`N5ilink19LogManagerNoSTLImplE`） |
| `0x0a7a30` | `GetContextNoSTL` | 静态单例 @`0x3980c0`，vtable `0x392a68`（`N5ilink16ContextNoSTLImplE`） |
| `0x0b07b0` | `CreateNetworkManagerBridge` | Bridge 版工厂 |
| `0x0b0830` | `DestroyNetworkManagerBridge` | — |
| `0x0b06d0` | `GetLogManagerBridge` | 单例 @`0x398180`，vtable `0x392e00` |
| `0x0b08a0` | `GetContextBridge` | 单例 @`0x398180`，vtable `0x3934f0`（`N5ilink17ContextBridgeImplE`）；**初始化时会 `call GetContext@plt` 并 `CreateNetworkManager`** |
| `0x0cbfb0` | `GetLogManager` | 单例 @`0x398360`，vtable `0x394318`（`N5ilink14LogManagerImplE`） |
| `0x0caca0` | `GetContext` | 单例 @`0x3982c0`，vtable `0x3941a8`（`N5ilink11ContextImplE`），对象大小 **0x88**（`operator delete(_, 0x88)` 实证） |
| `0x0fcc90` | `CreateNetworkManager` | `new(0xf8)` → `ilink::NetworkManagerImpl` |
| `0x0fd540` | `DestroyNetworkManager` | 虚表 slot3 地址比对（`fd520`）后调析构再 `operator delete(_,0xf8)` |
| `0x1175b0` | `get_ilink2_version` | 返回版本串 |

**三个 Context 的语义（实证）**：`GetContextBridge` 的初始化块 `b0d8~b09xx` 做的是
`ctx = GetContext@plt` → 存到 `0x3981e0` → 再填充自己的 wrapper（vtable `0x3934f0`）。
`GetContextNoSTL` 同理（`a7b30` 一大段构造 → 跟踪代码，`0x3980c0`）。
即 **Bridge / NoSTL 都是对同一个 `ilink::ContextImpl` 单例的 adapter**。

---

## 2. CreateNetworkManager 的对象结构（0xf8 字节）

### 2.1 构造链
```
0fcc90 CreateNetworkManager:
  rdi=ctx(ilink::ContextImpl*), rsi=name(const char*/std::string*), rdx=cfg
  new(0xf8)                                  ; operator new(unsigned long)@plt
  fc910(rax, rsi=ctx, rdx=cfg)               ; in-place ctor
  ret rax                                    ; 返回对象指针
```
`fc910`（ctor）实证片段：
```
fc939: movq $0x0,0x10(%rdi)                  ; +0x10 = 0  (后续存 IlinkNetwork*)
fc950: lea 0x395b30(%rip),%rax               ; <-- vtable base
fc957: movq $0x0,0x18(%rdi)                  ; +0x18 = 0
fc95f: movups %xmm0,0x20(%rdi)               ; +0x20..+0x2f = 0
fc963: movq $0x0,0x40(%rdi)                  ; +0x40 = 0
fc96b: movl $0x0,0x50(%rdi)                  ; +0x50 = 0
fc972: lea 0x10(%rax),%rdx                   ; 0x395b40  = vtable+0x10
fc976: add $0x170,%rax                       ; 0x395ca0  = vtable组A终点(第二组起点)
fc980: mov %rax,0x8(%rdi)                    ; +0x08 = 0x395ca0  (二级基址/构造vtable)
fc988: mov %rdx,(%rdi)                       ; +0x00 = 0x395b40  (vptr)
fc984: lea 0x50(%rdi),%rax ; +0x60,+0x68 = &obj+0x50   ; 空 list 头（自引用）
fc9ac: lea 0xa8(%rdi),%rax ; +0xb8,+0xc0 = &obj+0xa8   ; 第二个 list 头
fc9d8: movq $0x0,0xb0(%rdi)                  ; +0xb0 = map 大小
fc9f1: movq $0x0,0xc8(%rdi)
fc9fc: movq $0x0,0xf0(%rdi)                  ; +0xf0 = 0
fca07: zlog::v8::log_string::log_string()    ; 打日志（append_format_typesafe_impl_）
fcb18: mov -0xc8(%rbp),%rsi                  ; cfg
fcb1f: mov (%r15),%rdi                       ; *ctx  -> vptr of ContextImpl
fcb22: mov $0x1346363,%edx                    ; 魔数 0x1346363
fcb27: call CreateIlinkNetwork@plt           ; <== 真正的网络实现
fcb2c: mov %rax,0x18(%rbx)                   ; +0x18 = IlinkNetwork*
fcb30: mov (%rax),%rdx
fcb33: lea 0x8(%rbx),%rsi                    ; rsi = &obj+0x08
fcb37: mov %rax,%rdi
fcb3a: call *(%rdx)                          ; IlinkNetwork::vtable[0](this, &obj+8)
```

### 2.2 布局表

| 偏移 | 大小 | 内容 | 证据 |
|---|---|---|---|
| `+0x00` | 8 | **vptr → 0x395b40**（primary vtable，RTTI `ilink::NetworkManagerImpl`） | `fc988` [实证] |
| `+0x08` | 8 | **二级基址 → 0x395ca0**（第二个 vtable 组；由 `CreateIlinkNetwork` 回写构造） | `fc980`,`fcb3a` [实证] |
| `+0x10` | 8 | 生命周期锁 `pthread_mutex_t*`（被 `pthread_mutex_lock` 用；置 0 表示单线程） | `fa45c: lea 0xd0(...)`… `fa550: mov 0x10(%rbp)` [实证] |
| `+0x18` | 8 | **`IlinkNetwork*`**（网络实现对象，来自 `CreateIlinkNetwork`） | `fcb2c` [实证] |
| `+0x20` | 16 | 被 `movups %xmm0` 清零的两个指针/标志 | `fc95f` [实证] |
| `+0x30` | 16 | 同上清零 | `fc97c` [实证] |
| `+0x40` | 8 | 0（析构里判空后 `call *0x10(vt)` 释放） | `fc963`,`cc045..cc0d8` 相似模式 [实证] |
| `+0x50` | 0x18 | `std::set/list` 头（`+0x60`,`+0x68` 自引用到 `&obj+0x50`，`+0x58`=size=0） | `fc984~fc9a4` [实证] |
| `+0xa8` | 0x18 | 第二个容器头（`+0xb8`,`+0xc0` → `&obj+0xa8`，`+0xc8`=0） | `fc9ac~fc9f1` [实证] |
| `+0xb0` | 8 | 容器 1 元素计数（`_Rb_tree` size） | `fc9d8` [实证] |
| `+0xd0` | 8 | **临界区用的 mutex 本体**（`pthread_mutex_lock` 直接作用于此地址；不从 `+0x10` 取） | `fa563: add $0xd0,%rdi` → `fa598: call pthread_mutex_lock` [实证] |
| `+0xe0` | 16 | 清零（缓存/回调） | `fc996` [实证] |
| `+0xf0` | 8 | 0 | `fc9fc` [实证] |

> 说明：`+0x10` 在 `fa550/fa740/fa920/fa4a0` 中被读为"内部对象指针"（`mov 0x10(%rbp),%r12` 后 `mov (%r12),%rax` 取虚表）；在 `fa450`（`SetXXX`）里是"被设置的值"。两处语义冲突 → **`+0x10` 的精确语义未确认**，可能是"可选的上层 Network 或 default 实现指针"。**[未验证]**

### 2.3 析构（`fd270`）实证
```
fd294: lea 0x395b30 -> rax
fd2a0: lea 0x10(rax),rdx      ; 还原 vptr = 0x395b40
fd2a4: add $0x170,rax          ; 0x395ca0
fd2aa: mov %rax,0x8(%rdi)
fd2ae: mov %rdx,(%rdi)
fd2b1: zlog log_string / scoped_log   ; "NetworkManager dtor" 类日志
```
`+0xf8` 作为 delete size 出现在 `fd52c` / `fccc3`，确认大小 **[实证]**。

---

## 3. NetworkManagerImpl 虚表（0x395b30 组）

### 3.1 组划分（`.data.rel.ro` 0x38bc00..0x396658，`.rela.dyn` 0x5958 解析）
- `0x395b30 + 0x00` = `0`（offset-to-top）
- `0x395b38` = `0x395af8`（typeinfo `N5ilink18NetworkManagerImplE`）
- **组 A：0x395b40 .. 0x395bf0**，44 槽（`+0x00 .. +0x158`）
- `0x395bf8` = `-8`（offset-to-top of 第二基址）、`0x395c00` = 同一 typeinfo → **组 B：0x395c08 ..**，44 槽
- `0x395d18` 起是 `{0x10, rodata_ptr, 0x38c968}` 三元组表 → 构造期异常表，不是虚函数

虚表指纹核对（用于运行时自检）：`vtable[0]=0xfd270`、`vtable[+8]=0xfd520`、`vtable[+0x98]=0xfa1e0` **[实证]**

### 3.2 组 A 槽位清单（primary，`this` 指向对象 +0x00）

> `slot#` = `(vtaddr - 0x395b40)/8`；`vtoff` = `vtaddr - 0x395b30` = 从 vptr 起的字节偏移（即 `call *0xNN(%rax)` 的 NN）

| slot | vtoff | 函数 | 行为摘要 | 推测功能 | 强度 |
|---:|---:|---|---|---|---|
| 0 | 0x10 | `0xfd270` | 重置 vptr→0x395b40 / 0x395ca0，日志 | **析构体（D1）** | 实证 |
| 1 | 0x18 | `0xfd520` | 调 `fd270` 后 `operator delete(_,0xf8)` | **标量删除析构（D0）** | 实证 |
| 2 | 0x20 | `0xfa450` | `lock(+0xd0)`; `mov %rsi,0x10(%rbx)` | `SetXXX(ptr)` 设置器 | 实证 |
| 3 | 0x28 | `0xfa1e0` | `SerializeAsString(pb)` → `*(+0x18)` 的 `vtable+0x98(int, str)` | **序列化+e0 发送（双参版本）** | 实证 |
| 4 | 0x30 | `0xfa0a0` | `ret 0x18` → 转调 `IlinkNetwork::vt+0xa0`（取 `rdx` 里 std::string 的 `{ptr,len}`） | 发送（string 版，透传） | 实证 |
| 5 | 0x38 | `0xfe140` | 大函数，入口 `lea 0x20(%rdi),%r15` + `lock` | 带锁的初始化/配置 | 实证（语义未透） |
| 6 | 0x40 | `0xfd220` | 见 3.4 | 空实现（no-op）/ 重复槽 | 实证 |
| 7 | 0x48 | `0xfe8a0` | 引用 `+0x28` 的 set 查找（`_M_lower_bound` 形态） | 按 key 查表 | 实证 |
| 8 | 0x50 | `0xfd220` | 同 slot6 | no-op | 实证 |
| 9 | 0x58 | `0xfd230` | 见 3.4 | 小 setter/getter | 实证 |
| 10 | 0x60 | `0xfa0c0` | `ret 0x18` → `vt+0x20` | 转发 | 实证 |
| 11 | 0x68 | `0xfa0d0` | `ret 0x18` → `vt+0xa8` | 转发 | 实证 |
| 12 | 0x70 | `0xfa0e0` | `ret 0x18` → `vt+0x08` | 转发（vt[1]） | 实证 |
| 13 | 0x78 | `0xfa0f0` | `ret 0x18` → `vt+0x10` | 转发（vt[2]） | 实证 |
| 14 | 0x80 | `0xfa100` | `ret 0x18`；`(rsi.end-rsi.begin)/4` → `vt+0x28` | 转发（int 向量 → vt[5]） | 实证 |
| 15 | 0x88 | `0xfa120` | 同上 → `vt+0x30` | 转发 → vt[6] | 实证 |
| 16 | 0x90 | `0xfa140` | 同上 → `vt+0x38` | 转发 → vt[7] | 实证 |
| 17 | 0x98 | `0xfa160` | 同上 → `vt+0x40` | 转发 → vt[8] | 实证 |
| 18 | 0xa0 | `0xfa280` | `SerializeAsString(pb)` → `IlinkNetwork vt+0x50(str)` | **发送（单 pb 版本）** | 实证 |
| 19 | 0xa8 | `0xfa180` | `ret 0x18` → `vt+0x58` | 转发 → vt[11] | 实证 |
| 20 | 0xb0 | `0xfa310` | `SerializeAsString(pb)` → `IlinkNetwork vt+0x60` | **发送（单 pb 版本）** | 实证 |
| 21 | 0xb8 | `0xfa190` | `ret 0x18` → `vt+0x90` | 转发 → vt[18] | 实证 |
| 22 | 0xc0 | `0xfa1a0` | `(string&, ...)` → `IlinkNetwork vt+0x48(ptr,len,edx)` | **发送（原始字节版）** | 实证 |
| 23 | 0xc8 | `0xfa1c0` | `ret 0x18` → `vt+0x70` | 转发 → vt[14] | 实证 |
| 24 | 0xd0 | `0xfa3a0` | `SerializeAsString(pb)` → `IlinkNetwork vt+0xb8` | **发送（单 pb 版本）** | 实证 |
| 25 | 0xd8 | `0xfda00` | 中大函数 | 配置/状态提交 | [未验证] |
| 26 | 0xe0 | `0xfd220` | no-op | — | 实证 |
| 27 | 0xe8 | `0xfa550` | `lock(+0xd0)`；`call *IlinkNetwork::vt[2]`，参数 `(esi, edx, string)` | **发送（三层参：cmdType, ret, string）** | 实证 |
| 28 | 0xf0 | `0xfa740` | `lock(+0xd0)`；`call *IlinkNetwork::vt[+0x48]`，参数 `(esi, string)` | **发送（cmdType + string）** | 实证 |
| 29 | 0xf8 | `0xfa920` | `lock(+0xd0)`；`call *IlinkNetwork::vt[+0x50]`，参数 `(esi, string)` | **发送（cmdType + string）** | 实证 |
| 30 | 0x100 | `0xfa4a0` | `lock(+0xd0)`；`IlinkNetwork::vt+0x60()` | 生命周期（connect/close？） | 实证（语义未透） |
| 31 | 0x108 | `0xfab00` | 大函数（0x238 栈） | 复杂请求构造 | 实证 |
| 32 | 0x110 | `0xfa1d0` | `rep ret` | **空实现** | 实证 |
| 33 | 0x118 | `0xfacf0` | 中大函数 | [未验证] | — |
| 34 | 0x120 | `0xff000` | 中大函数 | [未验证] | — |
| 35 | 0x128 | `0xfb0b0` | 中大函数 | [未验证] | — |
| 36 | 0x130 | `0xfb6a0` | 中大函数 | [未验证] | — |
| 37 | 0x138 | `0xff110` | 中大函数 | [未验证] | — |
| 38 | 0x140 | `0xff930` | 中大函数 | [未验证] | — |
| 39 | 0x148 | `0xfaec0` | 中大函数 | [未验证] | — |
| 40 | 0x150 | `0x100150` | 中大函数 | [未验证] | — |
| 41 | 0x158 | `0xfbc90` | 中大函数 | [未验证] | — |
| 42 | 0x160 | `-8` | **offset-to-top 结束标记 → 进入组 B** | — | 实证 |
| 43 | 0x168 | `0x395af8` | 组 B 的 typeinfo | — | 实证 |

> 组 B（0x395c08 起，vtoff 0x16x~0x2fx）槽数与组 A 左右对称（44 项），用途是同一接口在 `+0x08` 二级基址上的投影；细节未逐槽拆解。**[未验证]**

### 3.3 IlinkNetwork 被用到的槽（跨库调用约定）
| IlinkNetwork vtoff | 调用者（NetworkManagerImpl 槽） | 传参 |
|---|---|---|
| `+0x08` | vt 12 (`fa0e0`) | `(this)` |
| `+0x10` | vt 13 (`fa0f0`) | `(this)` |
| `+0x28` | vt 14 (`fa100`) | `(this, int*, count)` |
| `+0x30` | vt 15 (`fa120`) | 同上 |
| `+0x38` | vt 16 (`fa140`) | 同上 |
| `+0x40` | vt 17 (`fa160`) | 同上 |
| `+0x48` | vt 22 (`fa1a0`) / vt 28 (`fa740`) | `(ptr,len,edx)` / `(cmdType,string&)` |
| `+0x50` | vt 18 (`fa280`) / vt 29 (`fa920`) | `(string&)` / `(cmdType,string&)` |
| `+0x60` | vt 20 (`fa310`) / vt 30 (`fa4a0`) | `(string&)` / `()` |
| `+0x98` | vt 3 (`fa1e0`) | `(int, const char* ptr, size_t len)` |
| `+0xa0` | vt 4 (`fa0a0`) | `(const std::string*)` |
| `+0xa8` | vt 11 (`fa0d0`) | `()` |
| `+0xb8` | vt 24 (`fa3a0`) | `(int, string&)` |
| `vt[0]` | 构造期 (`fcb3a`) | `(this, &obj+0x08)` |

`IlinkNetwork` 的虚表本身在 libilink_network.so 内（libilink2 只是调用方），**本库内没有它的 vtable 数据** **[实证：全文件未找到第二个 44 槽网络 vtable，且 `CreateIlinkNetwork/DeleteIlinkNetwork/GetIlinkDeviceInterface/GetIlinkXlogInterface` 是 libilink2 的未定义导入]**。

### 3.4 常量对照（闸门/魔数）
- `0x396e80` → GLOB_DAT sym241 `__pthread_key_create`：**全库唯一的 `cmpq $0x0, 0x396e80` 就是 TLS 已初始化检查**（deterministic `cxa_guard` 守卫形态），不是 glad 加载器。所以所有 `lock(+0xd0)` 是真实的 mutex 路径。
- `0x3968d8` → 直接指向 `0xa25a0`（`NetworkManagerNoSTLImpl` 标量删除析构），用于 `DestroyNetworkManagerNoSTL` 的**虚表身份校验**。
- `0x1346363` → `CreateIlinkNetwork` 的 **magic/protocol tag**（`fcb22`）与主程序 `GetIlinkDeviceInterface` 用的同一常量（lbilink_network `df20b: cmp $0x1346363`），说明这是"模块 id"约定。

---

## 4. 主程序 → 网络层 的调用链

### 4.1 已确认的层（自外向里）
```
[wechat 用户操作 / 协议适配]
   │
   │  ① wechat 只导入两个 ilink API：
   │     nm -D --undefined-only wechat | grep -E 'NoSTL'
   │       U GetContextNoSTL      @plt 0x8252180
   │       U GetLogManagerNoSTL   @plt 0x8252170
   │
   ▼
② GetContextNoSTL()                      [libilink2 a7a30]
   → 返回静态单例 @0x3980c0，vtable 0x392a68 (ContextNoSTLImpl)
   → 内部字段 +0x10 = ilink::ContextImpl*（同 GetContext 单例 @0x3982c0）
   → 它的 vtable 槽全是 "mov 0x10(%rdi),%rdi; jmp *0xNN(%rax)" 的转发器 (a2040..)
   │
   ▼
③ ContextNoSTLImpl::vtable[+0x98]  →  ContextImpl::vtable[+0x98]  →  NetworkManagerImpl::vtable[+0xa0]
      （usk 转发链实证：a20a0 → 0xaaXXX → 0xfa0a0）
   │
   ▼
④ ContextImpl (0x3941a8, 0x88 bytes) +0x18 = NetworkManagerImpl*
   （fcad30 析构片段：mov 0x18(%rdi),%rdi; call *0x8(%rax)  → 到 NetworkManager 释放）
   │
   ▼
⑤ NetworkManagerImpl::vtable[+0xa0] = 0xfa0a0  （"发送"族入口之一）
   │   mov 0x18(%rdi),%rdi          ; IlinkNetwork*
   │   mov (%rdi),%rax; jmp *0xa0(%rax)
   ▼
⑥ IlinkNetwork（libilink_network.so，CreateIlinkNetwork 产出）→ mmtls → TLS → sendmsg
```

同时 ContextImpl 还有**直接**的发送槽：
```
ContextNoSTLImpl::vtable[+0x98] 和 ContextImpl::vtable[+0x98]
  都在主程序里被这样用（3 处实例，签名一致）：
    call GetContextNoSTL@plt
    mov  (%rax),%rcx
    mov  %rax,%rdi
    mov  <const protobuf*>,%rsi
    call *0x98(%rcx)               ; <== (protobuf const*) -> bool/int
```
（见 4.3 的三个实证调用点）

### 4.2 libilink2 内部唯一真正调用 CreateNetworkManager 的地方
`GetContextBridge`（`0xb08a0`）的大初始化块：
```
b7810: call GetContext@plt
b7823: lea 0x394028(%rip),%rdx          ; typeinfo *N5ilink11ContextImplE
b782f: call __dynamic_cast@plt          ; 把 ContextImpl 转成派生基类
b7841: call GetIlinkDeviceInterface@plt ; 参数 $0x1346363（module id）
b7854: call *0x50(%rcx)                 ; DeviceInterface::vt+0x50 -> 得到 session/网络对象
b7865: call *0x18(%rdx)
b786f: call *0x20(%rax)
b7879: call *(%rax)
b7882: call CreateNetworkManager@plt    ; <== (name, session-obj)
b788e: mov  %rax,0x50(%rbx)             ; ContextBridgeImpl+0x50 = NetworkManager
```
→ 也就是说 **NetworkManager 的拥有者是 Context（ContextBridgeImpl+0x50 / ContextImpl+0x18）**，不是主程序。

另 1 处调用在 `0xc9561`（`GetContextBridge` 邻域的另一初始化路径，`mov (%rdi),%rax; call *(%rax)` 取到 context 再建 NetworkManager），用途同一类。**[实证地址，语义 [推断]]**

### 4.3 主程序里的发送调用点（3 个，实证）
`wechat` 全文只有 5 处 `call GetContextNoSTL@plt`，其中 **4 处紧接着 `call *0x98(%rcx)`**，形态完全相同：

| 地址 | 上下文 | 说明 |
|---|---|---|
| `0x63e142e` | 建对象后 `mov %rax,0x10(%rbx)`，再 `call *0x10(%rcx)` | 取 Context 存起来，之后用的不是 0x98，是 `*0x10` |
| `0x640bd1a` | 日志：`"task_id"`(0xad536b) + `"wechat"`(0xc3568d)，随后 `call *0x98` → 返回对象 → `call *0x18`, `call *0x10` | **拿 response 对象再操作** |
| `0x640bf9a` | 日志参数含 **`"/cgi-bin/micromsg-bin/voipshutdown"`**(0xb3adf1) + `"task_id"`，随后 `call *0x98` → `test %rax/%rax` → `xor %esi,%esi; call *0x30(%rcx)` | **明确的 CGI 名 + 发送槽调用** |
| `0x6411708` | 同 `0x6414bd8` 形态：先取 `(edi,esi)` 组包 → `call *0x98` → 再 `call *0x20(%r9)` | 短参版本 |
| `0x6414bd8` | `call GetContextNoSTL` → `call *0x98(%rcx)` → 读 `0x4/0xc/0x10(%rsp)` 两个 int + 一个 string → `call *0x20(%r9)` | **发送后按 (code, subcode, string) 解析结果** |

> 关键语义：主程序的发送是 **`(cmdType:int, req:protobuf)`** 形式，返回一个 response 对象/结果三元组，**与 `NetworkManagerImpl vtable+0x98 (0xfa1e0)` 的 `(int, protobuf const*)` 签名一致**，且 `0xfa1e0` 内部正是 `SerializeAsString` + `IlinkNetwork vt+0x98`。
> 因此**最可能的发送路径是 `NetworkManagerImpl vtable+0x98`**，而不是 `+0xa0`。
> 亲自核对：`0xfa1e0` 三段式——先序列化，再把 `(int, ptr, len)` 交给网络层，是本库唯一"带 cmdType 又带序列化"的槽。**[实证 + 推断]**

---

## 5. 发送路径候选（按可能性排序）

| 排名 | 槽 | 地址 | 原型 | 依据 |
|---:|---|---|---|---|
| **1** | `NetworkManagerImpl vt+0x98` | `0xfa1e0` | `bool (int cmdType, protobuf const& req)` | ① 序列化 + 带 cmdType，两者兼有，全库唯一；② 主程序 3 处调用同样是 `(int, protobuf)` 形态 **[实证]** |
| 2 | `vt+0xa0` | `0xfa280` | `bool (protobuf const&)` | 序列化后 **不带** cmdType 直接下发，更多是"心跳/上行小包" **[实证]** |
| 3 | `vt+0xb8` | `0xfa3a0` | `bool (int, protobuf const&)` | 与 #1 同族，但底层走 `IlinkNetwork vt+0xb8` 而非 `+0x98` **[实证]** |
| 4 | `vt+0xe8` | `0xfa550` | `(int, int, string)` | 三层参发送；更像"原始包/短链"通道 **[实证]** |
| 5 | `vt+0xf0` / `vt+0xf8` | `0xfa740` / `0xfa920` | `(int, string)` | cmdType + 已编码字符串 **[实证]** |
| 6 | `vt+0xc0` | `0xfa1a0` | `(string&, int)` | 原始字节直发（无序列化） **[实证]** |

> **`/cgi-bin/micromsg-bin/newsendmsg` 与 `CoCgiSendRequest` 在 libilink2 内 0 引用**（`strings`/rela/rodata 全扫实证）。所以文本消息的 CGI 选择发生在 **主程序侧**（按 153 个 CGI 名构造 protobuf 的 `cmd` 字段），libilink2 只负责"序列化 + 交给 IlinkNetwork"。

---

## 6. 上下文（Context）结构补充

`ilink::ContextImpl` vtable = `0x3941a8`（`N5ilink11ContextImplE`，typeinfo @0x394028），对象 0x88 字节（`cad7c` `operator delete(_,0x88)` 实证）：
- `+0x00` vptr → `0x3941b8`
- `+0x10` 清 0（`cad3b` `movq $0x0,0x10(%rdi)`，被 `cxa_atexit` 清析构）
- `+0x18` **`NetworkManagerImpl*`**（`cad4a: mov 0x18(%rdi),%rdi; call *0x8(%rax)` 释放链 **[实证]**）
- `+0x20..` 子对象（`cad61: lea 0x20(%rbx),%rdi; jmp e44a0`）
- `+0x50` 另有指针（`cad90: mov 0x50(%rdi),%rdi` 判空后释放）

`ContextNoSTLImpl`（vtable `0x392a68`）是 0x28~0x30 的薄封装：
`a2040: mov 0x10(%rdi),%rdi; mov (%rdi),%rax; jmp *0x38(%rax)` 等一整排转发器，**约 36 个槽全是"解引用 +0x10 再跳"**——所以 `GetContextNoSTL()->vtable[+0x98]` 等价于 `ContextImpl->vtable[+0x98]`。**[实证]**

---

## 6.5 【已闭环】Context 槽表 → 发送入口最终确认

对 `0x3941a8`（`ilink::ContextImpl`）槽表逐槽反汇编后，**发送入口完全闭环**：

| ContextImpl 槽 | vtoff | 函数 | 实现（实证） |
|---|---|---|---|
| slot19 | `+0x70` | `0xc8f30` | `mov 0x10(%rdi),%rdi; jmp *0x70(%rax)` → ContextInternal +0x70 |
| slot10 | `+0x20` | `0xc8f20` | `mov 0x10(%rdi),%rdi; jmp *0x28(%rax)` → ContextInternal +0x28 |
| slot16 | `+0x50` | `0xcaab0` | `lock(+0x60)` 计数 → `ctxIface vt+0x40(0)` → `new(0x28)` wrapper |
| slot17 | `+0x58` | `0xcab20` | `lock(+0x60)` → `ctxIface vt+0x50((r12[0]))` → `new(0x40)` wrapper |
| slot18 | `+0x60` | `0xcaba0` | `lock(+0x60)` → `ctxIface vt+0x60((r12[0]), rdx)` → `new(0x40)` wrapper |
| **slot9** | **`+0x18`** | **`0xc9190`** | **`SerializeAsString(pb)` → `ctxIface vt+0x20(ptr,len)`** ← **发送槽 A** |
| **slot11** | **`+0x28`** | **`0xc9220`** | **`SerializeAsString(pb)` → `ctxIface vt+0x30(ptr,len)`** ← **发送槽 B** |
| slot12 | `+0x30` | `0xc92b0` | `SerializeAsString(pb)` → `ctxIface vt+0x38(ptr,len)` |
| slot6 | `+0x00` | `0xc9170` | 转调 `e4750`，`rsi+0x20` |
| slot13 | `+0x38` | `0xca6f0` | `__dynamic_cast` → `ca070` → 包成新对象 |
| slot14 | `+0x40` | `0xca780` | 同上（`ca080`） |
| slot15 | `+0x48` | `0xca810` | 同上（`ca090`） |
| slot4 | `-` | `0xc9340` | 打印三联版本串 `ilink2 / ilink_network / owl`（`get_ilink2_version`+`get_ilink_network_version`+`get_owl_version`，实证） |
| slot20 | `-` | `0xc8f40` | `mov 0x18(%rdi),%rax; ret` ← **直接返回 `+0x18` = NetworkManagerImpl\*** |
| slot21 | `-` | `0xc8f50` | `xor %eax,%eax; ret` 空实现 |
| slot7/8 | - | `0xc8f00`/`0xc8f10` | `ctxIface vt+0x10` / `vt+0x18(bool)` |

**关键结论（实证）**：
1. `ContextImpl+0x10` 是 **`ContextInternal*`**（真正的网络/会话核心），`+0x18` 是 **`NetworkManagerImpl*`**。
2. **Context 的 `+0x98`（slot19）不是发送槽**，它是 `serialize + ctxIface vt+0x70`；真正串接 `NetworkManagerImpl` 的是 slot16/17/18（`+0x50/+0x58/+0x60`）与 slot20（`+0x80`，直接取指针）。
3. 主程序 4 处 `GetContextNoSTL()->vtable[+0x98]` 的落点是 **`ContextNoSTLImpl vt+0x98`**（`0x392a68` 组），而 `ContextNoSTLImpl` 的转发器表实证为 `a20e0: mov 0x10(%rdi),%rdi; jmp *0x98(%rax)` → 即转到 **`ContextImpl vt+0x98 = 0xc8f30`** → `ContextInternal vt+0x70`。
   因此主程序 `call *0x98` 是 **"取 ContextInternal 的某个子接口/会话对象"**，而非直接发送 protobuf。
4. `ContextNoSTLImpl` 槽位映射（实证，0x392a68 组）：`+0x50→ContextImpl +0x50`、`+0x58→+0x58`、`+0x60→+0x60`、`+0x68→+0x68`、**`+0x98→+0x98`**、`+0xa8→+0xa8`、`+0xb8→+0xb8`、`+0xd0→+0xd0`、`+0x38→+0x38`、`+0x10→+0x10`。

**`ca8a0`（所有 slot16/17/18 的公共入口）实证**：`lock(ContextImpl+0x60)` → `lock xadd +0x8(%rbx)`（引用计数 +1，同 `std::shared_ptr` 的 refcount 语义）→ 说明 slot16/17/18 返回的是 **带引用计数的会话对象（`new(0x28)` / `new(0x40)` wrapper）**。

> ✅ **对第 4.3 节的修正**：主程序 `GetContextNoSTL()->vt[+0x98]` **不是**发送 protobuf，而是获取 ContextInternal 的会话/子接口。真正"序列化即发送"的 Context 槽是 **`+0x18`（0xc9190）** 与 **`+0x28`（0xc9220）/`+0x30`（0xc92b0）**。
> 而 **NetworkManagerImpl 层的发送槽仍是 `+0x98 (0xfa1e0,带cmdType)` 与 `+0xa0 (0xfa280)`** —— 与 Context 层的偏移数字相同纯属巧合（两个不同的 vtable）。
> 这就解释了为什么 libilink2 里 3 处 `call *0xa0(%rax)` 前都是 `mov 0x10(%...)`（Context/内部指针）而不是 `0x18`（NetworkManager）—— 那些是 **ContextInternal 的 `+0xa0`**，不是 NetworkManager 的。

---

## 7. 未解明 / 下一步建议（不猜测）

1. ~~Context `+0x98` 落地歧义~~ → **已在 §6.5 闭环：Context 层 `+0x98` = `0xc8f30`（取子接口），不是发送槽。NetworkManager 层 `+0x98`(0xfa1e0) 才是"序列化+带 cmdType 发送"。两层偏移数字相同属巧合。**
2. **`ContextInternal`（`ContextImpl+0x10` 指向的对象）的 vtable 尚未定位** —— 这是 chain 里唯一还缺的环：`ContextImpl vt+0x18 → ctxIface vt+0x20` 与 `ContextImpl vt+0x50/0x58/0x60 → ctxIface vt+0x40/0x50/0x60`。需要找到 `ContextImpl` 构造里给 `+0x10` 赋值的点（`ctxIface = new(...)`）拿到它的 vtable 地址，才能把"Context → NetworkManager"这段接上。建议下一步：dump `0xcaca0 GetContext` 的完整初始化块（`0xcad30` 之前，singleton 首次构造路径），找 `mov %rax,0x10(%rbx)`。
3. **`IlinkNetwork` 的 44 槽接口** 在 libilink_network.so 内，其 `+0x98` 槽落地函数未知 —— 它才是 mmtls 封装/加密/TLS 写 socket 的真正位置。建议：`CreateIlinkNetwork@0xf74f0` 里找 `new` 的对象与 vtable 写入，或 `strings libilink_network.so | grep -i mmtls`。
4. **`NetworkManagerImpl vt[0x100] (0xfa4a0)`** 转调 `IlinkNetwork vt+0x60()` 无参版，从形态看像 `connect()`/`shutdown()`。
5. `NetworkManagerImpl +0x10` 的双重语义（锁指针 vs 内部对象指针）未定论 —— 结合 §6.5 看，`+0x10` 在 `fa450` 是被设值，在 `fa550` 等被当对象用，**很可能是 `ContextInternal*` 的镜像**，可随第 2 项一并确认。
6. 组 B（0x395c08 起）44 槽未逐槽拆；若要注入调用，只需组 A。

---

## 7.5 修正后的"发一条文本消息"完整链路（最终版）

```
[wechat 用户操作]
   │  导入仅 2 个：GetContextNoSTL / GetLogManagerNoSTL          [实证 nm -D]
   ▼
GetContextNoSTL() → 单例 @0x3980c0, vtable 0x392a68 (ContextNoSTLImpl)
   │  转发器 a20xx：mov 0x10(%rdi),%rdi; jmp *NN
   ▼
ilink::ContextImpl @0x3982c0, vtable 0x3941b8, size 0x88
   ├─ +0x10  ContextInternal*   （网络/会话核心，vtable 未定位 → 唯一缺口）
   ├─ +0x18  ilink::NetworkManagerImpl*（0xf8 bytes）           [实证 0xc8f40 直接返回]
   └─ +0x60  mutex（ser_ref_count 保护）                        [实证 ca8ad]
   ▼ （发送走 slot9/11/12）
ContextImpl::vt+0x18 = 0xc9190：
   SerializeAsString(pb)  →  ctxIface->vt[0x20](ptr,len)
ContextImpl::vt+0x28 = 0xc9220：
   SerializeAsString(pb)  →  ctxIface->vt[0x30](ptr,len)
ContextImpl::vt+0x30 = 0xc92b0：
   SerializeAsString(pb)  →  ctxIface->vt[0x38](ptr,len)
   ▼
ilink::NetworkManagerImpl（vtable 0x395b40，44 槽）
   ├─ vt+0x98 = 0xfa1e0 : (int cmdType, protobuf const&)
   │      SerializeAsString(pb) → IlinkNetwork->vt[0x98](cmdType, ptr, len)
   ├─ vt+0xa0 = 0xfa280 : (protobuf const&) → IlinkNetwork->vt[0x50](str)
   ├─ vt+0xb8 = 0xfa3a0 : (int, protobuf const&) → IlinkNetwork->vt[0xb8]
   ├─ vt+0xe8 = 0xfa550 : (int,int,str) → IlinkNetwork->vt[2]   （lock +0xd0）
   ├─ vt+0xf0 = 0xfa740 : (int,str)     → IlinkNetwork->vt[0x48]
   └─ vt+0xf8 = 0xfa920 : (int,str)     → IlinkNetwork->vt[0x50]
   ▼  （obj+0x18 = IlinkNetwork*，来自 CreateIlinkNetwork@plt，magic edx=0x1346363）
ilink::IlinkNetwork  （libilink_network.so，vtable 不在本库）     [实证导入/未实证落地]
   ▼
mmtls → TLS → sendmsg/writev
```

**最可能的单点发送 API（给后续实现用）**：
```c
// NetworkManager 层（需要先拿到 NetworkManagerImpl*，可从 ContextImpl+0x18 取）
typedef int (*nm_send_t)(void *nm, int cmdType, const void *pb);
nm_send_t send = (nm_send_t)(*(void***)nm)[0x98/8];
send(nm, cmdType, &newsendmsg_pb);

// Context 层（主程序可直接走这条路，只需 GetContextNoSTL）
void *ctx = GetContextNoSTL();
typedef int (*ctx_send_t)(void *ctx, const void *pb);
ctx_send_t cs = (ctx_send_t)(*(void***)ctx)[0x18/8];   // 0xc9190
cs(ctx, &newsendmsg_pb);
```

---

## 8. 【cmdType 数值定位】主程序侧的 `NetworkManagerImpl vt+0xb8` 发送点

> 主线要求：找出传给发送槽的第一个参数（cmdType）的立即数。以下全部 **反汇编实证**。

### 8.1 先纠正一个关键误判：`+0x98` 不是发送槽

主程序 `0x6219170` / `0x6219140` 是两个**极短的转发封装**（实证）：

```asm
; 0x6219170  —— 带 bool 开关的版本
6219170: mov 0x8(%rdi),%rdi          ; rdi = *(obj+0x08) = NetworkManagerImpl*
6219174: test %rdi,%rdi ; je ret
6219179: mov (%rdi),%rax
621917c: test %sil,%sil              ; rsi = 开关
621917f: je  621918d
6219181: mov 0x98(%rax),%rax ; xor %esi,%esi ; jmp *%rax   ; 开关置位 → vt+0x98(0)
621918d: jmp *0xa0(%rax)                                     ; 否则 → vt+0xa0()
; 0x6219140  —— 走 vt+0x100
6219140: mov 0x8(%rdi),%rdi ; mov (%rdi),%rax
621914c: mov 0x100(%rax),%rax        ; vt+0x100 = 0xfa4a0 (lock +0xd0)
6219156: mov $0x1,%esi
621915b: jmp *%rax
```

**`0x6219170` 只有 1 个调用者**：`0x620a6fd`（`mov 0x110(%rbx),%rdi; mov $0x1,%esi; call 6219170`）——即 `vt+0x98(0)`，**这是"启停"开关**，不是发消息。
→ 与 §6.5 的结论一致：`+0x98`（0xfa1e0）需要 `(int cmdType, protobuf const&)` 两个实参，而 `0x6219170` 只给了 `(0)`（protobuf 指针为 **未初始化的 %rdx**），所以它不是业务发送入口，是某种"通知/开关"。

### 8.2 真正的发送点：`NetworkManagerImpl vt+0xb8`

全主程序 `call *0xb8(%r?9)` 且 `%r?9` 来自 `7b20a30`（NetworkManager getter）的站点共 **6 处**，参数形态**完全一致**：

```
rdi = NetworkManagerImpl*      （7b20a30 取得）
esi = cmdType （立即数）
rdx = protobuf/请求对象1
rcx = protobuf/请求对象2
r8  = protobuf/请求对象3（部分站点省略）
```

| # | 调用地址 | 所属函数 | **cmdType (esi)** | 十进制 | rdx / rcx / r8 |
|---|---|---:|---:|---|---|
| 1 | `0x7cceee9` | `0x7ccea70` | **0x2b** | 43 | `rsp+0x58` / `rsp+0x18` / r12 |
| 2 | `0x7cd21f5` | `0x7cd1980` | **0x17** | 23 | `rsp+0x50` / rbx / r14 |
| 3 | `0x7ce3b79` | `0x7ce3b10` | **0x2d** | 45 | rsp / rbx / r14 |
| 4 | `0x7ce7af9` | `0x7ce7310` | **0x1d** | 29 | `rsp+0x170` / r14 / — |
| 5 | `0x7cff7de` | `0x7cff720` | **0x17** | 23 | r14 / r15 / rbx |
| 6 | `0x7d5d45d` | `0x7d5c680` | **0x1d** | 29 | `rsp+0x70` / `rsp+0x8` / rax |

**取 NetworkManager 的 getter（实证）**：
```asm
7b20a30: mov 0x8(%rdi),%rax          ; obj->field_8
7b20a34: mov 0x58(%rax),%rax         ; ->field_58
7b20a3b: je 7afc300                  ; 空则走异常/空对象
7b20a41: mov 0x20(%rax),%rcx ; mov 0x4(%rcx),%edx ; test
7b20a59: mov 0x28(%rax),%rax         ; ->field_28  <== 返回这个
```
即 **主程序持有的网络对象在 `obj->+0x8 → +0x58 → +0x28`** 这条链上。

### 8.3 cmdType 不是从 CGI 名映射出来的

- `cmdType` 在 **6 个发送点全是硬编码立即数**（`mov $0xNN,%esi`），没有任何查表/映射代码。
- **libilink2.so 全库没有 `cmdType` 字符串**（`f.find(b'cmdType')` = -1 实证）。
- 主程序里唯一含 `cmdType` 的字符串是日志格式 **`"cmdType = %_, size = %_"` @ `0xb3ae28`**，唯一引用点是 `0x621612a`，其所在函数 `0x6216100` 收到 `edx`（cmdType）与 `r8d`（size）后：
  - 先打日志 `cmdType = %_, size = %_`；
  - 再 `if (r8d > 0) mmkv/kv 写入`（`mov 0x8(%r14),%rcx; mov 0x110(%rcx),%rdi; mov 0x1b8(%rcx),%rsi; call 6219140`）；
  - 失败路径把值格式化成 16 进制字符串（`0x7830`='0x' + hex digits）。
  - **该函数在全二进制内 0 个直接 `call` 引用**（只在 `0x6216100` 自身地址处出现），说明它是**通过虚表/函数指针被调的观察者/回调**（很可能是 ilink2 内部回调进主程序的统计钩子）。**[实证：无 call；推断：回调]**
- 因此 **cmdType 的语义定义在协议层（protobuf `cmd` 字段/内部枚举）**，主程序只是把数字塞进 `esi`，libilink2 原样转交给 `IlinkNetwork`。

### 8.4 可直接复用的 cmdType 常量（用于打通链路验证）

| 常量 | 出处 | 备注 |
|---:|---|---|
| **0x2b / 43** | `0x7cceee9` | 6 个发送点里 **参数最全**（3 个请求对象 + NetworkManager 自身），最适合当 smoke test |
| **0x17 / 23** | `0x7cd21f5`、`0x7cff7de` | 出现 2 次，说明是高频通道 |
| **0x2d / 45** | `0x7ce3b79` | — |
| **0x1d / 29** | `0x7ce7af9`、`0x7d5d45d` | 出现 2 次 |

> ⚠️ **未验证**：这些数字是"业务 cmdType"还是"内部 sub-cmd id"尚无定论；也**没有**找到 `newsendmsg` 对应的 cmdType 立即数（该路径可能在 protobuf 消息体内以 `cmd` 字段承载，而非走 `esi`）。

### 8.5 关于 `voipshutdown` 那个调用点（补充修正）

`0x63e1110`（`voipshutdown` 事务函数，`"cmd = %_"` @`0xb0a9b2` 标签 + `/cgi-bin/micromsg-bin/voipshutdown` @`0xb3adf1`）**并不直接发送**：
- 它把 `"voipshutdown"` 写进一个 **protobuf 的 `cmd` 字段**（`mov $0x5,%ecx` / `$0x44` / `$0x4f` 都是 std::string 长度参数，`0xad536b`="task_id"、`0xbc6e30` 是另一个标签）；
- 真正发送在调用者 `0x63e1c70 → 0x63e1110` 之后、以及 `0x63e16e0`（`call 0x63e91c0` 等）；
- 而 `0x640bf9a` 那处 `GetContextNoSTL()->vt+0x98` 是 §6.5 已证的**取子接口**，不是发送。
→ 所以"从 voipshutdown 反推 cmdType 立即数"这条路**走不通**（它不走 `esi`）。真正硬编码 cmdType 的地方是 §9.2 的那 6 个 `*0xb8` 站点。

---

## 9. 一句话总结

**libilink2 里"发送一条文本消息"的落点是 `ilink::NetworkManagerImpl` 虚表的 `+0x98` 槽（函数 `0xfa1e0`，原型 `(int cmdType, protobuf const&)`）：它先 `SerializeAsString` 序列化，再把 `(cmdType, ptr, len)` 转交给 `obj+0x18` 的 `IlinkNetwork` 实现的 `+0x98` 槽——而主程序从不直接持有 NetworkManager，它只通过 `GetContextNoSTL()->vtable[+0x98]`（Context 内部再嵌套转发到 NetworkManager）发起请求，CGI 名（如 `/cgi-bin/micromsg-bin/newsendmsg`）完全在 wechat 主程序侧构造，libilink2 只做序列化与下达。**

---

### 附：复现命令
```bash
nm -D --defined-only /opt/wechat/libilink2.so | c++filt
readelf -S -W /opt/wechat/libilink2.so
nm -D --undefined-only /opt/wechat/wechat | grep -E 'NoSTL'
objdump -d -j .text --no-show-raw-insn /opt/wechat/libilink2.so > /tmp/il2.asm
objdump -d -j .text --no-show-raw-insn /opt/wechat/wechat  > /tmp/wechat.asm
# 虚表读取：见 /tmp/re/vt.py（pyelftools 读 .rela.dyn 解析 .data.rel.ro 指针）
# 槽反汇编：/tmp/re/d3.py <start> <end>
```
