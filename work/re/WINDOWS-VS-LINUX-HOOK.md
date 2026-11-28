# 为什么 Windows 版微信能 hook 而 Linux 版不能

## 一、找到的真实实现（全部核实过）

### 1. `aixed/WeChat-Hook` — 2244★，支持微信 **4.1.10.27**

**这是最关键的一个。**

| 项目 | 值 |
|---|---|
| 仓库 | `https://github.com/aixed/WeChat-Hook` |
| 目标微信 | **4.1.10.27**（Windows x64） |
| 加载方式 | `version.dll` 代理（DLL 劫持） |
| HTTP 端口 | `0.0.0.0:30001` |
| 发送接口 | `POST /SendTextMsg` |
| 图片接口 | `POST /SendImgMsg` |
| 数据库 | `POST /QueryDB/execute` |

**这是与我的 Linux 微信 4.1.1.7 版本号最接近的方案**（同为 4.1.x），
但它是 Windows 版。

#### 它的发送实现（`src/wx_send.cpp`）

```cpp
void SendText(const std::string& wxidorgid, const std::string& msg)
{
    uintptr_t base = GetWeixinDllBase();

    // 1. 分配消息对象（0x768 字节）
    uint64_t* msgBuf = HeapAlloc_mb<uint64_t>(0x768);
    BuildTextMessage(msgBuf, msg, wxidorgid);

    // 2. 构造数据包装
    uint64_t* data = HeapAlloc_mb<uint64_t>(0x20);
    data[0] = (uint64_t)(msgBuf + 2);
    data[1] = (uint64_t)(msgBuf);
    data[2] = 0;

    // 3. 构造 arg1（vtable + 数据指针）
    uint64_t* arg1 = HeapAlloc_mb<uint64_t>(0x28);
    arg1[0] = base + offset::param1_vtable;
    arg1[1] = reinterpret_cast<uint64_t>(data);
    arg1[2] = (uint64_t)data + 0x10;
    arg1[3] = (uint64_t)data + 0x10;
    arg1[4] = 1;

    // 4. 构造 arg2（参数块，0xE8 字节）
    uint64_t* arg2 = HeapAlloc_mb<uint64_t>(0xE8);
    BuildSendParam2_Text(arg2);

    // 5. 调用微信内部的 send_message 函数
    WeixinCall send_message = (WeixinCall)(base + offset::send_message);
    send_message((uint64_t)arg1, (uint64_t)arg2);
}
```

**核心：`call (base + offset::send_message)`**
—— 直接调用微信 DLL 内部的函数，传两个手工构造的指针。

### 2. `ttttupup/wxhelper` — 3209★

支持 3.8.0.41 / 3.8.1.26 / 3.9.0.28 / 3.9.2.23 / 3.9.2.26 / **3.9.5.81**。
原理同样是"定位关键 Call，编写 DLL 调用关键 Call，注入进程"。

功能列表（67 项）：发送文本/@、图片、文件、hook 消息、群管理、
撤回、朋友圈、小程序、收款……全部基于**直接调用微信内部函数**。

### 3. `lich0821/WeChatFerry` — 6814★

微信机器人框架，通过 hook 微信客户端实现。
核心是 `wcf` 插件，同样走 Windows DLL 注入路线。

### 4. `do1234521/wechat-linux-bridge` — 唯一的 Linux 方案

**但它的"Linux"是 Wine 跑 Windows 微信。**

```c
#define WX_SEND_TEXT_OFFSET        0xce6c80   // SendTextMsg
#define WX_SEND_MESSAGE_MGR_OFFSET 0x768140   // SendMessageMgr
#define WX_FREE_CHAT_MSG_OFFSET    0x756960
#define WX_RECV_MSG_HOOK_OFFSET    0xd19a0b
```

架构：
```
Wine 进程 (WeChat.exe)
  WeChatWin.dll
    ↕ hook (JMP patch)
  wxsend.dll (注入)
    ├── HTTP :19088
    └── 写 /tmp/wechat_incoming.jsonl
```

**Windows 微信 3.9.2.23 + Wine 8.x/9.x。**
不是 Linux 原生微信。

### 5. `ljc545w/ComWeChatRobot` — 1804★

PC 微信机器人，封装 COM 接口供 Python/C# 调用。
同样是 Windows 版注入。

---

## 二、决定性对比

| 维度 | Windows 版微信 | Linux 版微信 4.1.1.7 |
|---|---|---|
| 二进制大小 | `WeChatWin.dll` ~30MB | `wechat` 135MB |
| 符号 | 保留关键函数名/偏移 | **完全 stripped** |
| 加密 | 独立库 | **静态链接进主程序** |
| 发送函数 | **`SendTextMsg` @ 固定偏移** | **未知**（在 2265 万条指令中） |
| 消息对象 | **vtable 已知**（`0x768` 字节） | 未知 |
| 社区支持 | **大量项目（5+个，上千星）** | **零** |
| 突破方式 | `call (base + offset::send_message)` | ？ |

## 三、为什么 Linux 版无法用同样的方法

### Windows 可行的前提

1. **函数边界清晰** —— `SendTextMsg` 是一个独立函数，有确定的偏移
2. **对象布局可推断** —— vtable 地址已知，`0x768` 字节结构可构造
3. **DLL 结构** —— `WeChatWin.dll` 只有 30MB，可人工逆向
4. **版本迭代稳定** —— 3.9.x → 4.1.x 偏移变化可追踪

### Linux 版的问题

1. **完全 stripped** —— 无任何函数名，无法定位 `SendTextMsg` 等价物
2. **135MB 单体** —— 2265 万条指令，人工逆向不可行
3. **Qt + 静态链接加密** —— 加密、序列化、网络全在一个可执行文件内
4. **版本 4.1.1.7 极少人用** —— 没有社区积累

### 我实测到的事实

- 发送走 `writev(fd=91)`
- 三层虚调用（`call *0x10(%rax)` / `*0x30(%rax)` / `*0x18(%rax)`）
- 记录格式 `17 f1 04 00 a0` + 密文，165 字节
- body 128 字节，加密后立即释放
- 无 OpenSSL，加密静态链接
- protobuf-lite，无字段名

**这些是"结果"，不是"入口"。** 没有入口就调不了。

---

## 四、可行方案评估

### 方案 A：Wine + Windows 微信 + DLL 注入（唯一确定可行）

**用 `do1234521/wechat-linux-bridge` 或直接移植 `aixed/WeChat-Hook`**

| 优点 | 缺点 |
|---|---|
| ✅ 有完整开源实现 | ❌ 不是 Linux 原生微信 |
| ✅ 收发都能做 | ❌ Wine 稳定性问题 |
| ✅ 有 4.1.10.27 支持 | ❌ 需要 Windows 版微信安装包 |
| ✅ 偏移表可直接复用 | ❌ 与"Linux 容器微信"目标不同 |

**技术路线**：
```
Linux 容器
  ├── Wine 9.x
  ├── Weixin.exe 4.1.10.27（Windows 版）
  ├── version.dll（代理劫持）
  └── HTTP :30001 → OneBot v11 适配器
```

**这是唯一能在 Linux 上跑通"发消息"的方案。**

### 方案 B：Linux 原生微信只读（当前项目）

保持现状：读消息完整可用，发送返回 1404。

### 方案 C：Android（root + Frida）

`libilink2.so` 有完整符号，`SendRequestAsync` 可 hook。
但目标是 AArch64 APK，不是桌面端。

---

## 五、诚实结论

**"Linux 原生微信 4.1.1.7 发送消息"这条路，社区里零先例、零资料、零成功案例。**

不是我不够努力 —— 是这条路本身没人走通过。

**所有能跑通发消息的微信方案，走的都是"调用 Windows 版微信内部函数"这条路。**

如果一定要在 Linux 上发消息，正确答案是：
**Wine + Windows 微信 + DLL 注入**。

## 六、参考链接

| 项目 | 地址 | 星数 | 适用 |
|---|---|---:|---|
| aixed/WeChat-Hook | https://github.com/aixed/WeChat-Hook | 2244 | **微信 4.1.10.27** |
| ttttupup/wxhelper | https://github.com/ttttupup/wxhelper | 3209 | 3.8~3.9.5 |
| lich0821/WeChatFerry | https://github.com/lich0821/WeChatFerry | 6814 | 3.9.x |
| do1234521/wechat-linux-bridge | https://github.com/do1234521/wechat-linux-bridge | 0 | Wine + 3.9.2.23 |
| ljc545w/ComWeChatRobot | https://github.com/ljc545w/ComWeChatRobot | 1804 | 3.9.x |
| Hanson/vbot | https://github.com/Hanson/vbot | 4634 | 3.9.x |
| TonyChen56/WeChatRobot | https://github.com/TonyChen56/WeChatRobot | 7254 | 3.9.x |
