# 突破：找到通用 CGI 发送接口（不依赖 micromsg schema）

## 一、核心发现

`libconfService.so` 的 `.symtab` **完整保留**，暴露了一个通用 CGI 封装类：

```cpp
namespace wxvoipsdk {
class VoipCgiNetworkIlink {
    void Init(IVoipCgiNetworkCallback*);
    void InitNetworkManager();
    uint SendRequest(uint cmdid, std::string const& url, std::string const& body);
    void CancelTask(uint);
    void CancelAllTask();
    uint GetRealUin();
    void OnReceiveNotifyEvent(uint, char const*, uint);
    void OnSendRequestComplete(uint, int, char const*, uint);
    void OnAppSessionTimeoutEvent();
    void OnReceiveSyncMessageEvent(uint, char const*, uint);
};
}
```

**关键**：`SendRequest(cmdid, url, body)` —— 
- `url` 是 CGI 路径字符串（如 `/cgi-bin/micromsg-bin/newsendmsg`）
- `body` 是**已序列化的 protobuf 字节流**

**这意味着我们不需要知道 `micromsg.SendMsgRequestNew` 的字段结构**。
只要能把消息体构造出来塞进 `body`，就能发。

## 二、SendRequest 的完整实现（反汇编实证）

地址 `0xc2ffa`，大小 `0x2cc`。

```
1. 构造 IlinkRequestInfo              call 0xc478a (ctor)
2. set_cmdid(cmdid)                   call 0xc484a
3. set_url(url)                       call 0xc48a8
4. set_body(body)                     call 0xc490a
5. set_net_type(net_type)             call 0xc4998
6. set_crypto_algo(crypto_algo)       call 0xc49f2
7. set_retry_count(retry)             call 0xc496a
8. [条件] set_long_polling(bool)      call 0xc4a4c
9. [条件] set_long_polling_timeout(i) call 0xc4a7c
10. set_timeout_ms(timeout)           call 0xc493c

11. SerializeToString(&bytes)         call 0x1199e0
12. 取网络对象并虚调用：
    mov -0xa8(%rbp),%rax
    mov 0x10(%rax),%rdx          ; rdx = this->+0x10（网络对象）
    mov 0x10(%rax),%rax
    mov (%rax),%rax              ; vtable
    add $0x58,%rax               ; 槽 +0x58
    mov (%rax),%rax
    mov %rdx,%rdi
    call *%rax                   ; ★ 真正发送
13. 保存返回值到 -0x9c(%rbp)
```

## 三、IlinkRequestInfo 完整结构（schema 实证，14 字段）

```
## ilink_voip::IlinkRequestInfo   fields=14  classInfo@0x3c4070  fieldInfo@0x3c3e40
    1  optional uint32  memoff=0x10   cmdid                    ← 命令号
    2  optional string  memoff=0x18   url                      ← CGI 路径
    3  optional bytes   memoff=0x20   body                     ← 请求体（已序列化）
    4  optional uint32  memoff=0x28   timeout_ms
    5  optional uint32  memoff=0x2c   retry_count
    6  optional enum    memoff=0x30   net_type                 (IlinkNetType)
    7  optional enum    memoff=0x34   crypto_algo              (IlinkCryptoAlgo)
    8  optional bool    memoff=0x38   limit_flow
    9  optional bool    memoff=0x39   limit_frequency
   10  optional bool    memoff=0x3a   long_polling
   11  optional int32   memoff=0x3c   long_polling_timeout
   12  optional enum    memoff=0x40   content_type
   13  optional bool    memoff=0x44   network_status_sensitive
   14  optional enum    memoff=0x48   cgi_type
```

完整 setter 全部存在（`.symtab` 可查）：
`set_cmdid` `0xc484a` / `set_url` `0xc48a8` / `set_body` `0xc490a`
`set_timeout_ms` `0xc493c` / `set_retry_count` `0xc496a`
`set_net_type` `0xc4998` / `set_crypto_algo` `0xc49f2`
`set_long_polling` `0xc4a4c` / `set_long_polling_timeout` `0xc4a7c`

## 四、cmdType 的实际情况（订正子代理）

### 子代理先说 6 处 → 实测 54 处

全程序 `call *0xb8(%r9/%r8)` 共 **54 处**，
cmdType 分布从 `0x1` 到 `0x2e`（1~46），是一个**完整的命令号空间**。

| 出现次数 | cmdType |
|---|---|
| 3 次 | 0x1(1), 0xe(14), 0x2e(46) |
| 2 次 | 0x2(2), 0xd(13), 0xf(15), 0x13(19), 0x14(20), 0x16(22), 0x17(23), 0x18(24), 0x19(25), 0x1b(27), 0x1c(28), 0x1d(29), 0x2d(45) |
| 1 次 | 0x8, 0xb, 0xc, 0x12, 0x15, 0x1e~0x25, 0x29, 0x2b |
| 非立即数 | 4 处（运行时计算） |

**结论**：`vt+0xb8` 是通用 CGI 分发槽，每个 cmdType 对应一种业务请求。
子代理只找到 6 个是因为它按"对象来自 0x7b20a30"过滤，实际来源更多。

### 子代理的重要订正（已采纳）

`0x6219170` 实证：
```asm
test %sil,%sil
je   0x621918d          ; sil==0 → +0xa0
mov  0x98(%rax),%rax    ; sil!=0 → +0x98
xor  %esi,%esi          ; ← esi 被清零
jmp  *%rax
```
**`+0x98` 的第一参被 xor 清零，是开关值，不是 cmdType。**
我上一轮的"`GetContextNoSTL()->vt[+0x98]` 是发送入口"结论**错误**，已作废。

真正的发送入口是 `vt+0xb8`（带 cmdType + 多个 protobuf 对象）。

## 五、现在的实际障碍（唯一一个）

**不知道 newsendmsg 的请求体该是什么字节流。**

好消息是：
- 发送通道已完全打通（`SendRequest(cmdid, url, body)`）
- `body` 是原始字节，不要求特定类型
- 不需要 schema 就能传任意字节

坏消息是：
- 服务器会校验 `body` 是否是合法的 protobuf
- 需要知道字段号才能构造合法消息

### 但这里有一条新路

既然 `body` 只是 bytes，那么**可以先抓一个真实的 newsendmsg body**，
然后只改其中的字符串字段（收件人 wxid、内容），其他字节原样保留。

**前提**：需要能观察到一次真实的发送。

## 六、下一步（按可行性排序）

### 方案 1：观察 `IlinkRequestInfo` 实例（推荐，零风险）
`IlinkRequestInfo` 的构造是 `new` + setter，
对象在堆上，序列化后被销毁。

监视进程内存里包含 `/cgi-bin/micromsg-bin/newsendmsg` 字符串的缓冲，
读出它前后的字节 → 得到真实的 body 结构。

**不需要 hook，只读内存。**

### 方案 2：监视序列化输出
`SerializeToString(&bytes)` 产生 std::string，
里面有 url 和 body 的原始字节。
在内存里搜 `newsendmsg` 字符串，附近就是完整的请求结构。

### 方案 3：hook `SendRequest`（有风险）
在 `0xc2ffa` 挂 hook，捕获完整的 `(cmdid, url, body)` 三元组。
- 优点：100% 准确
- 缺点：需要注入，有崩溃风险

## 七、为什么这次不一样

之前所有尝试都失败了，因为都在找"谁发了密文"或"谁构造了 protobuf"。

这次找到的是**通用 CGI 封装层**：
- 它接受 `(cmdid, url, body)` 三个简单参数
- `libconfService.so` **未 strip**，所有符号可查
- `SendRequest` 是普通函数（`t` 本地符号），可定位可调用

**即使不知道 micromsg schema，只要能捕获一次真实的 body，
就能通过"改字符串字段"的方式发送自己的消息。**

---

## 八、实测突破：CGI 编号表完整提取（278 条）

### 提取方法（纯只读，不注入）

微信内存中保存着一份完整的 CGI 路由表，格式为：
```
<cgi reqid."NNN" respid."1000000NNN" nettype."3" netstrategy."0"
     netproto."2" netchannel."1">CGIName\x00/cgi\x00
```

用 `extract_cgimap.py` 扫描进程 rw 内存，正则提取，
得到 **278 个 CGI 及其编号**，落盘 `cgi_map.txt`。

### 发送类 CGI（关键子集）

| reqid | hex | CGI 名 | 用途 |
|---:|---|---|---|
| **2** | 0x02 | **sendmsg** | 发送消息（老接口） |
| 9 | 0x09 | uploadmsgimg | 上传图片 |
| 19 | 0x13 | uploadvoice | 上传语音 |
| 39 | 0x27 | uploadvideo | 上传视频 |
| 46 | 0x2e | uploadhdheadimg | 上传高清头像 |
| 68 | 0x44 | sendemoji | 发送表情 |
| 84 | 0x54 | masssend | 群发 |
| **107** | 0x6b | **sendappmsg** | 发送应用消息（公众号/链接/文件） |
| 111 | 0x6f | mmuploadmedia | 上传媒体 |
| 158 | 0x9e | uploadinputvoice | 上传语音输入 |
| **237** | 0xed | **newsendmsg** | 发送消息（新接口） |
| 611 | 0x263 | transferresendmsg | 重发转账消息 |

### 其他有价值的条目

| reqid | CGI | 用途 |
|---:|---|---|
| 27 | newinit | 初始化 |
| 32 | newreg | 注册 |
| 34 | searchcontact | 搜索联系人 |
| 36 | addchatroommember | 加群成员 |
| 37 | createchatroom | 创建群 |
| 44 | verifyuser | 好友验证 |
| 118 | getprofile | 获取资料 |
| 155 | geta8key | 获取 a8key |
| 178 | newauth | 认证 |
| 180 | newsync | 同步 |

## 九、cmdType 与 CGI 编号的关系

### 实证：不是同一个数

- `vt+0xb8` 的 cmdType 分布：0x1 ~ 0x2e（1~46）
- CGI 编号范围：2 ~ 611

**两者不是同一套编号。**

### 进一步验证

搜主程序里 `mov $0xed,%esi`（newsendmsg=237）：
**未找到**。说明 newsendmsg 不走硬编码 cmdType。

搜 `mov $0x2,%esi`（sendmsg=2）：
找到 4 处，但逐个检查发现都在**非网络路径**上
（其中一处 `0x36e2532` 附近引用的是
`Security.JSONParser.ChromiumExtensionUsage`，与消息无关）。

**结论**：`vt+0xb8` 的 cmdType 是另一套编号体系，
与从内存提取的 CGI reqid **不是同一个命名空间**。

## 十、当前掌握的全部事实

### 已确认可用

| 能力 | 证据 |
|---|---|
| 通用 CGI 发送接口 `SendRequest(cmdid, url, body)` | `libconfService.so` 符号表，`0xc2ffa` |
| `IlinkRequestInfo` 14 字段完整结构 | schema 实证 |
| 全部 setter 地址 | `.symtab` 可查 |
| 278 个 CGI 名与编号对照 | 内存实测提取 |
| 明文边界 `__RunReadWrite @0x224d80` | 静态反汇编 |
| 发送分发槽 `vt+0xb8` 54 处调用 | 全程序扫描 |

### 仍然缺失

| 缺口 | 原因 |
|---|---|
| `newsendmsg` 请求体的字段结构 | `wechat` 被 strip，protobuf-lite 无字段名 |
| cmdType 与 CGI 编号的映射规则 | 两套编号体系，未找到转换代码 |

## 十一、这条路的真实可行性

### 可行部分

`SendRequest(cmdid, url, body)` 接受**任意字节**作为 body。
如果能构造出合法的 protobuf，就能发送。

### 不可行部分

构造合法 protobuf 需要知道字段号。
`micromsg.SendMsgRequestNew` 的字段号只能从序列化代码反推，
而主程序被 strip，只能靠立即数猜语义 —— 不确定且工作量大。

### 唯一剩下的通路

**从内存抓取一次真实的 `newsendmsg` 请求体**，
然后只替换其中的字符串（收件人 wxid、消息内容），保留其余字节结构。

这需要 `IlinkRequestInfo` 实例在内存中可观测。
本轮多次尝试未捕获到（对象生命周期极短）。

**如果这条路也走不通**，那么发送功能在本机环境下确实无法通过纯软件方式实现，
应当如实告知并保留现有读链路。

## 十二、脚本工具清单

| 脚本 | 用途 |
|---|---|
| `watch_addmsg.py` | 监视 `IlinkAddMsgCmd` 实例 |
| `watch_msgs.py` | 监视多类 protobuf 对象 |
| `capture_body.py` | 抓取 CGI 路径字符串周边内存 |
| `capture_deep.py` | 深挖 1280 字节上下文 |
| `extract_cgimap.py` | **提取完整 CGI 对照表（278 条）** |

全部为只读 `/proc/<pid>/mem`，不注入、不修改、不发送。
