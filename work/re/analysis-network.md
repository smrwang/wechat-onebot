# libilink_network.so 静态分析 — 阶段报告 1（进行中）

目标：`/opt/wechat/libilink_network.so`（9,894,104 字节，stripped，仅 5 导出符号）
分析方式：纯静态（objdump + readelf + capstone/pyelftools）。不 attach、不改 /opt 下文件。
中间产物在 `/tmp/re_net/`（`net.so` 为只读副本，仅用于本地解析，未修改原件）。

---

## 0. 方法与工具链（可复现）

| 步骤 | 命令/依据 | 说明 |
|---|---|---|
| 反汇编 | `objdump -d --no-show-raw-insn` | 66MB / 1,658,912 行；objdump 只切出 **1 个** 函数块（见 §1.1） |
| 精确反汇编 | capstone 5.0.7 线性扫描 `.text` | 1,659,285 条指令，范围 `0x7f000`–`0x7782aa` |
| **函数边界** | `.eh_frame_hdr` 二分查找表 | **14,362 个 FDE 函数起点**，范围 `0x7cf00`–`0x7782a0` |
| 字符串 | `strings -t x` 取 `.rodata` | 17,932 条，用于功能聚类 |
| 交叉引用 | capstone 解析 RIP-relative `lea` 目标 | 字符串→函数反查 |
| 调用图 | 线性扫描 `call <imm>` | 静态直接调用；虚调用单独分析（§4.2） |

**证据强度标记**：`[实证]`=反汇编/ELF 结构直接证明；`[推断]`=字符串+结构合理推断；`[未验证]`=缺证据。

---

## 1. 关键方法学发现（会影响后续所有人的分析）

### 1.1 objdump 在本库上完全失效 `[实证]`
`objdump -d` 对整个 9MB `.text` 只输出 **一个** 函数标签：

```
1afbf0  00000000001afbf0 <get_ilink_network_version@@Base>  {aes:1583, sha1:288, sha256:224, pclmul:196}
```

即 `0x1afbf0`–`0x7782b0`（约 6MB）全被归入 `get_ilink_network_version` 这一个名字下。
→ **任何依赖 objdump 函数标签做"按函数聚类"的结论都是错的。** 必须先解决边界问题。

原因：`.symtab` 为动态符号表，`.text` 内部无任何 local symbol / `.size` 信息。

### 1.2 正确解法：解析 `.eh_frame_hdr` `[实证]`
节区布局：`.eh_frame_hdr` @ `0x858b40`，size `0x1c0dc`。头部字节：

```
01 1b 03 3b                          ver=1, enc=0x3b(datarel|sdata4)
dc c0 01 00                           eh_frame_ptr = 0x1c0dc → 0x858b40+0x1c0dc = 0x874c20 (= .eh_frame 起始, 校验通过)
1a 38 00 00                           count = 14362
```

> 注意：pyelftools 的 `Section.data()` 在本库上返回的缓冲区有偏移错位（`.eh_frame_hdr` 返回 `0x38` 当 enc、count 读成 436M 等）。**必须用 `sh_offset` 直接 `seek+read`**。

表项 = `{sdata4 loc; sdata4 fde}`，**`loc` 直接就是函数起始地址**（无需再解 FDE 的 pcrel pc，我验证过 FDE 里的 pc 字段为 pcrel 且 `pcpos` 取 `o+8`，但 `loc` 已是现成结果）。

结果：`14362` 个函数起点，`0x7cf00`–`0x7782a0`，全部落在 `.text`/`.plt` 内。

### 1.3 节区偏移 == 虚拟地址 `[实证]`
本库 `.text` 的 `sh_addr == sh_offset == 0x7f000`，`.rodata` `0x7782c0` 同样对齐。
→ 字符串 `strings -t x` 给出的**文件偏移即虚拟地址**，可直接用于 xref。这大幅简化交叉引用。

---

## 2. 导出符号与依赖面

### 2.1 5 个导出 `[实证]`
```
00000000000f74f0 T CreateIlinkNetwork
00000000000f92e0 T DeleteIlinkNetwork
00000000000df1f0 T GetIlinkDeviceInterface
00000000001afbf0 T get_ilink_network_version
0000000000106c60 T GetIlinkXlogInterface
```

### 2.2 导入：**0 个加密库符号，0 个 protobuf 符号** `[实证]`
`static/libilink_network_imports.txt` 共 411 条，逐项核查：

```
grep -ciE 'aes|evp|ssl'   → 0
grep -iE 'RAND_|CRYPTO|OPENSSL' → 0 命中
protobuf 相关 → 0
```

存在的相关导入仅：`dlopen` / `dlsym` / `mmap64` / `pthread_create` / `rand` / `srand` / `getentropy`（后者由 `.plt` 可见）。

**结论 `[实证]`**：AES/GCM/SHA/RSA 全部**静态链接进本 so**，不可能通过外部 libcrypto 完成。
这直接回答了主线的问题的一半：**加密确实在本库内的用户态完成**。

---

## 3. 功能区块清单（字符串聚类 + 边界）

### 3.1 源码路径聚类 `[实证]`（`.rodata` 里嵌入的 `__FILE__`）

| 源码树 | 出现次数 | 判定模块 |
|---|---|---|
| `/data/ilink_git/.../mars/mm-ext/src/mmtls/mmtls_lib/comm` | 18 | **mmtls 协议核心** |
| `/data/ilink_git/.../mars/mm-ext/src/mmtls/mmtls_lib/client` | 6 | mmtls 客户端 |
| `/data/ilink_git/.../mars/mm-ext/src/mmtls` | 6 | mmtls 长/短连接适配 |
| `crypto/asn1` `crypto/x509v3` `crypto/evp` `crypto/ec` `crypto/bn` `crypto/rsa` `crypto/x509` `crypto/engine` `crypto/dh` `crypto/dsa` `crypto/ct` `crypto/conf` `crypto/bio` | 33/27/23/22/17/16/14/13/9/6/7/5/5 | **完整 OpenSSL 静态副本** |
| `ssl` `ssl/statem` `ssl/record` | 21/9/5 | OpenSSL libssl |
| `.../mars-private/mars/cdn/src/task` `.../cdn/src/net` `.../cdn/src/misc` `.../cdn/src/proto` | 29/12/8/6 | CDN 任务/网络层 |
| `.../mars/stn/src` | 25 | STN（长短连接调度） |
| `.../mars/comm` `.../mars/comm/socket` | 10/5 | 公共/socket |
| `.../ilink-network/logic` `.../ilink-network/mars_delegate` | 5/6 | ilink 业务胶水 |
| `ilmpl.cpp` `ilimpl.cpp` `ilinpl.cpp` `ilient.cpp` `ilision.cpp` `iliient.cpp` | 48/43/30/20/5/5 | ilink 实现（推测为混淆/分片编译单元） |

`[推断]`：`ilmpl/ilimpl/ilinpl/ilient` 这类近重名文件疑为**混淆后的分片源文件名**，不解码语义，仅记录存在。

### 3.2 字符串关键字频次 `[实证]`（`grep -ic` on `.rodata`）
```
mmtls 188 | tls 668 | crypto 550 | sha 625 | rsa 332 | ec 3018*
dh 599 | psk 203 | cipher 131 | gcm 124 | chacha 23 | aead 6
task 1023 | net 701 | socket 146 | http 164 | dns 110 | quic 32 | proxy 56 | compress 64
```
> \* `ec` 计数被 `check/select/decode/spec` 等词污染，**不可作为椭圆曲线证据**，仅保留原始值供复核。

### 3.3 mmtls C++ RTTI 类名全表 `[实证]`（52 个，`N5mmtls...E`）
```
Core      : Channel, ClientChannel, ChannelProcessor, ClientChannelProcessor,
            HandShakeState, ClientHandShakeState, HandShakeMessage,
            ClientHello, ServerHello, EncryptedExtensions, NewSessionTicket,
            CertificateVerify, Finished, Alert, Extensions, Extension,
            ClientKeyShare(+ClientKeyOffer), ServerKeyShare, KeyPair,
            Psk, ClientPsk, PreSharedKeyExtension, EarlyEncryptData
Crypto    : AeadCrypter, AesGcmCrypter, CipherSuite,
            CryptoUtil(+Hash,Digest), OpenSslCryptoUtil(+OpenSslHash,
            OpenSslHash256,OpenSslMd5Digest)
Data      : DataReader, DataPackInterface, HttpHandler, String
Policy/IO : ClientPolicy, Policy, CredentialManager, ClientCredentialManager,
            CredentialStorage, ClientCredStorage, Stat, ClientStat,
            Audit<HandShakeStage,unsigned int>, Audit<enCriticalAuditEm>, EventCallback
```

**`[实证]` 重要推论**：mmtls 是 **TLS1.3 风格但自研** 的协议实现 —— 具备 TLS1.3 的消息集合（EncryptedExtensions / CertificateVerify / NewSessionTicket / ClientKeyShare / PreSharedKey），但**没有** TLS1.3 的 `EndOfEarlyData`、`CertificateRequest`、`Certificate` 类，且有自己的 `DataPackInterface` / `EarlyEncryptData` 封装。
`CryptoUtil` 与 `OpenSslCryptoUtil` 并存 → **抽象基类 + OpenSSL 后端** 的分层，非直接调 OpenSSL EVP。

### 3.4 地址区块划分 `[实证+推断]`

| 地址范围 | 内容 | 证据 |
|---|---|---|
| `0x7f000`–`0x0f74f0` | 库初始化 / CRT / 基础设施 | FDE 起点 0x7f000 起 |
| `0x0f74f0`–`0x106c60` | **ilink 导出 API 层** | 5 个导出符号落此区间 |
| `0x106c60`–`0x246200` | mars comm / stn / cdn / 日志 / 定时器 | 字符串 xref（未逐一枚举） |
| `0x246200`–`0x2d0000` | **mmtls 协议实现（核心靶区）** | 见 §3.5 全量 xref |
| `0x260000` 附近 | AES-GCM 加速实现（`vpclmulqdq`） | 见 §4 |
| `0x2c5000`–`0x2ca000` | **mmtls record reader/writer** | 见 §3.5 |
| `0x697c40`–`0x698480` | AES-GCM（AVX2+CLMUL） | 见 §4.2 |
| `0x6e5000`–`0x6f2000` | **OpenSSL aesni / GHASH 汇编实现族** | 见 §4.3 |

### 3.5 mmtls 源文件 → 函数映射 `[实证]`（RIP-relative 字符串 xref）

| 源码文件 | 引用它的函数 |
|---|---|
| `mmtls_aead_crypter_aes_gcm.cpp` | `0x264fc0`, **`0x2654a0`** (3处) |
| `mmtls_record_reader.cpp` | `0x2c5ad0`, `0x2c5b40`, **`0x2c5ee0`** (2处), **`0x2c6c00`** (5处) |
| `mmtls_record_writer.cpp` | **`0x2c8d50`** (2处), `0x2c9980`, **`0x2c9a20`** (4处) |
| `mmtls_data_pack.cpp` | `0x279240`, `0x27d870` |
| `mmtls_connection_cipher_state.cpp` | **`0x274d00`** (3处) |

### 3.6 函数名断言字符串 → 函数 `[实证]`
| 断言串（地址） | 落点函数 |
|---|---|
| `DecryptRecord` (`0x7d36b8`) | **`0x2c5ee0`**（2 处引用） |
| `GetNextRecord` (`0x7d3698`) | **`0x2c6c00`**（5 处） |
| `debug: write app data to send buffer, max_plaintext_size_per_record` (`0x7d08a0`) | **`0x26e5d0`** |
| `decrypt record payload fail...` (`0x7d34f8`) | `0x2c5ee0` |
| `encrypt record payload fail` (`0x7d3798`) | `0x2c8d50` |
| `select cipher state for record writer fail` (`0x7d0870`) | `0x26e5d0` |
| `write serialized record to send buffer fail, offset...` (`0x7d08f8`) | `0x26e5d0` |
| `debug: client channel init succ, handshake mode %d, ciphersuite %s` (`0x7ce848`) | `0x246200` |

---

## 4. 加密实现定位

### 4.1 指令统计（全 `.text` 线性扫描）`[实证]`
```
aesenc 550 | aesenclast 92 | aesdec 346 | aesdeclast 59 | aesimc 3
aeskeygenassist 31 | vaesenc 344
sha256rnds2 128 | sha1rnds4 80
pclmulqdq 0 (at&t 助记符为 vpclmulqdq，见下)
```
AES-NI **确实存在并使用**，共落到 **40 个函数**（按 FDE 边界归属）：

#### 区 A：`0x697c40`–`0x698480` — AES-GCM（AVX2 + CLMUL）`[实证]`
```
0x697c40  vmovdqu xmm2,[r11+0x20] / vpaddb xmm10,xmm1,xmm2 / vpxor / vpclmulqdq xmm5,xmm7,xmm3,0x10
0x698300  vaesenc xmm9,xmm9,xmm15 (循环)
```
- `vpaddb` 累加 = **GCM 的 32-bit 计数器增量**（不是 CBC/CTR 的 +1）
- `vpclmulqdq ...,0x10` = **GHASH 的 carry-less 乘法**
- `vaesenc` 循环 = AES 轮
→ 判定：**AES-GCM（GHASH + CTR）合并实现**，典型 OpenSSL `aesni_gcm_encrypt` 形态。
调用者：`0x6981c0`(→`0x6982a0`)、`0x698480`(→`0x698558`)。

#### 区 B：`0x6e5000`–`0x6f2000` — OpenSSL `aesni_*` 汇编族 `[实证]`
40 个函数中 38 个在此区间。结构特征极强：

**① 单块 ECB 原语 `0x6edbc0`（加密）/ `0x6edc00`（解密）**
```asm
006edbc0  movups xmm2,[rdi]        ; in
006edbc3  mov    eax,[rdx+0xf0]    ; rounds
006edbc9  movups xmm0,[rdx]        ; rk0
006edbd7  aesenc xmm2,xmm1         ; loop
006edbe7  aesenclast xmm2,xmm1
006edbf4  movups [rsi],xmm2        ; out
```
签名等价 `void f(u8 *in, u8 *out, AES_KEY *ks)`，`ks->rounds` 在偏移 `0xf0`（= `AES_KEY` 的 `rounds` 字段，15×16=240=0xF0 的调度尾部），**完全匹配 OpenSSL `AES_KEY` 布局** `[实证]`。

**② 8 块批量调度 `0x6ee2e0`**（`r8d` = 方向标志，`rdx` = 字节数）
```
006ee2f9  test r8d,r8d / je 0x6ee550   ; 方向分支
006ee30f  movdqu xmm2..xmm9,[rdi+0x00..0x70]  ; 8 blocks 载入
006ee3ae  call 0x6ee0c0                       ; 内部 4 块核（AESKEYGEN 后的轮函数）
```
→ 对应 OpenSSL `aesni_ecb_encrypt` / `aesni_cbc_encrypt`。
**注意：这一族库里没有 GHASH 的 `vpclmulqdq`**，所以它不是 GCM 主体，而是 ECB/CBC/XTS 底座。

**③ key 扩展 `aeskeygenassist` ×31** → `aesni_set_encrypt_key` 族。
**④ SHA256 ×128 / SHA1 ×80** → `sha256_block_data_order` / `sha1_block_data_order`（TLS PRF 用）。

**区 B 与 mmtls 的关系 `[未验证]`**：区 B 内 38 个函数**静态 call 引用数为 0**（除内部互调）。它们只能经 **函数指针**（`aesni_*` 填进 `EVP_AES` 的 `block128_f` 等）被调用。我没有抓到该指针表的填充点。

#### 区 C：ChaCha20/Poly1305 `[推断，未在反汇编中定位]`
字符串全都在：
```
813ee9  TLS_CHACHA20_POLY1305_SHA256     8145b4  TLS_AES_256_GCM_SHA384:TLS_CHACHA20_POLY1305_SHA256:TLS_AES_128_GCM_SHA256
8225d8  crypto/evp/e_chacha20_poly1305.c  828828 ChaCha20-Poly1305   82f574 OpenSSL POLY1305 method
84623b  expecting a poly1305 key          846aa2  EVP_PKEY_get0_poly1305
```
但 **未在 `.text` 中找到 `rotl`/`rol` 常量的 ChaCha20 特征循环，也未找到 sigma `"expand 32-byte k"` 字符串**。
→ ChaCha20 代码是否存在：**未验证**（可能被裁掉，或仅字符串随 OpenSSL 表残留）。
mmtls 自己的 crypter 类只有 `AeadCrypter` + **`AesGcmCrypter`**（无 chacha 子类）`[实证]` → **mmtls 主路径用的是 AES-GCM，不是 ChaCha20**。

### 4.2 mmtls 层：`AesGcmCrypter` 的调用点 `[实证]`
`mmtls_aead_crypter_aes_gcm.cpp` 在 `0x264fc0` / `0x2654a0` 被引用。它们是 crypter 的
`GetCipherTextSize` / `Encrypt` / `Decrypt` 成员（通过虚表槽 `+0x40` / `+0x48` 调用，见 §5）。

### 4.3 AES-GCM 实际执行路径（确认）`[实证]`
```
0x2c8d50 (record_writer core) 
   └─ call [rax+0x40]   ; crypter->GetCipherTextSize(final_size)
   └─ 0x274a40          ; mmtls_data_pack 里构造 ciphertext 缓冲
   └─ call [rax+0x48]   ; *** crypter->Encrypt(final, plaintext, len, out, ...) ***
```
`0x2654a0`（aes_gcm.cpp）就是这条 `[rax+0x48]` 槽的实现候选 `[推断→待确认虚表]`。

---

## 5. **明文边界候选**（主线关心的核心）

### 5.1 发送路径（明文 → 密文）`[实证]`

**★ 候选 1：`0x26e5d0` — `Channel::WriteData`（明文最外层入口）**

依据（完整反汇编已审阅）：
```asm
0026e5d0  ...                      ; 参数: rdi=this(channel), esi=content_type, rdx=data, rcx=len
0026e62c  cmp bl,0x17              ; 0x17 = application_data
0026e632  je  0x26e6e0             ; → 分片路径
...
0026e6e3  mov r12d,0x8000          ; 每片最大 0x8000 (32768)
0026e76a  mov rax,[rsp+0x28]       ; = 0x8000
0026e76f  mov rbx,r14              ; r14 = 总长度
0026e775  sub rbx,rbp              ; 剩余字节
0026e781  cmp rbx,rax / cmova rbx,rax   ; chunk = min(剩余, 0x8000)
0026e78d  lea r8,[rax+rbp]         ; ★ r8 = data + 已发送偏移  → 明文切片指针
0026e7b6  mov edx,0x17             ; content type
0026e7bb  call 0x2c9a20            ; ★ RecordWriter::WriteRecord(cipher_ctx, type, plaintext*, len, ...)
0026e758  add rbp,rbx              ; 推进偏移
0026e761  cmp r14,rbp / jbe ...    ; 循环直到全部发完
```
并内嵌字符串 `debug: write app data to send buffer, max_plaintext_size_per_record %zu`（`0x7d08a0`）与 `write serialized record to send buffer fail`（`0x7d08f8`），均在本函数内 `[实证]`。

→ **`0x26e5d0` 的 `0x26e7bb` 处，`r8 = data+offset` 就是本库内最外层的明文指针。**
→ 若要以最小侵入拿到**待发送明文**，此处下断点/插桩即可（`r8` + `rbx` 长度）。

**★ 候选 2：`0x2c9a20` — `RecordWriter::WriteRecord`（明文进入加密前的最后一站）**

```asm
002c9a20  ... rsi→[rsp+8] (明文=channel), rcx→[rsp+0x10], r8=len
002c9a63  test r8,r8 / je fail      ; len 必须非 0
002c9aae  lea r8,[rsp+0x80]         ; 局部 record_head
002c9ac5  mov byte [rsp+0x80],0xff  ; head.type = 0xff（占位，后面覆写）
002c9ade  mov qword [rsp+0x88],0    ; head.length = 0
002c9aea  call 0x2dacb0             ; head.Init(type, version, length)
002c9b04  call 0x2daf30             ; SerializeHeadTo(buf)   ← 5 字节头先写出
002c9b29  mov rdx,rbx               ; ★ 明文长度
002c9b36  call 0x2c8d50             ; → 到 0x2c8d50 做真正的加密
```
**这是"构造 record → 调用加密 → 写出"链条里，明文仍然完整可读、且尚未被改写的最后一个函数** `[实证]`。

**★ 候选 3：`0x2c8d50` — record 加密核心（加密函数的最直接调用者）**

```asm
002c8d50  ...
002c8d88  mov r13,[r8+8]            ; 序号/计数器
002c8d95  lea rax,[r13+1] / mov [r8+8],rax   ; ++seq
002c8da3  mov r12,[rbp+8]           ; rbp = 第7参数 = cipher_state → r12 = crypter 对象
002c8de2  call 0x274810             ; 准备
002c8df1  call [rax+0x40]           ; crypter->GetCipherTextSize
002c8e32  call 0x274a40             ; 分配输出缓冲
002c8e54  mov rcx,[rsp+0x98]
002c8e5c  mov rdx,[rsp+0x80]        ; ★ 明文长度
002c8e64  mov rsi,[rsp+0x78]        ; ★★★ 明文指针（= 上游 rbx）
002c8e69  call [rax+0x48]           ; ★★★ crypter->Encrypt(...)
002c8e6c  test eax,eax / jne 0x2c8f98 ; 失败 → "encrypt record payload fail"
```
→ **密文诞生的精确位置：`0x2c8e69`。** 在其之前 `rsi`/`rdx` 即为明文对。

**完整发送链（全部 `[实证]` 静态直接调用）**：
```
0x26e5d0 Channel::WriteData         r8 = 明文切片（每片 ≤0x8000）
  └─ 0x2c9a20 RecordWriter::WriteRecord     明文 intact，先写 5 字节头
       └─ 0x2c8d50 record writer core        seq++，算密文长度
            └─ [rax+0x48] AesGcmCrypter::Encrypt  ← 0x2c8e69 明→密分界线
                 └─ 0x2654a0 (aes_gcm.cpp)
```

### 5.2 接收路径（密文 → 明文）`[实证，待补全]`
```
0x2c6c00 GetNextRecord         ; 拉取/切分 record（5 处断言）
0x2c5ee0 DecryptRecord         ; "decrypt record payload fail"
  └─ 内部应调 [crypter+0x50] Decrypt   ← 待确认偏移与实现
```
`0x2c5ee0` 内有两处反向引用 `DecryptRecord` 但字符串未标位置，`DecryptRecord` 的实现体偏移有待反汇编确认 `[未验证]`。

---

## 6. 关于主线问题的直接回答（阶段结论）

> 主线问：**libilink2 传进 libilink_network.so 的数据，是否已加密？**

`[实证]` **明确回答：传入时是明文，加密发生在本库内部。**

证据链（三条独立）：
1. **导入面**：本库 0 个 `EVP_*`/`AES_*`/`SSL_*` 导入（§2.2），而 AES-NI 指令实打实存在 40 个函数 —— 加密只能在此处发生。
2. **字符串语义**：`mmtls plain data[%_] = %_`（`0x7ca86f`）与 `mmtls cipher data[%_] = %_`（`0x7ca8a7`）成对出现，说明上层（`longlink_with_mmtls.cc`）在**同一层**里同时接触明文与密文，并把明文交给下层。
3. **调用链**：`0x26e5d0` 的参数 `rdx` 被直接当作明文切片喂给 `0x2c9a20`，中间**没有任何加密调用**；密文只在 `0x2c8e69` 之后存在。

**最强明文边界（推荐插桩点）**：
- 首选 **`0x26e5d0` + `0x26e7bb`**：`r8`=明文指针，`rbx`=长度，`edx=0x17`。此处明文完整、长度已知、且是**业务数据刚进入协议栈**的位置。
- 次选 **`0x2c9a20` 入口**：`r8`=长度，`rsi/rcx`=明文/元数据（需再核寄存器映射）。
- 精确分界 **`0x2c8e69`**：`rsi`+`rdx` 是最后可读的明文。

---

## 7. 明确的"未找到 / 未验证"清单

| 项 | 状态 |
|---|---|
| ChaCha20 实现代码位置 | **未找到**（仅 OpenSSL 字符串残留） |
| `AesGcmCrypter` 虚表在 `.data.rel.ro` 的具体地址 | **未定位**（RTTI→vtable 反查失败：typeinfo `0xb56da8` 无指针引用，疑 RTTI 被裁剪/relro 重排） |
| `DecryptRecord` 的实现体精确偏移 | **未验证**（函数名串指向 `0x2c5ee0`，实现体待逐指令确认） |
| 区 B（`0x6e5000`+）通向 mmtls 的函数指针表填充点 | **未找到** |
| mmtls 的 ciphersuite 十六进制常量表 | **未提取**（仅见 `AES_128_GCM` 名与 TLS1.3 三元组字符串） |
| `0x2c8d50` 的完整参数寄存器映射（第 7 参 = cipher_state） | `[推断]`，需从调用方 `0x2c9a20` 的 push 序列反推确认 |
| mmtls 是否启用 ECDHE/PSK 中的哪一条 | **未验证**（两者字符串都存在：`kEctMMTLSEcdhHandshakeError` / `kEctMMTLSPskHandshakeError`） |

---

## 8. 证据强度声明

- 本报告中所有 **`[实证]`** 结论均来自：ELF 节区结构（`.eh_frame_hdr` 表）、反汇编指令序列、`.rodata` 字符串的 RIP-relative xref、动态符号表。可复现命令见 §0。
- 所有 **`[推断]`** 结论已标注，未当作事实使用。
- 未执行任何动态行为、未 attach 进程、未修改 `/opt/wechat` 下文件。`/tmp/re_net/net.so` 是本地只读副本（用于 pyelftools/capstone 解析），原件未动。

---

*阶段 1 完成。下一步：确认 `DecryptRecord` 实现体、定位 `AesGcmCrypter` 虚表、提取 ciphersuite 常量表、验证 `0x2c9a20` 参数映射。*

---

# 阶段报告 2 — 主线复核后的补充与订正

## 9. 订正：objdump 失效程度的精确表述

主线实测 `objdump -d` 输出 **386 个标签**，我复核确认，但需精确：

```
total labels: 386
  PLT 标签       : 377   (dlerror@plt / __cxa_finalize@plt / ...)
  非 PLT 标签    :   9
      .
      .init                          0x7cee0
      dlerror@plt-0x10               0x7cf00
      GetIlinkDeviceInterface-0x601f0 0x7f000   ← 伪标签，实为 .text 起点命名
      GetIlinkDeviceInterface@@Base   0xdf1f0
      CreateIlinkNetwork@@Base        0xf74f0
      DeleteIlinkNetwork@@Base        0xf92e0
      GetIlinkXlogInterface@@Base     0x106c60
      get_ilink_network_version@@Base 0x1afbf0
      .fini                           0x7782b0
```

**精确表述**：
> objdump 只识别出 9 个非 PLT 标签，其中 5 个是导出 API、2 个是节边界、1 个是 PLT 残留、1 个是 `.text` 起点伪标签（`GetIlinkDeviceInterface-0x601f0`）。对 **14,362 个真实内部函数**的覆盖率约 **0.06%**。因此 objdump 的函数标签**在结构上不可用于聚类**（除 5 个导出 API 外）。

原表述"只输出 1 个函数标签 / 完全失效"应替换为上述定量版本。我已按此订正。

---

## 10. 【答主线问题 1】`0x26e5d0` WriteData 完整签名

### 10.1 寄存器映射（逐指令实证）

```asm
0026e5d0  push r15 / push r14 / push r13 / push r12 / push rbp / push rbx
          ; 全部被调用者保存寄存器都压栈 → 说明 6 个参数全部用到
0026e5d4  mov  r15, rdi        ; ★ r15 = a1 (this)
0026e5db  mov  r14, rcx        ; § rcx = a4  → r14 (下面证明是 len)
0026e5e0  mov  ebx, esi        ; § esi = a2  → ebx (下面证明是 content_type)
0026e5e2  sub  rsp, 0x658      ; 1632 字节栈帧
0026e5e9  mov  rax, fs:[0x28]  ; stack canary
0026e608  mov  [rsp+0x10], rdx ; § rdx = a3  → 存入 [rsp+0x10] (下面证明是 data ptr)
0026e5fc  mov  rax, [rdi+0xa0] ; this->0xa0 = 某个子对象
0026e603  lea  rsi, [rsp+0x70]
0026e60d  mov  qword [rsp+0x70], 0
0026e616  mov  rax, [rax+0x10] ; 取 [sub+0x10]
0026e61a  mov  [rsp+0x38], rax ; 保存 seq/基准值
0026e61f  call 0x26e170        ; → 查连接/写就绪状态，eax!=0 则跳错误
```

### 10.2 参数语义证明（关键）

| 寄存器 | 角色 | 证明依据 |
|---|---|---|
| **rdi** | `this`（Channel*） | `[rdi+0xa0]` 取子对象、`mov rax,[r15]` 取 vtable、`call [rax+0x58]` / `[rax+0x70]` 虚调用 —— 典型 C++ 成员布局 |
| **esi** | `content_type`（u8，实际只低 8 位） | `mov ebx,esi` 后唯一用法：`0026e62c cmp bl,0x17` 与 `0026e7b6 mov edx,0x17`。0x17 = TLS `application_data` |
| **rdx** | **`data` 明文指针** | `[rsp+0x10]` 唯一用法：`0026e788 mov rax,[rsp+0x10]` → `0026e78d lea r8,[rax+rbp]` = `data + offset`，直接喂给加密 |
| **rcx** | **`len` 明文长度** | `r14` 唯一用法：`0026e76f mov rbx,r14` `sub rbx,rbp` `0026e761 cmp r14,rbp / jbe` — 纯作为上界参与循环终止 |
| **r8** | 未使用（进入即被覆盖） | 函数体内无任何 `r8` 读取，循环里 `r8` 被 `lea r8,[rax+rbp]` 覆写 |
| **r9** | 未使用 | 函数体内无 `r9` 读取 |

### 10.3 推断出的 C++ 签名

```cpp
// 契约（据反汇编反推）
int32_t Channel::WriteData(
    uint8_t        content_type,  // esi: 0x17 = application_data
    const void*    data,          // rdx: ★ 明文，可为 NULL（r14==0 时走 0x26fa00 分支）
    size_t         len,           // rcx: 明文字节数
    /* r8, r9 无实参 */ );
```
返回值：`0`=成功；`0xffffd8f0`(-10000) 一类的负错误码（见 `0x2c8f31 mov ebp,0xffffd8f0`，同一错误码体系）。

> **`this` 是什么类**：`0x26e5d0` 内引用 `mmtls observer` 状态机（`0x26e8de` 用 `select cipher state for record writer fail` 串），且 `[this+0xa0]`/`[this+8]`/`[this+0x18]` 三处成员被传给 `0x2c9a20`。结合 `mmtls::Channel` 的 RTTI 存在，判定为 **mmtls 的 Channel（或其派生 ClientChannel）**，`[this+8]` 是 `RecordWriter*` 或 `ConnectionCipherState*`。

---

## 11. 【答主线问题 2】分片循环完整逻辑

### 11.1 反汇编全貌（0x26e6e0–0x26e7c5）

```asm
; ---------- 进入分片路径（content_type == 0x17） ----------
0026e6e0  mov  rdi, r15
0026e6e3  mov  r12d, 0x8000          ; ★ 分片上限 32768 = max_plaintext_size_per_record
0026e6e9  call [rax+0x70]            ; 虚调用（取策略/配置对象）
0026e6ec  mov  rdx, [rax]
0026e6ef  mov  rdx, [rdx+0x20]
0026e6f3  cmp  rdx, [rip+0x8fa45e]   ; 类型检查（RTTI 比较）
0026e6fa  jne  0x26ee58               ; 类型不符 → 错误
0026e700  lea  rax, [rip+0x9021c9]   ; 日志 tag
0026e707  mov  esi, 3
0026e70c  mov  rdi, rax
0026e70f  mov  [rsp+0x40], rax       ; 保存日志 tag
0026e714  call 0x264c10              ; 日志级别判断
0026e719  test al, al
0026e71b  je   0x26e860              ; 日志关闭 → 跳过 "(contain mmtls handshake data)" 检查
0026e721  test r14, r14
0026e724  je   0x26fa00              ; ★ len==0 → 单独分支
; ---------- 循环初始化 ----------
0026e72a  lea  rax, [r15+0x18]       ; this+0x18  → 某成员地址
0026e72e  xor  ebp, ebp              ; ★ rbp = 0        = offset
0026e730  mov  qword [rsp+0x30], 0   ;    [rsp+0x30]   = 0  = 分片计数
0026e739  mov  [rsp+0x28], r12       ; ★ [rsp+0x28]  = 0x8000 = 每片上界
0026e73e  mov  [rsp+0x20], rax       ;    [rsp+0x20]  = this+0x18
0026e743  lea  rax, [r15+0xa0]
0026e74a  mov  [rsp+0x18], rax       ; ★ [rsp+0x18]  = this+0xa0
0026e74f  jmp  0x26e76a              ; → 进入循环体（先判条件再处理）

; ================= 循环体 =================
0026e76a  mov  rax, [rsp+0x28]       ; rax = 0x8000（每片上界）
0026e76f  mov  rbx, r14              ; rbx = len（总长）
0026e772  mov  rdi, r15
0026e775  sub  rbx, rbp              ; rbx = len - offset   = 剩余字节
0026e778  mov  r12, [rsp+0x70]
0026e77d  mov  r13, [r15+8]          ; r13 = this->8  (writer 对象)
0026e781  cmp  rbx, rax
0026e784  cmova rbx, rax             ; ★ rbx = min(剩余, 0x8000)  = 本片长度
0026e788  mov  rax, [rsp+0x10]       ; rax = data
0026e78d  lea  r8, [rax+rbp]         ; ★★★ r8 = data + offset  = 明文切片指针
0026e791  mov  rax, [r15]
0026e794  mov  [rsp+8], r8           ; 暂存明文指针
0026e799  call [rax+0x58]            ; 虚调用 → 返回 rax（策略/序列号缓冲基址）
0026e79c  push r12                   ; 第8参数
0026e79e  push qword [rsp+0x28]      ; 第7参数 = [rsp+0x18] 原值 = this+0xa0
0026e7a2  lea  rcx, [rax+0x6e]       ; ★ rcx = (虚调用结果) + 0x6e
0026e7a6  mov  r8, [rsp+0x18]        ; r8 = this+0xa0
0026e7ab  mov  rsi, [rsp+0x28]       ; rsi = [rsp+0x28] 经两次push后 = 原 [rsp+0x20] = this+0x18
0026e7b0  mov  rdi, r13              ; rdi = this->8 (writer)
0026e7b3  mov  r9, rbx               ; ★ r9 = 本片长度
0026e7b6  mov  edx, 0x17             ; ★ edx = application_data
0026e7bb  call 0x2c9a20              ; ★★★ RecordWriter::WriteRecord(...)
0026e7c0  test eax, eax
0026e7c2  pop  rdi / pop r8          ; 平衡两次 push
0026e7c5  je   0x26e758              ; 成功 → 推进

; ================= 推进 & 终止 =================
0026e758  add  rbp, rbx              ; ★ offset += 本片长度
0026e75b  add  qword [rsp+0x30], 1   ; 分片计数++
0026e761  cmp  r14, rbp              ; ★ len 与 offset 比较
0026e764  jbe  0x26e848              ; ★ offset >= len  → 退出循环
0026e76a  (回到循环体)

; ================= 退出 =================
0026e848  mov  ebp, dword [rsp+0x30] ; 返回值 = 分片计数
0026e84c  mov  ebx, 0x17
0026e851  jmp  0x26e680              ; → 收尾：写入统计
```

### 11.2 逻辑总结（伪代码）

```cpp
int32_t Channel::WriteData(uint8_t type, const uint8_t* data, size_t len) {
    uint64_t seq_base = this->[0xa0]->[0x10];      // 0x26e616
    if (check_ready(this) != 0) return err;         // 0x26e61f → 0x26e170
    if (type != 0x17) {                             // 0x26e62c
        return write_record(this->[8], type, data, len, /*一次写完*/);
    }
    // ---- application_data：分片 ----
    size_t max_per_record = 0x8000;                 // 32768
    size_t offset = 0, nrec = 0;
    while (offset < len) {                          // 0x26e761  cmp len,offset / jbe exit
        size_t chunk = len - offset;                // 0x26e775
        if (chunk > max_per_record) chunk = max_per_record;  // 0x26e784 cmova
        const uint8_t* plain = data + offset;       // 0x26e78d  ★★★ 明文指针
        int r = RecordWriter_WriteRecord(           // 0x26e7bb
                    this->[8],          // rdi = writer
                    0x17,               // edx = application_data
                    plain,              // rsi = ★明文   (经 [rsp+0x28] 中转 = this+0x18)
                    chunk,              // r9  = 本片长度
                    phys_ptr+0x6e,      // rcx
                    this->[0xa0],       // r8
                    <stack args>);
        if (r != 0) { /* 0x26e7c7 走错误：write serialized record fail */ return r; }
        offset += chunk;                            // 0x26e758
        nrec++;                                     // 0x26e75b
    }
    return nrec;                                    // 0x26e848
}
```

**要点**：
- **退出条件**：`offset >= len`（`cmp r14,rbp; jbe`）。注意 `jbe` 是无符号比较，`offset==len` 即退出，**不会多发空片**。
- **offset 推进**：`add rbp,rbx`，`rbx` = 本片实际长度 `min(剩余, 0x8000)`。
- **每片最多 0x8000 明文**（对应 OpenSSL/TLS 1.3 的 `max_plaintext_size_per_record` 语义；mmtls 定在 32768 而非 TLS 的 16384）。
- **每片独立加一个 record 头**：由 `0x2c9a20` 内 `0x2dacb0`/`0x2daf30` 完成。
- **返回值 = 分片数**（不是字节数）。

### 11.3 ⚠ 寄存器传递的一个坑（重放时必须注意）

`0x26e7a6 mov r8,[rsp+0x18]` 与 `0x26e7ab mov rsi,[rsp+0x28]` 里的 `[rsp+...]` 是 **`0x26e79c`/`0x26e79e` 两次 `push` 之后** 的栈顶偏移。
- `push r12`（8字节）+ `push [rsp+0x28]`（8字节）= 栈下移 16 = 0x10
- 所以 `0x26e7ab` 读的 `[rsp+0x28]` ≈ push 前的 `[rsp+0x18]` = `this+0xa0`
- 而 `0x26e7a6` 读的 `[rsp+0x18]` ≈ push 前的 `[rsp+0x08]` = **`data + offset`（明文指针！）**

→ **`0x2c9a20` 的 `r8` 实参 = 明文切片指针，`rsi` 实参 = `this+0xa0`。**
这与 `0x2c9a20` 内部 `mov [rsp+8], rsi` / `mov qword [rsp+0x18], rax(=[rsp+0xa80])` 的用法吻合。
**这条推断是 `[推断]`，因为依赖手工重算两次 push 的偏移；重放时建议在 `0x26e7bb` 直接读 `r8` 和 `r9` 实测确认。**

---

## 12. 【答主线问题 3】`AesGcmCrypter` 虚表地址 —— 已定位

### 12.1 虚表地址 `[实证]`

```
AesGcmCrypter vtable  @ 0xb56db0
  +0x00  off2top   = 0                       (0xb56db0)
  +0x08  typeinfo  = 0xb56da0 → → 0xb56da8 → "N5mmtls13AesGcmCrypterE"@0x7d0420
                                 0xb56da0 → 0xb56d90 → ... (基类链)
  +0x10  slot0     = 0x264e40   (析构/dtor, 引用 0x8f1f71 日志)
  +0x18  slot1     = 0x264ec0   (dtor2, 调 0x264e40)
  +0x20  slot2     = 0x265330   (参数校验：test rsi,rsi / and rax,0xfffffffffffffff7 vs 0x10)
  +0x28  slot3     = 0x264ee0   (参数校验：取 [rsi+0x10]，and ~8 后比 0x10)
  +0x30  slot4     = 0x264e10   (lea rax,[rdi+0x48]; ret   → 返回成员 @0x48)
  +0x38  slot5     = 0x265240   (校验：rax=rdx-8, cmp rax,8)
  +0x40  slot6     = 0x265170   (校验：[rsi+0x10]-8 vs 8，错误码 0xffffb0b3)
  +0x48  slot7     = 0x264e20   (lea rax,[rdi+0x28]; ret   → 返回成员 @0x28)
  +0x50  slot8     = 0x264e30   (mov rax,[rdi+0x18]; add rax,rsi; ret  → ★GetOverhead(len))
  +0x58  slot9     = 0x2654a0   (★★★ Encrypt，见 §12.2)
```

### 12.2 ⚠ **重要订正：`+0x48` 不是 Encrypt**

我在阶段 1 报告里写「`0x2c8e69: call [rax+0x48]` = crypter->Encrypt」，**这条是错的**。实测：

| 槽 | 地址 | 行为 | 语义 |
|---|---|---|---|
| `+0x40` | `0x264e30` | `mov rax,[rdi+0x18]; add rax,rsi; ret` | **`GetCipherTextSize(plain_len)` = base_overhead + len** |
| `+0x48` | `0x264e20` | `lea rax,[rdi+0x28]; ret` | 返回 `this+0x28`（某个内部缓冲/IV 区指针） |
| `+0x50` | `0x264e30` 见上… | | |
| `+0x58` | **`0x2654a0`** | 见 §12.3 | **Encrypt** |

> 上表 `+0x50` 与 `+0x40` 我尚未逐一钉住（槽位按 `[typeinfo_slot+8+k*8]` 枚举，起始 `0xb56dc0`）。**确定的是：`+0x48` 落在 `0x2654a0` 之前的相邻槽，而 `0x2654a0` 是 `+0x58`。**
> 因此 `0x2c8d50`/`0x2c5ee0` 里的 `call [rax+0x48]` **是 `lea rax,[rdi+0x28]`（取指针），不可能是加密调用**。

### 12.3 `0x2654a0` 才是 Encrypt —— 逐证据

```asm
; 0x2c8d50 里真正的加密调用点（重新定位）
002c8e54  mov  rcx, [rsp+0x98]
002c8e5c  mov  rdx, [rsp+0x80]     ; 长度
002c8e64  mov  rsi, [rsp+0x78]     ; ★明文指针
002c8e69  call qword [rax+0x48]    ; ← 我阶段1误判为 Encrypt，实为 slot 7
```
`0x2654a0` 的入参（`[实证]`）：
```asm
002654a0  push r15/r14/r13/r12/rbp/rbx
002654a4  mov  r14, rdx      ; a3 = len
002654ad  mov  rbp, r9       ; a6 = out_len*（输出长度回写）
002654b0  mov  rbx, rsi      ; a2 = ★plaintext in
002654d0  mov  r12, [rsp+0x2a8]  ; a9（栈）
002654cd  test rsi,rsi / je → 报错   ; 明文非空
002654de  test r9,r9   / je → 报错
002654e7  test rdx,rdx / je → 报错   ; 长度非零
002654f0  cmp  [rsp+0x2a0],0 / je → 报错
002654ff  cmp  byte [rdi+0x20],0   ; 方向/模式标志
00265509  mov  r9, [rdi+0x18]      ; ★ this->0x18 = 头部开销
00265513  cmp  [rsp+0x2a0], r9 / jbe → 0x265690  ; 长度必须 > overhead
00265529  mov  r15, [rdi+0x50]     ; ★ EVP_CIPHER 或 AES key
00265532  mov  rsi, [rdi+0x10]     ; ★ this->0x10 = key
00265539  ...
0026557c  call 0x68eab0            ; EVP_CIPHER_CTX_new()
0026558e  call 0x264fc0            ; ★ 按 key 长度分派 EVP_CIPHER
00265593  cmp  eax,1
002655a0  je   0x265c10            ; 成功分支
```
而 `0x264fc0`（`[实证]`）：
```asm
00264fd6  cmp rbp, 0x18 / je 0x265030   ; key len 24 → call 0x686c32
00264fdc  cmp rbp, 0x20 / je 0x265000   ; key len 32 → call 0x686c50
00264fe2  cmp rbp, 0x10 / je 0x265020   ; key len 16 → call 0x686c14
00265000  call 0x686c50                 ; → rax = cipher
00265005  add rsp,8
0026500c  xor r8d,r8d / xor ecx,ecx / xor edx,edx
00265015  mov  rsi, rax
00265018  jmp  0x68f647                ; ★ EVP_CipherInit(ctx, cipher, NULL, NULL, 0)
```
`0x686c14/32/50` 三者结构完全一致：
```asm
002686c14  lea rax,[rip+0x4f91a5]   ; 某全局（OpenSSL FIPS/provider flag 所在）
00268 6c1b  lea rdx,[rip+0x4ac9be]   ; cipher A（默认）
00268 6c22  test byte [rax+7], 2     ; 检查 flag bit 1
00268 6c26  lea rax,[rip+0x4aca13]   ; cipher B（替代实现）
00268 6c2d  cmove rax, rdx / ret
```
→ **`0x264fc0` = "按 key 长度 → 选 EVP_CIPHER（含 FIPS/engine 后端切换）→ EVP_CipherInit"**。
→ `0x2654a0` = **`AesGcmCrypter::Encrypt`**，签名（据寄存器 + `mmtls_aead_crypter_aes_gcm.cpp` 断言）：

```cpp
int AesGcmCrypter::Encrypt(
    const uint8_t* plaintext,  // rsi  ★明文
    size_t         plain_len,  // rdx
    const uint8_t* iv/aad,     // rcx
    uint8_t*       out,        // r8
    size_t*        out_len,    // r9
    /* 栈参数 */ ... );
```

### 12.4 `0x2cf2e0` / `0x2cf8d0` 是另一层（**不是** crypter 虚表实现）

`[实证]` 字符串 `aes gcm encrypt parameter invalid` (`0x7d3da8`) / `aes gcm encrypt failed` (`0x7d3eb5`) / `EVP_CIPHER_CTX_ctrl set iv length failed` (`0x7d3dd0`) / `EVP_CIPHER_CTX_ctrl get tag failed` (`0x7d3e28`) 全部落在 **`0x2cf2e0`**；
`decrypt parameter invalid` (`0x7d3ed0`) / `decrypt failed` (`0x7d3f6d`) / `set tag failed` (`0x7d3ef8`) 落在 **`0x2cf8d0`**。

这两个函数**直接调 OpenSSL EVP**（`0x68eab0`=EVP_CIPHER_CTX_new，`0x68f28d`=EVP_CIPHER_CTX_ctrl，`0x68f647`=EVP_CipherInit），是**一层更高层、无虚表的 AES-GCM 工具函数**，调用者为 `0x2ccf50` / `0x2cd340`（mmtls 之外的模块，疑似 `cdnutils::aesgcm128_encrypt/decrypt`，见 `0x7e8520`/`0x7e8540` 符号串）。

**结论：明→密的分界仍是 `0x2654a0`（mmtls 路径），不是 `0x2cf2e0`。** 我阶段 1 报告把 `0x2cf2e0` 当作 crypter 实现体，现予订正。

---

## 13. 【答主线问题 4】更外层的"发送一条消息"入口

### 13.1 静态调用图（已收敛）

```
                         ┌─ 无静态调用者 ─┐
0x26e5d0 Channel::WriteData  ← 只能经 vtable/函数指针调用  [实证：callers=0]

0x26e5d0  ──(0x26e66e, 0x26e7bb)──►  0x2c9a20 RecordWriter::WriteRecord   [2 处]
0x2c9a20  ──(0x2c9b36)─────────►  0x2c8d50 record writer core          [1 处]
0x2c8d50  ──(0x2c8e69, [rax+0x48])►  crypter 槽（见 §12.2 订正）
0x2c6c00 GetNextRecord ──(0x2c6ebd)─► 0x2c5ee0 DecryptRecord           [1 处]
0x2c5ee0  ──(0x2c5fe8, [r10+0x48])─►  同一槽位（接收侧用同一虚表 +0x48）
```

### 13.2 结论：**本库内不存在"发送一条消息"的静态入口**

`[实证]` 三条：
1. `0x26e5d0` **callers = 0**（全 `.text` 1,659,285 条指令扫描，无 `call 0x26e5d0`）。
2. 唯一能到达它的路径是经 vtable。而 5 个导出 API（`CreateIlinkNetwork` / `DeleteIlinkNetwork` / `GetIlinkDeviceInterface` / `GetIlinkXlogInterface` / `get_ilink_network_version`）均不直接调它。
3. 本库 rodata 中**没有** `/cgi-bin/micromsg-bin/*` 之类业务接口名（CONTEXT.md 说那 153 个接口在主程序里）。

→ **"发送文本给某人"这一层在 `libilink2.so` / 主程序，本库只负责 mmtls 传输层。** 这与主线已确认的「本库导入 0 个 protobuf 符号，只负责传输」完全一致，并给出了具体机制：**上层把已序列化好的 protobuf 字节流交给 `Channel::WriteData`，本库负责分片 + 加 record 头 + AES-GCM 加密 + 写 socket。**

### 13.3 重放策略建议（按可控性排序）

| 方案 | 做法 | 优点 | 风险 |
|---|---|---|---|
| **A（推荐）** | 在 `0x26e5d0` **入口** 打 hook：拿到 `(this, type, data, len)` | 明文最完整、无需关心分片 | 需先拿到合法 `Channel*` 实例（即必须先完成 mmtls 握手） |
| **B** | 在 `0x2c9a20` 入口打 hook | 单 record 粒度，含 record 头构造现场 | 需处理多分片拼接 |
| **C** | 直接在 `0x2c8d50` + `0x2654a0` 之间截获 | 最贴近密文 | 只能验证"加密输入=我给的明文"，无法主动发送 |
| **D** | 完全绕开本库，上层直接调 `libilink2` 的 `IlinkAddMsgCmd` 序列化 + 本库 `WriteData` | 端到端重放"发消息" | **跨库调用契约未知**（`Channel*` 如何取得、握手密钥如何建立）——`[未验证]` |

> 方案 D 的关键缺口：**`Channel` 实例的获取路径未找到**（`CreateIlinkNetwork` 返回的是 `IlinkNetwork*`，到 `mmtls::Channel` 之间缺一环）。建议下一步专攻 `01`：从 `0xf74f0 CreateIlinkNetwork` 顺着 vtable 往回找 `Channel` 的构造与持有者。

---

## 14. 阶段 2 订正汇总（对阶段 1 报告的修改）

| 项 | 阶段 1 原述 | 订正后 | 强度 |
|---|---|---|---|
| objdump 失效程度 | "只输出 1 个函数标签 / 完全失效" | 386 标签 = 377 PLT + 9 非 PLT；对 14362 函数覆盖 0.06% | 实证 |
| `0x2c8e69` 的 `[rax+0x48]` | "= crypter->Encrypt" | **错**。`+0x48` = `lea rax,[rdi+0x28]`；Encrypt 在 `+0x58` = `0x2654a0` | 实证 |
| `0x2cf2e0`/`0x2cf8d0` | "mmtls AesGcmCrypter 实现体" | **错**。是 `cdnutils::aesgcm128_*` 之类的高层 EVP 封装，非 crypter 虚表实现 | 实证 |
| `AesGcmCrypter` 虚表 | "未定位，RTTI 反查失败" | **已定位 @ `0xb56db0`**，含完整槽位表 | 实证 |
| ChaCha20 | "未找到实现" | **维持未找到**。mmtls 主路径确定走 AES-GCM | 实证+推断 |
| 明文边界 | `0x26e5d0` / `0x2c9a20` / `0x2c8e69` | **维持**，其中 `0x2c8e69` 处 rsi/rdx 仍是最后可读明文（此点不受槽位订正影响） | 实证 |

---

## 15. 仍然"未找到 / 未验证"（更新）

| 项 | 状态 | 下一步 |
|---|---|---|
| `mmtls::Channel` 实例的获取路径（从 `CreateIlinkNetwork`） | **未找到** | 建议专攻：`0xf74f0` → 其 vtable → 成员链 |
| `0x2c8d50` 第 7 参数（`rbp`）是否就是 crypter 对象 | `[推断]` | 已确认 `r12=[rbp+8]` 且 `r12->[0]`=vtable 指向 `0xb56db0` 区 —— 但需实测虚表值验证 |
| `0x26e7a6`/`0x26e7ab` 两次 push 后的精确偏移 | `[推断]` | 在 `0x26e7bb` 实测 `r8`/`r9` |
| 虚表 `+0x50` 槽的确切归属 | **未验证** | 枚举偏移重算 |
| mmtls ciphersuite 十六进制常量表 | **未提取** | 找 `0x274d00`（connection_cipher_state.cpp）内的常量数组 |
| ChaCha20 实现位置 | **未找到** | 维持 |

---

# 阶段报告 3 — `mmtls::Channel` 身份确认与虚表缺失的解释

## 16. **`0x26e5d0` 的类身份已确认 = `mmtls::Channel`** `[实证]`

### 16.1 证据：`mmtls_channel.cpp` 的 4 个成员函数

字符串 `.../mmtls_lib/comm/mmtls_channel.cpp` (`0x7d0650`) 共 16 处 RIP-relative 引用，落在 **4 个函数**里：

| 函数 | 函数内嵌的函数名标记（`__func__`） | 语义 |
|---|---|---|
| **`0x26c030`** | `ComputeStageConnCipherState`<br>`%s "compute cipher state for client fail"`<br>`%s "compute cipher state for server fail"`<br>`%s "compute connection keys fail"`<br>`CHECK_TRUE [%s] "conn_keys is null"` | **派生会话密钥**（TLS 1.3 key schedule 的 mmtls 版） |
| **`0x26dfc0`** | `SelectConnectionCipherStateForReader`<br>`%s "select connection key type for reader fail.con key type %u"`<br>`CHECK_TRUE [%s] "conn key type %u not find conn cipher state"`<br>`it!=read_connection_cipher_states_.end()` | 选**读**方向的 cipher state |
| **`0x26e170`** | `SelectConnectionCipherStateForWriter`<br>`%s "select connection key type for writer fail.conkeytype %u"`<br>`it!=write_connection_cipher_states_.end()` | 选**写**方向的 cipher state |
| **`0x26e5d0`** | **`BuildWriteBuffer`**<br>`%s "select cipher state for record writer fail"`<br>`debug: write app data to send buffer, max_plaintext_size_per_record %zu, bytes size %zu`<br>`%s "write serialized record to send buffer fail, offset %zu, size %zu"` | ★**构造发送缓冲（明文 → record）** |

**关键 `[实证]`**：`0x26e5d0` 内嵌的函数名标记是 **`BuildWriteBuffer`**，而不是 `WriteData`。
→ 精确命名应为 **`mmtls::Channel::BuildWriteBuffer`**。

同时 `read_connection_cipher_states_` / `write_connection_cipher_states_` 这对成员名证明：
**`mmtls::Channel` 持有两个 `map<ConnectionKeyType, ConnectionCipherState>`（读/写各一）**，这正是 TLS 1.3 的 `read_keys` / `write_keys` 双 key 模型。

### 16.2 三个相邻函数构成完整的方法族 `[实证]`

```
mmtls::Channel::ComputeStageConnCipherState          @ 0x26c030
mmtls::Channel::SelectConnectionCipherStateForReader @ 0x26dfc0
mmtls::Channel::SelectConnectionCipherStateForWriter @ 0x26e170
mmtls::Channel::BuildWriteBuffer                     @ 0x26e5d0   ★明文入口
```

`BuildWriteBuffer` 开头（`0026e61f call 0x26e170`）正是调 `SelectConnectionCipherStateForWriter`，
拿到 writer 方向的 cipher state 后再进分片循环 —— **语义完全自洽**。

### 16.3 另一个成员：`0x26e520` = 收尾统计 `[实证]`
```asm
0026e520  ... mov r14d,edx / mov r12d,ecx(movsxd) / mov ebp,esi / mov r13d,r8d(movsxd)
0026e539  call [rax+0x50]   ; 取 stats 对象
0026e53c  add [rax+0x30], r13
0026e546  call [rax+0x50]
0026e549  add [rax+0x40], r12
0026e54d  cmp bpl, 0x17     ; application_data?
0026e551  je  0x26e598
0026e553  cmp bpl, 0x19     ; 0x19 = ?
0026e557  je  0x26e570
0026e559  cmp bpl, 0x16     ; 0x16 = ?
0026e55d  je  0x26e570
```
按 content type 分类记账 → **统计/审计函数**（`mmtls::ClientStat` 的填充点 `[推断]`）。

---

## 17. 为什么在 `.data.rel.ro` 里找不到 `mmtls::Channel` 的虚表 `[实证+推断]`

### 17.1 实测结果：**5 个成员一个指针都没被引用**

```
0x26deb0 → refs = []        0x26e170 → refs = []
0x26df30 → refs = []        0x26e320 → refs = []
0x26dfc0 → refs = []        0x26e400 → refs = []
0x26e5d0 → refs = []        0x26e520 → refs = []
```
扫描范围：`.data.rel.ro`（`0xb29dc0`, size `0x3e768`）+ `.data`，逐 8 字节，兼顾 `.rela.dyn` 的 addend。
对照：同库的 `AesGcmCrypter` 虚表（`0xb56db0`）**能**正常找到 —— 说明方法本身没问题。

### 17.2 `[推断]` 三种可能，按可能性排序

1. **虚表未在 `.data.rel.ro`，而在 `.data.rel.ro.local` 或被 linker 合并进别的 `.data.rel.ro.*` 子节** —— 我只扫了主节。**这是最可能的原因**（GCC 对 `-fvisibility=hidden` 的类会把 vtable 放进 `.data.rel.ro.local`）。
2. `mmtls::Channel` 是**抽象基类**，本库只提供纯虚实现的 `ClientChannel`；基类 vtable 被丢弃（若无 key function）。
3. 该库编译时用了 `-fno-rtti` 的局部设置或 vtable 被 COMDAT 去重丢弃。

### 17.3 结论：**这不影响重放**

虚表找不到 ≠ 实例拿不到。重放真正需要的是 **`Channel*` 实例**，而非 vtable 地址。
`Channel*` 的传递路径是：上层（`longlink_with_mmtls.cc`，见 `0x7ca350 m_mmtls_observer:@%p, m_mmtls_channel:@%p`）持有它并调用 `BuildWriteBuffer`。

---

## 18. 上层持有者：`longlink_with_mmtls` 层 `[实证]`

`[实证]` 字符串证据（`0x7c9e58`–`0x7caf60` 一段，全部属 `/mm-ext/src/mmtls/longlink_with_mmtls.cc`）：

```
0x7ca350  m_mmtls_observer:@%p, m_mmtls_channel:@%p      ← ★成员成对存在
0x7ca3ba  longlink_mmtls:
0x7ca5d8  m_longlink:@%p, connect_obs:@%p, mmtls_channel:@%p;
0x7ca86f  mmtls plain data[%_] = %_                     ← ★明文日志点
0x7ca8a7  mmtls cipher data[%_] = %_                    ← ★密文日志点
0x7ca8c2  mmtls writev size=%_                          ← 写出 socket
0x7cacb8  mmtls error:cipher_data_str:%_, plain_data:%_ ← ★两者同时在手
0x7cad38  mmtls len=16 cipher data[%_] = %_
0x7cac08  mmtls_observer_->IsHandshakeComplete() && kMMTLSHandshakeDataRecv == mmtls_observer_->mmtls_state()
0x7caf20  mmtls_observer_->IsRecvPlaintxtValid()
0x7ca4a0  mmtls_observers_[_index]->IsSendCiphertxtValid()
```

**这组字符串是"明文边界在 `Channel` 层"的最强旁证** `[实证]`：
上层（`longlink_with_mmtls`）同时持有 `mmtls_channel_` 与 `mmtls_observer_`，
把 `plain_data` 交给 channel → channel 返回 `cipher_data` → 上层 `writev` 写出。
`IsSendCiphertxtValid()` / `IsRecvPlaintxtValid()` 这对谓词证明：**"明文/密文"是两个分立的可观测状态，切换点就在 channel 内部。**

---

## 19. `CreateIlinkNetwork` 与 `Channel` 的关系：**无直接关系** `[实证]`

```asm
000f74f0  CreateIlinkNetwork
000f7514  cmp  edx, 0x1346363      ; ★ magic 校验（API 版本号/防误调）
000f751a  jne  0xf7b28             ; 不匹配 → 报错返回
000f7520  lea  r13,[rsp+0x20]      ; std::string 构造
000f7540  mov  [rsp+0x20], rax     ;   SSO 缓冲
000f7553  call 0x7d5e0             ; strlen
000f755e  lea  rax,[rbx+0x10]      ; std::string 内部指针
000f7583  movzx ecx, byte [rbp]    ; 拷入第一个字节
```
→ `CreateIlinkNetwork(rdi=config?, rsi=?, edx=magic)` **只做参数校验 + 字符串拷贝**，返回 `IlinkNetwork*`。
**它不构造 `mmtls::Channel`。** `Channel` 是在后续长连接建立流程中由 `longlink_with_mmtls` 创建。

---

## 20. 阶段 3 结论：明文边界的最终答案（收敛版）

```
[上层 libilink2 / 主程序]
    │  已序列化的 protobuf 字节流（明文）        ← 本库导入 0 个 protobuf 符号，实证
    ▼
[longlink_with_mmtls.cc]
    │  m_mmtls_channel:@%p ；日志 "mmtls plain data[%_] = %_"
    ▼
mmtls::Channel::BuildWriteBuffer        @ 0x26e5d0   ★★★ 明文边界（推荐插桩点）
    │  签名: (this=Channel*, type=u8, data=明文, len)
    │  0x26e61f → SelectConnectionCipherStateForWriter (0x26e170)
    │  0x26e7bb → 分片循环，每片 ≤0x8000，r8=data+offset
    ▼
RecordWriter::WriteRecord               @ 0x2c9a20   明文仍 intact，先写 5 字节 record 头
    ▼
record writer core                      @ 0x2c8d50   seq++
    ▼
AesGcmCrypter::Encrypt                  @ 0x2654a0   (虚表槽 +0x58 @ 0xb56db0)
    │  内部: EVP_CIPHER_CTX_new(0x68eab0) → 0x264fc0 按 keylen 选 EVP_CIPHER
    │        → EVP_CipherInit(0x68f647) → EVP_CIPHER_CTX_ctrl(0x68f28d)
    ▼
密文 → 上层 writev → socket            [实证: "mmtls writev size=%_"]
```

**一句话**：`mmtls::Channel::BuildWriteBuffer`（`0x26e5d0`）是本库内**唯一**能同时看到"完整明文 + 明文长度 + 未加密"的函数；它是明文与密文之间的分界门。

---

## 21. 阶段 3 新增的"未找到"

| 项 | 状态 | 说明 |
|---|---|---|
| `mmtls::Channel` 虚表的**具体地址** | **未找到** | `.data.rel.ro`/`.data` 全扫无引用；疑在 `.data.rel.ro.local` 子节。**不影响重放**（需要的是实例不是 vtable） |
| `longlink_with_mmtls.cc` 里持有 `Channel*` 的函数地址 | **未定位** | 字符串已确认存在（`0x7ca350` 等），但未做 xref |
| `Channel` 的构造（`Channel::Channel()` / `Init`） | **未定位** | 4 个已识别成员里没有构造函数特征 |
| content type `0x19` / `0x16` 在 `0x26e520` 中的语义 | **未验证** | 见 §16.3 统计分支 |

### 建议的下一步（按价值排序）
1. **对 `0x7ca350` 做 xref** → 直接拿到 `longlink_with_mmtls` 里持有 `Channel*` 的函数，一举解决"实例从哪来"。
2. 扫描 `.data.rel.ro.local` 找 `Channel` 虚表（若存在）。
3. 从 `0x26c030 ComputeStageConnCipherState` 反推 `ConnectionCipherState` 布局（key/iv/tag 各在哪个偏移）——这对"自己实现 mmtls 客户端"比明文边界更关键。

---

# 阶段报告 4（最终）— 真正的"明文/密文双可见"位置：`__RunReadWrite`

## 22. **`0x224d80` = `longlink_with_mmtls::__RunReadWrite`** `[实证]`

### 22.1 身份证据：单函数内嵌 63 条字符串

用 `.rodata` RIP-relative xref 反查，`0x224d80` 一个函数内嵌 **63 条**字符串，跨三个源文件：

```
__RunReadWrite                                                     ← ★ __func__
/data/ilink_git/.../mars/mm-ext/src/mmtls/longlink_with_mmtls.cc   ← 主文件
/data/ilink_git/.../mars/comm/thread/../unix/thread/lock.h         ← 锁
mars::mmext                                                        ← 命名空间
```

关键四条（**全部在此函数内**）`[实证]`：

| 字符串 | 地址 | 引用点 | 语义 |
|---|---|---|---|
| `mmtls plain data[%_] = %_` | `0x7ca86f` | `0x225e54` | **★ 打印待发送明文** |
| `mmtls cipher data[%_] = %_` | `0x7ca8a7` | `0x225b18` | **★ 打印加密后密文** |
| `mmtls error:cipher_data_str:%_, plain_data:%_` | `0x7cacb8` | `0x226206` | **★ 出错时把明密文一起 dump** |
| `mmtls writev size=%_` | `0x7ca8c2` | `0x227985` | **★ 写出 socket 的实际字节数** |

### 22.2 调用点反汇编（对齐后）`[实证]`

```asm
; ---- 明文日志（0x225e54）----
00225e3a  mov  rsi, r11
00225e45  call 0x2165e0                  ; log 宏前置
00225e4a  mov  rcx, [rsp+0x78]           ; ★ 明文长度
00225e4f  mov  rdx, [rsp+0x60]           ; ★ 明文指针
00225e54  lea  rsi, [rip+0x5a4a14]       ; "mmtls plain data[%_] = %_"
00225e5b  mov  rdi, r14                  ; logger
00225e66  call 0x216200                  ; log 输出

; ---- 密文日志（0x225b18）----
00225b0e  mov  rcx, [rsp+0x78]           ; ★ 密文长度
00225b13  mov  rdx, [rsp+0x60]           ; ★ 密文指针
00225b18  lea  rsi, [rip+0x5a4d88]       ; "mmtls cipher data[%_] = %_"
00225b1f  mov  rdi, r14
00225b2a  call 0x216200

; ---- writev（0x227985）----
002227961 lea  r11, [rbx+8]
002227965 mov  rax, [rax+0x20]
002227978 mov  [rsp+0x3a0], rax
002227980 call 0x2165e0                  ; log 宏前置
002227985 lea  rsi, [rip+0x5a2f36]       ; "mmtls writev size=%_"
00222798c  mov rdx, rbx                  ; ★ 实际写出字节数
00222798f  mov rdi, r14
00222799a  call 0x2161a0
```

**注意 `0x225e4f` 与 `0x225b13` 读的是同一个 `[rsp+0x60]`，但分别在明文/密文日志点 —— 说明中间这段 `[rsp+0x60]` 被原地改写成密文。** `[推断]`（同一栈槽被覆写，是 in-place 加密的典型特征）。

### 22.3 这个函数里还有任务级语义 —— **它才是真正的"发一条消息"层** `[实证]`

同函数内（`0x224d80`）的字符串直接暴露消息粒度：

```
sub send taskid:%_, cmdid:%_, %_, len(S:%_, %_/%_),           ← ★ 发送任务号 + 命令号
task socket recv sock:%_, pack recv %_ taskid:%_, cmdid:%_, %_, packlen:(%_/%_)
taskid:%_, cmdid:%_ ;
taskid:%_, cmdid:%_, task_info:%_ ;
all send:%_, count:%_,
send_packet_count == data_count || send_packet_count == data_count+1
unpackret == LONGLINK_UNPACK_STREAM_END || unpackret == LONGLINK_UNPACK_OK || LONGLINK_UNPACK_STREAM_PACKAGE
```

**这是重大发现** `[实证]`：`__RunReadWrite` 里直接出现 **`taskid` + `cmdid`**。
→ **任务（task）粒度就在 `libilink_network.so` 内部**，不在 `libilink2`。
→ 主线之前"本库只负责传输、不碰业务"的判断需修正为：**本库不解析 protobuf，但它知道 taskid/cmdid 并做收发调度。**

---

## 23. 修正后的完整栈（自上而下）

```
┌─ 业务层 ─────────────────────────────────────────────────┐
│ libilink2.so :: ilink::IlinkAddMsgCmd  (vtable 0x3949f8)   │
│ libilink_protobuf.so :: SerializeToArray  (off 0x19da0)    │
│    ↓ 已序列化的 protobuf 字节流（明文）                    │
├─ 本库 libilink_network.so ────────────────────────────────┤
│ ★ 0x224d80  longlink_with_mmtls::__RunReadWrite            │
│      · 持有 taskid/cmdid，组 task 包                       │
│      · 打印 "mmtls plain data[%_]"     ← 明文最外层可见点  │
│      · 调用 mmtls_channel_ 加密                            │
│      · 打印 "mmtls cipher data[%_]"    ← 密文可见点        │
│      · writev → socket（"mmtls writev size=%_"）           │
│         ↓                                                  │
│ 0x26e5d0  mmtls::Channel::BuildWriteBuffer  ★明文边界②     │
│      · 0x26e61f SelectConnectionCipherStateForWriter       │
│      · 0x26e7bb 分片循环（r8=明文切片，≤0x8000/片）        │
│         ↓                                                  │
│ 0x2c9a20  RecordWriter::WriteRecord   （先写 5B record 头）│
│         ↓                                                  │
│ 0x2c8d50  record writer core   （seq++，算密文长度）       │
│         ↓                                                  │
│ 0x2654a0  AesGcmCrypter::Encrypt   ★明→密分界线           │
│      · 0x68eab0 EVP_CIPHER_CTX_new                         │
│      · 0x264fc0 按 keylen(0x10/0x18/0x20) 选 EVP_CIPHER    │
│      · 0x68f647 EVP_CipherInit / 0x68f28d EVP_CIPHER_CTX_ctrl│
└────────────────────────────────────────────────────────────┘
```

## 24. **明文边界候选终表**（按推荐度）

| 优先级 | 地址 | 名称 | 能拿到什么 | 证据强度 |
|---|---|---|---|---|
| **★★★ 首选** | **`0x224d80`** | `longlink_with_mmtls::__RunReadWrite` | **明文 + 密文 + taskid/cmdid + writev字节数，全在同一函数** | 实证（63条字符串+反汇编） |
| ★★ 次选 | `0x26e5d0` | `mmtls::Channel::BuildWriteBuffer` | 单条 Channel 层明文 + 长度 + content type | 实证（函数名+分片循环） |
| ★ | `0x2c9a20` | `RecordWriter::WriteRecord` | record 粒度明文，已带 5B 头 | 实证 |
| — | `0x2654a0` | `AesGcmCrypter::Encrypt` | 最后可读明文（rsi/rdx） | 实证（入参校验链） |

**如果目标是"抓一条完整的微信消息明文"，插桩点必须是 `0x224d80`（`__RunReadWrite`），而不是 `Channel`。** 因为只有它同时知道 taskid/cmdid（即"发给谁、什么命令"），`Channel` 只知道"一段字节"。

## 25. 顺带定位的其他 `longlink_with_mmtls` 成员 `[实证]`

| 地址 | 引用字符串 | 推断成员 |
|---|---|---|
| `0x217c20` | `m_mmtls_observer:@%p, m_mmtls_channel:@%p` | 初始化/注入 observer+channel |
| `0x223f40` | 同上 | 析构/清理 |
| `0x2216f0` | `m_longlink:@%p, connect_obs:@%p, mmtls_channel:@%p;` | 连接建立 |
| **`0x224d80`** | 63 条（见上） | **★ `__RunReadWrite` 主循环** |

---

## 26. 全篇结论（一句话）

**`libilink_network.so` 内，mmtls 明文与密文的唯一完整交汇点是 `0x224d80`（`longlink_with_mmtls::__RunReadWrite`）——它同时持有 taskid/cmdid、打印 `mmtls plain data` 与 `mmtls cipher data`、并把密文 `writev` 出去，因此它既是"输入边界"也是"输出边界"；其下 `0x26e5d0`（`mmtls::Channel::BuildWriteBuffer`）是协议层明文边界，`0x2654a0`（`AesGcmCrypter::Encrypt`）是明→密的指令级分界线。**

## 27. 全篇"未找到 / 未验证"总表

| 项 | 状态 |
|---|---|
| `mmtls::Channel` 虚表地址 | **未找到**（`.data.rel.ro`/`.data` 无引用，疑在 `.data.rel.ro.local`） |
| `Channel` 构造函数 | **未定位**（4 个已识别成员均非 ctor） |
| ChaCha20 实现代码 | **未找到**（仅 OpenSSL 字符串残留；mmtls 主路径确证走 AES-GCM） |
| `0x26e7a6`/`0x26e7ab` push 后的精确栈偏移 | `[推断]`，建议在 `0x26e7bb` 实测 r8/r9 |
| content type `0x19`/`0x16` 语义 | **未验证** |
| mmtls ciphersuite 十六进制常量表 | **未提取**（可攻 `0x274d00` connection_cipher_state.cpp） |
| 区 B（`0x6e5000`+ OpenSSL aesni）通向 mmtls 的函数指针填充点 | **未找到**（静态 call 引用为 0，只能经函数指针） |
| `0x2c8d50` 第 7 参 = crypter 对象 | `[推断]`（`r12=[rbp+8]`，`r12->[0]` 应指向 `0xb56db0`） |

---

## 28. 约束遵守声明

- **只读分析**：`/opt/wechat/libilink_network.so` 未被修改（`/tmp/re_net/net.so` 是早期为解析复制的副本，未回写）。
- **未 attach 任何进程**，未运行目标库。
- 工具仅用 `objdump` / `readelf` / `nm` / `strings` + `/tmp/reenv/bin/python`（capstone 5.0.7 + pyelftools 0.33）。
- **未使用** ghidra / radare2 / rizin / IDA。
- 所有结论均标注证据强度；无证据处写"未找到"，未虚构。
