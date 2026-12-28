#!/bin/bash
set -euo pipefail
umask 077
D=$(cd "$(dirname "$0")" && pwd -P)
cd "$D"
exec >> "$D/build.log" 2>&1
[[ ! -f build.exit && ! -e signing.pem && ! -e src && "$D" = "$HOME"/.cache/phebs127.* ]]
sha=$1
repo=$2
test "$(id -u)" != 0
trap 'rc=$?; if [[ -f "$D/signing.pem" ]]; then unlink "$D/signing.pem"; fi; echo "$rc" > "$D/build.exit"; date -u' EXIT
trap 'exit 143' TERM
trap 'exit 130' INT
trap 'exit 129' HUP
export PATH="$HOME/.local/bin:$HOME/.local/opt/node-v24.18.0-linux-x64/bin:/usr/local/bin:/usr/bin:/bin"
export GOFLAGS=-p=4 npm_config_audit=false npm_config_fund=false TMPDIR="$D/tmp"
mkdir tmp
mkdir -p bin
ulimit -n 65536
date -u
[[ "$sha" =~ ^[a-f0-9]{40}$ ]]
git clone --quiet --no-checkout -b "${3:-main}" "$repo" src
cd src
git checkout --quiet --detach "$sha"
test "$(git rev-parse HEAD)" = "$sha"
test -z "$(git status --porcelain)"
echo "$sha" > "$D/commit"
short=$(git rev-parse --short=8 HEAD)
v=v0.3.31-pr.phebs127.g"$short"
echo "$v" > "$D/version"
uname -srm; go version; git --version; node --version; surreal version; nproc; df -h "$D"
test "$(go env GOOS)/$(go env GOARCH)" = linux/amd64
test "$(command -v git)" = /usr/bin/git
# Match release mode bits in a private directory, even under a restrictive umask.
(umask 022; make VERSION="$v" release smoke-release > "$D/release.log" 2>&1)
test -z "$(git status --porcelain)"
bundle="$D/src/dist/phebs-$v-linux-amd64"
go version -m "$bundle/phebs" | grep -E 'vcs\.|vcs='
python3 - "$D" "$short" <<'PY'
import pathlib,json,sys
out=pathlib.Path(sys.argv[1])/'templates'
out.mkdir()
for f in pathlib.Path('release/packs/templates').glob('*.json'):
    obj=json.loads(f.read_text())
    obj['release_id']='rel-test-127-'+sys.argv[2]+'-'+obj['pack_id']+'-'+obj['release_version']
    (out/f.name).write_text(json.dumps(obj,indent=2)+'\n')
assert len(list(out.glob('*.json')))==16
PY
openssl genpkey -algorithm ED25519 -out "$D/signing.pem"
pub=$(openssl pkey -in "$D/signing.pem" -pubout -outform DER |tail -c 32 | base64 -w0)
keyid="phebs-test-127-$short"
go run ./scripts/release package -bundle "$bundle" -output "$D/test-package" -templates "$D/templates" -artifacts release/packs/artifacts -key "$D/signing.pem" -key-id "$keyid" >"$D/pack.log" 2>&1
if [[ -f "$D/signing.pem" ]]; then unlink "$D/signing.pem"; fi
test "$(grep -Fc "public key $pub" "$D/pack.log")" = 16
test "$(find "$D/test-package/packs/artifacts" -type f | wc -l)" = 222
diff -qr "$D/test-package/packs/artifacts" release/packs/artifacts
cat >"$D/selection.yaml" <<EOF
release_selection:
  path: "$D/test-package/packs/selection"
  artifacts_path: "$D/test-package/packs/artifacts"
  keys:
    - id: "$keyid"
      public_key: "$pub"
EOF
cd "$D"
apt-get download universal-ctags=6.2.1-1
dpkg-deb -x universal-ctags*.deb tools
cp tools/usr/bin/ctags-universal bin/universal-ctags
bin/universal-ctags --version
sha256sum test-package/runtime/phebs test-package/runtime/bin/* src/spike/t421/plan-v4.json selection.yaml bin/universal-ctags > runtime.sha256
date -u
