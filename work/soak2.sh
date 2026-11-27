#!/bin/bash
# 隔夜长跑监控：每 3 分钟采样一次，记录容器 + API 健康
OUT=/tmp/soak2.log
: > $OUT
T="Authorization: Bearer $(grep WXOB_TOKEN ~/桌面/工作区/wechat-onebot/docker/.env|cut -d= -f2)"
while true; do
  TS=$(date +%H:%M:%S)
  ST=$(sg docker -c "docker inspect --format '{{.State.Health.Status}}' wechat-onebot" 2>/dev/null)
  MEM=$(sg docker -c "docker stats wechat-onebot --no-stream --format '{{.MemUsage}}'" 2>/dev/null|cut -d'/' -f1|tr -d ' ')
  RESP=$(curl -s -m 5 -H "$T" 127.0.0.1:5701/wechat_get_client_status 2>/dev/null)
  if [ -z "$RESP" ]; then
    echo "$TS health=$ST mem=$MEM API_TIMEOUT" >> $OUT
  else
    echo "$RESP" | python3 -c "
import json,sys,datetime
try:
    d=json.load(sys.stdin)['data']['data']; s=d['scan_stats']
    print(f\"$TS health=$ST mem=$MEM agent={d['agent_rss_mb']}MB scans={s['scans']} msgs={s['messages']} unattr={s['unattributed']} run={d['running']} login={d['logged_in']}\")
except Exception as e: print(f'$TS PARSE_ERR {e}')
" >> $OUT
  fi
  sleep 180
done
