#!/bin/bash
# 带 LD_PRELOAD 探针的无头启动（bwrap 等价隔离面 + 真 Xvfb）
# 用法: s1_probe.sh <wxp.so 绝对路径> <输出目录>
set -eu
SO="${1:?需要 wxp.so 路径}"
OUT="${2:?需要输出目录}"
mkdir -p "$OUT"
exec bwrap \
  --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 --ro-bind /bin /bin \
  --ro-bind /etc /etc --ro-bind /home/smr/wxspike/root/opt /opt \
  --ro-bind "$(dirname "$SO")" /hook \
  --dev-bind /dev /dev --proc /proc \
  --tmpfs /run --tmpfs /tmp --tmpfs /var \
  --ro-bind /tmp/.X11-unix/X99 /tmp/.X11-unix/X99 \
  --bind "$OUT" "$OUT" \
  --bind /home/smr/wxspike/home3 /home/smr/wxspike/home3 \
  --unshare-pid --unshare-ipc --unshare-uts --unshare-cgroup \
  --die-with-parent \
  --setenv HOME /home/smr/wxspike/home3 \
  --setenv QT_QPA_PLATFORM xcb --setenv DISPLAY :99 \
  --setenv LD_LIBRARY_PATH /opt/apps/com.tencent.wechat/files \
  --setenv LD_PRELOAD /hook/$(basename "$SO") \
  --setenv WXHOOK_PROBE_OUT "$OUT/hook-probe.log" \
  --chdir /opt/apps/com.tencent.wechat/files -- /opt/apps/com.tencent.wechat/files/wechat
