# 发送网络栈的真实位置（gdb 实证）

## 一、实验方法

`gdb -p <pid>`，在 `writev` 下断点，过滤 `fd=91`（微信唯一长连接），
打印完整调用栈。纯观察，不修改、不注入。

## 二、结果：5 次 writev(91) 的调用栈完全相同

```
#0  __GI___writev (fd=91, iov=0x7c4ec404a1b0, iovcnt=1)
#1  0x00005651e209d7cb        ← wechat 内
#2  0x00005651e2098d62        ← wechat 内
#3  0x00005651e1acfd81        ← wechat 内
#4  start_thread
#5  clone3
```

### 换算为文件偏移

| 帧 | 运行时地址 | 文件偏移 |
|---|---|---|
| #1 | `0x5651e209d7cb` | **`0x6fcd7cb`** |
| #2 | `0x5651e2098d62` | **`0x6fc8d62`** |
| #3 | `0x5651e1acfd81` | **`0x69ffd81`** |

**三帧全部在 `wechat` 主程序的 `.text` 内，无一落在任何 .so 中。**

## 三、决定性结论

### 发送网络栈在 wechat 主程序里，不在 ilink

之前所有基于 `libilink_network.so` 的推断（`Channel::BuildWriteBuffer @0x26e5d0`、
`AesGcmCrypter::Encrypt @0x2654a0`）**都不是实际发送路径**。

### 实证：`Encrypt @0x7c4f392654a0` 零命中

在同一断点实验里，`Encrypt` 入口断点在 90 秒内**一次都没被命中**，
即使期间发了消息。彻底否定。

## 四、三层虚调用结构

### 帧 #3：`0x69ffd50`

```asm
0x69ffd50: push %r14
0x69ffd52: push %rbx
0x69ffd53: sub  $0x68,%rsp
0x69ffd57: mov  %rdi,%rbx        ; 保存 this
0x69ffd5a: call ...
0x69ffd62: mov  %rbx,%rdi
0x69ffd65: mov  (%rbx),%rdi      ; 取 vptr
0x69ffd68: mov  (%rdi),%rax
0x69ffd6a: call *0x10(%rax)      ; 虚调用 vt+0x10
```

### 帧 #2：`0x6fc8d62`

```asm
... 4c 89 f7        mov %r14,%rdi
... 89 ee           mov %ebp,%esi
... ff 50 30        call *0x30(%rax)    ; 虚调用 vt+0x30
```

### 帧 #1：`0x6fcd7cb`

```asm
48 8b 07           mov (%rdi),%rax
31 f6              xor %esi,%esi
4c 89 ea           mov %r13,%rdx
ff 50 18           call *0x18(%rax)    ; 虚调用 vt+0x18
```

**三层全是虚调用**，最终到达 `writev`。

## 五、这意味着什么

### 好消息

1. **发送路径完全在 `wechat` 里** —— 不需要跨库追踪
2. **明文一定在这三层调用链下游的某个缓冲区** —— 只要在 `writev` 前一刻读 `iov_base` 即可
3. **可以用 gdb 在 `writev` 断点直接读取明文？** —— 不能，`iov_base` 已是密文

### 关键问题：明文在哪一层变密文？

三层虚调用 → `writev`。加密发生在其中某一层。

**可以直接验证**：在这三帧的每一帧，读取 `iov_base` 指向的内容，
看哪一层是明文、哪一层变密文。

### 可执行的下一步

在 `writev(91)` 断点处：
1. 读 `iov_base`（密文，已知）
2. 用 `up` 逐层上溯，每层检查寄存器中的缓冲区
3. 找到第一层出现明文的帧

**这是确定性实验，一定能定位加密边界。**

## 六、与前 8 条路线的关系

| # | 路线 | 状态 |
|---|---|---|
| 1-8 | 之前所有路线 | 已否定 |
| **9** | **strace / gdb 观察 `writev(fd=91)`** | **✅ 成功捕获真实发送** |
| **10** | **gdb 逐层上溯找明文边界** | **待执行，确定性可行** |

## 七、诚实声明

- 前 8 条路线的失败，根源是**都假设发送走 `libilink_network.so`**
- 本次 gdb 调用栈实证：**发送走 `wechat` 自己的网络栈**
- 这个发现改变了整个技术方向
- 但**仍未拿到明文**，第 10 条路线待验证
