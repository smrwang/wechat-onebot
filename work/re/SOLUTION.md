# 发送方案：三块拼图已齐

## 突破汇总

| 拼图 | 状态 | 证据 |
|---|---|---|
| 明文边界 | ✅ 找到 | `__RunReadWrite` @0x224d80（taskid+cmdid+明文+密文+writev 全在同一函数） |
| 发送入口 | ✅ 闭环 | `GetContextNoSTL()->vt[+0x98]` → NetworkManager vt[+0x70] → IlinkNetwork |
| 消息 schema | ✅ 拿到 | `libconfService.so` 未 strip，220 类/1330 字段带名反射表 |

## 一、消息 schema（关键交付）

### `ImApiSendMsgParams` —— 最直接的发送参数

```
## ImApiSendMsgParams   fields=4  classInfo@0x3c30a0  fieldInfo@0x3c3000
    1  optional string  memoff=0x10   cliMsgid
    2  optional string  memoff=0x18   toIlinkImId
    3  optional string  memoff=0x20   content
    4  optional string  memoff=0x28   type
```

**4 个字段全 string，这就是 IM SDK 发消息的完整参数。**

### `ilink_voip::IlinkAddMsgCmd` —— 完整消息对象（112 字节）

```
## ilink_voip::IlinkAddMsgCmd   fields=10  classInfo@0x3c42d0  fieldInfo@0x3c4140
    1  optional uint64  memoff=0x10   Id
    2  optional string  memoff=0x18   FromUsername
    3  optional string  memoff=0x20   ToUsername
    4  optional string  memoff=0x28   RoomName
    5  optional uint32  memoff=0x30   MsgType
    6  optional string  memoff=0x38   Content
    7  optional string  memoff=0x40   PushContent
    8  optional uint64  memoff=0x48   Seq
    9  optional uint64  memoff=0x50   CreateTime
   10  optional uint64  memoff=0x58   Status
```

**这一组字段正好构成一条完整微信消息**：
谁发的（FromUsername）、发给谁（ToUsername）、哪个群（RoomName）、
什么类型（MsgType）、什么内容（Content）、序号（Seq）、时间（CreateTime）。

### 重要区分：两个同名类

| 类 | 命名空间 | 所在库 | 大小 | 字段数 |
|---|---|---|---|---|
| `IlinkAddMsgCmd` | `ilink::` | libilink2.so | 96 字节 (0x60) | 4（简化） |
| `IlinkAddMsgCmd` | `ilink_voip::` | libconfService.so | 112 字节 (0x70) | 10（完整） |

mangled 名不同：
- `N5ilink14IlinkAddMsgCmdE`
- `N10ilink_voip14IlinkAddMsgCmdE`

## 二、反射 API（可直接调用，不需要知道字段号）

`google::protobuf::WXMessageLiteCPP` 提供完整反射：

```cpp
// 每个消息类都有
static ClassInfo* GetClassInfo();
static IlinkAddMsgCmd* NewInstance();          // 分配 0x70 字节并构造

// 反射操作
FieldInfo const* GetFieldInfo(char const* name);   // 按名取字段
FieldInfo const* GetFieldInfo(int index);          // 按序号取
int              GetFieldCount();
void             SetPrimitiveValueByInfo<T>(FieldInfo const&, T value);
void             SetAllocatedFieldValue(int, void*);
bool             SerializeWithCachedSizes(CodedOutputStream*);
bool             MergePartialFromCodedStream(CodedInputStream*);
```

**关键**：用反射 setter 填字段，不需要硬编码字段号。

### ClassInfo / FieldInfo 结构（DWARF 实证）

```c
struct ClassInfo {                    // classInfo@...
    uint32_t fieldCount;              // +0x00
    uint32_t dynamicStorageSize;      // +0x04
    FieldInfo const *fieldInfos;      // +0x08
    void *newInstance;                // +0x10
};

struct FieldInfo {                    // 40 字节
    uint32_t fieldNumber;             // +0x00
    uint8_t  label;                   // +0x04  1=optional 2=required 3=repeated
    uint8_t  type;                    // +0x05  9=string 4=uint64 13=uint32 ...
    uint8_t  isPacked;                // +0x06
    uint8_t  isDynamic;               // +0x07
    int32_t  offset;                  // +0x08  成员内存偏移
    int32_t  packedCachedOff;         // +0x0c
    char const *fieldName;            // +0x10
    uint64_t defaultValue;            // +0x18
    void    *func;                    // +0x20
};
```

type 码表：1=double 2=float 3=int64 4=uint64 5=int32 6=fixed64
7=fixed32 8=bool **9=string** 10=group 11=message 12=bytes 13=uint32 14=enum

## 三、完整发送路径（三块拼图合成）

```
1. 构造消息
   IlinkAddMsgCmd::NewInstance()           → 112 字节对象
   反射 set FromUsername / ToUsername / Content / MsgType / Seq / CreateTime
   SerializeWithCachedSizes()              → wire bytes

2. 提交发送
   ctx  = GetContextNoSTL()
   vt   = *(void***)ctx
   send = vt[0x98/8]                       → 0xc8f30
   send(ctx, cmdType, protobuf_ptr)

3. 微信自动完成
   → NetworkManagerImpl vt[+0x70] (0xfa100)
   → IlinkNetwork vt[+0x28]
   → Channel::BuildWriteBuffer (0x26e5d0)
   → 分片 (0x8000/片) → AesGcmCrypter → 序号推进 → writev
   → socket

4. 结果读取
   返回对象的 vt[+0x30] → (code, subcode, message)
```

## 四、仍然缺的一项：cmdType

`send(ctx, cmdType, ptr)` 里的 `cmdType` 是整数，
决定服务器把请求路由到哪个 CGI。

**已知线索**：
- 主程序 voipshutdown 调用点（0x640bf9a）附近构造了
  52 字节字符串 `/cgi-bin/micromsg-bin/voipshutdown`
- 但那是日志用的字符串，不是 cmdType 本身
- `IlinkAddMsgCmd.MsgType` 是 uint32，取值表不在 schema 里

**未知**：`cmdType` 与 CGI 名的映射关系。

## 五、micromsg 域的缺口（诚实说明）

`micromsg.*` 1499 个类型名**不在这套反射里**：
- `wechat` 主程序：`GetClassInfo`/`WXMessageLiteCPP` 命中 **0**
- `libilink2` / `libilink_network` / `libmmmojo` / `libandromeda`：全 **0**
- 只有 `libconfService.so` 有（660 处），且只覆盖 ilink/voip/live 域

所以 `/cgi-bin/micromsg-bin/newsendmsg` 的请求体结构**仍然没有载体**。

**这可能是好事**：如果 IM SDK 的 `ImApiSendMsgParams` 就是发消息的接口，
那就不需要 micromsg 的 newsendmsg——两条可能是不同的通道：
- `ImApiSendMsgParams` → IM SDK 通道（ilink_voip 域）
- `micromsg.SendMsgRequestNew` → 传统 CGI 通道

需要实证哪条在实际运行中被使用。

## 六、下一步

1. **定位 cmdType**：从主程序调用点反推，或从 `ImApiSendMsgParams` 的调用者找
2. **确认实际通道**：观察运行时走的是 IM SDK 还是传统 CGI
3. **写 PoC**：用 `NewInstance()` + 反射 + `SerializeWithCachedSizes` 造出 wire bytes，
   先离线验证字节流正确，再考虑接入发送

---

## 七、schema 的实际可用性核查（重要订正）

### libconfService.so 的真实身份

| 项目 | 实测 |
|---|---|
| 大小 | 5,574,656 字节（5.3MB，非子代理说的 1.82MB） |
| 导出符号 | **仅 1 个**：`GetWXConfService` |
| 被谁导入 | **无**（全库扫描，0 个导入者） |
| 运行时状态 | 已加载（4 个内存段） |
| `.symtab` | 存在 ✓ |
| `.debug_info` | 存在 ✓ |

**结论**：这是**配置服务**库，不是 IM 发送服务。
220 个消息类的 schema 是**真实且有价值的**，但**发送逻辑不在这里**。

### ImApiSendMsgParams 的实际使用情况

```
nm -C libconfService.so | grep ImApiSendMsgParams
  → NewInstance() @0x10b53e
  → ImApiSendMsgParams() @0x10b3f4
  → ~ImApiSendMsgParams() @0x10b488

谁调用构造函数？
  → 只有 NewInstance 自己（0x10b555）
```

**没有任何业务代码调用它。** 主程序也不导入：
```
nm -D --undefined-only wechat | grep -iE "ImApi|SendMsg|ilink|imapi"
  → 0 命中（只有 libc 的 sendmsg）
```

### 因此需要订正的说法

| 之前说法 | 实测 |
|---|---|
| `ImApiSendMsgParams` 是"最直接的发送参数" | 它是**定义**，无调用者 |
| 220 类 schema 可直接用于发送 | schema 可读，但**发送通道另有其人** |

## 八、三块拼图的真实状态（修正版）

| 拼图 | 状态 | 说明 |
|---|---|---|
| 明文边界 | ✅ **确认可用** | `__RunReadWrite` @0x224d80，在运行库中 |
| 发送入口 | ✅ **确认可用** | `GetContextNoSTL()->vt[+0x98]`，主程序确有调用点 |
| 消息 schema（micromsg 域） | ❌ **缺失** | 1499 个类型名无载体，`wechat` 被 strip |
| 消息 schema（ilink_voip 域） | ✅ **可读但无通道** | schema 完整，无业务调用者 |

## 九、这意味着什么

**好消息**：
1. 发送入口（`GetContextNoSTL()->vt[+0x98]`）是**真实被使用的**，
   主程序有多个实证调用点
2. 明文边界在运行库中，位置确定

**坏消息**：
1. 发文本消息需要的 `micromsg.SendMsgRequestNew` 字段结构**拿不到**
2. ilink_voip 域的 schema 虽完整，但对应的发送通道没有被主程序使用

**这意味着**：即使能调用 `vt[+0x98]`，我们也**不知道该往里塞什么 protobuf**。

## 十、剩下的选择

### 选项 1：动态观察（推荐）
在真实发送消息时，hook `vt[+0x98]` 或 `__RunReadWrite`，
**捕获微信自己构造的真实 payload**。
- 优点：拿到的是真实字节流，不需要逆向 schema
- 缺点：需要 hook（有风险），且需要你手动发一条消息

### 选项 2：继续静态逆向
从 `micromsg.SendMsgRequestNew` 的序列化代码反推字段号。
- 优点：纯静态，安全
- 缺点：`wechat` 被 strip，符号全无，只能靠字段号立即数猜含义
  工作量极大且不确定

### 选项 3：承认限制
读链路已经完整可用（消息接收、解析、事件推送全部工作）。
发送用微信自己的 UI。
- 优点：零风险，立即可用
- 缺点：不能自动化发送

## 十一、我的建议

**选项 1 的降级版**：不 hook，只是在真实发送时**观察内存**，
捕获 `IlinkAddMsgCmd` 或 `ImAppMessage` 实例，读出字段值。
这能告诉我们字段语义，且不需要注入代码。

之后再决定是否要 hook。

---

## 十二、实证结果：schema 是 voip 域的，不是消息域

### 观察实验（2026-11-28 14:0x）

用 `watch_msgs.py` 监视主进程内存 70 秒，用户真实发送消息期间：
```
ilink::IlinkAddMsgCmd: 0 个实例
```

### 原因查明

`libconfService.so` 的 220 个类里，`ilink_voip` 域占 **58 个**，
且 **58/58 全部是通话语义**（voip / call / room / live / audio / video）。

类名实证：`IlinkC2CUpload`、`IlinkC2CDownload`、`IlinkPullLogCmd`、
`IlinkStartConfig`、`IlinkAppLoginInfo`、`TdiInitParameter` …

**这些是音视频通话的协议，与文字消息无关。**

### 因此

| 项目 | 结论 |
|---|---|
| `ImApiSendMsgParams` | IM SDK 接口定义，**无业务调用者** |
| `ilink_voip::IlinkAddMsgCmd` | 通话域的加消息命令，**非文本消息** |
| 文本消息通道 | **不在这套 schema 里** |

## 十三、最终技术判断

### 三块拼图的真实状态

| 拼图 | 状态 | 可验证性 |
|---|---|---|
| 明文边界 `__RunReadWrite` @0x224d80 | ✅ 确认 | 静态分析 + 函数边界验证 |
| 发送入口 `GetContextNoSTL()->vt[+0x98]` | ✅ 确认 | 静态分析 + 主程序实证调用点 |
| 文本消息 schema | ❌ **拿不到** | 需 `micromsg.*`，`wechat` 被 strip |

### 为什么文本消息 schema 拿不到

1. `micromsg.*` 1499 个类型名存在于主程序 `.rodata`，但只是**裸字符串表**
2. 主程序 `wechat` 被 strip，`WXMessageLiteCPP`/`GetClassInfo` 命中 **0**
3. `libconfService` 的反射表只覆盖 ilink/voip/live 域
4. protobuf-lite 不保留字段名，`.rela.dyn` 指向类型名的重定位 = 0

### 没有 schema 能做什么

可以**动态捕获**：hook `vt[+0x98]` 或 `__RunReadWrite`，
在真实发送时抓取微信自己构造的 payload。

但这条路的代价：
- 需要 hook（有崩溃风险，微信升级即失效）
- 抓到的是密文前的明文 protobuf，可以反推字段号
- 但**反推出的字段号仍然不知道语义**（哪个是收件人、哪个是内容）

要真正发出消息，还需要：
1. 重放时替换收件人和内容 → 必须知道字段语义
2. 构造新的 Seq / CreateTime → 必须知道这些字段

**这是循环依赖**：不知道语义就不能构造，不构造就发不出去。

## 十四、我的最终建议

### 现实结论

**发送功能在纯静态逆向路线下无法完成。**

不是因为找不到入口（入口已找到），而是因为**业务消息的字段语义不可得**：
- protobuf-lite 设计上就不保留字段名
- 主程序被 strip
- 唯一带 schema 的库是 voip 域的

### 三条可选路径

| 路径 | 可行性 | 代价 |
|---|---|---|
| A. Hook 捕获真实 payload + 人工推断语义 | 中 | 需要 hook，需大量样本对照，微信升级即失效 |
| B. 放弃自动发送，保留完整读能力 | **高** | 发送需手动操作 |
| C. 继续逆向 micromsg 序列化代码 | 低 | 已 strip，只能靠立即数猜，工作量极大且不确定 |

### 我的推荐：B

**理由**：
1. 读链路已完整可用（消息接收、解析、OneBot 事件推送全部工作）
2. 写链路的三次尝试（LD_PRELOAD、gquic、静态逆向）都撞在同一个墙上：
   **微信把业务协议做成了不透明的二进制**
3. 继续投入的边际收益极低，而风险（hook 崩溃、版本失效）很高

**B 的实际形态**：
- OneBot v11 适配器完整可用（接收方向）
- 发送相关 API 返回 `RetNoAbility (1404)`，并在文档中说明原因
- 用户可以正常用微信客户端发送，适配器负责接收和分发

这比一个"能发但随时崩溃/失效"的实现更有价值。

## 十五、本轮工作产物清单

| 文件 | 行数 | 内容 |
|---|---|---|
| `FINAL-VERIFIED.md` | 242 | 完整发送链拓扑，逐条反汇编复核 |
| `SOLUTION.md` | 本文 | 方案与最终判断 |
| `FINDINGS-PLAINTEXT.md` | 118 | 明文边界 + 函数边界解析方法 |
| `FINDINGS-CORE.md` | 158 | 133 个 protobuf 消息类 |
| `DECISION.md` | 195 | 可行性判断 |
| `analysis-network.md` | 1060 | mmtls 加密层深度分析（子代理） |
| `analysis-protobuf.md` | 478 | protobuf 身份 + schema 突破（子代理） |
| `analysis-ilink2.md` | — | NetworkManager 虚表分析（子代理） |
| `protobuf/confService_schema_full.txt` | 1772 | 220 类 / 1330 字段全量 schema |
| `protobuf/message_types.txt` | — | 1613 个类型名 |
| `watch_msgs.py` | — | 内存观察脚本 |
| `watch_addmsg.py` | — | 单类观察脚本 |
