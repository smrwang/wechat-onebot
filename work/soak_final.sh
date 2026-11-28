#!/bin/bash
# 最终稳定性测试：每 60s 采样，跑 2 小时
LOG=/tmp/soak_final.log
: > "$LOG"
T="Authorization: Bearer $(grep WXOB_TOKEN docker/.env|cut -d= -f2)"
BAD=0
for i in $(seq 1 120); do
  st=$(sg docker -c "docker inspect wechat-onebot --format '{{.State.Health.Status}}'" 2>/dev/null)
  rss=$(sg docker -c "docker inspect wechat-onebot --format '{{.State.Health.FailingStreak}}'" 2>/dev/null)
  js=$(curl -s -m 5 -H "$T" 127.0.0.1:5701/wechat_get_client_status 2>/dev/null)
  row=$(echo "$js" | python3 -c "
import json,sys
try:
    d=json.load(sys.stdin)['data']['data']; s=d['scan_stats']
    print(f\"msgs={s['messages']} contacts={s['contacts']} unattr={s['unattributed']} scans={s['scans']} rss={d['agent_rss_mb']}MB\")
except Exception: print('API_FAIL')" 2>/dev/null)
  echo "$(date +%H:%M:%S) health=$st fails=$rss $row" >> "$LOG"
  if [ "$st" != "healthy" ] || echo "$row" | grep -q "API_FAIL\|unattr=[1-9]"; then BAD=$((BAD+1)); fi
  sleep 60
done
echo "异常采样: $BAD / 120" >> "$LOG"
