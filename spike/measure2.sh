#!/bin/bash
# measure2.sh <label> <sleep...> ; 按 exe 路径聚合，避免命令行自匹配
L="$1"; shift
for t in "$@"; do
  sleep "$t"
  RSS=0; PSS=0; N=0; NAMES=""
  for d in /proc/[0-9]*; do
    p=${d#/proc/}
    exe=$(readlink "$d/exe" 2>/dev/null) || continue
    case "$exe" in
      *com.tencent.wechat/files/*) ;;
      *) continue ;;
    esac
    r=$(awk '/^VmRSS/{print $2}' "$d/status" 2>/dev/null)
    s=$(awk '/^Pss:/{print $2}' "$d/smaps_rollup" 2>/dev/null)
    [ -n "$r" ] && RSS=$((RSS+r))
    [ -n "$s" ] && PSS=$((PSS+s))
    N=$((N+1))
  done
  printf "%-12s after=%2ss procs=%2d rss=%4dMB pss=%4dMB\n" "$L" "$t" "$N" "$((RSS/1024))" "$((PSS/1024))"
done
