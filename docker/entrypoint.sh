#!/bin/sh
# 容器入口：Xvfb → 微信 → 适配器（顺序固定；任一退出则整体退出，由 compose restart 策略兜底）
set -eu

log() { printf '[entrypoint] %s\n' "$*"; }

if [ -z "${WXOB_TOKEN:-}" ]; then
  log "FATAL: WXOB_TOKEN 未设置（安全基线：access_token 必填）"
  exit 78
fi

# 1) 最小 X 服务器（关 GLX/Composite：实测 64MB → 14MB）
log "starting Xvfb :99"
Xvfb :99 -screen 0 800x600x24 -nolisten tcp -extension GLX -extension Composite &
XVFB_PID=$!
sleep 1

# 2) 微信（如果镜像里带了本体）
if [ -x /opt/wechat/wechat ]; then
  log "starting wechat"
  ( cd /opt/wechat && ./wechat ) &
  WX_PID=$!
else
  log "WARN: /opt/wechat/wechat 不存在（未打入微信本体）→ 只启动适配器，状态为 degraded"
  WX_PID=0
fi

# 3) 适配器
log "starting wechat-onebot"
/usr/local/bin/wechat-onebot &
OB_PID=$!

term() {
  log "收到终止信号，优雅退出"
  kill -TERM "$OB_PID" 2>/dev/null || true
  [ "$WX_PID" != "0" ] && kill -TERM "$WX_PID" 2>/dev/null || true
  kill -TERM "$XVFB_PID" 2>/dev/null || true
  wait || true
  exit 0
}
trap term INT TERM

# 任一子进程退出即整体退出（避免"适配器活着但微信死了"的假健康）
wait -n "$XVFB_PID" ${WX_PID:+"$WX_PID"} "$OB_PID" 2>/dev/null || wait "$OB_PID" || true
log "子进程退出，容器结束"
