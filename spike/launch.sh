#!/bin/bash
# launch.sh <label> <qpa> ; 记录 pid 到 $HOME/wxspike/<label>.pid
L="$1"; QPA="${2:-xcb}"
cd $HOME/wxspike/root/opt/apps/com.tencent.wechat/files || exit 1
setsid env HOME=$HOME/wxspike/home QT_QPA_PLATFORM="$QPA" ./wechat > $HOME/wxspike/"$L".log 2>&1 < /dev/null &
echo $! > $HOME/wxspike/"$L".pid
sleep 1
echo "launched label=$L qpa=$QPA pid=$(cat $HOME/wxspike/$L.pid)"
