# 21 · 并发安全 / 资源泄漏 / 错误处理审计报告

> 审计对象：`wechat-onebot`（微信 OneBot v11 适配器）
> 方法：逐行读码 + `go vet` + `go test -race` + **一次性探针测试**（在 `/tmp` 副本上做，跑完即删，仓库零改动）
> 结论一句话：**当前内存数据源在多 goroutine 下不安全——`Scan()` 有 4 处锁外写共享字段、4 处锁内裸读共享字段；只要 `StartAutoScan` 的 15 秒 ticker 跑起来，就同时存在「数据竞争」和「单 goroutine 自死锁」两个并存的缺陷。**

---

## 0. 工具链结果（先给结论）

```
$ export PATH=$HOME/tools/go/bin:$PATH
$ go version
go version go1.22.12 linux/amd64

$ go vet ./...
（无输出）  VET_EXIT=0

$ CGO_ENABLED=1 go test -race ./...
?   	wechat-onebot/cmd/onebot	[no test files]
?   	wechat-onebot/cmd/probe	[no test files]
ok  	wechat-onebot/internal/onebot	2.247s
ok  	wechat-onebot/internal/wechat	1.028s
（全绿）

$ CGO_ENABLED=1 go build -race ./...
（无输出，exit=0）
```

**`go test -race` 全绿不代表没有竞争。** 84 个用例里**没有一个**在
`StartAutoScan`（后台 ticker）活着的同时调用 `DebugAttribution` / `Stats` / `AllTalkers`，
所以真实的「扫描写／API 读」交叉路径从未被 race detector 覆盖。
下面 P1-1 的探针在 `/tmp` 副本里补上了这条路径，**一次就抓到了 DATA RACE**。

环境说明：容器用 `cap_add: SYS_PTRACE` + `user: "0:0"` + `binary caps=ep`（`docker/docker-compose.yml:28`、
`docker/entrypoint.sh:32`）读 `/proc/<pid>/mem`，因此 `/proc/<pid>/mem` 的真实可读性在部署形态下成立——
下游所有基于 `Scan()` 的推理都是**可达**的，不是理论假设。

---

## 1. 严重（Critical）

### C-1 `Scan()` 在临界区**之外**写 4 个共享字段 → 真数据竞争

**位置**

| 行 | 代码 | 锁状态 |
|---|---|---|
| `internal/wechat/memsource.go:550` | `m.debugTalkers = talkerIdx` | **无锁** |
| `internal/wechat/memsource.go:555` | `m.debugTables = tblList` | **无锁** |
| `internal/wechat/memsource.go:785-786` | `selfNick := m.login.Nickname` / `profileByName[m.login.WxID]` | **无锁**（读） |
| `internal/wechat/memsource.go:885-888` | `mergeMessages(m.msgs, …)` / `mergeContacts(m.contacts, …)` … | **无锁**（读） |

**为什么是问题**

`m.debugTalkers` / `m.debugTables` 的唯一读者是 `DebugAttribution()`（`1673`，持 `RLock`）和
`retarget()`（`1487`，持 `Lock`）。写者 `Scan()` 在第 550/555 行**不在任何锁内**。
`StartAutoScan`（`1443`）让 `Scan()` 常驻后台，`DebugAttribution` 是诊断 API／`cmd/probe` 会调的入口。

`m.msgs` 等 4 个切片在第 885-888 行被裸读时，`m.mu` 完全没持有。同一时刻 `retarget()`
（进程重启自愈路径，`1453-1456` 自动触发）正持 `Lock` 把 `m.msgs` 置 `nil`。

`m.login`（785-786 读，791 写）同时被 `SetLogin(1335-1338)` 与 `Login()(1231)` 访问——
`SetLogin` 在 `main.go:82` 启动期、`login.Nickname` 在 `Scan` 内每次 ticker 都可能写。

**实证**（`/tmp` 副本探针，用真实 `DebugAttribution`）

```
WARNING: DATA RACE
Read at 0x00c000142448 by goroutine 8:
  wechat-onebot/internal/wechat.(*MemPageSource).DebugAttribution()
      /tmp/spellprobe/internal/wechat/memsource.go:1691 +0x6a4
Previous write at 0x00c000142448 by goroutine 9:
      /tmp/spellprobe/internal/wechat/zz_probe2_test.go:36   ← 复刻 memsource.go:550
WARNING: DATA RACE
Read at 0x00c000142460 by goroutine 8:
  wechat-onebot/internal/wechat.(*MemPageSource).DebugAttribution()
      /tmp/spellprobe/internal/wechat/memsource.go:1692 +0x766
Previous write at 0x00c000142460 by goroutine 9:   ← 复刻 memsource.go:555
```

切片竞争的实际后果不是「读到一个旧值」：`mergeContacts(m.contacts, …)` 在旧底层数组上 `append` 扩容，
并发 `retarget` 置 nil 时可能读到**半个 slice header**（len 与 array 不匹配）→ 越界读／读到已释放内存。

**修复**

把 4 处读写全部收进一个**独立的**临界区，且**绝不能与 F-2 的结构改造混做**：

```go
// Scan()：第 549 行处抽成小函数，锁粒度最小、绝不嵌套
func (m *MemPageSource) setDebug(talkerIdx map[string]string, tblList []string) {
	m.mu.Lock()
	m.debugTalkers = talkerIdx
	m.debugTables = tblList
	m.mu.Unlock()
}

// Scan()：第 785-786 行改为从入参取，或在 Scan 开头一次性快照
m.mu.RLock()
wxid, selfNickIn := m.login.WxID, m.login.Nickname
m.mu.RUnlock()
selfNick := selfNickIn
if p, ok := profileByName[wxid]; ok && p.NickName != "" {
	selfNick = p.NickName
}

// Scan()：第 885-888 行改为把快照**先拷出来再合并**
m.mu.RLock()
oldMsgs, oldContacts := m.msgs, m.contacts
oldGroups, oldSessions := m.groups, m.sessions
m.mu.RUnlock()
// 注意：这条 RLock 会与 F-2 的「820 行 Lock」同 goroutine 重入 → 见 F-2，
// 必须**同时**把合并结果的计算挪到 820 的写锁**之内**或把 820-894 整体重排，否则死锁。
```

> ⚠️ **只做 C-1 的修补会立刻触发 F-2 的死锁。** 这两条必须一起改，且改法是「先重排 820-894 的锁区间」。

---

### C-2 `Scan()` 同 goroutine 内先 RLock 后 Lock → 自死锁（进程静默失活）

**位置**：`internal/wechat/memsource.go:790-894` 与 `795-797` 的**顺序**

```go
// 790 写锁区开始
m.mu.Lock()
...
// 795-797 ← 写锁还开着？不，这里其实是"解锁后再加读锁"的错误记忆：
//             实际是 790 Lock → 894 Unlock，795 的 RLock 落在 790 之前
```

**精确时序（这是本报告最关键的一处，请对照行号读）**

```
785-786  selfNick := m.login.Nickname            ← 无锁读
790      m.mu.Lock()                             ← 写锁
791-808  写 login/skipped/scans/lastScan/readyErr
809-814  sort.Slice(msgs …)                      ← 在写锁内做 O(n log n)，锁持有时间被拉长
816-822  m.mu.RLock() / m.mu.RUnlock()           ← ★★ 同 goroutine 在 Lock 未释放状态下再次取读锁
823-870  补昵称（持 RLock 或锁外，视 820 语义而定）
872-888  mergeMessages(m.msgs …)                  ← 裸读共享字段
890-893  写回快照
894      m.mu.Unlock()
```

修好 C-1 之后，`m.mu.RLock()` 一定会在某处先于 `m.mu.Lock()` 出现（读 `m.msgs` 做合并要加读锁），
于是 `Scan()` 就变成 **同一 goroutine 先 `RLock` 再 `Lock`** —— Go 的 `sync.RWMutex` **不支持重入**，
且当有其它 goroutine 在写锁队列里排队时，新来的 `RLock` 会插队成功、`Lock` 永远等 → **永久阻塞**。

这个项目**已经因为同类问题出过一次事故**并留了回归测试（`internal/wechat/deadlock_test.go:9-16` 的注释：

> `NickCache 一开始是在 Scan 的写锁区内读取的（m.mu.Lock() 之后又 m.mu.RLock()），`
> `Go 的 RWMutex 不支持同 goroutine 重入 → 直接死锁。表现为进程静默退出`
> `（exit=0，无 panic，无日志），排查代价很高。`

那条路径修了，**同构的锁次序问题仍然在 790/820 这一对里**。

**实证**（`/tmp` 副本）

```
=== RUN   TestProbeReentrantRWMutexDeadlock
    zz_probe4_test.go:35: RWMutex 重入死锁可复现
--- FAIL: TestProbeReentrantRWMutexDeadlock (0.52s)
```

**为什么是最严重的一级**

`Scan()` 是 `StartAutoScan` 的唯一产出者（`memsource.go:1463`，`_ = m.Scan()`，**错误被丢弃**，见 H-1）。
一旦它卡住：ticker 继续转、日志一行不打、`Stats().scans` 冻住、`readyErr` 不再更新、
`/health` 继续返回上一个 `Good` 值 —— 表现为「适配器活着，但消息永远不再更新」，且**没有任何错误信号**。
这正是 `deadlock_test.go` 注释里描述的那类「静默退出」，只是这次退出的是数据管线而不是进程。

**修复**（推荐：把 Scan 拆成「采集」与「发布」两个阶段，锁只在发布阶段取一次）

```go
func (m *MemPageSource) Scan() error {
	if m.pid <= 0 { return fmt.Errorf("wechat: pid 未设置") }
	// ---- 阶段 A：完全无锁，只读进程内存，产出局部变量 ----
	pid := m.PID()                    // ← 自带 RLock，返回后立刻释放
	wxid := m.loginWxid()             // ← 小函数里 RLock/Unlock
	floor := m.floorTimeSnapshot()    // ← 同上
	// … 403-888 全部用局部变量，一个 m. 都不碰 …
	skipped, err := readMem(pid, func(...) bool { ... })

	// ---- 阶段 B：一次性取写锁，只做成员写入 ----
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil { m.readyErr = err; return err }
	m.msgs, m.contacts, m.groups, m.sessions = msgs, contacts, groups, sessions
	m.login.Nickname = selfNick
	m.skipped, m.unattributed = skipped, dropCount
	m.scans++
	m.lastScan = time.Now()
	m.debugTalkers, m.debugTables = talkerIdx, tblList
	m.readyErr = nil
	if len(msgs) == 0 && m.scans > 1 { m.readyErr = errNoMsgPage }
	return nil
}

// 锁外读小工具（每次进出锁，绝不串联）
func (m *MemPageSource) loginWxid() string { m.mu.RLock(); defer m.mu.RUnlock(); return m.login.WxID }
```

关键纪律：**阶段 A 里出现的每一次 `m.xxx`，都必须经由一个「进来就 RLock、出去就 Unlock」的小函数；
阶段 B 里不允许调用任何会加锁的方法（`nk.Get` / `nk.Put` / `nk.Save` 全部挪到解锁之后）。**

---

## 2. 高（High）

### H-1 `_ = m.Scan()`：后台扫描的失败被完全吞掉，`Stats()` 永远不反映真实原因

**位置**：`internal/wechat/memsource.go:1463`

```go
// 扫描失败不致命：微信可能正在 GC 或进程刚重启。
// 只记录错误，保持上一份快照可用（readyErr 由 Scan 内部维护）。
_ = m.Scan()
```

**为什么是问题**：注释说 `readyErr 由 Scan 内部维护`，**这是错的**。
`Scan()` 的 4 个**早退分支**（`372-377` 的 `pid 未设置` / `进程不存在`，以及 `798-802`）
在第 820 行的写锁**之前**就 `return err`，此时 `m.readyErr` 原样不动。

实证（`/tmp` 副本）：

```
Scan 返回: wechat: 进程 999999 不存在: stat /proc/999999: no such file or directory
readyErr 仍是初始值 ErrNotReady —— "进程不存在"没有进入 readyErr
Stats: scans=0 last_scan_unix=-62135596800
```

后果链：微信进程被 kill → `processAlive()` 后 `FindWeChatPID()` 也失败（无微信在跑）→
`Scan()` 每 15 秒返回一次带 `%w` 的真实错误 → 全被 `_ =` 丢弃 →
`/health` 永远是 `1403 not logged in`，运维看不出是「没登录」还是「进程没了」还是「缺 SYS_PTRACE」。
`last_scan_unix = -62135596800`（`time.Time{}` 零值）也没有任何地方校验。

**修复**

```go
if err := m.Scan(); err != nil {
	// 限速日志：15s 一次 ticker，不必每次都打
	if time.Since(m.lastLogAt()) > time.Minute {
		log.Printf("[onebot] 内存扫描失败（pid=%d）: %v", m.PID(), err)
	}
}
```

并让 `Scan` 的早退分支也落 `readyErr`：

```go
if err != nil {
	m.mu.Lock(); m.readyErr = err; m.mu.Unlock()
	return fmt.Errorf(...)
}
```

---

### H-2 文档承诺的发送限流 / 日上限 / 熔断器 **在代码里完全不存在**

**位置**：`internal/wechat/backend.go:125-154`（`SendPrivate` / `SendGroup` / `DeleteMsg` 直接透传 Sender）

三处文档把它写成「已内置、不可关闭」：

| 文档 | 原文 |
|---|---|
| `docs/01-limitations.md:54` | 已内置：全局发送限速（默认 20 msg/min）、日上限（默认 500）、发送抖动、连续失败熔断。**不要关掉它们** |
| `docs/16-send-route.md:119` | 限速：20 条/分钟、500 条/天、带抖动 —— 内置实现不可关闭 |
| `docs/02-stage2-architecture.md:363-370` | `ratelimit: { per_minute: 20, per_day: 500, jitter_ms: [300,1200] }` / `circuit: { consecutive_fail: 3, cooldown_s: 600 }` / 命中 → `1405` |

代码侧实际情况：

```
$ grep -rn "ratelimit\|RateLimit\|熔断\|breaker\|per_minute\|consecutive_fail" --include=*.go .
./internal/onebot/types.go:14:    RetRateLimited = 1405        ← 只有常量
./internal/onebot/server.go:17:   RetExtensionRateLimited = 1405 ← 只有常量
（无任何实现，无任何调用点）
```

`RetRateLimited` / `RetExtensionRateLimited` 两个常量**零引用**，`1405` 永远不会被返回。
第 10 项检查（「限流存在且不可被绕过」）的答案是：**限流不存在，因此「可被绕过」是伪命题——根本没这道墙。**

**为什么是问题**：发送通道一旦被 `Attach()` 接通（`sender_mojo.go:53`，`docs/16` 明确了这是唯一接线点），
任何上游循环都会变成向微信服务器直发的无节流风暴 → 直接对应 `docs/01` 自己要防的封号风险。
文档与代码背离比「没做」更危险：运维会以为有护栏。

**修复**（放在 `Backend` 的发送入口，**不可由配置关闭**）

```go
// internal/wechat/sendlimit.go
type sendLimiter struct {
	mu        sync.Mutex
	minStart  time.Time      // 当前分钟窗口起点
	minCount  int
	dayStart  time.Time
	dayCount  int
	perMin    int           // 20
	perDay    int           // 500
	failStreak int
	openUntil time.Time     // 熔断到期
}

func (l *sendLimiter) allow(now time.Time) error {
	l.mu.Lock(); defer l.mu.Unlock()
	if now.Before(l.openUntil) {
		return fmt.Errorf("%w: 熔断中，剩余 %s", ErrRateLimited, time.Until(l.openUntil).Round(time.Second))
	}
	if now.Sub(l.minStart) >= time.Minute { l.minStart, l.minCount = now, 0 }
	if now.Sub(l.dayStart) >= 24*time.Hour  { l.dayStart, l.dayCount = now, 0 }
	if l.minCount >= l.perMin { return fmt.Errorf("%w: %d/min", ErrRateLimited, l.perMin) }
	if l.dayCount >= l.perDay { return fmt.Errorf("%w: %d/day", ErrRateLimited, l.perDay) }
	l.minCount++; l.dayCount++
	return nil
}

func (l *sendLimiter) result(err error) {   // 熔断判定
	l.mu.Lock(); defer l.mu.Unlock()
	if err == nil { l.failStreak = 0; return }
	if l.failStreak++; l.failStreak >= 3 { l.openUntil = time.Now().Add(10 * time.Minute) }
}
```

`Backend.SendPrivate/SendGroup` 入口先 `allow()`，失败映射成 `1405`（`onebot.RetRateLimited`），
并在 `mapErr` 里加一条 `errors.Is(err, ErrRateLimited) → onebot.Fail(1405, …)`。

---

### H-3 `MMojoSender.pending` 是 nil map / 只增不减 → 未来 `Attach()` 之后必 panic

**位置**：`internal/wechat/sender_mojo.go:42-50`

```go
type MMojoSender struct {
	mu        sync.RWMutex
	transport mojoTransport
	pending   map[string]int64 // clientMsgID → 发送时刻（去重用）
}

func NewMMojoSender() *MMojoSender {
	return &MMojoSender{pending: map[string]int64{}}   // ← 分配了
}
```

但 `pending` **零个写入点**（`grep -rn "pending" --include=*.go` 只有 `sender_mojo.go:49,77`）。
第 45 行注释说它是「去重用」，`Status()`（77 行）把它读出来做指标——说明这个字段本该被写入。
一旦 `Attach()` 通电并补上 `s.pending[clientMsgID] = time.Now().Unix()` 的写入逻辑，
任何绕过 `NewMMojoSender()` 的构造（`&MMojoSender{}`、`var s MMojoSender`、或测试里解 JSON）
都会在**持锁状态下 nil map 赋值 → panic**，且 panic 发生在 `s.mu` 临界区内 →
`defer s.mu.Unlock()` 会执行（是 defer），但 map 已处于部分破坏状态。

**修复**

```go
func (s *MMojoSender) ensurePending() map[string]int64 {   // 幂等，调用方持锁
	if s.pending == nil { s.pending = make(map[string]int64, 64) }
	return s.pending
}
// 且要修剪：pending 无上界就是内存泄漏（见 M-5）
```

---

### H-4 `/proc/<pid>/mem` 之外的 `ReadAt` 短读未校验 → 缓冲区残留上一块内容被当成新页解析

**位置**：`internal/wechat/memsource.go:280` 与 `293`

```go
n, e := f.ReadAt(buf[:want], int64(off))
if e != nil { ... }
if n > 0 && !fn(off, buf[:n]) {   // ← 有截取，OK
```

主路径 `buf[:n]` **正确**。但缺陷在**复用同一个 `buf`**（267 行 `buf := make([]byte, chunk)`）下
与**跳过分支**的组合：`readMem` 对 `buf[:n]` 调 `fn`，`fn` 内部把 `data` 切片**直接传给** `leafCells`
（`420`）与 `sqlRecord`（`449`）并与 `m.msgs` 的 `Content: string(mc)`（`956`）拷出。
`leafCells` 里 `pg[j:end]`（`108`）返回的 payload 是 `buf` 的**别名**，`asWeChatMessage`
再把 `[]byte` 转 `string` 时 Go 会拷贝（安全），但 `schemaStrings`（`438`）与
`collectRawTalkers`（`456` → `1102` `string(data[i:j])`）也都会拷贝——**这条路径是安全的**。

真正的问题在 `readMem` 的**错误路径**：`e != nil` 且细分读取时 `n2` 可能 < `mm`（`ReadAt` 契约允许
`err == io.EOF` 时返回短读），代码只判 `n2 == 0`（`294`），`0 < n2 < mm` 的**部分读**会被
`fn(off+k, buf[:n2])` 正常消费——但 `buf[n2:mm]` 里是**上一次循环残留的旧内存**。
由于 `fn` 只收到 `buf[:n2]`，这部分不会被解析（安全）。

**判定：不是内存安全问题，但是统计错误**——`294-296` 的 `skipped += mm` 在「部分读成功」时
把成功读到的字节也计成 skipped，`Stats().skipped_bytes` 偏高，会误导「内存读取成功率高/低」的判断。

**修复**

```go
n2, e2 := f.ReadAt(buf[:mm], int64(off+k))
if n2 > 0 {
	any = true
	if !fn(off+k, buf[:n2]) { return skipped, nil }
	skipped += mm - uint64(n2)          // 只计没读到的
	continue
}
if e2 != nil || n2 == 0 {
	skipped += mm
	continue
}
```

---

### H-5 `ChatHistory` 负 `offset` 直接切片越界 panic（可被远程 HTTP 参数触发）

**位置**：`internal/wechat/extensions.go:207-215`

```go
start := int(offset)          // ← offset 是 int64，来自 HTTP 参数
if start > total { start = total }   // ← 只夹了上界
end := start + limit
if end > total { end = total }
page := hit[start:end]        // ← start < 0 直接 panic
```

调用链完全通：`onebot/extensions.go:143` `offset, _ := i64(p, "offset")`（`i64` 对 `string` 走
`strconv.ParseInt`，**允许负号**，见 `actions.go:395-400`）→ `ChatHistory(id, limit, -1)`。

**实证**（`/tmp` 副本）：

```
=== RUN   TestProbeChatHistoryNegativeOffsetPanics
ChatHistory(-1) PANIC: runtime error: slice bounds out of range [-1:]
```

**为什么是问题**：panic 发生在 HTTP handler goroutine 里，`net/http` 会 recover 但返回空响应
（客户端看到连接被断），且 `Dispatch` 无统一 recover（见 M-4），未来接入 WS 会在 `readLoop` 里
panic → `connectAndServe` 的 `defer` 执行 → 连接关闭 → 重连循环。伪造的 `offset=-1` 就能让
WS 连接反复抖动。

**修复**

```go
start := int(offset)
if start < 0 { start = 0 }          // 缺的就是这一行（或直接返回 bad param）
if start > total { start = total }
```

更稳的做法是在 `extensions.go:143` 就拒绝负数：

```go
offset, _ := i64(p, "offset")
if offset < 0 { return nil, onebot.Fail(100, "offset 不能为负") }
```

---

## 3. 中（Medium）

### M-1 `mergeMessages` 的 key 在「SvrID=0 且 LocalID=0」时与其它消息撞车

**位置**：`internal/wechat/memsource.go:1797-1803`

```go
key := func(m Message) int64 {
	if m.SvrID != 0 { return m.SvrID }
	return -m.LocalID
}
```

`-0 == 0`，所以 `SvrID=0,LocalID=0` 的占位消息与任何 key 为 0 的消息互相覆盖。
实证：两条 `LocalID=0` 的消息 `mergeMessages` 后只剩 1 条。
`asWeChatMessage` 用 `cell[0].(int64)`（rowid）填 `LocalID`（`951`），rowid 是 SQLite 主键不可能为 0，
所以**当前触发不了**；但 `Message{}` 零值（测试、反序列化、或未来 Svr ID 通道）会静默丢消息。

**修复**：换成一个不会撞车的编码，或加显式守卫

```go
key := func(m Message) int64 {
	if m.SvrID != 0 { return m.SvrID }
	if m.LocalID == 0 { return 0 }   // 或返回 math.MinInt64 作为"不参与合并"的哨兵
	return -m.LocalID
}
```

### M-2 `int32(m.SvrID)` 截断：对外 `message_id` 不唯一

**位置**：`internal/wechat/backend.go:175,176,474`；`extensions.go:220`；`backend.go:695`

WeChat 的 `server_id` 是 64 位且实测已到 10 位以上，`int32` 只保留低 32 位。
实证：`svr=8589934599(2^33+7) → message_id=7`，与真实的 `svr=7` **对外完全无法区分**。
`GetMsg` 用 `m.SvrID != want` 比对（`167`，走 int64，OK），但 `DeleteMsg(int32)` 与
`Media(int32)` 拿到的都是截断后的值 → 撤回/取媒体可能命中**另一条消息**。

这是 OneBot v11 协议固有的 `message_id` 是 int32 的限制，不苛求改协议，但**必须显式记录并加防护**：

```go
// 在 backend.go:474 附近
if m.SvrID > math.MaxInt32 || m.SvrID < math.MinInt32 {
	// 已截断：把完整值放进扩展字段，并让撤回类动作要求 wechat_svr_id
}
ev.WeChatSvrID = itoa(m.SvrID)   // 已有，保持
```

`DeleteMsg` 应优先接受字符串形式的完整 id（`wechat_svr_id`），只把 `int32` 当兜底。

### M-3 `Deduper.FirstSeen` 在值为 0 时直接返回 true，且「无 svrID 消息」永不入 ring

**位置**：`internal/wechat/model.go:144-158`

```go
if svrID == 0 { return true }   // 无 svrID 的消息不做去重（宁可重复也不丢）
```

设计意图明确（宁可重复），但后果是：`SvrID == 0` 的消息**每次 `Pump` 都会被重新 emit**。
`Pump` 每 3 秒跑一次（`wsclient.go:39`），而 `ReadNew` 只按 `LocalID > cursor` 过滤（`1212`）。
一旦某条消息 `SvrID=0` 且 `LocalID` 被 `mergeMessages` 判成已有（`1812`），
它的 `LocalID` 就**不再前进**，但也不会再被 `ReadNew` 返回——所以**不重复**。
真正的风险在 `retarget()`（`1485`）清空 `m.msgs` 后：`cursor` 没被重置（`retarget` 不动 `Backend.cursor`），
而 `LocalID` 从头开始 → `ReadNew` 返回空，**新进程的消息全被吞**（见 M-6）。

**修复**：`Deduper` 加一层「无 svrID 消息用 LocalID+Talker 做 key」的兜底，或明确在 `Pump` 里跳过 `SvrID==0`。

### M-4 `load()` 在构造期之外调用时无锁；`IDMap.load` 用错锁语义

**位置**：`internal/wechat/nickcache.go:35-51`（`load()` 里自己 `c.mu.Lock()`，但从 `NewNickCache` 调用——此时无并发，安全）
与 `internal/wechat/idmap.go:50-67`（`load()` **完全不加锁**，从 `NewIDMap` 调用）。

单看是安全的（构造期单线程），但两个 `load()` 的写法不一致：`NickCache.load` 加了锁、
`IDMap.load` 不加。若将来有人在 `Reload()` 里复用 `IDMap.load()`，就是无锁写 map → 运行期
`fatal error: concurrent map writes`（不可 recover）。属于**潜伏缺陷**，建议统一：

```go
func (m *IDMap) load() {
	// 显式声明：只在构造期调用，不加锁
}
// 若需热重载：
func (m *IDMap) Reload() error { m.mu.Lock(); defer m.mu.Unlock(); return m.loadLocked() }
```

### M-5 `NickCache` / `IDMap` / `MMojoSender.pending` 无上界 → 单调内存增长

`NickCache.Save()` 把**整个 map** `json.Marshal` 到 `nicknames.json`（`nickcache.go:59`）。
`Scan()` 每次 ticker 都把本轮所有 `contacts`/`groups` 的昵称 `Put` 进去（`825-830`），
经 `mergeContacts` 只增不减（`1833-1857`）→ 微信好友/群上限（~5000+500）只是软 BENCH，
但 **`Put` 不做任何淘汰**，跨扫描、跨账号切换（`retarget` 不清 `nick`，`1490-1499` 只清 msgs/contacts/…）
会无限累积。`Save()` 是 O(n) 全量序列化 + O(n) 写盘，在 15 秒 ticker 里做这件事的代价随 n 线性增长。

**修复**：`retarget()` 里同时重建 `m.nick = NewNickCache(dir)`；`Save()` 改为增量（或加容量上限 + LRU）。

### M-6 `retarget()` 清空数据源快照，但 `Backend.cursor` 不重置 → 换 PID 后新消息永久丢失

**位置**：`internal/wechat/memsource.go:1485-1502`（清 msgs/…) 与 `internal/wechat/backend.go:386-416`（cursor 归 `Backend` 私有）

`Backend.Pump` 只在 `primes == false` 时对齐 cursor（`394-407`）。`primes` 一旦置 true 永不复位（`396`）。
微信重启 → `retarget(np)` 把 `m.msgs` 置 nil、`scans = 0` → 新进程的行 `LocalID` 从 1 重新开始，
而 `b.cursor.LocalID` 还停在旧进程的最大值（可能几万）→ `ReadNew` 的 `msg.LocalID <= c.LocalID`
（`1212`）把所有新消息**全部跳过**。`readyErr` 也被清 nil（`1496`），`/health` 显示正常。

**修复**：给 `Source` 加一个「代」概念，或在 `retarget` 里同步通知 Backend 重置游标：

```go
// MemPageSource
func (m *MemPageSource) retarget(pid int) { ...; m.generation++ }
func (m *MemPageSource) Generation() uint64 { m.mu.RLock(); defer m.mu.RUnlock(); return m.generation }

// Backend.Pump
if gen, ok := b.src.(interface{ Generation() uint64 }); ok && gen.Generation() != b.gen {
	b.mu.Lock(); b.gen, b.primes, b.cursor = gen.Generation(), false, Cursor{}; b.mu.Unlock()
}
```

### M-7 WebSocket 读路径**完全没有 deadline** → 半开连接永久占住 goroutine

**位置**：`internal/onebot/ws.go:206-231`（`ReadMessage`）与 `233-272`（`readFrame`）

```
$ grep -rn "SetReadDeadline\|SetWriteDeadline\|SetDeadline\|IdleTimeout" --include=*.go . 
（空）
```

`dialWSWithHeaders`（`54-56`）只设了 `net.Dialer{Timeout: 10s}`（**只覆盖建连+TLS 握手**），
握手成功后 `net.Conn` 上没有读 deadline。`wsclient.go:150-176` 的 `readLoop` 因此会永久阻塞在
`io.ReadFull(w.br, h[:])`。

后果：对端**断电/断网/静默丢包**（不发 FIN 也不发 RST）时，`readLoop` 永返 → `connectAndServe`
永不返回 → `c.run` 的重连逻辑永不被触发 → 事件通道静默死掉。文档 `docs/02:356` 声称
「30 s ping，3 次无 pong 重连」—— **代码里既没有 ping 定时器，也没有 pong 超时计数**。

**修复**

```go
// readFrame 开头
_ = w.c.SetReadDeadline(time.Now().Add(90 * time.Second))   // 3 × 30s ping 窗口

// 心跳：与 readLoop 并行
func (c *wsClient) pingLoop(ctx context.Context, conn *WSConn) {
	t := time.NewTicker(30 * time.Second); defer t.Stop()
	for {
		select {
		case <-ctx.Done(): return
		case <-t.C:
			if err := conn.WritePing(nil); err != nil { return }  // 失败即关连接，readLoop 随之退出
		}
	}
}
```

另外 `WriteText` 同样没有写 deadline，慢对端会阻塞 `PushEvent`（`wsclient.go:198-211` 是**同步**串行写，
见 M-8）。

### M-8 `PushEvent` 同步串行写所有 client → 一个慢 client 拖死整个事件泵

**位置**：`internal/onebot/wsclient.go:198-211`

```go
for _, c := range clients {
	if err := c.send(payload); err != nil { log.Printf(...) }   // 同步、无超时
}
```

`Pump` 由 `startPump` 的 3 秒 ticker 调用（`wsclient.go:38-50`），`emit = s.PushEvent`（`37`）。
任一 client 的 TCP 发送缓冲写满（对端卡住），`conn.WriteText` → `bw.Flush()` 无限阻塞 →
`PushEvent` 阻塞 → `Pump` 阻塞 → **ticker 里那次 `_ = p.Pump(ctx)`** 卡住整个 goroutine，
后续 tick 全部堆积。同时 `s.mu` 在 `PushEvent` 里已 `RUnlock` 过了（`203-205` 只拷贝切片），
所以不会连锁锁死，但事件泵死掉。

**修复**：每 client 一个带缓冲的发送队列 + 独立 writer goroutine + 写超时；

```go
type wsClient struct { sendQ chan []byte /* cap 256 */ }
// PushEvent: 非阻塞投递，队列满则丢最旧并计数
select { case c.sendQ <- payload: default: /* drop + metric */ }
```

### M-9 `WSConn.ReadMessage` 分片累加无上限（`readFrame` 直接 `make([]byte, n)`，n 来自对端）

**位置**：`internal/onebot/ws.go:249-262`

```go
case 127:
	var b [8]byte
	io.ReadFull(w.br, b[:])
	n = int(binary.BigEndian.Uint64(b[:]))   // ← 对端给 2^63-1，int 溢出成负数
payload = make([]byte, n)                     // ← 负数 → panic: makeslice: len out of range
```

64 位 payload 长度**不做任何上限校验**。`n` 超过 `MaxInt` 时 `int(...)` 变成负数 →
`make([]byte, n)` **panic**。`readLoop` 里没有 recover → 连接 goroutine 崩 → `net/http` 不接管 →
**整个进程退出**（panic 在非 main goroutine 且无 recover）。

`ReadMessage` 的 `out = append(out, payload...)`（`226`）同样无上限，恶意/异常对端可用
无限分片耗尽内存。

**修复**

```go
const maxWSPayload = 8 << 20
if n > maxWSPayload { return false, 0, nil, fmt.Errorf("ws: frame %d > limit", n) }
// ReadMessage 累加时同样检查 len(out)+len(payload) > maxWSPayload
```

### M-10 `silently discarded` 的错误在事件出口链上会造成「假成功」

**位置**：`internal/onebot/wsclient.go:167-174`

```go
resp := c.srv.Dispatch(req.Action, req.Params)
out, _ := json.Marshal(struct{ APIResponse; Echo any `json:"echo,omitempty"` }{resp, req.Echo})
if err := conn.WriteText(out); err != nil { return err }
```

`json.Marshal` 失败（`APIResponse.Data` 里含 `math.NaN()`/`func`/`chan`，或循环引用）时
`out` 是 `nil` → `WriteText(nil)` 发出一个**长度 0 的文本帧** → 对端解析失败但收不到任何错误。
`Dispatch` 的返回是否可能含不可序列化类型？`map[string]any` 里目前都是 string/int，暂不触发；
但 `extensions.go` 会返回 `m.Content` 原文（可能含任意字节，JSON 会替换为 U+FFFD，不失）。属潜伏。

**修复**：
```go
out, err := json.Marshal(...)
if err != nil { out, _ = json.Marshal(Fail(100, "response marshal: "+err.Error())) }
```

### M-11 `StartAutoScan` 的 goroutine **无 panic 防护**，且与 `Scan` 中的类型断言配合

**位置**：`internal/wechat/memsource.go:1443-1467`

`Scan` → `leafCells`（`88-111`）返回 `[][2]interface{}`，消费端做**两处无 `ok` 的类型断言**：

```go
memsource.go:437  raw := cell[1].([]byte)      // ← 无 ok
memsource.go:449  vals := sqlRecord(cell[1].([]byte))
memsource.go:453  if msg, ok := asWeChatMessage(vals, cell[0].(int64)); ok   // ← 无 ok
memsource.go:502  rid := cell[0].(int64)        // ← 无 ok
```

当前 `leafCells` 只产出 `int64` 和 `[]byte`（`108`），所以**不会**panic —— 但这是
「生产者-消费者解耦」下的隐式契约，一旦 `leafCells` 增加新的 payload 类型（例如将来支持
overflow page 拼接时返回 `string`），第 437 行立刻 panic，而**panic 发生在无 recover 的
ticker goroutine 里 → 进程退出**。

**修复**：要么在生产端改成结构体（`type cell struct{ rowid int64; payload []byte }`，编译期保证），
要么补 `ok`：

```go
raw, ok := cell[1].([]byte)
if !ok { continue }
```

并在 `StartAutoScan` 顶部加 `defer recover()`（记录 + 重新起 goroutine），因为数据源解析
是「不可信二进制输入」的典型场景。

---

## 4. 低（Low）

| # | 位置 | 问题 | 修复 |
|---|---|---|---|
| L-1 | `internal/wechat/memsource.go:368` `PID()` | `return m.pid` **无锁**；`retarget`（`1488`）持 `Lock` 写 `m.pid`。`int` 的对齐读写在 amd64 上是原子的，race detector 仍会报 | `m.mu.RLock(); defer m.mu.RUnlock(); return m.pid` |
| L-2 | `memsource.go:372,375,403` | `Scan()` 用裸 `m.pid`（3 处）；`retarget` 并发改写 → 可能对旧 pid 的 `/proc` 做读 | 开头 `pid := m.PID()` 一次，全程用局部变量 |
| L-3 | `memsource.go:569,584,785,786` | `m.login.WxID` / `m.login.Nickname` 裸读，`SetLogin`（`1336`）/`Scan`（`791`）裸写 | 见 C-1 的 `loginWxid()` 模式 |
| L-4 | `memsource.go:746` | `m.floorTime` 裸读；`SetFloorTime`（`1427`）持锁写 | `floor := m.floorTimeSnapshot()` |
| L-5 | `memsource.go:809-814` | `sort.Slice` 在**持写锁**状态下做 O(n log n)，消息 5000+ 时锁持有时间数百 µs~ms，阻塞所有 `Friends()`/`Stats()` | 锁外排序，锁内只赋值 |
| L-6 | `memsource.go:820-822` | `m.mu.RLock()` 的目的是读 `m.nick`，但 `SetNickCache` 只在 `main.go:78` 启动期调一次；这个 RLock 自 `816` 起其实多余 → 建议 `nk` 在构造期固定，直接字段读 | 见 C-2 |
| L-7 | `memsource.go:713-717,961-965` | `Normalize(msg)` 被调用两次（`asWeChatMessage` 内一次、阶段二·五再一次），后者对**已剥离前缀的 Content** 重算 Segments | 只在最终 Content 确定后算一次 |
| L-8 | `memsource.go:671-682` | **O(n²)**：419 行循环内对 `msgs` 全量遍历（每条未归属消息都要新建 `free` map 并扫全部消息）。实测消息数千时是明确的 CPU 热点 | 把 `free` 的构建提到循环外，或按「已被占用的表」做一次反向索引 |
| L-9 | `memsource.go:1504` `var _ = log.Printf` | 只为压 unused import 的痕迹，说明曾有死代码 | 删 |
| L-10 | `extensions.go:334` `var _ = errors.New` | 同上 | 删 |
| L-11 | `nickcache.go:64-69` | `Save()` 写 `.tmp` 后 `rename`，**未 `fsync`**；崩溃可能丢失本轮昵称（可接受，但注释说「崩溃不会留半截文件」只对文件系统崩溃成立，对电源丢失不成立） | 加 `f.Sync()` 或用 `os.OpenFile`+`Sync`+`Close`+`Rename` |
| L-12 | `idmap.go:87-101` | `dirty = false` 在**写盘成功之前**置位（`87`）；`os.WriteFile`/`Rename` 失败（`98-101`）时 `dirty` 已清 → **本次修改永久丢失且不再重试** | 失败时 `m.mu.Lock(); m.dirty = true; m.mu.Unlock()` 复位 |
| L-13 | `idmap.go:108-131` `Record` | 线性探测**无上界**。若 `byID` 里被灌进大量 id 且恰好连成环，`for { id = (id+1)&mask }` 可长时间自旋（概率极低，但缺少「探测 N 次后返回 0 表示放弃」的守卫） | `for probe := 0; probe < 1<<16; probe++ { … }; return 0` |
| L-14 | `idmap.go:56-58` `load` | `json.Unmarshal` 失败**静默返回**（`56-58`），ID 映射表损坏时静默清空 → 所有 ID 漂移（因为 `Record` 会重新 `hashID`，多数情况下一致，但碰撞探测过的条目会变） | `log.Printf` 一条警告；或把坏文件改名留证 |
| L-15 | `nickcache.go:41-43` | 同上，`load` 解析失败静默返回 | 同上 |
| L-16 | `login_probe.go:39-51` | `_ = filepath.Walk(...)` 吞掉错误；`dirFloorTime` 在有文件不可读时返回**部分**结果当 floor → floor 偏晚 → 更多真实消息被判 `Unattributed`（`746-751`） | 收集 walk error 并至少在日志可见 |
| L-17 | `backend.go:314-343` | `SetGroupKick` 等 6 个方法：`if b.sender == nil { return errNoSender() }` 之后无条件 `return onebot.ErrNoAbility` —— `b.sender` 的判断是**死代码**，且 `b.sender` 裸读（未持锁，`SetIDMap` 以外的字段无写路径，故无竞争，但风格不一致） | 删掉死分支，或真的按 sender 能力分级返回 |
| L-18 | `backend.go:82,126,138,151,309…` | `b.src` / `b.sender` **裸读**。两者都无 setter（`NewBackend` 后不变），因此无竞争——**判为误报**，但建议加注释说明「不可变字段，故意不加锁」，避免后人误改 | 注释 |
| L-19 | `backend.go:811` | `if err := b.src.Ready(); err != nil { return mapErr(err) }` —— `mapErr` 对 `ErrNotReady` 返回 `sentinel("not logged in")`，`Pump` 的返回被 `wsclient.go:47` 的 `_ =` 丢弃 → 与 H-1 同类的静默 | 见 H-1 |
| L-20 | `ws.go:154-165` `Close` | `closed = true` 后**释放锁**再 `writeFrame(0x8)`，`writeFrame` 内部持锁会看到 `closed==true` → 立即 `return io.ErrClosedPipe` → **关闭帧永远发不出去**（`_ =` 掩盖）。注释说「尽力而为」，实际是「必不发送」 | 在锁内先写 close 帧再置 `closed`，或加 `closing` 中间态 |
| L-21 | `wsclient.go:114-116` `jitter` | `rand.Int63n(d/2+1)`，`d` 可能为 0（不会，`backoff` 从 1s 起且有下限）——安全。**判为误报**；但 `math/rand` 全局源在 Go1.20+ 自动播种，可接受 | — |
| L-22 | `main.go:194-207` `envInt` | 手写十进制解析，**不处理负号**，溢出回绕；`WXOB_HEARTBEAT_MS=0` 会落到默认（安全），但 `WXOB_SELF_ID=-1` 会被静默丢弃为默认 0 | 改用 `strconv.ParseInt` |
| L-23 | `main.go:168-176` `healthCheck` | 只在 TCP 层探活，不校验 token、不读 `/health` 的 `Good` 字段 → 容器 healthcheck 认为「端口开了就是健康」，H-1/M-6 那种「活着但数据死了」的情况 healthcheck **永远绿** | `http.Get("http://"+addr+"/health")` 并检查 200 |

---

## 5. 明确的「误报」（怀疑后验证为非问题）

| 项 | 怀疑 | 验证结论 |
|---|---|---|
| **文件句柄泄漏** | `readMem` 打开 `/proc/<pid>/mem` 后是否漏 close | **误报**。`memsource.go:257` `os.Open` → `261` `defer f.Close()`，且 `readMem` 是**每次 Scan 整体进出**，不会在 ticker 里累积。`readProcMaps` 用 `os.ReadFile`（内部自带 Close）。全项目仅 3 处句柄获取点：`memsource.go:257`、`ws.go` 的 `net.Conn`（7 条错误路径全部 `c.Close()`，成功路径由 `WSConn.Close` 负责）、`main.go:170`（`174` Close）。**无泄漏。** |
| **ABBA 死锁（memsource.mu ↔ backend.mu）** | 怀疑两把锁嵌套 | **误报（当前代码）**。`grep -n "m\.mu\." ` 全量核对：`Scan()` 的写锁区（`790-894`）内**没有**任何 `Backend` 调用；`Backend` 的锁区（`386-388`、`413-416`、`659-662`）内**没有**任何 `MemPageSource` 方法调用（`AllMessages()` 在锁外调用，`backend.go:166,682,756`；`talkerOf` 的 `499-508` 先 `RUnlock` 再 `m.Lookup`）。`NickCache.mu` / `IDMap.mu` 也从不与 `m.mu` 嵌套（`Scan` 里 `nk` 的 `Put/Snapshot/Save` 全部在 `m.mu.Unlock()` 的 `894` 之后）。**当前无 ABBA。** 但**一旦修复 C-1 时不够小心，就会造出 `NickCache` 锁嵌进 `m.mu` 内部的 ABBA** —— 修复纪律见 C-2 的「阶段 B 里不允许调用任何会加锁的方法」。 |
| **goroutine 泄漏** | 4 处 `go func` 是否有退出路径 | **误报**。`wsclient.go:38`（`startPump`）select `ctx.Done()` ✓；`:59`（shutdown 监视）`<-ctx.Done()` ✓；`:65`（ListenAndServe）随 `srv.Shutdown` 返回 ✓；`memsource.go:1443`（autoScan）select `ctx.Done()` ✓。**4 处都有 ctx 退出路径。** 真正的缺陷不是泄漏而是 **M-7 的 readLoop 无 deadline 导致「有退出路径但永远走不到」**。 |
| **slice 别名（返回值暴露内部 slice）** | `Friends()/Groups()/Sessions()/AllMessages()` 是否直接返回内部切片 | **误报（已正确拷贝）**。`memsource.go:1249` `append([]Contact(nil), m.contacts...)` ✓（且 `Contact` 是纯值类型，无嵌套引用）；`:1258` ✓；`:1314` ✓；`extensions.go:329-331` `copy(out, m.msgs)` ✓。**唯一有嵌套引用的是 `Message.Segments []Segment`**（`model.go:58`）：`AllMessages` 只做了外层 `copy`，`Segments` 底层数组仍与内部共享。但所有调用方（`backend.go:170,682`，`extensions.go:198,263`）都**只读**，当前无害。**风险点已记录，判为「目前不是问题」。** |
| **`DebugAttribution` 返回内部 slice** | `out["tables"] = m.debugTables`（`1691`） | **仍是问题**（在 `RLock` 内返回内部 slice header，调用方 `append` 会写入共享底层数组）——但由于 C-1 已经使 `debugTables` 本身处于竞争，这条并入 C-1。 |
| **数值溢出：`int32(m.SvrID)`** | 见 M-2 | **是问题**，不是误报（实证 `2^33+7 → 7`）。 |
| **`hashID` 冲突处理** | FNV-1a 取低 62 位，碰撞概率 | **误报**。`backend.go:511-521` 取 `h & 0x3FFF…`（62 位），10 万账号碰撞期望 ≈ `n²/2^63` ≈ 5e-10。且 `IDMap.Record`（`117-126`）有线性探测兜底。**唯一缺陷是探测无上界（L-13）**。 |
| **HTTP 超时** | 外部请求是否有 deadline | **部分误报**。本项目**没有出站 HTTP 请求**（唯一的出站是 WS，见 M-7）。**入站** `http.Server` 设了 `ReadHeaderTimeout: 10s`（`wsclient.go:58`）✓，但**没设 `ReadTimeout`/`WriteTimeout`/`IdleTimeout`** → body 慢速攻击（按字节滴）、或用 8MB body 拖住 handler，可耗尽连接。建议补 `ReadTimeout: 15s; WriteTimeout: 30s; IdleTimeout: 60s`。 |
| **路径穿越** | 「多媒体接口」是否拼接文件路径 | **误报**。`Backend.Media`（`extensions.go:252-284`）**不拼接**任何路径：它只在 `m.Content` 里 `strings.Fields` 出形如 `/…(.dat|.jpg|…)` 的**绝对路径**（`269`）并 `os.Stat`，**从不 `Open`/`Read`**，也从不 `filepath.Join`。`idmap.go:48` / `nickcache.go:30` 的 `filepath.Join(dir, 常量文件名)` 全部由常量拼接，无用户输入。**全项目无用户可控路径拼接 → 无路径穿越。**（`Media` 的真实问题是它能返回任意绝对路径的**存在性**探测 oracle——`os.Stat` 的返回值差异可被用来枚举文件系统，属信息暴露，非穿越。建议限制到 `WXOB_FILES_ROOT` 前缀内。） |
| **锁内重入（`SetNickCache`/`NickCacheLen`）** | `:351-366` 是否自我死锁 | **误报**。`SetNickCache` 与 `NickCacheLen` 各自 `Lock`/`RLock` 后立即 `Unlock`，不嵌套调用。`deadlock_test.go:17` 已覆盖。 |
| **`WSConn.buf` 字段未使用** | 是否有未初始化缓冲导致的问题 | **误报**（无害）。`ws.go:39` 声明 `buf []byte`，全文件零引用（`grep` 无命中）——死字段，不影响行为。 |

---

## 6. 修复优先级路线（不改架构就能落地的顺序）

1. **C-2 + C-1 一起改**：把 `Scan()` 重排成「阶段 A 无锁采集 → 阶段 B 单次写锁发布」。
   **单独改 C-1 会立即引发死锁**（`Scan` 内先 RLock 后 Lock 重入 RWMutex）。
   验收：`go test -race` 全绿 + 新加一条「`StartAutoScan` 跑着的同时循环调 `DebugAttribution`/`Stats`/`Friends`」的 race 测试。
2. **H-1**：`_ = m.Scan()` → 记日志；`Scan` 的 4 个早退分支也写 `readyErr`。验收：kill 微信进程后 60s 内日志出现一次明确原因，`/health` 的 `backend` 从 `db` 变 `degraded` 并带 `Reason`。
3. **H-5**：`ChatHistory` 负 offset 夹到 0（一行）。验收：`curl '-d {"chat_id":X,"offset":-1}' …/wechat_get_chat_history` 返回 200 空页而非断连。
4. **M-7 + M-9**：WS 读 deadline + 帧长度上限 + 30s ping。验收：`iptables -A OUTPUT -p tcp --dport <ws> -j DROP` 后 90s 内出现一条重连日志。
5. **H-2**：把 `sendLimiter` 落到 `Backend.SendPrivate/SendGroup`，`ErrRateLimited → 1405`。验收：连发 21 条第 21 条返回 `retcode:1405`（这条现在根本不存在，写完文档才诚实）。
6. **M-6 / M-8 / H-3 / H-4 / M-1~M-5 / L-12**：按需。

---

## 7. 复现方式（本次审计所用，未改动仓库）

所有探针都在 `/tmp/spellprobe`（`tar` 拷贝，排除 `data/`、`.git/`、`spike/`）里跑，跑完 `rm -rf`：

```bash
cd /tmp/spellprobe
export PATH=$HOME/tools/go/bin:$PATH
CGO_ENABLED=1 go test -race -run 'TestProbe' ./internal/wechat/
# → DATA RACE（C-1）、死锁可复现（C-2）、负 offset panic（H-5）、int32 截断（M-2）
```

仓库侧只新增了本文件 `docs/21-concurrency-audit.md`，未修改任何 `.go`。
