#!/bin/sh
# 容器入口。
#
# 架构前提：微信跑在宿主上，容器只是旁路读取 /proc/<pid>/mem。
#
# 为什么容器以 root 启动却在最后降权：
#   Docker 的 --cap-add 只在 uid=0 时进入有效集；
#   非 root 用户（USER 10001）跑起来 CapEff 恒为 0，
#   读别的 uid 的 /proc/<pid>/mem 直接被 Yama 拒绝。
#   所以：root 启动 → 用 setpriv 把 CAP_SYS_PTRACE 提为 ambient →
#   降权到目标 uid。这样进程仍是非 root，但持有那一个能力。
set -eu

log() { printf '[entrypoint] %s\n' "$*"; }

if [ -z "${WXOB_TOKEN:-}" ]; then
  log "FATAL: WXOB_TOKEN 未设置（安全基线：access_token 必填）"
  exit 78
fi

TARGET_UID="${WXOB_RUN_UID:-1000}"
TARGET_GID="${WXOB_RUN_GID:-1000}"

if [ ! -r "/proc/${WXOB_WX_PID:-1}/mem" ] && [ "${WXOB_WX_PID:-}" ]; then
  log "WARN: 读不到 /proc/${WXOB_WX_PID}/mem"
  log "      需要 --pid=host + SYS_PTRACE，且容器 uid 与微信 uid 一致"
fi

log "以 uid=${TARGET_UID} 运行（保留 CAP_SYS_PTRACE）"
exec setpriv \
  --reuid="${TARGET_UID}" --regid="${TARGET_GID}" --clear-groups \
  --inh-caps=+sys_ptrace --ambient-caps=+sys_ptrace \
  --bounding-set=+sys_ptrace \
  /usr/local/bin/wechat-onebot
