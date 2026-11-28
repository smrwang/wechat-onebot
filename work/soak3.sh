#!/bin/bash
# 本轮修复后的稳定性复测：每 120s 采样一次
LOG=/tmp/soak3.log
: > "$LOG"
T="Authorization: Bearer $(grep WXOB_TOKEN docker/.env|cut -d= -f2)"
for i in $(seq 1 60); do
  st=$(sg docker -c "docker inspect wechat-onebot --format '{{.State.Health.Status}}'" 2>/dev/null)
  js=$(curl -s -m 5 -H "$T" 127.0.0.1:5701/wechat_get_client_status 2>/dev/null)
  row=$(echo "$js" | python3 -c "
import json,sys
try:
    d=json.load(sys.stdin)['data']['data']; s=d['scan_stats']
    print(f\"msgs={s['messages']} sess={s['sessions']} unattr={s['unattributed']} scans={s['scans']} agent={d['agent_memory_mb']}\")
except Exception: print('api=FAIL')" 2>/dev/null)
  echo "$(date +%H:%M:%S) health=$st $row" >> "$LOG"
  sleep 120
done
