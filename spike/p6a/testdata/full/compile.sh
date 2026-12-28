#!/bin/bash
set -euo pipefail
D=$(dirname "$0")
cd "$D"
umask 077
export PATH="$D/bin:$HOME/.local/bin:/usr/bin:/bin" GOMAXPROCS=4 TMPDIR="$D/tmp"
cd "$D/src"
sha256sum internal/servicequery/full_partition.go spike/p6a/{rpc,full_*}_test.go spike/t421/combined_scale_{native,continuous,full}_linux_test.go >"$D/probes.sha256"
go test -p=4 -c -tags phebs_combined_scale_native -o "$D/fresh.test" ./spike/t421
(
 cd spike/t421
 "$D/fresh.test" -test.v -test.count=1 -test.run '^TestCombined(Scale|Timing|Readiness)' >"$D/controls.log" 2>&1
)
go test -p=4 -c -tags phebs_p6_full -o "$D/bin/p6.test" ./spike/p6a
cd "$D"
sha256sum bin/p6.test bin/universal-ctags fresh.test > "tools.sha256"
bin/p6.test -test.run '^TestFull(WorkerSnapshots|TransferIntegrity|QueryCoverage|CheckpointObjects|SourcePageIntegrity)$' -test.v > "$D/p6-check.log" 2>&1
tail -3 "$D/p6-check.log"
