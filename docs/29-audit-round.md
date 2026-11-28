# 第三方独立审计与修复记录

> 本轮不再"自己说自己好"，而是派三个独立审计子代理**站在挑错的立场**做验收，
> 然后按它们的发现逐条修复。下面是完整记录。

## 为什么这么做

自己测自己有个结构性缺陷：**测的都是自己想到的路径**。
`go test -race` 全绿、`go vet` 零告警、21/21 API 回归通过 ——
听起来无懈可击，但并发审计用一条补丁测试立刻抓出 `DATA RACE`。

原因很简单：84 个既有用例里，**没有一个**在后台 ticker 活着时
调用 `DebugAttribution`。竞态只在真实并发交叉时发生，
单线程顺序测试永远碰不到。

## 三个审计方向

| 审计 | 立场 | 结论 |
|---|---|---|
| Docker 部署合规 | 12 项硬性要求逐条核 | 11 项达标，1 项阻断 |
| OneBot v11 规范一致性 | 对照官方 spec 逐字段核 | 7 个 P0 硬伤 |
| 并发/资源/错误处理 | 写探针实测，不靠读代码 | 2 严重 + 5 高 + 11 中 + 23 低 |

## Docker 审计（12 项）

**达标**：900m/700m 内存、1.0 CPU、只绑 127.0.0.1、业务 uid=1000、
healthcheck 四参数齐全、根文件系统只读、pids_limit 256、
restart=unless-stopped、CGO_ENABLED=1 + libzstd1、无 docker.sock、
无 privileged、无明文密码。

**阻断项 —— healthcheck 在 5s 余量边缘运行**：

```
$ docker exec wechat-onebot /usr/local/bin/wechat-onebot health
耗时 3229ms   timeout 只有 5000ms
```

根因：`health` 子命令被放在**整个后端初始化之后**，每次探活都先跑
`DetectLoginInfo` 的 `filepath.Walk`（590MB 目录 / 49 个 db）+ 内存扫描。

审计员的原话很准确：

> 3.2s 对 5s 只有 1.8s 余量，任何一次 IO 抖动或目录增长都会翻成
> unhealthy，进而触发重启循环。这正是"通过但不稳健"的典型。
> 观察期内确实已触发 5 次超时失败。

**修法**：`health` 移到 `flag.Parse()` 之后、一切初始化之前。
探活只需要端口能连上，没有任何理由等后端。

**实测：3229ms → 60ms，余量 1.8s → 4.94s。**

另两项：探活地址从 `0.0.0.0`（靠内核副作用解析到回环）改成显式
`127.0.0.1`；补上 compose 注释声称但实际没配的 `no-new-privileges:true`。

## OneBot v11 审计（7 个 P0）

| # | 问题 | 后果 | 修法 |
|---|---|---|---|
| 1 | 参数错误返回 1400 而非 100 | 下游收到 1400 会**停掉重推队列**（100 是"改参数重试"，1400 是"别重试"，语义完全相反） | 加 `ErrBadParam` 哨兵，`errToResponse` 识别 |
| 2 | HTTP 响应缺顶层 echo | 客户端按 echo 配对请求，收不到就超时 | `Echo any` + 非导出 `echoSet`，两阶段序列化 |
| 3 | message_id 64→32 位截断 | 微信 svr_id 实测 `4900767961925764233`，截断后 `get_msg` 查不到 | 全链路 int64 |
| 4 | `message` 被 omitempty 吞掉 | 成功时整个键消失，客户端 KeyError | 去掉 omitempty |
| 5 | 缺 `auto_escape` | 无法发送含 `[` `]` 的纯文本 | 读参数，为 true 时不解析 CQ 码 |
| 6 | video/forward 段丢失 | 下游看到"有消息但内容空" | 补两个映射分支 |
| 7 | `get_credentials` 参数全丢 | 与 `get_cookies` 的 1404 登记自相矛盾 | 解析 domain，注释写明微信无 cookie 体系 |

**第 2 项有个反直觉的细节**，值得单独记：

> 单纯加 `omitempty` 不够 —— 客户端发 `"echo": null` 时仍会丢键。

因为 Go 的 `nil` 无法区分"没传"和"传了 null"。必须用一个非导出的
`echoSet bool` 单独记"有没有传"，再在 `MarshalJSON` 里两阶段处理。

## 并发审计 —— 最关键的一条

审计员明确指出：

> **单独修 C-1 会立刻触发 C-2。**

这是整份报告最有价值的判断。两个缺陷：

- **C-1**：`Scan()` 在锁外写 `m.debugTalkers`，与并发读者的 `RLock` 构成 DATA RACE
- **C-2**：写锁区内又 `RLock` —— RWMutex 不可重入，自死锁

修 C-1 的自然做法（把锁外写挪到锁内）会**立刻**撞上 C-2。
所以正确修法不是补锁，是重构：

```
阶段 A（无锁）：开头一次 RLock 取全快照，之后全程局部变量
阶段 B（单次写锁）：一次性发布到 m.*
```

**为什么这个 bug 特别恶劣**：死锁表现为**进程静默退出** ——
`exit=0`、无 panic、无日志、`/health` 继续绿。
本轮开发中已经实际踩到一次（服务起来后 HTTP 完全无响应，
`docker logs` 只有一个孤儿 health 进程），排查了很久。

## 本轮修掉的其他高危项

| 编号 | 问题 | 后果 |
|---|---|---|
| H-5 | `ChatHistory` 负 offset → `hit[-1:]` panic | **远程可触发**的进程崩溃 |
| M-6 | `retarget()` 不重置 `Backend.cursor` | 微信重启后新消息**永久丢失**，/health 仍绿 |
| M-7 | WS 读路径零 deadline | 对端静默断网时永久阻塞，重连永不触发 |
| M-9 | WS 帧长度 `int(uint64)` 溢出 | `make([]byte, 负数)` panic → 整进程退出 |

## 自己发现的一个回归

修并发时把 `knownSet` 的构建留在了合并旧快照之前，导致
"上轮已知、本轮没扫到"的会话里消息全被判 `Unattributed` ——
线上实测 `unattr` 稳定卡在 4。

修法：`knownSet` 纳入旧快照的会话。实测 `unattr` 4 → 0。

顺带修了 `get_login_info` 返回 wxid 而非昵称（自己不在好友表里，
取不到 profile 就退化成 wxid；改成三级：profile > 持久缓存 > 已有值）。

## 审计员的"误报清单"同样有价值

并发审计明确列出 8 项**怀疑后验证为不是问题**的：

- 文件句柄泄漏 —— 无（3 处获取点全部 `defer Close`）
- ABBA 死锁 —— 当前无（全量核对了锁区嵌套）
- goroutine 泄漏 —— 无（4 处都有 ctx 退出路径）
- slice 别名 —— 已正确拷贝
- 路径穿越 —— 无（`Media` 只 `os.Stat`，从不 Join/Open）
- hashID 冲突 —— 概率 5e-10 且有探测兜底

这部分同样重要：**知道什么不用改，和知道什么必须改一样省时间。**

## 最终验收

```
gofmt -l .                    → 空
go vet ./...                  → 无输出
go test ./... -count=1        → ok onebot / ok wechat
go test ./... -race           → ok onebot / ok wechat
API 回归                       → 21/21
healthcheck 耗时               → 60ms（timeout 5s）
容器状态                       → healthy, fails=0
unattributed                  → 0
```

## 仍未完成（如实记录，不粉饰）

- **H-2 限流不存在**：`docs/01:54` 承诺"20/min、500/day、熔断"，
  代码里 `1405` 常量零引用。发送通道一旦接通就是无节流直发。
- **M-8 `PushEvent` 同步串行**：一个慢 client 拖死事件泵。
- **Phase B 真实发送**：`MMojoSender` 的 protobuf 请求体仍未解出，
  所有发送类 API 返回 1404。唯一可行路线是 `LD_PRELOAD` 抓包
  （`work/sendhook/`），需要人工重启微信。
- **Phase G 多媒体**：只验证了接收侧解析，发送/资源 ID/临时文件未做。

这些都是**已知且明确**的，不是"不知道还有什么没做"。
