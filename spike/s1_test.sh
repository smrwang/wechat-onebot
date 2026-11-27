#!/bin/bash
exec bwrap \
  --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 --ro-bind /bin /bin \
  --ro-bind /etc /etc --ro-bind /home/smr/wxspike/root/opt /opt \
  --dev-bind /dev /dev --proc /proc \
  --tmpfs /run --tmpfs /tmp --tmpfs /var \
  --ro-bind /tmp/.X11-unix/X99 /tmp/.X11-unix/X99 \
  --bind /home/smr/wxspike/home3 /home/smr/wxspike/home3 \
  --unshare-pid --unshare-ipc --unshare-uts --unshare-cgroup \
  --die-with-parent \
  --setenv HOME /home/smr/wxspike/home3 \
  --setenv QT_QPA_PLATFORM xcb --setenv DISPLAY :99 \
  --setenv LD_LIBRARY_PATH /opt/apps/com.tencent.wechat/files \
  --chdir /opt/apps/com.tencent.wechat/files -- /opt/apps/com.tencent.wechat/files/wechat
