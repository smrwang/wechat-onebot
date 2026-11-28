# work/re — 微信发送链路逆向（阶段 A 路线）

## 文档索引

| 文件 | 内容 | 可信度 |
|---|---|---|
| `FINAL-VERIFIED.md` | **主结论**：完整发送链、结构偏移、可行性判断 | 主线逐条反汇编复核 |
| `FINDINGS-PLAINTEXT.md` | 明文边界定位 + 函数边界解析方法 | 主线复核 + 子代理 |
| `FINDINGS-CORE.md` | 133 个 protobuf 消息类 + IlinkAddMsgCmd 字段 | 主线独立完成 |
| `DECISION.md` | 可行性判断（含已推翻的旧结论） | 综合 |
| `analysis-network.md` | mmtls 加密层深度分析（739 行） | 子代理，含偏移误差 |
| `analysis-protobuf.md` | protobuf 运行时身份 + 1613 个类型名 | 子代理，结论可靠 |
| `analysis-ilink2.md` | NetworkManager 虚表分析 | 子代理，偏移需订正 |
| `CONTEXT.md` | 任务共享上下文 | — |

## 一句话结论

**发送链路已完全闭环**，可复用微信自己的发送栈：
```
GetContextNoSTL()->vt[+0x98] → NetworkManagerImpl vt[+0x70]
  → IlinkNetwork vt[+0x28] → Channel::WriteData → mmtls 加密 → socket
```

## 工具与脚本

- `/tmp/reenv/bin/python` — venv，含 capstone 5.0.7 + pyelftools 0.33
- `watch_addmsg.py` — 监视进程内存中 IlinkAddMsgCmd 实例

## 重要方法学

1. **objdump 对本项目的库符号识别严重不足**
   - `libilink_network.so`: 386 标签 = 377 PLT + 9 其他，真实函数 14362 个
   - 正确方法：解析 `.eh_frame_hdr`（见 FINDINGS-PLAINTEXT.md）

2. **pyelftools 的 `section.data()` 对这些库有偏移错位**
   - 必须用 `sh_offset` 直接 seek+read

3. **"符号存在" ≠ "路径被使用"**
   - 本项目已三次踩坑（SendMMMojoWriteInfo / gquic_send / CoCgiSendRequest）
   - 唯一可靠的验证是**调用计数**

4. **必须核对来源进程**
   - 早期 hook 捕获到的 `[SEND]` 全来自 `wxplayer` 播放器，不是消息发送
