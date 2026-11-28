# libilink_protobuf.so 与 wechat 主程序：protobuf 消息类型静态分析

分析对象：`/opt/wechat/wechat`（141,664,136 B，PIE，`.rodata` 在文件偏移 0x9F0340 / vaddr 0x9F0340，长 28,439,316 B）
与 `/opt/wechat/libilink_protobuf.so`（188,272 B）。
方法：`readelf -SW/-lW/--dyn-syms`、`nm -D`、`c++filt`、`strings -a -t`、pyelftools 直接读 `.rodata`/`.rela.*`/`.dynsym`。全程只读，未 attach 进程，未修改任何 `/opt/wechat` 文件。

所有结论分三档标注：**[实证]** = 有可直接复现的命令/字节证据；**[推断]** = 基于实证的结构性推理，但缺一步直接确认；**[未找到]** = 明确搜过且没有。

---

## 0. 结论先行

- 任务前提里"libilink_protobuf.so 含 Descriptor / Reflection / 描述符池"这一判断 **在实际二进制里不成立**。它是 **lite 版（protobuf-lite / ilink 定制 namespace `ilink::protobuf`）运行库**，只有 WireFormatLite / CodedStream / ExtensionSet / ZeroCopyStream / strutil，**没有任何 Descriptor、DescriptorPool、Reflection、DynamicMessage、TextFormat、DescriptorProto 支撑代码**。所以"从 .so 里 dump schema"这条路在静态层面不通。
- 但主程序 `wechat` 里 **有 1613 个完整的全限定消息类型名字符串**（`micromsg.*` 1499 / `ilink.*` 41 / `wmpf.*` 27 / `player.*` 25 / `ocr.*` 21），以及 **179 个 `.pb.cc` 源文件路径**（含目录结构）。这是真的 schema 目录信息。**[实证]**
- **字段名（field name）在二进制里不存在**。lite 运行时不需要字段名，编译时全部丢弃；实测 .rodata 中没有任何指向这些类型名字符串的重定位/指针（`.rela.dyn` 中指向 `micromsg.*` 等 fq name 的 ABS 重定位数 = 0），说明它们是以**裸字符串表**形式躺在 .rodata，由**没有导出符号的注册表代码**按固定步长索引——不是 C++ 静态对象。
- 因此：**消息类型清单拿到了；字段号/字段类型/嵌套结构拿不到（静态）。** 详见 §5 和 §6。

---

## 1. libilink_protobuf.so 的真实身份（推翻原假设）

### 1.1 namespace 是 `ilink::protobuf`，不是 `google::protobuf` **[实证]**

```
$ grep -c "_ZN6google8protobuf8internal" static/libilink_protobuf_exports.txt
0
$ c++filt < static/libilink_protobuf_exports.txt | grep -c "FieldDescriptor"
22
```

22 个 `FieldDescriptor` 全部是 **`ExtensionSet::AddXxx/SetXxx` 的形参类型**，不是描述符类本身：

```
ilink::protobuf::internal::ExtensionSet::AddInt32(int, unsigned char, int, ilink::protobuf::FieldDescriptor const*)
ilink::protobuf::internal::ExtensionSet::RegisterMessageExtension(ilink::protobuf::MessageLite const*, int, unsigned char, bool, bool, ilink::protobuf::MessageLite const*)
```

`FieldDescriptor` 在这里是 **前向声明的不完整类型指针**（extension 只需要透传它），库里没有 `FieldDescriptor` 的定义、没有 `Descriptor`、没有 `DescriptorPool`、没有 `Reflection`、没有 `DynamicMessage`。原文"42 个 Descriptor/Reflection/Field 相关符号"实际是 22 个、且全是 ExtensionSet 形参。

### 1.2 导出清单是典型的 protobuf-lite 运行库 **[实证]**

536 个导出按功能分：

| 模块 | 代表符号 | 说明 |
|---|---|---|
| WireFormatLite | `WriteInt32/WriteString/WriteMessage/WriteGroup/ReadPackedEnumNoInline/SkipField` | 编解码 |
| io | `CodedInputStream::PushLimit/ReadVarint32Fallback/ReadTagFallback`、`CodedOutputStream::VarintSize32Fallback`、`ZeroCopyInputStream/OutputStream`、`FileInputStream/FileOutputStream/IstreamInputStream/OstreamOutputStream/LimitingInputStream/ConcatenatingInputStream` | IO |
| internal | `ExtensionSet::*`（整套 ~40 个）、`RepeatedPtrFieldBase::Reserve/Swap`、`FieldSkipper::SkipMessage/SkipField`、`GeneratedExtensionFinder`、`ExtensionFinder` | 运行时 |
| MessageLite | `ParseFromArray/ParsePartialFromArray/ParseFromString/SerializeToArray/SerializeAsString/AppendToString/MergeFromCodedStream/ByteSizeLong` | 基类 |
| strutil/stubs | `SimpleItoa/SimpleFtoa/SimpleDtoa/FastHexToBuffer/StringPrintf/StringAppendF/SplitStringUsing/JoinStrings/StripString/CEscapeString/safe_strtof/NoLocaleStrtod` | 辅助 |

`.rodata` 里的源码路径直接自证版本与模块：

```
/data/devops-wconan-component/workspace/p-7b54498edf6c4de19e8362189ec5d6be/src/ilink-protobuf/2fdb89c6_1734667205/src/extension_set.cc
.../src/ilink-protobuf/2fdb89c6_1734667205/src/message_lite.cc
.../src/ilink-protobuf/2fdb89c6_1734667205/src/wire_format_lite.cc
.../src/ilink-protobuf/2fdb89c6_1734667205/src/io/coded_stream.cc
.../src/ilink-protobuf/2fdb89c6_1734667205/src/io/zero_copy_stream_impl.cc
.../src/ilink-protobuf/2fdb89c6_1734667205/src/io/zero_copy_stream_impl_lite.cc
.../src/ilink-protobuf/2fdb89c6_1734667205/src/stubs/strutil.cc
.../src/ilink-protobuf/2fdb89c6_1734667205/src/stubs/substitute.cc
```

**没有** `descriptor.cc`、`descriptor.pool.cc`、`reflection_ops.cc`、`dynamic_message.cc`、`text_format.cc`。**[实证]**

版本特征：为 **proto2 风格 lite**（存在 `ExtensionSet`、`WriteGroup`、`InitializationErrorString`、`"; because it is missing required fields: "` 文案 → required 字段语义，proto3 没有这些）。**[实证]**

`libilink_protobuf.so` 自身 **不 import 任何 protobuf 符号**（`readelf --dyn-syms | grep UND | grep -c protobuf` = 0），完全自包含。

### 1.3 .proto 文件名搜索：全盘只有 andromeda 的 3 个，与微信业务无关 **[实证]**

```
$ for f in wechat libilink2.so libilink_network.so libilink_protobuf.so libmmmojo.so libandromeda.so libconfService.so libowl.so libroam_migration.so libwxtrans.so wxutility wxplayer; do
    echo "$f: $(strings -a $f | grep -cE '\.proto$')"; done
wechat: 0 | libilink2.so: 0 | libilink_network.so: 0 | libilink_protobuf.so: 0
libmmmojo.so: 0 | libandromeda.so: 5 | libconfService.so: 0 | libowl.so: 0
libroam_migration.so: 0 | libwxtrans.so: 0 | wxutility: 0 | wxplayer: 0
$ strings -a libandromeda.so | grep -E '\.proto$'
quic_trace.proto
.placeholder.proto
google/protobuf/descriptor.proto
```

`libandromeda.so` 是 Chromium/QUIC 栈（`quic_trace.proto`、`google/protobuf/descriptor.proto` 是 QUIC trace 采集用的）。**注意**：这意味着 andromeda 里有**完整的 google protobuf（含 descriptor.proto 的反射代码）**，理论上那里有 DescriptorPool 可用——但它跟 `micromsg` schema 无关，只是"运行时存在一个能解析 `descriptor.proto` 的池"。**[实证 + 由此得出的旁路推论见 §6.4]**

主程序 `wechat` 里 `.proto` 文件名 = 0，因为**它引用的是 `.pb.cc`（生成后的 C++ 源），不是 `.proto`**。

---

## 2. 主程序里的 schema 目录（这是本任务最有价值的实证产出）

### 2.1 179 个 `.pb.cc` 源路径 **[实证]**

```
$ strings -a /opt/wechat/wechat | grep -E '\.pb\.cc' | wc -l     # 179
```
去重后 179 个（其中 176 个是唯一路径，3 个重复出现于不同字符串块）。路径分三类根：
- `/data/devops-xwechat/workspace/xwechat_linux_x86_64_rel/kernel/foundation/network/protocol/...`（**微信业务协议，绝大多数**，161 个）
- `/data/devops-xwechat/workspace/xwechat_linux_x86_64_rel/kernel/component/mmipc/utility/protocol/utility_message.pb.cc`
- `/data/devops-xwechat/workspace/mars_linux_wconan/mars-private/...`（mars CDN/SMC/MMDNS 基础库，~14 个）

完整清单已落盘：[pb_cc_files.txt](pb_cc_files.txt)。

**发送最相关的那一条（实证，直接命中）**：

```
/data/devops-xwechat/workspace/xwechat_linux_x86_64_rel/kernel/foundation/network/protocol/micromsg/message_send.pb.cc
```

同一目录下另有 `message_pat.pb.cc`（拍一拍）、`message_revoke.pb.cc`（撤回）、`message_settop.pb.cc`（置顶）、`message_voice.pb.cc`（语音）、`base_request.pb.cc` / `base_response.pb.cc`。

### 2.2 1613 个全限定消息类型名 **[实证]**

`.rodata` 中以 NUL 分隔、且前后都是 NUL（即"独立字符串"）的消息类型名共 **1526** 个；另外 **87** 个只以"拼接块"形式出现（多个名字被压进同一个字符串、甚至中间夹着 `.pb.cc` 路径），这些是**被链接器字符串尾部合并（string tail merging）吃掉了 NUL** 的同一批数据：

```
b'...\x00/data/.../micromsg/message_send.pb.cc\x00/data/.../micromsg/set_chatroom_announcement.pb.cc\x00micromsg.UpdateWxaStarRecordRequest\x00micromsg.OnlineInfo\x00...'
```

完整清单：[message_types.txt](message_types.txt)（1613 条）、[standalone_types.txt](standalone_types.txt)（1526 条独立串）、[not_standalone.txt](not_standalone.txt)（87 条被合并的）。

命名空间分布：`micromsg.*` 1499、`ilink.*` 41、`wmpf.*` 27、`player.*` 25、`ocr.*` 21。
（`mmfinder.*` 的 20 个字段级名字也存在于同一区域，但其 fq 名多数落在被合并的块里，计数偏低，不要当作完整清单。）

`micromsg.*` 的命名后缀高度规整，说明是同一套生成规则：`...Request` / `...Response` / `...Req` / `...Resp` / 纯数据类型（`...Info` / `...Data`）。

### 2.3 发送相关消息类型（任务第 2 项，已定位） **[实证]**

从 1613 条里筛出 send/addmsg 语义的：

| 全限定名 | 判定依据 | 与 `/cgi-bin/micromsg-bin/newsendmsg` 的关系 |
|---|---|---|
| **`micromsg.SendMsgRequestNew`** | 字符串实体 @ `.rodata` vaddr `0xb5ce9a` | **强关联**：`New` 后缀 + `SendMsg` + 与 `SendMsgResponseNew` 成对，且落在 `message_send.pb.cc` 相邻的字符串簇 |
| **`micromsg.SendMsgResponseNew`** | @ `0xc3c79f` | 与上成对 |
| `micromsg.SendAppMsgRequest` / `Response` | @ `0xa2667c` / 邻近 | 公众号/应用消息发送（`sendappmsg` 接口） |
| `micromsg.SendPatRequest` / `SendPatResponse` | @ `0xb5d3ad` | 拍一拍（`sendpat` 接口，CONTEXT 已确认存在） |
| `micromsg.SendFileUploadMsgReq`/`Resp`/`SendFileUploadMsgFileInfo` | — | 文件上传消息 |
| `micromsg.SendOpenIMVerifyRequestReq`/`Resp`、`SendOpenIMVerifyReplyReq`/`Resp` | — | OpenIM 好友验证 |
| `micromsg.VoIPMtSendBannerMsgRequest`/`Response` | — | VoIP 横幅 |
| `micromsg.BizOneMassSend`、`BizRecent48hOrOneMassSend` | — | 公众号群发（标志位，非消息体） |
| `ilink.IlinkAddMsgCmd`、`ilink.IlinkBypassMsgItem`、`ilink.IlinkBypassMsgList`、`ilink.IlinkMsgIotAppMsg` | 只在合并块中出现 | **ilink 通道**的加消息命令（非 micromsg CGI 通道） |

**旁证（服务端字段）**：`.rodata` vaddr `0xa5aaa7` 处的独立串：
```
b'\x00retcode\x00cgi_success\x00union_source\x00openim hb not supported\x00'
```
`retcode` 与 `cgi_success` 相邻、且 `GetChatroomTopMsgInfo` 一带（`0xa1684c`）出现：
```
b'h5_url\x00cmd_id\x00time_line\x00BaseRequest\x00unreadCount\x00'
```
这两组是 **lite 运行时不会出现的东西**——lite 不保留字段名。它们是**上层业务代码里手写的字段名常量**（日志/JSON/埋点/显式序列化辅助），这证明微信团队自己在某些路径上是按字符串名访问字段的（大概是一层自研的反射式层）。**这构成 §6.3 建议的确凿动机。**

---

## 3. `micromsg.BaseRequest`：为什么它是关键，以及静态层面为什么到此为止

`micromsg.BaseRequest` @ `.rodata` vaddr `0xa2641b`，紧邻字符串：

```
b'update_status\x00last_scan_start_time\x00dir2\x00\xa11900\xb1D291...\xc1\x00\xa10B00\xb1EE8B...\xc1\x00
   ...assign_skbuffer to==nullptr\x00micromsg.BaseRequest\x00micromsg.SKBuiltinBuffer_t\x00micromsg.MmecGetProductH5UrlResp\x00...'
```

三类东西在同一段里交错：日志字符串、**msgpack 风格的片段**（`\xA1`=fixstr(1) / `\xB1`=fixstr(17) / `\xC1` 等 Rey 的 MessagePack 标签，见 `EE8BCA81FB06E9AD...` 这类定长十六进制）、以及**裸 fq 类型名**。这说明消息类型名所在的区域是**一个统一的内嵌 schema/编码辅助表**，和 log 字符串共用 .rodata。

`BaseRequest` 是每个 micromsg CGI 请求的第一个字段（`sessionkey` / `uin` / `deviceid` / `clientversion` 等），也是 CONTEXT 里 `/cgi-bin/micromsg-bin/*` 通吃的前提。它的类型名有实证，但字段号没有 —— 见下节。

---

## 4. 尝试的定性方法及其失败点（为什么字段结构拿不到）

按任务书的三条线索逐条做了，全部测过：

### 4.1 `protobuf_AddDesc_*` / `descriptor_table_*` → 不存在 **[实证]**

```
$ strings -a wechat | grep -iE "protobuf_AddDesc|descriptor_table_|_descriptor_init"   # 0 行
$ readelf --dyn-syms -W wechat | grep -ci protobuf                                      # 0
$ readelf --dyn-syms -W wechat | awk '$7!="UND" && $4=="FUNC"' | wc -l                  # 1（只有 main）
$ readelf -S -W wechat | awk '/\.symtab/{c++} END{print c+0}'                            # 0
```

主程序是 **strip 过的 PIE**，`.dynsym` 里只导出 `main`，其余 1129 个 FUNC 全是 `UND`（导入）。既没有 `protobuf_AddDesc_micromsg_2fmessage_5fsend_2eproto` 这类函数名，也没有 `descriptor_table_...` 变量名。**符号层这条路彻底没有。**

### 4.2 指向类型名字符串的指针/重定位 → 0 个 **[实证]**

如果 `.pb.cc` 的 `descriptor_table` 结构还在，它必然含一个指向 fq name 字符串的绝对指针。实测（全文件字节搜索 4 字节/8 字节指针）+ 重定位扫描：

```
micromsg.SendMsgRequestNew   vaddr 0xb5ce9a   ptr-hits(32bit)=0   ptr-hits(64bit)=0
micromsg.BaseRequest         vaddr 0xa2641b   ptr-hits=0
micromsg.SendAppMsgRequest   vaddr 0xa2667c   ptr-hits=0

# 所有 lib 的 .rela.* 中 R_X86_64_64 且 symname 以 micromsg./ilink./mmfinder./wmpf./mars. 开头的：
libilink_network.so: 0 | libilink2.so: 0 | libconfService.so: 0 | libmmmojo.so: 0 | libandromeda.so: 0
```

即：这些类型名字符串**没有任何静态指针引用**。它们是纯数据，由一段**必须靠运行时计算才定位**的代码消费（相邻字符串长度固定 → 很可能是一张 **stride 固定的表**，或 `std::map` 的 key 从连续区间按长度切分）。二进制里 strip 掉符号后，静态层面无法直接建立 "名字 → 描述符" 的映射。**[实证]**

### 4.3 字段名（snake_case）→ 存在但**不属于 schema** **[关键判据]**

.rodata 里确实有 6802 个 snake_case 串（`msg_source`、`client_msg_id`、`to_user_name`、`aeskey`、`session_id`、`create_time`…），但逐一定位后全部落入**日志格式化串 / SQL 列名 / 配置文件 key / JSON 键**的语境：

```
0xa1684c  ...'h5_url\x00cmd_id\x00time_line\x00BaseRequest\x00unreadCount\x00'...
0xbb3740  ...'cmd_id:%d, anSeq:%d, nRet:%d'...        ← 日志
0xa4d924  ...'uin:%_, clientversion:%_, nettype:%_, datatype:%_'...   ← 日志
```
真实的 protobuf **缺失**这些（微信 protobuf 惯用的 `nMsgId`/`nCreateTime`/`strContent` 驼峰式，实测 **0 命中**），且 `touch_scene`、`new_msgid`、`encrypt_type` **0 命中**。

结论：**lite 编译产物不带字段名**，这是 protobuf 的既定行为（`--cpp_out=lite` 只生成 field-number 常量 `kXxxFieldNumber`，不生成 name 字符串）。要字段名，需要 **full runtime** 的 `FileDescriptorProto`/`DescriptorPool`，而这份 lite 库里根本没有。**[实证 → 结论]**

### 4.4 反证：wechat 里根本没有调用 protobuf 的痕迹 **[实证 + 强推断]**

```
$ readelf --dyn-syms -W wechat | grep -ci protobuf                       # 0（未 import 任何 protobuf 符号）
$ strings -a wechat | grep -cE "WireFormat|protobuf::"                    # 0
$ strings -a wechat | grep -c "ParseFromArray failed"                     # 1（仅错误日志文案）
$ strings -a wechat | grep -c "N6google8protobuf"                          # 5（只是给别的库看的 typeinfo 串）
```

**但 `libilink2.so` 明确 import 了 41 个 `ilink::protobuf::*` 符号**，且其 `.pb.cc` 全部在 `ilink/src/zidl/` 下：

```
$ readelf --dyn-syms -W libilink2.so | grep UND | grep -c ilink8protobuf   # 41
  UND ilink::protobuf::MessageLite::ParseFromArray(void const*, int)
  UND ilink::protobuf::internal::WireFormatLite::WriteString(int, std::string const&, CodedOutputStream*)
  UND ilink::protobuf::internal::WireFormatLite::WriteMessage(int, MessageLite const&, CodedOutputStream*)
  UND ilink::protobuf::internal::VerifyVersion(int, int, char const*)
  UND ilink::protobuf::internal::GeneratedExtensionFinder / ExtensionFinder
$ strings -a libilink2.so | grep '\.pb\.cc'
.../src/ilink/37cd4f8f_1750400126/src/zidl/ilink.pb.cc
.../zidl/ilink_auth.pb.cc          .../zidl/ilink_auth_face.pb.cc
.../zidl/ilink_auth_internal.pb.cc .../zidl/ilink_base.pb.cc
.../zidl/ilink_co_zidl.pb.cc       .../zidl/ilink_network.pb.cc
```

`libilink_network.so` 同理：`.pb.cc` = `ilink-network/protofile/google/ilink_client.pb.cc`、`ilink_network.pb.cc`，外加 mars 的 `smc/mmsnscdn/wxconfig/cdncache/snsimage_download/svrkit.cdnrule/downloadstate/uploadstate`。

**所以真实的 protobuf 使用图是：**
- **ilink 域**（`libilink2.so` + `libilink_network.so`）：**真用 protobuf**，schema 在 `ilink/src/zidl/*.proto`，走 ilink 通道。这是我们**能**拿到结构化消息的一侧（虽然下游同样是 lite，字段名仍不可得，但符号/边界可达）。
- **micromsg 域**（1583 个 `micromsg.*` 类型名 + 161 个 `.pb.cc` 路径 + `newsendmsg`）：类型名、文件名有，**但对应代码不在任何已加载的 .so 的导出/导入表里**，主程序也没 import protobuf。→ **强烈推断这些 `message_send.pb.cc` 之类是「编译期生成、用例/注册表被静态链接进 wechat，且调用路径被某种内部机制（自研反射层/懒初始化表）持有」**，而这些类型名正是**那个自研反射层的注册表内容**。**[推断，证据强度：中—高]**

### 4.5 有效但没打通的：wechat 是 strip 的，但 libconfService 有 symtab **[实证]**

```
$ for f in wechat libilink2.so libilink_network.so libilink_protobuf.so libconfService.so libmmmojo.so libandromeda.so; do
    echo "$f symtab:$(readelf -S -W $f | awk '/\.symtab/{c++} END{print c+0}')"; done
wechat:0  libilink2.so:0  libilink_network.so:0  libilink_protobuf.so:0
libconfService.so:1   libmmmojo.so:0  libandromeda.so:0
```
`libconfService.so` 是唯一**带 `.symtab`** 的库（1477 个 `N6google8protobuf*` 串、7520 条 `.rela.dyn`），但它只导出 1 个符号 `GetWXConfService`，`.rodata` 里 **0 个** `micromsg.*` 类型名。→ 这里面有**另一份 google protobuf 的完整实现**，可当"解析器"用（见 §6.4），但不含微信业务 schema。

---

## 5. 能给出的 .proto 形式还原：仅类型名与文件名，字段结构无实证

**明确声明：以下 .proto 是"骨架 + 占位"，字段部分没有任何实证支撑，不得当作可用 schema。**

```protobuf
// 文件级证据：.pb.cc 路径 = micromsg/message_send.pb.cc，package 由类型名 fq 前缀确定为 micromsg
syntax = "proto2";                      // [实证] lite 运行时含 required/ExtensionSet/WriteGroup → proto2
package micromsg;                       // [实证] 类型名前缀

// [实证] 存在（fq 名 @ .rodata 0xb5ce9a / 0xc3c79f）
message SendMsgRequestNew {
  // 字段 1 极可能是 BaseRequest（微信惯例，同类 Request 皆然），但字段号与类型 未找到 实证
  optional BaseRequest  BaseRequest  = 1;   // [推断]
  // content / msg_type / to_user / client_msg_id / create_time / msg_source ...
  //                                   = ?;   // [未找到]（字段名与字段号均无二进制证据）
}
message SendMsgResponseNew {
  // [未找到] 字段结构
}

// [实证] 存在（0xa2641b / 相邻 0xa26420 附近 micromsg.SKBuiltinBuffer_t）
message BaseRequest {
  // sessionkey / uin / deviceid / clientversion 等  [未找到]（无字段名、无字段号证据）
}
message SKBuiltinBuffer_t {
  // len / buffer（bytes）  [未找到]
}
```

**字段号规则（可做下一步的起点，属外部先验知识而非本次实证，标注为 [推断]**）：WireFormatLite 的 `WriteInt32(int field_number, ...)` 第一个参数就是字段号常量，编译后以立即数形式出现在 `.text`。**只要能定位到某个 `WriteMessage(1, ...)` / `WriteString(2, ...)` 的调用点，就能反推字段号**——这是静态可达的，前提是先定位到 `xSendMsgRequestNew` 的 `SerializeWithCachedSizes` 函数体（见 §6.2）。

---

## 6. 这个方向走不通的部分、原因、下一步

### 6.1 走不通的：从 `libilink_protobuf.so` 提取 schema

**原因**：它是 lite 运行库，`--cpp_out=lite` 的产物里**没有** `FileDescriptorProto` 字节数组。full runtime 的 schema 提取依赖 `descriptor_table_<file>` 里内嵌的 `FileDescriptorProto` 序列化串（含所有字段名/类型/嵌套），lite 编译时根本不生成这段数据。这是 protobuf 设计上的确定行为，不是被 strip 掉的——**再努力也找不到，因为不存在**。**[实证]**

### 6.2 建议 A：定位 `SerializeWithCachedSizes` / `MergeFromCodedStream` 代码段，从立即数反推字段号

strip 后仍可用"结构指纹"定位，因为这些函数**必然**以 `WireFormatLite::Write*` / `Read*` 为骨干：

1. `libilink2.so` 的 `.rela.plt` / `.got.plt` 里 `WireFormatLite::WriteMessage` / `WriteString` / `WriteInt32` 的 PLT stub 地址可直接拿到（41 个 protobuf import 里全在）。
2. 在 `.text` 里找 `call PLT(WireFormatLite::WriteString)` 的**调用密度高的函数**（一个 message 的 serializer 会连调 5–20 次），再用 `objdump -d --start-address` 逐条看 `mov $imm, %esi` 形式的 field number 立即数。
3. 每个候选函数体里 `lea rdx, [rip+X]` 的 X 指回 `.rodata` 的哪段——如果指向 §2.1 的 fq 类型名区，就确认了"这个 serializer 属于哪个 message"。
4. 由此产出：`SendMsgRequestNew` 的 `{字段号: wire type, 子类型名}` 表。

**这条路径在 micromsg 域能否走通，取决于 wechat 主程序里有没有 `Write*` 调用**——而 `readelf --dyn-syms` 显示 wechat **没 import protobuf**。**所以先在 ilink 域（libilink2/libilink_network）验证方法可行，同时补一个关键动作：确认 wechat 是否把自己的 protobuf 实现拷了一份进来（静态链接 / 内部 namespace），方法是搜索 wechat `.text` 中是否存在 protobuf 特征常量表，例如 `kWireTypeForFieldType` / `kFieldTypeToCppTypeMap` 的等价字节模式**（16 字节固定数组，可在 libilink_protobuf.so 里先取出其内容当指纹再全盘搜）。

> 已知可直接用的指纹：`libilink_protobuf.so` 导出 `ilink::protobuf::internal::WireFormatLite::kWireTypeForFieldType`（R 型 OBJECT）与 `kFieldTypeToCppTypeMap`——把这两块字节 dump 出来，就是全盘搜索 wechat 是否内嵌同款 runtime 的指纹。**这是下一步最省力的一击。**

### 6.3 建议 B：顺着"自研反射层"的字段名常量反查注册代码

`retcode`/`cgi_success`/`cmd_id`/`unreadCount`/`h5_url` 这些**字段名常量确实存在于 .rodata**，说明微信有一层**按名字取字段**的代码。定位方法：找 `.rodata` 中这些串的地址被哪条 `lea` 引用（因为 wechat 无 reloc，只能用反汇编在 `.text` 里搜 `lea reg, [rip+disp]` 使 `rip+disp == 目标vaddr`；`.text` 79 MB，用 capstone 全量扫一遍约需几分钟，可行）→ 得到访问函数 → 顺着它的 vtable / 调用者找到"名字→字段号"映射表 → **那张表就是 schema**。

这条比 §6.2 更有希望，因为**名字表已经实证存在**，缺的只是"谁在用它"。

### 6.4 建议 C（是否可行取决于许可边界，此处仅记录）：以 andromeda / confService 的 full runtime 作为解析器

`libandromeda.so` 含 `google/protobuf/descriptor.proto`，`libconfService.so` 带 `.symtab` 且含 1477 个 google protobuf 类型串 → 这两处**有完整 DescriptorPool/Reflection**。
若后续允许动态手段，最省事的验证是：在本地用 pyelftools 从 `newsendmsg` 的真实抓包字节中按 wire format 裸解（不需要 schema，只需 `tag = (field<<3)|wiretype` 逐层 `varint/length-delimited` 拆分），**用二进制本身反推结构**——这属"从样本反推"，与任务第 4 项验证方式一致，且完全静态。**当前环境未提供样本，故本轮未执行。**

### 6.5 明确说"未找到"的清单

- `.proto` 文件名（微信业务域）：**未找到**（0 个；仅 andromeda 有 quic_trace/descriptor）
- `protobuf_AddDesc_*` / `descriptor_table_*` 符号：**未找到**（wechat strip，dynsym 仅 `main`）
- 指向 `micromsg.*` 类型名的静态指针/重定位：**未找到**（0 个）
- 字段名（protobuf field name）：**未找到**（lite 不生成；`.rodata` 的 snake_case 全部属日志/SQL/配置/JSON）
- `Micromsg.MessageSend` 等完整 .proto 结构：**未找到**
- `NewSendMsg*` / `AddMsg` 类型名：**未找到**（微信用的是 `SendMsgRequestNew`，注意词序是 Send-Msg-Request-New，不是 NewSendMsgRequest）
- 真实 protobuf 二进制样本：**未找到**（本任务范围内无抓包/内存样本，未 attach 进程，符合硬约束）
- Full runtime 的 `Reflection`/`Descriptor`/`DynamicMessage`：**未找到**（`libilink_protobuf.so` 是 lite，无此实现）

---

## 7. 产物清单

| 文件 | 内容 | 行数 |
|---|---|---|
| [message_types.txt](message_types.txt) | 1613 个全限定消息类型名（从 wechat `.rodata` 提取） | 1613 |
| [standalone_types.txt](standalone_types.txt) | 其中 1526 个"前后皆 NUL"的独立字符串 | 1526 |
| [not_standalone.txt](not_standalone.txt) | 87 个被链接器字符串合并吃掉 NUL 的名字（含 `ilink.IlinkAddMsgCmd`） | 87 |
| [pb_cc_files.txt](pb_cc_files.txt) | 179 个 `.pb.cc` 源文件绝对路径 | 179 |

复现命令（只读）：
```bash
strings -a -t d /opt/wechat/wechat | grep -oE "/data/devops-xwechat/[^ ]*\.pb\.cc" | sort -u
c++filt < static/libilink_protobuf_exports.txt | grep -c FieldDescriptor        # 22，全为 ExtensionSet 形参
readelf --dyn-syms -W /opt/wechat/wechat | awk '$7!="UND" && $4=="FUNC"'        # 仅 main
readelf --dyn-syms -W /opt/wechat/libilink2.so | grep UND | grep -c ilink8protobuf   # 41
```

---

## 8. 一句话总结

**`libilink_protobuf.so` 是 protobuf-lite 运行库、不含任何 schema，但主程序 `wechat` 的 `.rodata` 里实证存在 1613 个 `micromsg.*` 全限定消息类型名与 179 个 `.pb.cc` 文件路径（发送请求为 `micromsg.SendMsgRequestNew` / `message_send.pb.cc`，BaseRequest 在 `base_request.pb.cc`），字段名与字段号因 lite 编译 + strip 而不存在——下一步应从"字段名常量反查其访问代码"或"用 `WireFormatLite::kWireTypeForFieldType` 的字节指纹全盘搜 wechat 是否内嵌了同款 runtime"切入，而非继续在 `libilink_protobuf.so` 里找描述符。**

---

# 9. 【重大突破 · 追加章节】真正的 schema 找到了：`libconfService.so` 里有一套带字段名的反射表

第 0–8 节是在 `wechat` + `libilink_protobuf.so` 上做的，结论是"字段名/字段号不可得"。**这个结论在 `libconfService.so` 上被推翻了。**
`libconfService.so`（1.82 MB，**未 strip，带完整 `.symtab` + DWARF 调试信息**）内含微信自研的 `google::protobuf::WXMessageLiteCPP` —— 一套 **lite 之上的反射层**，为每个消息类型生成静态 `<Class>::GetClassInfo()`，返回 `WXFieldDescriptor::ClassInfo`，内含逐字段的 `FieldInfo` 数组，**字段名、字段号、字段类型、label、内存偏移全部齐全**。

## 9.1 数据结构（来自 DWARF，非推测）

```
namespace google::protobuf::WXFieldDescriptor {
  enum Label { LABEL_OPTIONAL=1, LABEL_REQUIRED=2, LABEL_REPEATED=3 };       // decl_line 43
  enum FieldType { TYPE_DOUBLE=1, TYPE_FLOAT=2, TYPE_INT64=3, TYPE_UINT64=4,
                   TYPE_INT32=5, TYPE_FIXED64=6, TYPE_FIXED32=7, TYPE_BOOL=8,
                   TYPE_STRING=9, TYPE_GROUP=10, TYPE_MESSAGE=11, TYPE_BYTES=12,
                   TYPE_UINT32=13, TYPE_ENUM=14, TYPE_SFIXED32=15,
                   TYPE_SFIXED64=16, TYPE_SINT32=17, TYPE_SINT64=18 };          // decl_line 96
  struct FieldInfo {          // byte_size 40, decl_line 52
    /*+0x00*/ uint32 fieldNumber;
    /*+0x04*/ uint8  fieldLabel;     // Label
    /*+0x05*/ uint8  fieldType;      // FieldType
    /*+0x06*/ bool   isPacked;
    /*+0x07*/ bool   isDynamic;
    /*+0x08*/ int32  offset;         // 成员相对 message 基址的字节偏移
    /*+0x0c*/ int32  packedFieldCachedSizeOffset;
    /*+0x10*/ const char* fieldName;
    /*+0x18*/ union { 默认值 ...; const MessageLite* messageDefaultValue; } ;
    /*+0x20*/ union { IsEnumValidFuncType isEnumValidFunc; NewInstanceFuncType newInstanceFunc; };
  };
  struct ClassInfo {          // byte_size 24, decl_line 92
    /*+0x00*/ uint32 fieldCount;
    /*+0x04*/ uint32 dynamicStorageSize;
    /*+0x08*/ const FieldInfo* fieldInfos;
    /*+0x10*/ NewInstanceFuncType newInstanceFunc;   // 见 9.4 实测修正
  };
}
```

`WXMessageLiteCPP` 提供的反射 API（全部有 `.symtab` 符号，可直接按名字定位）：
`GetFieldInfo(char const*)` / `GetFieldInfo(int)` / `GetFieldCount()` / `HasFieldValue(char const*)` / `HasFieldValue(int)` / `SetHasFieldValue(...)` / `ClearFieldValue(int)` / `GetValueByInfo(FieldInfo const&)` / `SetPrimitiveValueByInfo<T>(...)` / `_GetDynamicValueByOffset(int)` / `GetNoneNilPointerFieldValue(...)` / `SetAllocatedFieldValue(int, void*)` / `GetTypeName()` / `ByteSize()` / `SerializeWithCachedSizes(CodedOutputStream*)` / `MergePartialFromCodedStream(CodedInputStream*)`。
每个消息类还有 `static XXX::NewInstance()`（`.symtab` 可见）与 `virtual GetTypeName()`（返回 protobuf 类型名）。

## 9.2 实测：`ilink_voip::IlinkAddMsgCmd` 的 10 个字段（这才是"发送消息命令"的真身）

`.data` @ `0x3c4140`（`_ZZNK10ilink_voip14IlinkAddMsgCmd12GetClassInfoEvE9fieldInfo`，size 400 = 10×40）：

| # | label | type | 成员偏移 | 字段名 | proto 名 |
|---|---|---|---|---|---|
| 1 | optional | uint64 | +0x10 | `Id` | 消息 ID |
| 2 | optional | string | +0x18 | `FromUsername` | 发送者 |
| 3 | optional | string | +0x20 | `ToUsername` | 接收者 |
| 4 | optional | string | +0x28 | `RoomName` | 群/房间名 |
| 5 | optional | uint32 | +0x30 | `MsgType` | 消息类型 |
| 6 | optional | string | +0x38 | `Content` | 正文 |
| 7 | optional | string | +0x40 | `PushContent` | 推送文案 |
| 8 | optional | uint64 | +0x48 | `Seq` | 序列号 |
| 9 | optional | uint64 | +0x50 | `CreateTime` | 创建时间 |
| 10 | optional | uint64 | +0x58 | `Status` | 状态 |

`mmcloudim::AddMsgCmd` 是**逐字节同构**的第二份（`fieldInfo@0x3c3800`，字段名完全相同），说明这是同一套 `.proto` 在两个 module 各生成一份。

`GetTypeName()` 实证：`mmcloudim::AddMsgCmd` → `"AddMsgCmd"`（`lea` 到 `.rodata 0x14ac88`）；`ilink_voip::IlinkAddMsgCmd` → `"IlinkAddMsgCmd"`（`.rodata 0x14af8d`）。

对象布局实证：`mmcloudim::AddMsgCmd::NewInstance()` @ `0x10cb16` 里 `mov $0x70,%edi; call _Znwm` → **对象 112 字节**（= 16 字节 `MessageLite` vptr/头 + 10 字段 × 8 + 16 字节 `cached_size_`/填充），与 `CheckTypeAndMergeFrom`/`SwapWith` 的 `sizeof` 一致。

## 9.3 其它发送/消息类（同一张表，直接可用）

| 类 | 字段（号:名:类型） |
|---|---|
| `ilink_voip::IlinkBypassMsgItem` (8) | 1 `msgid`:uint64, 2 `from_username`:string, 3 `to_username`:string, 4 `msg_type`:uint32, 5 `content`:bytes, 6 `createtime`:uint64, 7 `seq`:uint64, 8 `msg_session_id`:string |
| `ilink_voip::IlinkBypassMsgList` (1) | 1 `msgitems`:repeated message |
| `ilink_voip::IlinkMsgIotAppMsg` (3) | 1 `appid`:string, 2 `uin`:uint64, 3 `appbody`:bytes |
| **`ImApiSendMsgParams` (4)** | 1 `cliMsgid`:string, 2 `toIlinkImId`:string, 3 `content`:string, 4 `type`:string |
| `ImAppMessage` (4) | 1 `cmdid`:uint32, 2 `msgid`:uint64, 3 `create_time`:uint64, 4 `body`:bytes |
| `ParsedImAppMessage` (5) | 1 `fromIlinkImId`:string, 2 `msgid`:uint64, 3 `create_time`:uint64, 4 `content`:string, 5 `mediatype`:uint32 |
| `mmcloudvoipmt::SendMsgReq` (7) | 1 `sdkinfo`:message, 2 `group_info`:message, 3 `roomid`:uint64, 4 `roomkey`:uint64, 5 `memberid`:uint32, 6 `timestamp`:uint64, 7 `content`:bytes |
| `mmcloudvoipmt::SendMsgRsp` (3) | 1 `roomid`, 2 `roomkey`, 3 `memberid` |
| `mmcloudim::BaseRequest` (3) | 1 `Uin`:uint64, 2 `DeviceID`:string, 3 `ClientVersion`:uint32 |
| `mmcloudim::BaseResponse` (2) | 1 `Ret`:int32, 2 `ErrMsg`:string |
| `mmcloudim::CloudVoipReq` (2) | 1 `BaseRequest`:message, 2 `ReqBody`:string |
| `wxvoipsdk::ConfCmdMsg` (2) | 1 `content`:bytes, 2 `from_memberid`:uint32 |

**`ImApiSendMsgParams` 是本次最直接的收获**：它有 `cliMsgid` / `toIlinkImId` / `content` / `type` 四个 string 字段——这就是 IM SDK 层"发一条消息"的最小参数集，`toIlinkImId` 是 ilink 体系的收件人 ID。

## 9.4 全量 schema 落盘

**220 个消息类、1330 个字段**已全部解出，写入 [confService_schema_full.txt](protobuf/confService_schema_full.txt)（1772 行，含每个类的 `classInfo` / `fieldInfo` 地址、每字段的 fieldNumber / label / type / 成员偏移 / 名称 / repeated 的 newInstanceFunc 地址）。
覆盖的命名空间：`ilink_voip`（61 类）、`mmcloudvoipmt`（~60 类，VoIP 信令）、`mmcloudim`（12 类）、`wxvoipsdk`（~25 类）、`mmilinklive`（7 类）、IM SDK 顶层（`ImApi*`/`ImAppMessage`/`ILinkIMSDK*` 等 ~30 类）。
类型分布（实证统计）：uint32 323、string 237、uint64 230、bytes 167、message 152、int32 112、bool 63、enum 36、int64 8、float 2。

复现命令：
```bash
readelf --symbols -W /opt/wechat/libconfService.so | grep '9classInfo$'   # 220 条
# classInfo: u32 fieldCount, u32 dynamicStorageSize, ptr fieldInfos, ptr newInstance
# fieldInfo(40B): u32 fieldNumber, u8 label, u8 type, u8 isPacked, u8 isDynamic,
#                 i32 offset, i32 packedCachedOff, ptr fieldName, u64 dflt, u64 func
```

## 9.5 关键判据修正（必须记入）

1. **原文"`FieldDescriptor` 只是 ExtensionSet 形参"仅对 `libilink_protobuf.so` 成立**。`libconfService.so` 里有**真正完整的** `WXFieldDescriptor::FieldInfo` / `ClassInfo` 定义（DWARF 逐成员可见），是微信自研的**反射式 schema 载体**——不是 lite 的裸常量表。
2. 该反射层的字段表**是静态生成在 `.data`**（不是运行时构造），因此**纯静态就能拿全**；不需要 attach、不需要 hook。
3. `micromsg.*`（1499 个类型名）**不在** `libconfService.so` 里——这套反射只覆盖 ilink/voip/live 域。micromsg 域的 schema 仍需另找载体（因为 `wechat` 主程序被 strip 且不 import protobuf，见 §4.4）。
4. `libilink2.so` **没有** `GetClassInfo` / fieldInfo 表（0 条），它只是 protobuf-lite 的使用者；schema 在 `libconfService.so`。这解释了"为什么在 ilink2 里顺着 `ParseFromArray 0xd7b80` 找不到字段名"。

## 9.6 立即可执行的下一步（照做即可发消息）

1. **用反射 API 直接构造**：`ImApiSendMsgParams::NewInstance()` → `SetPrimitiveValueByInfo` / `GetFieldInfo("cliMsgid")` 填 4 个字段 → `SerializeWithCachedSizes(CodedOutputStream*)` 得到 wire bytes。这条路**不需要知道字段号**，反射层自己处理。
2. **按上表手写 .proto**（字段号已实证）：
   ```protobuf
   syntax = "proto2";
   package ilink_voip;
   message IlinkAddMsgCmd {
     optional uint64 Id = 1;           optional string FromUsername = 2;
     optional string ToUsername = 3;   optional string RoomName = 4;
     optional uint32 MsgType = 5;      optional string Content = 6;
     optional string PushContent = 7;  optional uint64 Seq = 8;
     optional uint64 CreateTime = 9;   optional uint64 Status = 10;
   }
   ```
   一行 `protoc --decode=ilink_voip.IlinkAddMsgCmd` 即可验证线上抓包。
3. **补 micromsg 域**：在 `/opt/wechat` 全目录搜 `WXMessageLiteCPP` / `GetClassInfo` 符号（`readelf -s` 遍历所有 `.so`），看是否有第二个带 schema 的库；同时确认 `wechat` 主程序里是否存在同款 `classInfo` 结构（用 §9.4 的 40 字节 `FieldInfo` 字节模式做全盘指纹扫描——这是纯静态可做的）。
4. **`MsgType` 枚举**：`IlinkAddMsgCmd.MsgType` 是 uint32 而非 enum，说明取值不在本表内；需从调用点（填 `+0x30` 的代码）或 wire 样本反推（文本=1 一类惯例，未实证，勿当结论）。
