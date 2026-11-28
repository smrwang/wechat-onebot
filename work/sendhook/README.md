# 发送链路观察器

## 为什么旧方案不成立

旧 `capture.c` 挂钩 `writev`。实测证据推翻了它：

```
strace -f -p <wechat> -e trace=network -c
  54 calls  sendmsg     ← 全部网络 I/O 走这里
   0 calls  writev
```

而且 `mars`/`mmtls` 在**用户态**就完成加密（`libilink2.so` 里静态链接），
所以系统调用层只能看到密文。旧方案从原理上就抓不到明文。

## 现在的挂钩点

`libmmmojo.so` 的 `SendMMMojoWriteInfo`，这是 IPC 请求出口，
发生在加密之前。

证据链：

| 项 | 证据 |
|---|---|
| 符号未剥离 | `nm -D libmmmojo.so` 有 24 个导出，含 Send/Get/Create 全套 |
| 调用方 | `nm -D --undefined-only wechat` → `U SendMMMojoWriteInfo` |
| 绑定方式 | `readelf -r wechat` → `R_X86_64_JUMP_SLOT`（PLT 延迟绑定） |
| 可被 PRELOAD 拦截 | JUMP_SLOT 走 `_dl_lookup_symbol_x`，GOT 解析优先 PRELOAD |
| ABI | 反汇编：`rdi`=ctx，`rsi`=info；两者为 NULL 早退；返回恒 0 |

## 已完成的验证

- [x] Hook 编译（`sendhook2.so`，`-Wall` 零警告）
- [x] 加载进微信主进程（`/proc/<pid>/maps` 5 段）
- [x] 不影响微信启动与登录（数据目录、socket、容器读取均正常）
- [x] 加载标记写入（多进程架构下每个子进程都打标记）
- [ ] **观察到 SendMMMojoWriteInfo 实际调用** ← 需要一次真实发送

当前 `GOT[0x8b8a0] = 0x818f230` 仍是未解析的 PLT stub，
证明该符号**从未被调用**——这也解释了为什么日志里只有 `[load]`。

## 安全边界

- 不修改参数、不修改返回值、不吞异常
- 只记录元信息（pid / 句柄地址），**不落任何正文**
- 总开关 `WXOB_SENDHOOK=1`，默认关闭
- 启动失败自动回滚到无 Hook 模式

## 用法

```bash
./restart_wechat.sh              # 正常启动（无 Hook）
./restart_wechat.sh --hook       # 带观察器启动
cat /tmp/wxsendhook/calls.log    # 查看记录
```
