#!/bin/bash
# 模拟容器：隐藏 dbus socket + 空 /run + 隔离 pid，只暴露 X11 与程序目录
exec bwrap \
  --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 --ro-bind /bin /bin \
  --ro-bind /etc /etc --ro-bind /home/smr/wxspike/root/opt /opt --dev-bind /dev /dev --proc /proc \
  --tmpfs /run --tmpfs /tmp --tmpfs /var \
  --bind /home/smr/wxspike/home2 /home/smr/wxspike/home2 \
  --bind /tmp/.X11-unix /tmp/.X11-unix \
  --unshare-pid --unshare-ipc --unshare-uts --unshare-cgroup \
  --die-with-parent --setenv HOME /home/smr/wxspike/home2 \
  --setenv QT_QPA_PLATFORM xcb --setenv DISPLAY :0 --setenv XAUTHORITY /run/user/1000/xauth --ro-bind /run/user/1000/.mutter-Xwaylandauth.CD6GY3 /run/user/1000/xauth --ro-bind /run/user/1000/bus /run/user/1000/bus --ro-bind /run/dbus /run/dbus \
  --setenv LD_LIBRARY_PATH /opt/apps/com.tencent.wechat/files \
  --chdir /opt/apps/com.tencent.wechat/files -- /opt/apps/com.tencent.wechat/files/wechat
