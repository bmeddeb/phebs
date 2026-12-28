#!/bin/bash
D=$(dirname "$0")
cd "$D"
source "$D/watch.sh"
dir="$D/remote-$1"
label=coord
trap finish EXIT
mkdir "$dir/partition"
export PHEBS127_ROOT="$dir" PATH="$D/bin:/usr/bin:/bin" HOME="$dir/coord-home" TMPDIR="$dir/coord-tmp" GOMAXPROCS=3 GOMEMLIMIT=1GiB
mkdir "$HOME" "$TMPDIR"
export GIT_CONFIG_NOSYSTEM=1 LANG=C TZ=UTC
watch_resources "$$" coord &
watchpid=$!
for i in 1 2 3; do
 if [[ "$i" != 1 ]]; then
   export PHEBS127_PRIOR=$(cat "$dir/prior")
 fi
 export PHEBS127_EPOCH=$i
 "$D/bin/p6.test" -test.v -test.run='^TestFullComparison$' -test.timeout=5h >> "$dir/coord.log" 2>&1
 if [[ "$1" = continuous ]]; then break; fi
done
test -s "$dir/partition/recovered-3.json"
