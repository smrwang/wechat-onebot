# 消息解码：从乱码到可读（本轮核心修复）

> 这份文档记录 2026-11-28 这一轮实测暴露并修复的解码缺陷。
> 所有结论都有**同一批真实数据**的前后对比作证据，不是推测。

## 1. 问题的发现

隔夜验收时，`get_friend_msg_history` 返回 14 条消息，其中 **7 条是二进制乱码**：

```
"(�/�`�\x03�\x0f\x00v�I,�'����\x7f'G�a\x1dmۛ��$�IJ!_\uef53�i\x00"
```

只有 `测试`、`test-1` 两条是正常中文。而群消息更糟——全部乱码。

## 2. 根因一：message_content 是 Zstd 压缩的

### 怎么定位的

写了个探针打印每条消息记录的原始列值：

```
ct=1795806789 len(mc)=6     CT15=0 CT16=4 head=e6b58be8af95   ← "测试" UTF-8
ct=1795807364 len(mc)=6     CT15=0 CT16=4 head=746573742d31   ← "test-1"
ct=1795801970 len(mc)=1677  CT15=4 CT16=0 head=28b52ffd60...  ← Zstd 魔数
```

规律非常清晰：

| 列 | 含义 | 值 | 说明 |
|---|---|---|---|
| `[15]` | `WCDB_CT_message_content` | `0` | 明文 |
| `[15]` | 同上 | `4` | **Zstd 压缩** |
| `[16]` | `WCDB_CT_source` | `4` | 偶见于部分记录 |

`28 b5 2f fd` 是 Zstd 帧魔数（小端 `0x28B52FFD`）。

### 验证

把载荷 dump 出来用系统 `zstd` 解：

```bash
$ zstd -d -c /tmp/z2.bin | head -c 200
<msg><appmsg appid="" sdkver="0"><title>"示例用户戊" 拍了拍 "lhc"</title>...
```

确认无误。

### 实现（`internal/wechat/zstd.go`）

项目原则是「零外部 Go 依赖」，但离线环境拉不到 `klauspost/compress`，
所以用 **cgo 绑定系统 libzstd** —— 这是全项目**唯一**的 cgo 例外，
且只依赖 debian/ubuntu 必装的 `libzstd1`。

几个踩过的坑：

1. **没有 `zstd.h`**：不装 `libzstd-dev` 就没有头文件。
   → 手写四个函数的 `extern` 声明，只用稳定 ABI：
   `ZSTD_decompress` / `ZSTD_isError` / `ZSTD_getErrorName` /
   `ZSTD_getFrameContentSize`。
2. **没有 `libzstd.so`**：系统只有 `libzstd.so.1`。
   → 链接写成 `-l:libzstd.so.1`（冒号语法直指具体文件名）。
3. **无 cgo 构建**：`zstd_nocgo.go` 提供桩，`IsZstd` 仍可用，
   只用于 `CGO_ENABLED=0` 的交叉编译冒烟测试。

Docker 相应改成 `CGO_ENABLED=1` + 装 `libzstd1`。
**如果哪天有人把镜像改回 `CGO_ENABLED=0`，群消息会立刻全变空文本。**

## 3. 根因二：消息类型是 64 位打包值

### 现象

某些记录的 `local_type` 是 `266287972401`，不是任何已知消息类型。

### 解开

```
266287972401 = 0x3E_0000_0031
               高32位 = 0x3E = 62   （拍一拍子类型）
               低32位 = 0x31 = 49   （appmsg 主类型）
```

微信把 appmsg 子类型打包进高 32 位。之前整个当 `Type` 用，
`case MsgApp:` 分支永远进不去，所以拍一拍全走了 `unknown` 兜底。

### 修复

```go
rawType := toI64(v[2])
mainType := rawType & 0xFFFFFFFF
subType  := rawType >> 32
msg := Message{Type: MsgType(mainType), SubType: int(subType), ...}
```

拆分后 `Type=49 SubType=62`，与官方 `MsgType` 语义对齐。

## 4. 根因三：群消息归属

### 三层判据（按强度排序）

1. **`<chatusername>`（最强）** — appmsg 载荷自报所属会话：
   ```xml
   <patinfo><chatusername>49401336461@chatroom</chatusername></patinfo>
   ```
   这是消息自己说的，比任何推断都准。

2. **正文前缀 `wxid_xxx:\n`** — 群里别人发的消息独有形态：
   ```
   wxid_sample_user0002:\n<msg><emoji fromusername="wxid_sample_user0002" ...
   ```
   私聊不会出现。

3. **会话表唯一性** — 只在以上都失败时兜底。

### 发送者

- 有前缀 → 前缀里的 wxid
- 是 appmsg → `<patinfo><fromusername>`
- 最后统一用联系人表换成昵称

### ⚠️ 顺序陷阱（踩过，必须记住）

前缀剥离**必须在归属之后**：

```
错误顺序：剥离前缀 → 归因（IsGroupTalker 拿不到 Talker，整条链失效）
正确顺序：归因 → 剥离前缀 → 回填昵称
```

第一版就栽在这，表现为「群消息能归对了，但发送者永远是群号」。

## 5. 根因四：公众号推送是 XML 不是文本

`filehelper` 里的腾讯新闻推送，`type=1`（看起来是纯文本），
但内容是一坨 17KB 的 `<mmreader>` XML。

修复：`Normalize` 开头先检测 `<mmreader>`，解析成「[来源]标题」。
顺手给 `extractTag` 加了 CDATA 剥离（`<![CDATA[腾讯新闻]]>` 是标配写法）。

## 6. 前后对比（同一批数据）

### 群消息 `49401336461@chatroom`

| | 修复前 | 修复后 |
|---|---|---|
| 内容 | `<msg><appmsg appid="" sdkver="0"><title>"示例用户戊"...`（原始 XML） | `"示例用户戊" 拍了拍 "lhc"` |
| 发送者 | `1174900261457983467`（群号） | `示例用户戊` |
| 表情消息 | `wxid_sample_user0002:\n<msg><emoji fromusername...` | `[表情]` |

### 私聊 / 系统会话

| | 修复前 | 修复后 |
|---|---|---|
| filehelper 推送 | `<?xml version="1.0"?>\n<mmreader>...`（17KB） | `[腾讯新闻]妻子出轨后意外怀孕...` |
| 乱码消息 | `"(�/�`�\x03�\x0f\x00v�I,...` | 正常中文 |

### 统计

| 指标 | 修复前 | 修复后 |
|---|---|---|
| `unattributed` | 4~5 | **0** |
| 可读消息 | 7/14 | **32/32** |
| API 回归 | 16/17 | **19/19** |

## 7. 另一个发现：系统会话不受时间下限约束

换号后 `filehelper` 的腾讯新闻推送保留了**换号前**的时间戳，
被 `create_time < floor_time` 规则判成「别的账号的消息」，4~5 条被藏起来。

系统会话（`filehelper` / `weixin` / `newsapp` / `medianote`）不随账号迁移，
时间下限对它们不成立 —— 明确豁免。

## 8. 回归测试

新增 8 个测试全部锁定上述行为，其中最关键的一个：

```go
// 用 520 字节真实微信载荷（拍一拍，CT=4）验证解压
func TestZstdRoundTrip(t *testing.T) {
    // 520 → 1156 字节，且必须含 chatusername
}
```

这个测试用的是从真实内存 dump 出来的字节，不是构造数据 ——
如果解压逻辑退化，它会立刻失败。

## 9. 仍未解决的（如实记录）

- **跨页截断的记录解不开**：内存页边界切断的 Zstd 帧（实测 2 条）
  无法解压。当前策略是置空内容保留元数据，不推假数据。
- **历史深度受限于内存**：只有渲染过的消息页在内存里，
  未渲染的历史拿不到（`coverage` 字段已如实说明）。
- **群成员名单是「见过的成员」**，不是完整名单 ——
  member 表不在内存页里，只能从消息发送者前缀反推。
