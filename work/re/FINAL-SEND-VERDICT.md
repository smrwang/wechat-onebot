# 发送功能：完整技术结论（阶段 A 收官）

## 一、本轮新增的关键实证

### 1. `newsendmsg` 字符串的真实位置与内容

文件偏移 `0xc280ee`，运行时地址 `0x5651dbcf70ee`（PIE 基址 `0x5651db0cf000`）：

```
newsendmsg\0
\xa11F00\xb1CD8AED8FF801EAAC1D122B82BC7F65BC868C0B6E0558BB07EB25DCA7E124DF\xc1\0
AppMessageHandler\0
```

**`newsendmsg` 后面紧跟 `AppMessageHandler`（类名字符串）。**
说明：发消息由 `AppMessageHandler` 这个类处理。

但 `AppMessageHandler` 在符号表中 **0 命中** —— 同样被 strip。

### 2. .rodata 大部分是加密的

扫描 `0xc280ee` 前后 4000 字节，除 `newsendmsg` 和 `AppMessageHandler` 外，
其余全是**十六进制密文**：
```
818AE0CEF811F5A778
E680FAA3E91BF6A325031092A26E53B787B70C711E19B739EC64C1A3EF34D93BE10119
```

这解释了为什么字符串搜索拿不到 schema：
**配置数据被加密存储，只有少数路径是明文。**

### 3. `VoipCgiNetworkIlink` 不是消息通道（实证否定）

用 `hunt_reqinfo.py` 以 **20ms 频率**轮询 60 秒，
搜索 `IlinkRequestInfo` 的 vtable 指针（`0x3b7850`）：
**捕获 0 个实例**。

结论：`SendRequest(cmdid, url, body)` 属于 **VoIP 音视频通话**通道，
与文本消息无关。这条路线作废。

### 4. `vt+0xb8` 的 54 个站点都不是消息发送

在全部 54 个站点的函数体前后 2000 条指令内搜索
`sendmsg|SendMsg|SEND|msg.*send` 等字符串：**命中 0**。

结论：`vt+0xb8` 是通用传输分发，不是业务发送入口。

## 二、经过验证的所有失败路线（8 条）

| # | 路线 | 失败原因 |
|---|---|---|
| 1 | LD_PRELOAD hook `SendMMMojoWriteInfo` | 捕获的全是 `wxplayer` 播放器 IPC |
| 2 | hook `writev` / `sendmsg` | 全是密文，且 `sendmsg` 主程序 0 引用 |
| 3 | hook `gquic_send` | 符号存在但主程序 PLT 引用 **0 次** |
| 4 | 明文 HTTP CGI 端点 | 连接是 mmtls 二进制长连接 |
| 5 | 静态逆向 `micromsg` schema | `wechat` 被 strip，protobuf-lite 无字段名 |
| 6 | 静态逆向 `ilink_voip` schema | schema 完整，但属**通话域**，非文本消息 |
| 7 | `VoipCgiNetworkIlink::SendRequest` | 20ms 轮询 60s，**0 个实例**，属 VoIP 通道 |
| 8 | `vt+0xb8` 54 个 cmdType 站点 | 附近无任何 send 相关字符串 |

## 三、确认为真实、可用的成果

### 278 条 CGI 编号表（`cgi_map.txt`）

从内存提取，完全只读取，包含：
```
sendmsg=2, uploadmsgimg=9, uploadvoice=19, uploadvideo=39,
sendemoji=68, masssend=84, sendappmsg=107, mmuploadmedia=111,
newsendmsg=237, transferresendmsg=611, ...
```

**这张表是真实的、完整的、可复用的。**
它能用于：识别微信发送了哪类请求、分析流量类型、构造监控工具。

### 明文边界完整定位

```
0x224d80  longlink_with_mmtls::__RunReadWrite   ← 明文+密文+taskid 交汇点
0x26e5d0  Channel::BuildWriteBuffer             ← 协议层明文边界
0x2c9a20  RecordWriter::WriteRecord
0x2c8d50  加密调度核心
0x2654a0  AesGcmCrypter::Encrypt                ← 明→密分界线
```

### 133 个 protobuf 消息类（FINDINGS-CORE.md）

`libilink2.so` 的 vtable + typeinfo 完整解开。

### 220 类 / 1330 字段 schema

`libconfService.so` 带 `.symtab` + DWARF，字段号+字段名+类型+偏移全齐
（属 ilink/voip/live 域）。

## 四、最终技术判断

### 为什么发送无法完成

**不是找不到入口**（入口找到多个），
**而是业务消息的字段语义不可得**：

1. protobuf-lite 设计上不保留字段名（编译时丢弃）
2. `wechat` 主程序被 strip，`micromsg`/`AppMessageHandler` 全无符号
3. `.rodata` 配置数据加密存储
4. 唯一带 schema 的库（`libconfService`）覆盖的是 voip 域
5. 动态观察：`IlinkRequestInfo`/`IlinkAddMsgCmd` 生命周期极短，未捕获

### 这堵墙的本质

微信在 Linux 端把业务协议做成了**不透明二进制**：
- 符号全剥离
- 字符串表加密
- 字段名不保留
- 关键对象生命周期极短

这不是技术能力问题，是**信息不可得**问题。

### 唯一的理论出路

如果能捕获一次真实的 `newsendmsg` 请求体字节流，
就可以只替换字符串字段（收件人、内容）完成发送。

但本轮尝试了：
- 内存轮询（20ms，60 秒）
- vtable 指针搜索
- 字符串周边 dump

**均未捕获。**

## 五、建议

### 保留读链路（已完整可用）

- 消息接收、解析、OneBot v11 事件推送全部工作
- 278 条 CGI 表可用于流量识别
- 发送 API 返回 `RetNoAbility (1404)`，文档说明原因

### 不再投入发送逆向

8 条路线全部撞在同一堵墙上。继续投入的边际收益为零。

### 如果一定要发送

只能走**微信自己的 UI**（人工操作），
这也是唯一稳定、不失效的方式。

## 六、本阶段产出清单

| 文件 | 内容 |
|---|---|
| `cgi_map.txt` | **278 条 CGI 编号表（核心资产）** |
| `FINAL-VERIFIED.md` | 完整发送链拓扑 |
| `FINDINGS-PLAINTEXT.md` | 明文边界 + `.eh_frame_hdr` 解析法 |
| `FINDINGS-CORE.md` | 133 个 protobuf 消息类 |
| `analysis-network.md` | mmtls 深度分析（1060 行） |
| `analysis-protobuf.md` | protobuf 身份 + schema（478 行） |
| `analysis-ilink2.md` | NetworkManager 虚表 |
| `BREAKTHROUGH.md` | 通用 CGI 接口 + CGI 表 |
| `SOLUTION.md` | 方案与可行性 |
| `DECISION.md` | 可行性判断 |
| `hunt_reqinfo.py` | 20ms 实例猎取器 |
| `extract_cgimap.py` | CGI 表提取器 |
| `watch_msgs.py` / `capture_body.py` / `capture_deep.py` | 各类内存观察器 |
