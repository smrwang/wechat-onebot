# 核心发现：133 个 protobuf 消息类已定位

## 方法

`libilink2.so` 的 `.data.rel.ro` 段（0x38bc00-0x396658）里存着 140 个 vtable。
每个 vtable 的 `+0` 槽被重定位到 `MessageLite::SerializeWithCachedSizesToArray`，
`+3` 槽指向该类的 typeinfo。

typeinfo 布局（Itanium C++ ABI）：
```
typeinfo+0x00 → vtable for __cxxabiv1::__class_type_info
typeinfo+0x08 → 类型名字符串指针
```
顺着 `+0x08` 读 C 字符串，再用 `c++filt` demangle，就得到全部类名。

**133/140 成功解析**（7 个无 typeinfo，应为 `BaseResponse` 之类的特殊实例）。

## 消息类清单（节选，与发送相关）

| vtable 槽 | 类名 |
|---|---|
| 0x3949f8 | `ilink::IlinkAddMsgCmd` ← **发送消息命令** |
| 0x391b78 | `ilink::AddMsgCmd` |
| 0x38f850 | `ilink::IlinkAppMessage` |
| 0x391b00 | `ilink::MsgIotAppMsg` |
| 0x394980 | `ilink::IlinkMsgIotAppMsg` |
| 0x394ea8 | `ilink::IlinkBypassMsgItem` |
| 0x394f20 | `ilink::IlinkBypassMsgList` |

其他关键类：`BaseResponse`、`EncryptInfo`、`LoginResult`、`AuthSectResp`、
`NetworkSectResp`、`IlinkUserInfo`、`CloudCgiRequest`、`IlinkC2CUpload`。

## 二进制里的实证字符串

```
N5ilink9AddMsgCmdE        ← AddMsgCmd 的 mangled 名
N5ilink14IlinkAddMsgCmdE  ← IlinkAddMsgCmd 的 mangled 名
FAILED to parse AddMsgCmd proto   ← 真实错误字符串，证明该类用于消息解析
```

## IlinkAddMsgCmd 对象结构

- 对象大小 **0x60 = 96 字节**（证据：析构函数 `mov $0x60,%esi` 传给 `operator delete`）
- vtable 15 槽，布局：
  ```
  [-4] 0x0e3570   基类偏移/typeinfo 前项
  [-3] 0x0d7b80   ← 实际是 ParseFromArray（反汇编证实）
  [-2] 0x0ce5c0   析构
  [-1] 0x0d5310   New()
  [ 0] ——         Serialize（GOT，运行时填）
  [+1] 0x0cc140   ByteSize 系
  [+3] 0x394450   typeinfo
  [+4] 0x0e3770   dtor
  [+5] 0x0e3790   dtor+delete
  ```

## 字段解析证据（ParseFromArray @ 0x0d7b80）

```asm
movzbl (%rdx),%esi      ; 读 tag
shr    $0x3,%eax        ; field_number = tag >> 3
and    $0x7,%edx        ; wire_type   = tag & 7
cmp    $0x2,%eax        ; field 2 ?
je     ...
cmp    $0x3,%eax        ; field 3 ?
je     ...
cmp    $0x1,%eax        ; field 1 ?
je     ...
cmp    $0x4,%edx        ; wire_type==4 → end group
je     ...
call   WireFormatLite::SkipField   ; 未知字段跳过
```

**结论**：`IlinkAddMsgCmd` 有 4 个可识别字段（1..4），其中：
- field 1 是 length-delimited（wire_type=2）
- 标志位存在 `+0x24` 偏移（`orl $0x1,0x24(%rbx)` = "has_field1"）

## 为什么 GOT 搜不到 RIP 相对引用

140 个 Serialize 槽全在 `.data.rel.ro`，而 `.text` 里搜不到指向它们的
rip-relative 指令。说明调用是**通过虚表间接调用**（`call *(%rax)`），
这是正常 C++ 多态，不是异常。

## 下一步（已明确）

1. 反汇编 `IlinkAddMsgCmd` 的 Serialize 实现 —— 需先确定它在哪个函数
   （不在 vtable 的 +4/+5 槽，那两个是析构）
2. 用已确认的字段号 + wire type 手工构造 protobuf，对照 ParseFromArray 验证
3. 找**谁构造了 IlinkAddMsgCmd**（即业务层 → 消息对象），这是重放的关键

## IlinkAddMsgCmd 字段结构（完整还原）

### 构造函数（0xe35e0，初始化在 0xe3590）

```asm
mov  0x2b3581(%rip),%rax   ; 加载空 string 单例
movq $0x0,0x08(%rdi)       ; field 1 置空
movq $0x0,0x38(%rdi)
movq $0x0,0x40(%rdi)
movq $0x0,0x48(%rdi)
movq $0x0,0x50(%rdi)
mov  %rax,0x10(%rdi)       ; +0x10 = 空 string 单例（field 2 的 SSO 缓冲）
mov  %rax,0x18(%rdi)
mov  %rax,0x20(%rdi)
mov  %rax,0x28(%rdi)
mov  %rax,0x30(%rdi)
movl $0x0,0x58(%rdi)
ret
```

对象大小 **0x60 = 96 字节**（析构 `mov $0x60,%esi` → `operator delete`）。

### 字段表（ParseFromArray @ 0xd7b80 反汇编实证）

| 字段 | wire_type | 类型 | 偏移 | 证据 |
|---|---|---|---|---|
| 1 | 2 | `string` | +0x08 | `call WireFormatLite::ReadString` |
| 2 | 0 | `varint` | +0x10 | `test %edx,%edx` (wt=0) + `mov %rax,0x10(%rbx)` |
| 3 | 2 | `bytes` | +0x18 | `call WireFormatLite::ReadBytes` |
| 4 | 2 | `bytes`/`string` | +0x20 系 | 跳转到 0xd7f86 |

`has_*` 标志位图存于 **+0x24**：
- field 1 → `orl $0x1`
- field 2 → `orl $0x2`
- field 3 → `orl $0x4`

### 字段分派逻辑（0xd7bb5 起）

```asm
movzbl (%rdx),%esi    ; 读 tag
mov    %esi,%eax
shr    $0x3,%eax      ; field_number
mov    %esi,%edx
and    $0x7,%edx      ; wire_type
cmp    $0x2,%eax      ; field 2
cmp    $0x3,%eax      ; field 3
cmp    $0x1,%eax      ; field 1
cmp    $0x4,%edx      ; wire_type 4 = end-group
call   WireFormatLite::SkipField   ; 未知字段跳过
```

### 运行时验证

从真实进程（pid=411971）的 `/proc/<pid>/mem` 读到 vtable 已完全解析：

```
IlinkAddMsgCmd vtable @ 0x7c4f39f949d8
  [ 4] 0x7c4f38c19da0  →  libilink_protobuf.so + 0x19da0
                          = MessageLite::SerializeWithCachedSizesToArray
```

**证明**：libilink2 的消息类在运行时确实绑定到 libilink_protobuf 的序列化实现，
链路完整，可以在序列化层拦截。

### 未找到实例

在 rw 内存段里搜 vtable 指针，**0 个实例**。
说明 IlinkAddMsgCmd 只在真正发起发送时创建——当前未触发。
