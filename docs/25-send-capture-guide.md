# 25 · 发送抓包指南（5 分钟）

## 你要做的（只有 4 步）

```bash
# 1) 关掉微信（右上角退出，不是隐藏到托盘）
#    确认进程没了：
pgrep -x wechat || echo "已退出"

# 2) 带抓包器启动微信
cd ~/桌面/工作区/wechat-onebot/work/sendhook
mkdir -p /tmp/wxcap
LD_PRELOAD=$PWD/capture.so DISPLAY=:0 \
  XAUTHORITY=/run/user/1000/.mutter-Xwaylandauth.TMK8Y3 \
  DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus \
  XDG_RUNTIME_DIR=/run/user/1000 \
  setsid /opt/wechat/wechat >/dev/null 2>&1 &

# 3) 微信正常登录（如果要求扫码就扫），
#    给「文件传输助手」发一条内容唯一的消息，比如：
#        cap-test-20261128

# 4) 回来告诉我「发完了」，我接着分析
```

**不需要 sudo。不需要改任何系统配置。**

---

## 恢复原状

```bash
pkill -x wechat
# 正常启动即可（不带 LD_PRELOAD）
setsid env DISPLAY=:0 XAUTHORITY=/run/user/1000/.mutter-Xwaylandauth.TMK8Y3 \
  DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus \
  XDG_RUNTIME_DIR=/run/user/1000 /opt/wechat/wechat >/dev/null 2>&1 &
```

抓包器是纯用户态的 `.so`，加载失败不影响微信运行（`LD_PRELOAD` 只是"预加载"，
如果符号解析有问题微信照常启动）。

---

## 我会拿到什么

`/tmp/wxcap/*.bin` 里是微信**在 TLS 加密前**写出的用户态缓冲区。
格式：`[fd:u32][段数:u32][每段长度:u32]×N[载荷]×N`

其中一条应该包含你发的那条消息的明文，以及包着它的 MMojo 请求结构。

拿到之后我做：
1. 用唯一文本定位那条请求
2. 反推 protobuf 字段编号与类型
3. 构造自己的请求 → 直接调 `SendMMMojoWriteInfo` 发出去
4. 发送通道接通 → `send_private_msg` / `send_group_msg` 从 1404 变成真发

---

## 如果抓不到

三种可能，按可能性排序：

1. **微信走的是 `sendto` 而不是 `writev`** —— `capture.c` 里加一个 `sendto` 的包装即可（5 分钟）
2. **加密在更上层，写出的已经是密文** —— 那就要 hook mmtls 的加密入口，工作量大一档
3. **微信用了 `io_uring` 或 `splice`** —— 前者新版本才用，后者走管道不走 socket 缓冲区

无论哪种，`/tmp/wxcap` 里有没有文件、文件长什么样，都能告诉我下一步往哪走。

---

## 为什么现在不做

重启微信有概率要求重新扫码。你已经在睡觉，扫码只能等你醒。
所以我把它整理成上面 4 步，你什么时候有空什么时候做，5 分钟的事。
