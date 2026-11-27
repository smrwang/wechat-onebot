#!/bin/sh
# 容器入口。
#
# 架构前提：微信**跑在宿主上**，容器只是旁路读取 /proc/<pid>/mem。
# 因此这里不做 X 服务器、不起微信，只做三件事：
#   1. 校验必需环境变量
#   2. 等微信进程可用（可选，WXOB_WAIT_WECHAT=1 时）
#   3. exec 适配器（exec 让 PID 1 就是它，信号直达）
set -eu

log() { printf '[entrypoint] %s\n' "$*"; }

if [ -z "${WXOB_TOKEN:-}" ]; then
  log "FATAL: WXOB_TOKEN 未设置（安全基线：access_token 必填）"
  exit 78
fi

# 共享 /proc 是硬前提：拿不到微信的 /proc 就等于拿不到数据。
# 这里只做提示，不阻塞（宿主上微信可能还没启动，适配器会重试并如实报 1403）。
if [ ! -d /host/proc ] && [ ! -r "/proc/${WXOB_WX_PID:-1}/mem" ]; then
  log "WARN: 看不到微信的 /proc/<pid>/mem"
  log "      需要：--pid=host + cap_add SYS_PTRACE，或让容器与微信共享 PID 命名空间"
  log "      适配器会持续重试，状态如实反映为未就绪"
fi

if [ -n "${WXOB_WX_PID:-}" ]; then
  log "目标微信进程 pid=${WXOB_WX_PID}"
  if [ ! -d "/proc/${WXOB_WX_PID}" ]; then
    log "WARN: /proc/${WXOB_WX_PID} 不存在（pid 变了？用 WXOB_WX_PID 重新指定）"
  fi
else
  log "未指定 WXOB_WX_PID，适配器将自动探测微信进程"
fi

log "启动 wechat-onebot（http=${WXOB_HTTP}）"
exec /usr/local/bin/wechat-onebot
