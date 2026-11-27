# 测试报告（自动生成口径 · 手工维护）

> 更新：2026-11-14 · 环境：Ubuntu 26.04 / Go 1.22.12（`~/tools/go`）/ 8 核 15 GiB

## 一、执行方式

```bash
export PATH=$HOME/tools/go/bin:$PATH
go vet ./...                 # 静态检查
go test ./... -count=1       # 单元 + 集成
go test ./... -race -count=1 # 竞态检测
```

## 二、结果汇总（最近一次）

| 包 | 用例数 | `-count=1` | `-race` |
|---|---|---|---|
| `internal/onebot` | 33 | ok | ok |
| `internal/wechat` | 8 | ok | ok |
| `cmd/onebot` | 0（仅构建） | — | — |
| `go vet` | — | clean | — |

代码规模：19 个 `.go`（2371 行实现 + 1121 行测试），41 个测试函数。

## 三、覆盖内容（逐项）

### OneBot 协议层

| 用例 | 覆盖点 |
|---|---|
| `TestEscapeRoundTrip` | CQ 码转义 9 组边界（`&` `[` `]` `,`、二次转义、引号、换行）双向可逆 |
| `TestStringEscapesText` | 正文只转义 `&[]`，**不转义逗号**（与 go-cqhttp 一致） |
| `TestSplitBasic` / `TestSplitMalformed` | 正常解析 + 未闭合/空类型/缺 `=` 容错 |
| `TestSplitEscapedBracketNotTreatedAsCQ` | 转义后的 `[CQ:…]` 不得被解析成段 |
| `TestStringStable` | 同输入两次序列化字节一致（字段顺序稳定） |
| `TestAuth` | 无 token→401、错 token→401、`Bearer` 与 `?access_token=` 均放行 |
| `TestParamForms` | GET query / POST JSON（字符串）/ POST JSON（段数组）/ POST urlencoded |
| `TestDispatchCodes` | 1404（微信无能力）、1404（未实现）、102（未知）、1400（缺参）、0（正常） |
| `TestNoLogin` | 未登录 → 1403 |
| `TestValidateConfig` | 缺 token / 无通道 必须拒绝启动 |
| `TestHealth` | `/health` 200 |
| `TestHTTPConcurrent` | **50 并发** send_private_msg，无丢写、无串包 |
| `TestHTTPSlowBackend` | 慢 backend（50ms）不阻塞 handler |
| `TestHTTPBadPayloads` | 非法 JSON / 空 JSON / 数组 / 缺参 / 未知 Content-Type |
| `TestHTTPHugeMessage` | 200 KB 消息参数不崩 |
| `TestHTTPUnknownAction` | 未知 action → 102（非 404） |
| `TestPushEventAfterClose` | 关闭后推送不 panic |
| `TestWSFrameRoundTrip` | 客户端帧掩码/长度编码（125/126/70000 三档） |
| `TestWSReadServerFrame` | 服务端帧解析 + 自动回 pong |
| `TestWSReverseIntegration` | **真实 TCP 握手**：`X-Self-ID`/`X-Client-Role`/`Authorization` 三头校验；action→echo 关联；心跳事件；**断线 1s 退避重连** |
| `TestWSBadFrameIgnored` | 非法 JSON 帧后连接仍可用 |
| `TestWSRoleDefault` | role 缺省回落 universal |

### 微信接入层

| 用例 | 覆盖点 |
|---|---|
| `TestDeduper` | svrID 去重 + 容量挤出 + svrID=0 不去重 |
| `TestCursorSalt` | WAL salt 变化判定游标作废（防重放） |
| `TestNormalizeText/Image/Voice/AppFile/AppQuote/System` | 六类消息解析 |
| `TestNormalizeUnknownKeepsData` | 未知类型保留原文（不丢数据） |
| `TestSystemActors` | 系统消息抽取 operator/target |
| `TestBackendNotReady` | 无数据源 → 报错 + Status.Good=false |
| `TestBackendMemSource` | 内存数据源登录/状态 |
| `TestBackendPumpAndDedup` | Pump 推送、自己发的不推、重复 Pump 不重复推 |
| `TestBackendPumpSourceError` | 数据源不可用 → 返回错误 + degraded |
| `TestBackendCursorInvalidated` | salt 变化后重读 |
| `TestHashIDStable` | wxid→int64 稳定且为正 |
| `TestToWeChatSegments` | 段转换 + 未知段报错（不静默丢弃） |
| `TestBackendNoAbilityForGetMsg` | `get_msg` 返回 ErrNoAbility |

## 四、测试过程中发现并修复的真实缺陷

| # | 缺陷 | 影响 | 修法 |
|---|---|---|---|
| 1 | 正文与 CQ 参数共用同一转义集 | 文本里的逗号被改写成 `&#44;`，破坏原文 | 拆分 `EscapeCQ`（正文）与 `EscapeCQParam`（参数） |
| 2 | `Split` 未对正文反转义 | `&#91;CQ:…&#93;` 解析后仍是转义形态 | flush 时 `UnescapeCQ` |
| 3 | **WSConn 写并发无锁** | 心跳 goroutine 与响应 goroutine 并发写同一 `bufio.Writer` → **race detector 实测报 DATA RACE** | 加 `wmu sync.Mutex` + `closed` 标记 |
| 4 | 测试 fake backend 无锁 | 50 并发下丢写（44/50），会掩盖真实问题 | fake 加锁 + 提供 `sentCount/sentAt` |
| 5 | 集成测试重连断言串行读 channel | 测试自身死锁 | 拆成两个独立 select |

> 第 3 条是**生产代码**的并发缺陷，由 `-race` 抓到，属本轮最有价值的产出之一。

## 五、尚未覆盖（明确列出，不冒充）

| 项 | 原因 |
|---|---|
| 真实微信端到端（登录/收发/多媒体） | 需 H1（小号扫码） |
| 容器内运行、资源限制、OOM 行为 | 需 H2（Docker） |
| 72h 稳定性、1C/1GB 压测 | 需 H1+H2 |
| SQLCipher 真实库解密 | 需 H1（登录后才有 db_storage） |
| `get_msg` / `get_forward_msg` 等 14 个 action | 未实现，按设计返回 1404 并记录 |
