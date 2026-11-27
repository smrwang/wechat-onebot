#!/bin/bash
# 长跑监控：每分钟记录一次 RSS / 扫描次数 / 错误
OUT=/tmp/soak.log
: > $OUT
END=$(( $(date +%s) + ${1:-14400} ))   # 默认 4 小时
T="Authorization: Bearer t"
while [ $(date +%s) -lt $END ]; do
  PID=$(pgrep -x wxob | head -1)
  if [ -z "$PID" ]; then
    echo "$(date +%H:%M:%S) DEAD 进程消失" >> $OUT
    sleep 60; continue
  fi
  RSS=$(awk '/VmRSS/{print $2}' /proc/$PID/status 2>/dev/null)
  RESP=$(curl -s -m 5 -H "$T" 127.0.0.1:5799/wechat_get_client_status 2>/dev/null)
  if [ -z "$RESP" ]; then
    echo "$(date +%H:%M:%S) rss=${RSS}kB API_TIMEOUT" >> $OUT
  else
    echo "$RESP" | python3 -c "
import json,sys,datetime
try:
    d=json.load(sys.stdin)['data']['data']
    s=d['scan_stats']
    print(f\"{datetime.datetime.now():%H:%M:%S} rss=${RSS}kB agent={d['agent_rss_mb']}MB scans={s['scans']} msgs={s['messages']} unattr={s['unattributed']} running={d['running']} logged={d['logged_in']}\")
except Exception as e:
    print(f'PARSE_ERR {e}')
" >> $OUT
  fi
  sleep 60
done
echo "$(date +%H:%M:%S) 监控结束" >> $OUT
