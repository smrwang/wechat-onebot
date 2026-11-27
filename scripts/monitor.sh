#!/bin/bash
# 资源监控：读 cgroup v2 + 进程树，输出一行 CSV（便于 72h 采样落盘）
# 用法: monitor.sh [容器ID或cgroup路径] [间隔秒] [次数]
set -u
CID="${1:-}"
INTERVAL="${2:-60}"
COUNT="${3:-0}"

cg_path() {
  if [ -n "$CID" ] && [ -f "/sys/fs/cgroup/system.slice/docker-$CID.scope/memory.current" ]; then
    echo "/sys/fs/cgroup/system.slice/docker-$CID.scope"; return
  fi
  if [ -n "$CID" ] && [ -d "/sys/fs/cgroup/docker/$CID" ]; then
    echo "/sys/fs/cgroup/docker/$CID"; return
  fi
  # 退化：用当前进程所在 cgroup
  awk -F: '$1=="0"{print "/sys/fs/cgroup"$3}' /proc/self/cgroup
}

CG=$(cg_path)
echo "ts,cg_mem_current_mb,cg_mem_peak_mb,cg_oom_kills,cg_cpu_usec,wx_rss_mb,wx_pss_mb,procs"
i=0
while :; do
  ts=$(date +%s)
  cur=$(awk '{printf "%.1f", $1/1048576}' "$CG/memory.current" 2>/dev/null || echo 0)
  peak=$(awk '{printf "%.1f", $1/1048576}' "$CG/memory.peak" 2>/dev/null || echo 0)
  oom=$(awk '/^oom_kill /{print $2}' "$CG/memory.events" 2>/dev/null || echo 0)
  cpu=$(awk '{print $1}' "$CG/cpu.stat" 2>/dev/null | head -1)
  cpu=$(awk '/^usage_usec/{print $2}' "$CG/cpu.stat" 2>/dev/null || echo 0)
  rss=0; pss=0; n=0
  for d in /proc/[0-9]*; do
    exe=$(readlink "$d/exe" 2>/dev/null) || continue
    case "$exe" in *com.tencent.wechat*|*/opt/wechat/*) ;;
                  *) continue ;;
    esac
    r=$(awk '/^VmRSS/{print $2}' "$d/status" 2>/dev/null); p=$(awk '/^Pss:/{print $2}' "$d/smaps_rollup" 2>/dev/null)
    [ -n "$r" ] && rss=$((rss+r)); [ -n "$p" ] && pss=$((pss+p)); n=$((n+1))
  done
  printf "%s,%s,%s,%s,%s,%d,%d,%d\n" "$ts" "$cur" "$peak" "$oom" "$cpu" "$((rss/1024))" "$((pss/1024))" "$n"
  i=$((i+1))
  [ "$COUNT" -gt 0 ] && [ "$i" -ge "$COUNT" ] && break
  sleep "$INTERVAL"
done
