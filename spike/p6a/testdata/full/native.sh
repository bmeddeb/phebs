#!/bin/bash
D=$(dirname "$0")
cd "$D"
source "$D/watch.sh"
dir="$D/$1-$2"
label=native
if [[ $1 == remote ]]; then
 export PHEBS127_SYNC="$dir/sync"
 test -d "$dir/sync"
else
 mkdir -m700 "$dir"
fi
trap finish EXIT
sha256sum -c --quiet runtime.sha256
export PATH=$D/bin:$HOME/.local/bin:/usr/bin:/bin
export PHEBS60_COMBINED_SCALE_REQUEST="$dir/request.json" PHEBS127_SELECTION="$D/selection.yaml" PHEBS127_CTAGS="$D/bin"
printf '{"mode":"%s","runtime":"%s/test-package/runtime","surreal":"%s/.local/bin/surreal","git":"/usr/bin/git","work":"%s/work","result":"%s/result.json"}\n' "$2" "$D" "$HOME" "$dir" "$dir" > "$dir/request.json"
cd "$D/src/spike/t421"
watch_resources "$$" native &
watchpid=$!
"$D/fresh.test" -test.v -test.count=1 -test.timeout=4h -test.run '^TestLinuxCombinedScaleRequiredNative$' > "$dir/measurement.log" 2>&1
test -s "$dir/work/ready-3.json"
test -s "$dir/result.json"
