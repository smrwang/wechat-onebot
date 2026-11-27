#!/bin/bash
# launch.sh <label> <qpa> ; 记录 pid 到 /home/smr/wxspike/<label>.pid
L="$1"; QPA="${2:-xcb}"
cd /home/smr/wxspike/root/opt/apps/com.tencent.wechat/files || exit 1
setsid env HOME=/home/smr/wxspike/home QT_QPA_PLATFORM="$QPA" ./wechat > /home/smr/wxspike/"$L".log 2>&1 < /dev/null &
echo $! > /home/smr/wxspike/"$L".pid
sleep 1
echo "launched label=$L qpa=$QPA pid=$(cat /home/smr/wxspike/$L.pid)"
