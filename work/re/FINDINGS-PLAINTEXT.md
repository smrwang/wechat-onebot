# 明文边界已定位（子代理分析 + 主线独立验证）

## 结论

明文数据在 `libilink_network.so` 内部、加密**之前**存在，边界清晰可拦。

## 三条独立证据

### 1. 导入面证据
```bash
nm -D --undefined-only libilink_network.so | grep -ciE "aes|evp_|ssl_|crypto_"
# → 0
objdump -d libilink_network.so | grep -cE "vaesenc|aesenc"
# → 1032
```
库**不导入**任何 AES/SSL 符号，但**内部有 1032 条 AES 指令**。
结论：加密完全在本库内部完成，不依赖外部 OpenSSL。

### 2. 字符串证据
`mmtls plain data[%_]` 与 `mmtls cipher data[%_]` 出现在同一层
（`longlink_with_mmtls.cc`），说明明文与密文均由本库处理。

### 3. 调用链实证（反汇编）

```
0x26e5d0  Channel::WriteData
   ↓ 0x26e7bb:  mov $0x17,%edx        ; 0x17 = TLS application_data
                call 0x2c9a20          ; RecordWriter::WriteRecord
0x2c9a20  RecordWriter::WriteRecord
   ↓ 0x2c9b36:  call 0x2c8d50
0x2c8d50  Core（加密调度）
   ↓ 0x2c8e69:  call *0x48(%rax)       ; AesGcmCrypter::Encrypt（虚表第9槽）
```

**加密调用的 ABI（0x2c8e69 前 5 条指令实证）**：
```asm
mov 0xa0(%rsp),%r8    ; 参数5
mov 0x98(%rsp),%rcx   ; 参数4
mov 0x80(%rsp),%rdx   ; 参数3 = 明文长度
mov 0x78(%rsp),%rsi   ; 参数2 = 明文指针
call *0x48(%rax)      ; 参数1 = this（Crypter 对象）
```

## 函数边界验证方法（重要）

**objdump 对本库的符号识别严重不足**：386 个标签里 378 个是 PLT，
真正的内部函数标签只有 8 个。

正确方法：解析 `.eh_frame_hdr`（0x858b40）
```
前4字节: 01 1b 03 3b
  version=1, eh_frame_ptr_enc=0x1b, fde_count_enc=0x03, table_enc=0x3b
  FDE count = 14362
```
得到 **14362 个真实函数起点**。验证结果：
```
0x26e5d0 → 函数起点 0x26e5d0 (+0x0)   ✓ 精确
0x2c9a20 → 函数起点 0x2c9a20 (+0x0)   ✓ 精确
0x2c8d50 → 函数起点 0x2c8d50 (+0x0)   ✓ 精确
```

注意：pyelftools 的 `section.data()` 对此库有偏移错位，
必须用 `sh_offset` 直接 seek+read。

## 最易重放的入口（新发现）

`0x270270` 是 `WriteData` 的薄包装：
```asm
mov 0x10(%rdx),%rcx    ; rcx = *(rdx+0x10)
mov 0x8(%rdx),%rdx     ; rdx = *(rdx+0x8)
movzbl %sil,%esi
jmp 0x26e5d0           ; 尾调用 WriteData
```

`std::string` 布局（libstdc++）：
```
[+0x00] char*  数据指针
[+0x08] size_t 长度
[+0x10] union  { size_t 容量 | char SSO 缓冲[16] }
```

所以签名等价于：
```cpp
WriteData(int record_type /*esi*/, const std::string *data /*rdx*/, ...)
```

**这是重放的最短路径**：只要构造一个合法的 `mmtls` 会话并调用此函数，
就能发送任意 record。

## 与既有结论的修正

| 之前判断 | 修正 |
|---|---|
| "无独立 libssl/libcrypto" | 无**外部 so 依赖**，但本库内部静态链接了完整 OpenSSL 副本 |
| "gquic 是传输层" | 支持不成立：本库 QUIC 相关字符串仅 32 条，无 QUIC 记录层实现 |
| "objdump 可做函数聚类" | 不成立：符号识别严重不足，必须用 .eh_frame_hdr |

## 加密算法身份

mmtls 主路径是 **AES-GCM**，不是 ChaCha20。
- 52 个 mmtls RTTI 类名里只有 `AeadCrypter` + `AesGcmCrypter`
- ChaCha20 只有 OpenSSL 源码路径字符串残留，无实现
- GCM 主体在 0x697c40 / 0x698300（`vpaddb` 计数器 + `vpclmulqdq` GHASH + `vaesenc`）

## record 头格式（实证）

`0x2daf30` 逐字节序列化：
```
{type: 1 byte} {version: 2 bytes 大端} {length: 8 bytes}
```
type 集合含 0x15 / 0x16 / 0x17 / 0x19。

## 剩余未知

1. `WriteData` 的完整 5 参数含义（rdi/rsi/rdx/rcx/r8）
2. 分片循环逻辑（0x26e758-0x26e7bb）
3. `AesGcmCrypter` 虚表地址（确认 +0x48 槽）
4. **业务层如何构造消息**（谁调用 WriteData，从 IlinkAddMsgCmd 到 record 的完整路径）
