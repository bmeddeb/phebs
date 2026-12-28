#!/bin/bash
D=$(dirname "$0")
cd "$D"
source "$D/watch.sh"
label=worker
dir="$D/$1"
trap finish EXIT
export PHEBS127_WORKER="$dir" PATH="$D/bin:/usr/bin:/bin" HOME="$dir/home" TMPDIR="$dir/tmp" GOMAXPROCS=3 GOMEMLIMIT=2GiB
mkdir "$HOME" "$TMPDIR"
ulimit -n 65536
watch_resources "$$" worker &
watchpid=$!
for i in {1..5}; do
 rc=0
 "$D/bin/p6.test" -test.v -test.run='^TestFullServe$' -test.timeout=5h >> "$dir/worker.log" 2>&1 || rc=$?
 echo "$(date +%s.%N) process $i exit $rc" >>"$dir/worker.log"
 if [[ "$rc" != 77 ]]; then exit "$rc"; fi
done
exit 77
