# 逆向任务共享上下文

## 目标
打通 Linux 微信 4.1.1.7 的真实消息发送，为 OneBot v11 适配器提供 SendPrivate/SendGroup 实现。
当前所有发送 API 返回 1404（无能力）。

## 已确认事实（不要重复验证）
1. 网络 I/O 走 sendmsg/writev 到 TLS socket，writev 实测为 0 次调用
2. 加密在用户态完成，mmtls 静态链接进二进制，无独立 libssl/libcrypto
3. 主程序 `wechat` 对 SendMMMojoWriteInfo 有 2 处 PLT 引用但从不调用
4. gquic_send 定义在 libandromeda.so（148 导出），主程序 PLT 引用 0 处
5. 已提取 153 个 /cgi-bin/micromsg-bin/* 接口，含 newsendmsg/sendappmsg/sendemoji/sendpat
6. CoCgiSendRequest 只是字符串（日志名），不在符号表

## 关键新发现（本次分析基础）
`libilink_protobuf.so` 导出 536 个符号，包含 **完整 protobuf 实现**：
- MessageLite::ParseFromArray(const void*, int)
- MessageLite::SerializePartialToArray(void*, int)
- MessageLite::SerializeAsString()
- 42 个 Descriptor/Reflection/Field 相关符号
即：可以解码 protobuf 消息为结构化数据。

## 文件位置
- /opt/wechat/wechat              主程序
- /opt/wechat/libilink2.so        1MB，13 导出（网络管理器工厂）
- /opt/wechat/libilink_network.so 9MB，5 导出（最大，最可能含 mmtls）
- /opt/wechat/libilink_protobuf.so 536 导出
- /opt/wechat/libmmmojo.so        1MB，24 导出（IPC）
- /opt/wechat/libandromeda.so     148 导出（QUIC）
- 符号表已导出到 ./static/

## 工具
- objdump / readelf / nm（系统自带）
- /tmp/reenv/bin/python（含 capstone 5.0.7 + pyelftools 0.33）
- **没有** ghidra/radare2/rizin，不要假设可用

## 硬约束
- **纯静态分析**：不 attach 进程、不修改二进制、不运行 hook
- 不改 /opt/wechat 下任何文件（只读）
- 结论必须有反汇编/符号/字符串证据，不猜测
- 无法确认的写"未验证"，不要编造
