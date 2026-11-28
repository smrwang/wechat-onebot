# Scan 并发模型修复：数据竞争 + 重入死锁

> 独立审计（子代理）用探针实证了 `MemPageSource` 的两个并存缺陷。
> 这份文档记录为什么必须**一起修**，以及修复后的并发契约。

## 1. 两个缺陷

### C-1 数据竞争（已实证 DATA RACE）

`Scan()` 在**锁外**写共享字段：

```go
m.debugTalkers = talkerIdx       // 无锁写
m.debugTables  = tblList         // 无锁写
```

而读者 `DebugAttribution()` 持 `RLock` 读它们。探针输出：

```
WARNING: DATA RACE
Read at ... by goroutine N:
  wechat.(*MemPageSource).DebugAttribution()  memsource.go:1691
Previous write at ... by goroutine M:
  wechat.(*MemPageSource).Scan()              memsource.go:550
```

`StartAutoScan` 的 15s ticker 让这条路径**必然**被走到。

### C-2 重入死锁

同一函数里：

```go
m.mu.Lock()          // 842 行附近
...
m.mu.RLock()         // 曾经的 795 行：想读 m.nick
m.mu.RUnlock()
...
m.mu.Unlock()
```

Go 的 `sync.RWMutex` **不可重入**。同 goroutine 先 Lock 再 RLock：
- 若期间无其他写者排队 → 可能侥幸通过
- 若有写者在等 → 新 RLock 排在写者后面 → **永久阻塞**

后果非常恶劣：**进程静默退出**（exit=0、无 panic、无日志、`/health` 继续绿）。
本轮开发中这个坑已经实际触发过一次（服务起来后 HTTP 完全无响应，
`docker logs` 只有一个孤儿 health 进程），排查花了很久。

## 2. 为什么必须一起修

这是整件事最关键的一点：

> **单独修 C-1 会立刻触发 C-2。**

因为修 C-1 的自然做法是「把锁外写挪到锁内」：

```go
m.mu.Lock()
...
m.mu.RLock()          // ← 想读 m.msgs 做合并
prev := m.msgs
m.mu.RUnlock()        // ← 这里是重入死锁
```

所以正确的修法不是"补锁"，而是**重构扫描为两个阶段**。

## 3. 修复：两阶段扫描

```go
func (m *MemPageSource) Scan() error {
    // 阶段 A 起点：一次 RLock 取全所需快照
    m.mu.RLock()
    pid       := m.pid
    loginSnap := m.login
    nk        := m.nick
    prevMsgs     := m.msgs
    prevContacts := m.contacts
    prevGroups   := m.groups
    prevSessions := m.sessions
    prevScans    := m.scans
    m.mu.RUnlock()

    // 阶段 A（无锁）：全部在局部变量里采集、解析、合并
    // ... 几百行，不碰任何 m.* 字段 ...

    // 阶段 B（单次写锁）：一次性发布
    m.mu.Lock()
    m.msgs         = msgs
    m.contacts     = contacts
    m.groups       = groups
    m.sessions     = sessions
    m.debugTalkers = talkerIdx
    m.debugTables  = tblList
    m.mu.Unlock()
}
```

**契约**：
1. `Scan` 全程只取两次锁：开头一次 RLock（快照），结尾一次 Lock（发布）
2. 中间**零**共享内存访问
3. 快照取到后，其他 goroutine 怎么改都不影响本轮扫描

修复后的锁位置（`memsource.go`）：

```
384:  m.mu.RLock()     ← 阶段 A 起点
393:  m.mu.RUnlock()
842:  m.mu.Lock()      ← 阶段 B 发布
920:  m.mu.Unlock()
```

## 4. 为什么 `-race` 全绿却抓不到

审计的关键发现：

> 84 个既有用例，没有一个在 `StartAutoScan` ticker 活着时调用
> `DebugAttribution`/`Stats` —— 真实交叉路径完全未被覆盖。

`-race` 只能在**实际并发执行到**时检测。单线程顺序调用两个函数，
即使在同一个 goroutine 里写后读同一字段，也不会报 race。

补的测试（`internal/wechat/race_test.go`）：

```go
// 写者反复 Scan，读者反复调 8 个只读接口，跑 200ms
func TestScanVsReadersNoRace(t *testing.T) { ... }

// 连续 20 次 Scan，10s 超时把死锁转成失败
func TestScanNoReentrantLock(t *testing.T) { ... }
```

## 5. 已修的相关问题

同一轮审计还查出并修了：

| 编号 | 问题 | 修法 |
|---|---|---|
| H-5 | `ChatHistory` 负 offset → `hit[-1:]` panic（**远程可触发**） | 夹到 0 |
| P1 | healthcheck 3.2s，逼近 5s 超时，假绿灯 | health 分支移到初始化之前，60ms |
| P2 | 探活连 `0.0.0.0`（靠内核副作用） | 显式改 `127.0.0.1` |
| P3 | compose 注释声称 no-new-privileges 但没配 | 补上 |

## 6. 未修的（如实记录）

以下问题审计列出但本轮未处理，原因是优先级或需要更长验证周期：

- **H-2 限流不存在**：`docs/01:54` 承诺"20/min、500/day、熔断"，
  代码里 `1405` 常量零引用。发送通道一旦接通就是无节流直发。
  → 这是**文档与实现不符**，必须在发送上线前补齐。
- **M-7 WS 读路径无 deadline**：`grep SetReadDeadline` 全项目为空，
  `docs/02:356` 写的"30s ping / 3 次无 pong 重连"代码里不存在。
  对端静默断网时 `readLoop` 永返，重连永不触发。
- **M-6 `retarget()` 不重置 `Backend.cursor`**：微信重启后新消息永久丢失。
- **M-9 WS 帧长度不校验上限**：64 位长度 `int()` 溢出成负数 → `make()` panic。
- **M-8 `PushEvent` 同步串行**：一个慢 client 拖死事件泵。

这些都记在 `docs/21-concurrency-audit.md` 的完整清单里（37 条），
按审计建议的落地顺序推进。
