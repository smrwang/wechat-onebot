#!/bin/bash
# 用带 Hook 的方式重启微信，失败自动回滚。
#
# 用法：
#   ./restart_wechat.sh            # 正常启动（清空 Hook）
#   ./restart_wechat.sh --hook     # 带观察器启动
#
# 回滚保证：如果 Hook 导致微信 5 秒内没起来，自动不带 Hook 重启。
set -u
MODE="${1:-}"
HOOK_DIR="$(cd "$(dirname "$0")" && pwd)"
LOG=/tmp/wechat_start.log

stop_wechat() {
  pkill -x wechat 2>/dev/null
  for i in $(seq 1 20); do
    pgrep -x wechat >/dev/null 2>&1 || return 0
    sleep 0.5
  done
  pkill -9 -x wechat 2>/dev/null
  sleep 1
}

start_wechat() {
  local preload="${1:-}"
  cd /opt/wechat || exit 1
  if [ -n "$preload" ]; then
    setsid env \
      DISPLAY=:0 \
      WAYLAND_DISPLAY=wayland-0 \
      XAUTHORITY=/run/user/1000/.mutter-Xwaylandauth.TMK8Y3 \
      DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus \
      XDG_RUNTIME_DIR=/run/user/1000 \
      HOME=/home/smr \
      LD_PRELOAD="$preload" \
      WXOB_SENDHOOK=1 \
      WXOB_SENDHOOK_OUT=/tmp/wxsendhook/calls.log \
      WXPROBE_MARK=/tmp/wxprobe_loaded.txt \
      nohup /opt/wechat/wechat >"$LOG" 2>&1 </dev/null &
  else
    setsid env \
      DISPLAY=:0 \
      WAYLAND_DISPLAY=wayland-0 \
      XAUTHORITY=/run/user/1000/.mutter-Xwaylandauth.TMK8Y3 \
      DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus \
      XDG_RUNTIME_DIR=/run/user/1000 \
      HOME=/home/smr \
      nohup /opt/wechat/wechat >"$LOG" 2>&1 </dev/null &
  fi
}

wait_up() {
  for i in $(seq 1 24); do
    if pgrep -x wechat >/dev/null 2>&1; then
      local p=$(pgrep -x wechat|head -1)
      # 进程存在且没立刻退出
      sleep 2
      pgrep -x wechat >/dev/null 2>&1 && { echo "  ✓ 微信已启动 pid=$p"; return 0; }
    fi
    sleep 1
  done
  return 1
}

echo "== 停止微信 =="; stop_wechat; echo "  已停止"

if [ "$MODE" = "--hook" ]; then
  echo "== 带 Hook 启动 =="
  rm -f /tmp/wxprobe_loaded.txt
  start_wechat "$HOOK_DIR/sendhook3.so"
  if ! wait_up; then
    echo "  ✗ Hook 模式启动失败，回滚"
    stop_wechat; start_wechat ""; wait_up && echo "  ✓ 已回滚到正常模式"
    exit 1
  fi
  sleep 3
  if [ -f /tmp/wxprobe_loaded.txt ]; then
    echo "  ✓ Hook 已加载: $(cat /tmp/wxprobe_loaded.txt)"
  else
    echo "  ? 未见加载标记（constructor 可能未触发）"
  fi
else
  echo "== 正常启动 =="; start_wechat ""; wait_up || echo "  ✗ 启动失败"
fi
