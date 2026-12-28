#!/bin/bash
set -euo pipefail
umask 077
cg=/sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup)
watch_resources() {
 while kill -0 "$1" 2>/dev/null; do
  free=$(df -B1 --output=avail "$D" | tail -1)
  printf '%s %s %s %s %s\n' "$(date +%s)" "$free" "$(cat "$cg/memory.current")" "$(awk 'NR==1{print $2}' "$cg/cpu.stat")" "$(du -sB1 "$dir" 2>/dev/null | cut -f1)" >>"$dir/$2-series"
  if ((free<21474836480)); then kill -TERM "$1"; echo disk-floor > "$dir/$2-failure"; return 1; fi
  sleep 10
 done
}
finish() {
  rc=$?
  if [[ -n ${watchpid:-} ]]; then kill "$watchpid" 2>/dev/null || true; fi
  { date -u; head -3 "$cg/cpu.stat"; echo "peak $(cat "$cg/memory.peak")"; cat "$cg/memory.events"; du -sb "$dir"; df -B1 "$dir"; } > "$dir/$label-resources"
  echo "$rc" > "$dir/$label-exit"
}
