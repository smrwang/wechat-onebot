# 逆向结论与可行性判断

## 一、已确认的技术事实（全部有反汇编/实证支撑）

### 1. 加密边界精确定位

```
业务层
  ↓
0x26e5d0  Channel::WriteData          ← 明文最完整的位置
  ↓ 0x26e7bb: mov $0x17,%edx (TLS application_data)
  ↓           call 0x2c9a20
0x2c9a20  RecordWriter::WriteRecord   ← 明文仍完整，前面只加了 record 头
  ↓ 0x2c9b36: call 0x2c8d50
0x2c8d50  Core
  ↓ 0x2c8e69: call *0x48(%rax)        ← AesGcmCrypter::Encrypt
                                            ← 明 → 密的分界线
```

### 2. WriteData 不是虚函数

在全部 PROGBITS 段里搜 `0x26e5d0` 作为 8 字节值，**0 处命中**。
结论：它不是 vtable 项，**可以直接按地址调用**，不需要伪造虚表。

### 3. 明文入口的最短调用形态

`0x270270` 是 WriteData 的薄包装（尾调用）：
```asm
mov 0x10(%rdx),%rcx    ; std::string 的容量/SSO 字段
mov 0x8(%rdx),%rdx     ; std::string 的长度
movzbl %sil,%esi
jmp 0x26e5d0
```
即签名等价于 `WriteData(int type, const std::string *data, ...)`。

### 4. 库已加载在当前进程

`libilink_network.so` 在主进程 pid 内（基址 0x7c4f39000000），
说明发送能力就在运行中的微信里，不需要重启或注入新进程。

## 二、被推翻的三个判断（重要）

| 原判断 | 实证结论 |
|---|---|
| libilink_protobuf 含 Descriptor/Reflection，可 dump schema | **错**。是 protobuf-lite，无 Descriptor/DescriptorPool/Reflection。22 个 FieldDescriptor 全是 ExtensionSet 的形参（前向声明） |
| 字段名可从二进制提取 | **错**。lite 运行时不需要字段名，编译时丢弃。`.rela.dyn` 里指向类型名的重定位 = 0 |
| objdump 能识别函数边界 | **不够**。386 个标签里 378 个是 PLT，内部函数只有 8 个。必须用 `.eh_frame_hdr`（14362 个 FDE） |

## 三、拿到了什么

### 完整消息类型目录
主程序 `.rodata` 里 **1613 个全限定消息类型名**：
- `micromsg.*` 1499 个（业务协议）
- `ilink.*` 41 个（传输层）
- `wmpf.*` 27 / `player.*` 25 / `ocr.*` 21

**发送消息的关键类型**：
| 类型 | 对应 CGI |
|---|---|
| `micromsg.SendMsgRequestNew` | `/cgi-bin/micromsg-bin/newsendmsg` |
| `micromsg.SendMsgResponseNew` | 同上（响应） |
| `micromsg.SendAppMsgRequest` | `sendappmsg` |
| `micromsg.SendPatRequest` | `sendpat` |
| `micromsg.SendFileUploadMsgReq` | `sendfileuploadmsg` |

源文件路径实证：`micromsg/message_send.pb.cc`

### 传输层消息类（libilink2，133 个已解析）
| vtable 槽 | 类名 |
|---|---|
| 0x3949f8 | `ilink::IlinkAddMsgCmd` |
| 0x391b78 | `ilink::AddMsgCmd` |
| 0x38f850 | `ilink::IlinkAppMessage` |

`IlinkAddMsgCmd` 字段结构（反汇编实证）：
| 字段 | wire_type | 类型 | 偏移 |
|---|---|---|---|
| 1 | 2 | string | +0x08 |
| 2 | 0 | varint | +0x10 |
| 3 | 2 | bytes | +0x18 |
| 4 | 2 | bytes | +0x20 系 |

对象 96 字节，has 标志位图在 +0x24。

## 四、还缺的关键一环

**从「业务意图（发给谁、发什么）」到「IlinkAddMsgCmd 对象」的映射没有找到。**

已经在 rw 内存段搜索 `IlinkAddMsgCmd` 的 vtable 指针，**0 个实例**，
说明该对象只在真正发送时创建。构造点只有两处（0xe3636、0xf6b36），
都是 `default_instance()` 单例初始化，不是发送路径。

## 五、三条可行路线的实际评估

### 路线 A：注入 + 调用 WriteData（最短，但风险最高）
- 优点：明文边界明确，函数非虚，库已加载
- 缺点：需要合法的 Channel 对象 + 已协商的 mmtls 会话密钥；
  自己构造这些 = 自己实现 mmtls 握手，工作量等于重写协议栈
- **实际不可行**（除非劫持现有 Channel 实例）

### 路线 B：劫持现有连接（中等风险，可行）
- 在 WriteData 上挂 hook，**在微信自己发送时**捕获明文 record
- 然后**重放**该 record（改收件人/内容）
- 障碍：record 里有序号（nonce/sequence），重放会被服务器拒绝
- 需要确认：mmtls 是否有 anti-replay

### 路线 C：找到业务层入口（最正，工作量最大）
- 从 `micromsg.SendMsgRequestNew` 的序列化代码入手
- 但符号全剥离，且字段名不存在，只能靠字段号 + wire type 反推
- 需要先知道 `message_send.pb.cc` 编译后的代码在哪

## 六、下一步建议

1. **先验证路线 B 的可行性**：确认 mmtls 是否有 anti-replay / 序号机制
   （查 record 头里的 length 字段之后是否还有 nonce）
2. 如果无 anti-replay，路线 B 就是最优解
3. 如果有，回到路线 C，但需要先解决"字段号 → 语义"的映射

---

## 七、mmtls 完整架构（从二进制源码路径提取）

```
mars/mm-ext/src/mmtls/
├── longlink_with_mmtls.cc        ← 长连接（消息收发主路径）
├── shortlink_with_mmtls.cc       ← 短连接（CGI 请求）
├── mmtls_ctrl_info.cc
└── mmtls_lib/
    ├── client/
    │   ├── mmtls_client_channel.cpp          ← 通道，含 con_seq_number_
    │   ├── mmtls_client_channel_processor.cpp
    │   ├── mmtls_client_credential_manager.cpp  ← 凭据管理
    │   ├── mmtls_client_credential_storage.cpp
    │   └── mmtls_client_psk.cpp              ← PSK
    └── comm/
        ├── mmtls_aead_crypter_aes_gcm.cpp    ← AES-GCM 实现
        ├── mmtls_alert.cpp
        ├── mmtls_channel.cpp
        ├── mmtls_ciphersuite.cpp
        ├── mmtls_connection_cipher_state.cpp  ← 加密状态（含序号）
        ├── mmtls_data_pack.cpp
        ├── mmtls_extensions.cpp
        ├── mmtls_handshake_messages.cpp
        ├── mmtls_handshake_state.cpp
        ├── mmtls_http_pack.cpp
        ├── mmtls_key_pair.cpp
        ├── mmtls_openssl_crypto_util.cpp
        ├── mmtls_psk.cpp
        ├── mmtls_record_head.cpp
        ├── mmtls_record_reader.cpp
        └── mmtls_record_writer.cpp
```

## 八、防重放机制确实存在（路线 B 的硬障碍）

字符串实证：
```
con_seq_number_                        ← 连接序号成员变量
GetFirstSequenceID                     ← 获取初始序号
invalid sequence number                ← 服务器校验失败的错误
CHECK_TRUE [%s] "connection sequence number is null"
```

`con_seq_number_` 属于 `mmtls_client_channel`，每条 record 携带递增序号。
**结论：抓包重放旧 record 会被服务器以 "invalid sequence number" 拒绝。**

## 九、最终可行性判断

| 路线 | 可行性 | 原因 |
|---|---|---|
| A. 自建 Channel 调用 WriteData | **不可行** | 需要完整 mmtls 握手（ECDHE + PSK + 证书链），等于重写协议栈 |
| B. Hook WriteData 抓明文后重放 | **不可行** | con_seq_number_ 防重放，旧序号被拒 |
| B'. Hook WriteData 抓明文后**重新加密** | **理论可行** | 需要拿到会话密钥 + 能推进序号 |
| C. 完整逆向协议后自实现 | **可行但工作量巨大** | 132 个源文件的协议栈 |
| D. 找到业务层 sendmsg 入口直接调用 | **最有希望** | 绕过协议细节，复用现有连接 |

### 路线 D 的关键
微信自己发送时，走的是：
```
业务层 → IlinkAddMsgCmd 对象 → 序列化 → longlink_with_mmtls → WriteData → 加密 → socket
```
如果能找到"业务层 → IlinkAddMsgCmd"的那一环，就能**让微信自己完成加密和序号管理**。

已知：
- `IlinkAddMsgCmd` vtable 槽 0x3949f8
- 构造函数 0xe35e0
- ParseFromArray 0xd7b80
- 字段：1=string(+0x08), 2=varint(+0x10), 3=bytes(+0x18), 4=bytes
- 运行时搜索：0 个实例（未在发送态）
- 构造点：0xe3636 / 0xf6b36，都是 default_instance 单例

**下一步必须做**：在微信**真实发送一条消息时**，观察内存里是否出现
`IlinkAddMsgCmd` 实例（vtable 指针 = base+0x394a08）。如果有，就能：
1. 抓出该实例的字段值（知道字段语义）
2. 找到创建它的调用栈（找到业务入口）
