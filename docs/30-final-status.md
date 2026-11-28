# 最终交付状态

> 更新时间：2026-11-28 12:15 ｜ 账号：小号 `bot测试` ｜ 容器：`healthy`

## 一、跑起来的东西

```
账号    bot测试 (wxid 已脱敏 ***4r22)
数据源  memory-page（读 /proc/<pid>/mem 解密后的明文 SQLite 页）
进程    微信 PID 95797, uid 1000
扫描    26 消息 / 7 联系人 / 1 群 / 2 会话
健康    ready_ok=true, unattributed=0
资源    24MB / 900MB
```

容器的硬性指标（独立审计逐条核过）：

| 项 | 值 |
|---|---|
| 内存上限 / 预留 | 900MiB / 700MiB |
| CPU | 1.0 核 |
| 端口 | 只绑 `127.0.0.1:5701` |
| 运行时身份 | 业务 uid=1000（非 root） |
| 根文件系统 | 只读 |
| pids_limit | 256 |
| restart | unless-stopped |
| healthcheck | 60ms（timeout 5s，余量 4.94s） |
| 危险挂载 | 无 docker.sock，无 privileged，无明文密码 |

## 二、API 覆盖

| 类别 | 状态 |
|---|---|
| 标准 OneBot v11 信息类 | 全通（login/status/version/friend/group/member/stranger/history/msg） |
| 标准 OneBot v11 发送类 | 返回 1404（MMojo protobuf 请求体未解出，见第四节） |
| 微信扩展 `wechat_*` | 状态/历史/资料/群成员 全通 |
| 无能力项 | `send_like`/`get_cookies`/`get_csrf_token` 如实返回 1404 |
| 不支持项 | `get_recent_contact`/`get_online_clients` 如实返回 102 |

回归脚本 `work/api_regression.sh`：**21/21 通过**。

## 三、本轮修掉的真问题

三轮独立审计（Docker 合规 / OneBot 规范 / 并发资源）找出的，
全部逐条修完：

### 会让进程静默死亡的

| 问题 | 表现 |
|---|---|
| `Scan()` 锁外写共享字段 | 数据竞争（race 探针实证） |
| `Scan()` 写锁区内再 RLock | RWMutex 重入 → **静默死锁，exit=0 无日志** |
| WS 帧长度 `int(uint64)` 溢出 | `make([]byte, 负数)` panic → 整进程退出 |

前两个**必须一起修**：单独修数据竞争会立刻触发死锁。
修法不是补锁，是重构成「无锁采集 → 单次写锁发布」两阶段。

### 会让数据悄悄丢的

| 问题 | 表现 |
|---|---|
| `retarget()` 不重置游标 | 微信重启后新消息**永久丢失**，/health 仍绿 |
| `AllTalkers` 漏消息来源 | filehelper 历史恒返回 0 条 |
| `floor_time` 无容差 | 自己的 4 条历史被误判成外来数据 |
| WS 读路径无 deadline | 对端静默断网，重连永不触发 |

### 会让下游误判的

| 问题 | 表现 |
|---|---|
| 参数错误返回 1400 | 下游**停掉重推队列**（1400=别重试，100=改参数） |
| `message_id` 64→32 截断 | `get_msg` 查不到真实消息 |
| HTTP 缺顶层 echo | 客户端配对失败、超时 |
| `ChatHistory` 负 offset | **远程可触发**的 panic |
| healthcheck 3.2s | 5s 超时只剩 1.8s 余量，观察期实际超时 5 次 |

### 文档承诺了但代码里没有的

**限流**。`docs/01-limitations.md` 白纸黑字写着「20 msg/min、
日上限 500、抖动、熔断，不要关掉它们」，而代码里 `1405` 常量
**零引用** —— 这层保护根本不存在。

已补：四道闸（分钟滑窗 / 日上限 / 200-900ms 抖动 / 5 次失败熔断 60s），
协议层映射 1405 让下游退避重试，**不提供关闭开关**。

## 四、明确没做的（不粉饰）

### Phase B 真实发送 —— 唯一的硬墙

`MMojoSender` 的 protobuf 请求体没能解出来。微信 4.x 的 IPC 走
MMMojo 共享内存通道，消息体是自定义 protobuf schema，没有公开文档，
静态分析拿不到 field 编号语义。

已排除的路线（不要再试）：

- gdb 打断点于 `libc` 的 `sendmsg`/`sendto` —— 微信不走这条
- gdb 打断点于 `libmmmojo` 导出函数 —— 符号被剥离
- bpftrace —— `perf_event_paranoid=4`
- XTEST/XSendEvent/uinput 模拟输入 —— 已实现但被客户端忽略
- 直接写 WCDB 数据库 —— 会破坏原库

**唯一可行路线**：`LD_PRELOAD` 抓 `write`/`writev` 拿真实请求体
（`work/sendhook/` 已有骨架），需要**人工重启微信**并手动发一条消息。
这是需要你配合的一步。

### 其他

- **Phase G 多媒体**：接收侧解析已通（图片/表情/文件），
  发送侧、资源 ID 管理、临时文件生命周期未做。
- **Phase F 事件系统**：游标持久化、WAL 监控、分片切换未做。
  （冷启动对齐、世代重置、断线重连已做）
- **历史深度**：受限于内存里能扫到的页，早期消息会随进程运行被覆盖。
  这不是 bug，是读内存路线的固有天花板。

### 微信客户端本身的限制（永久）

`send_like`（无此功能）、群禁言、群头衔、群成员完整列表
（只能看到发过言的）、`get_stranger_info` 对真陌生人、
`delete_msg` 只有 2 分钟窗口。这些**不是没实现，是客户端不支持**。

## 五、怎么验证

```bash
# 探活（应 < 100ms）
time sg docker -c "docker exec wechat-onebot /usr/local/bin/wechat-onebot health"

# 状态
T="Authorization: Bearer $(grep WXOB_TOKEN docker/.env|cut -d= -f2)"
curl -s -H "$T" 127.0.0.1:5701/wechat_get_client_status | python3 -m json.tool

# 全量 API 回归（应 21/21）
./work/api_regression.sh

# 质量门禁
export PATH=$HOME/tools/go/bin:$PATH
gofmt -l . && go vet ./... && CGO_ENABLED=1 go test -race ./...
```

## 六、本轮的成本与收获

**成本**：3 个子代理审计 + 1 个修复子代理，加上我做的
并发重构、限流实现、四处数据丢失修复。

**收获**：`go test -race` 全绿、`go vet` 零告警、21 项 API 回归通过 ——
这套"看起来很稳"的状态，被子代理用一条补丁测试就打破了。
84 个用例里没有一个覆盖「ticker 活着时并发调用 DebugAttribution」。

**教训**：自测只能证明"我想到的路径是对的"。
真正的稳健性要靠**站在挑错立场**的第三方，
而且它们必须被允许写探针实测，而不是只读代码。
