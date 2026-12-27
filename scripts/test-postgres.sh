#!/usr/bin/env bash
# Integration-only cluster. Never run SQL against a database from the caller's environment.
set -euo pipefail
umask 077
smoke=false
packs=()
if [[ $# == 2 && ( $1 == --smoke-bundle || $1 == --smoke-package ) ]]; then
  smoke=true
  bundle=$2
  if [[ $1 == --smoke-package ]]; then
    bundle=$2/runtime
    packs=(-expect-packs)
  fi
  [[ -n $2 && -x $bundle/phebs ]] || { echo "missing release runtime" >&2; exit 2; }
else
  command -v surreal >/dev/null || { echo "missing integration dependency: surreal" >&2; exit 1; }
fi
for tool in postgres initdb pg_ctl psql openssl git; do
  command -v "$tool" >/dev/null || { echo "missing integration dependency: $tool" >&2; exit 1; }
done
postgres --version
[[ $(postgres --version) == *" 18."* ]] || { echo "PostgreSQL 18 required" >&2; exit 1; }
unset PGSERVICE PGSERVICEFILE PGOPTIONS PGHOSTADDR PGDATABASE PGUSER PGPASSWORD PGSSLMODE
unset PHEBS_CHECKPOINT_FIRST PHEBS_RTT_PORT PHEBS_MEASURE_OWNER PHEBS_MEASURE_PATHS
measure_cost=false
parent=/tmp
if [[ $# == 2 && $1 == --measure-cost && $2 == owner ]]; then
  export PHEBS_MEASURE_OWNER=1
elif [[ $# == 2 && $1 == --measure-paths && $2 =~ ^(socket|tls-0|tls-5|tls-20)$ ]]; then
  export PHEBS_MEASURE_PATHS=1
elif ! $smoke && (( $# )); then
  if [[ $# == 2 && $1 == --measure-cost && $2 =~ ^(postgresql|surrealkv|tls-0|tls-5|tls-20)$ ]]; then
    measure_cost=true
  elif [[ $# != 2 || $1 != --measure-checkpoint || ! $2 =~ ^(postgresql|surrealkv)$ ]]; then
    echo "usage: $0 [--smoke-bundle DIR | --smoke-package DIR | --measure-checkpoint postgresql|surrealkv | --measure-paths socket|tls-0|tls-5|tls-20 | --measure-cost owner|postgresql|surrealkv|tls-0|tls-5|tls-20]" >&2
    exit 2
  fi
  # Keep both data directories on the same volume. pg_ctl passes the
  # socket directory to a shell and PostgreSQL limits socket path length.
  parent=${TMPDIR:?set TMPDIR to a short absolute path on persistent storage}
  [[ $parent =~ ^/[a-zA-Z0-9_./-]+$ && ${#parent} -le 65 ]] || {
    echo 'TMPDIR must be an absolute path of at most 65 characters using only letters, digits, _, ., / and -' >&2
    exit 2
  }
  export PHEBS_CHECKPOINT_FIRST=$2
  printf 'commit=%s first=%s checkpoint_workers=1 pg_pool=6+owner transport=local_socket_or_labeled_tls surreal=local_ws os_cache=retained\n' "$(git rev-parse HEAD)" "$2"
  git status --porcelain
  uname -nsmr
  go version
  surreal version
  git --version
  df -T "$parent"
  printf 'logical_processors=%s\n' "$(getconf _NPROCESSORS_ONLN)"
fi
root=$(mktemp -d "$parent/phebs-pg.XXXXXXXX")
cleanup() {
  if [[ -f "$root/db/postmaster.pid" ]]; then
    pg_ctl -D "$root/db" -m immediate -w stop || return 1
  fi
  rm -rf -- "$root"
}
trap cleanup EXIT
export PGHOST="$root" PGPORT=$((49152 + RANDOM % 15000))
export PHEBS_TEST_SOCKET="$root" PHEBS_TEST_PORT="$PGPORT"
initdb -D "$root/db" --no-locale -E UTF8 --auth-local=peer --auth-host=scram-sha-256 >/dev/null
touch "$root/db/phebs-test-only"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost \
  -addext 'subjectAltName=DNS:localhost' -keyout "$root/db/server.key" \
  -out "$root/db/server.crt" 2>"$root/openssl.log"
cp "$root/db/server.crt" "$root/ca.crt"
cat > "$root/db/pg_hba.conf" <<'HBA'
local all phebs_migrator,phebs_runtime peer map=fixture
local all all peer
hostssl phebs_boot phebs_runtime 127.0.0.1/32 scram-sha-256
HBA
if [[ -n ${PHEBS_MEASURE_PATHS:-} && $2 == tls-* ]]; then
  echo 'hostssl phebs_visibility phebs_runtime 127.0.0.1/32 scram-sha-256' >> "$root/db/pg_hba.conf"
elif $measure_cost && [[ $2 == tls-* ]]; then
  echo 'hostssl phebs_checkpoint phebs_runtime 127.0.0.1/32 scram-sha-256' >> "$root/db/pg_hba.conf"
fi
printf 'fixture %s phebs_runtime\nfixture %s phebs_migrator\n' "$(id -un)" "$(id -un)" > "$root/db/pg_ident.conf"
pg_ctl -D "$root/db" -l "$root/server.log" -o "-k $root -p $PGPORT -h 127.0.0.1 -c ssl=on" -w start
openssl rand -hex 24 > "$root/password"
psql -X -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d postgres <<SQL
CREATE ROLE phebs_migrator LOGIN;
CREATE ROLE phebs_runtime LOGIN PASSWORD '$(cat "$root/password")';
SQL
databases=(
  phebs_managed_revisions phebs_managed_connections
  phebs_continuity_signal phebs_continuity_browser phebs_continuity_head phebs_p6a phebs_p6b
  phebs_readback phebs_transfer_cancel phebs_midtransfer phebs_cutover phebs_rollback phebs_partial phebs_transfer
  phebs_skew phebs_backup phebs_export phebs_restore phebs_interrupted phebs_server_fault phebs_reload phebs_reload_overlap phebs_first_watch phebs_discovery phebs_reload_queue phebs_reload_revisions phebs_reload_status phebs_retire phebs_profiles phebs_boot phebs_contract phebs_owner phebs_other phebs_repos phebs_queue phebs_plan
  phebs_recovery phebs_jobs phebs_history phebs_retry phebs_stale phebs_wake
  phebs_users phebs_local phebs_first phebs_oidc phebs_keys phebs_browser phebs_bearer phebs_credentials phebs_auth_upgrade
  phebs_acl phebs_owner_reads phebs_visibility phebs_typed phebs_typed_nav phebs_typed_exec phebs_typed_interrupted
  phebs_events phebs_event_http phebs_event_prune phebs_event_bearer
  phebs_service phebs_service_fault phebs_service_delta phebs_service_legacy phebs_service_view
  phebs_service_holding phebs_service_admission phebs_service_transition phebs_projection_point
  phebs_service_history phebs_service_exhaust phebs_service_pending
  phebs_service_resume phebs_service_replace phebs_service_behind
  phebs_call_leaf phebs_call_coverage phebs_call_fanout phebs_call_revision
  phebs_call_conditional phebs_call_summaries phebs_call_eligible phebs_call_page
  phebs_call_repair phebs_call_unit phebs_call_stale phebs_call_partial
  phebs_call_reactivate phebs_call_v1 phebs_call_v2 phebs_call_max
  phebs_call_invalidation_{1..5} phebs_call_race phebs_call_lease
  phebs_call_protobuf phebs_call_thrift phebs_call_fault phebs_call_replay
  phebs_proof_{immutable,invalid,expiry,restart,read,rollback,race,order}
  phebs_ret_{cost,jobs,gen,cat,legacy,typed,derived,pins,upgrade,trim,stage,publish,shared,rootorder,workspace,preimage,partition}
  phebs_evidence phebs_replay phebs_ev_reverse
  phebs_ev_merge phebs_ev_atom phebs_ev_staged phebs_ev_pin
  phebs_ev_batch phebs_ev_guard phebs_ev_race phebs_ev_delete
  phebs_ev_sweep phebs_ev_replacement phebs_ev_stale phebs_ev_occurrence
  phebs_ev_lifecycle phebs_ev_downgrade phebs_ev_retired phebs_ev_repair

  phebs_publication phebs_pub_commit phebs_pub_recovery
  phebs_gen_window_mixed phebs_gen_window_deferred phebs_gen_window_tokens
  phebs_generation phebs_gen_failure phebs_observation_progress phebs_relationship_failure phebs_gen_runner phebs_gen_recovery
  phebs_gen_delete phebs_status phebs_enum phebs_lease phebs_commit phebs_checkpoint
)
if $smoke; then
  databases=(phebs_smoke)
elif [[ -n ${PHEBS_MEASURE_OWNER:-} || -n ${PHEBS_MEASURE_PATHS:-} ]]; then
  databases=(phebs_visibility)
elif [[ -n ${PHEBS_CHECKPOINT_FIRST:-} ]]; then
  databases=(phebs_checkpoint)
  if $measure_cost && [[ $2 != tls-* ]]; then databases+=(phebs_queue phebs_cost); fi
fi
for db in "${databases[@]}"; do
  psql -X -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d postgres -c "CREATE DATABASE $db"
  psql -X -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d "$db" <<SQL
REVOKE ALL ON DATABASE $db FROM PUBLIC;
GRANT CONNECT ON DATABASE $db TO phebs_migrator, phebs_runtime;
CREATE SCHEMA phebs AUTHORIZATION phebs_migrator;
GRANT USAGE ON SCHEMA phebs TO phebs_runtime;
SQL
done
if $smoke; then
  # Only Git on PATH for the fixture, migrator and server. The bundle
  # manifest and signed pack checks still run in the normal smoke driver.
  go build -o "$root/smoke" ./scripts/release-smoke
  mkdir "$root/tools"
  ln -s "$(command -v git)" "$root/tools/git"
  PATH="$root/tools" "$root/smoke" -bundle "$bundle" -postgres-fixture "${packs[@]}" -timeout 3m
  rows=$(psql -XAt -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d phebs_smoke -c 'SELECT count(*) FROM phebs.repo')
  [[ $rows == 1 ]] || { echo "unexpected PostgreSQL repository count" >&2; exit 1; }
  echo "PostgreSQL smoke passed with one persisted repository and Git-only PATH"
  exit 0
fi
if [[ -n ${PHEBS_MEASURE_OWNER:-} || -n ${PHEBS_MEASURE_PATHS:-} ]]; then
  export PHEBS_FOCUSED_INDEX="$PWD/bin/phebs-focused-index"
  test -x "$PHEBS_FOCUSED_INDEX" || { echo 'run make bin/phebs-focused-index first' >&2; exit 1; }
  export PHEBS_ZOEKT_GIT_INDEX="$PWD/bin/zoekt-git-index"
  test -x "$PHEBS_ZOEKT_GIT_INDEX" || { echo 'run make bin/zoekt-git-index first' >&2; exit 1; }
  if [[ -n ${PHEBS_MEASURE_PATHS:-} ]]; then
    go test -c -tags postgresintegration -o "$root/paths.test" ./cmd/phebs
    (cd cmd/phebs && python3 ../../scripts/measure-postgres.py "$root/paths.test" "$2")
  else
    go test -p 1 -tags postgresintegration -count=1 -timeout=3m -v \
      -run '^TestPostgresPermissionVisibility$/^postgresql$' ./cmd/phebs
  fi
  if grep -Fiq 'integration-password' "$root/server.log"; then exit 1; fi
  exit 0
fi
if [[ -n ${PHEBS_CHECKPOINT_FIRST:-} ]]; then
  export PHEBS_ZOEKT_GIT_INDEX="$PWD/bin/zoekt-git-index"
  test -x "$PHEBS_ZOEKT_GIT_INDEX" || { echo 'run make bin/zoekt-git-index first' >&2; exit 1; }
  if $measure_cost; then
    go test -c -tags postgresintegration -o "$root/store.test" ./internal/store
    python3 scripts/measure-postgres.py "$root/store.test" "$2"
    if [[ $2 != tls-* ]]; then
      "$root/store.test" -test.timeout=3m -test.v -test.run '^TestOperatingSurrealHistory$'
      go test -count=1 -tags postgresintegration -timeout=3m -v -run '^TestOperatingHistory$' ./internal/store/postgres
    fi
  else
    go test -count=1 -tags postgresintegration -timeout=3m -v -run '^TestPostgresSearchCheckpoint$' ./internal/store
  fi
  psql -X -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d phebs_checkpoint -Atc \
    "SELECT 'pg_database_bytes=' || pg_database_size(current_database())"
  exit 0
fi
# Exercise both paths that serialize on the setup row against a stricter
# database default. The adapter needs a fresh snapshot after the lock wait.
psql -X -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d postgres <<SQL
ALTER DATABASE phebs_first SET default_transaction_isolation = 'serializable';
ALTER DATABASE phebs_oidc SET default_transaction_isolation = 'serializable';
SQL
# The CLI package boots both engines for recovery, transfer and cutover.
go test -race -p 1 -tags postgresintegration -count=1 -timeout=4m -v \
  -run '^Test(Postgres|StorageSelection)' ./internal/config ./internal/store/postgres ./internal/store ./internal/extractionpublication ./internal/observationpublication ./internal/relationshippublication ./internal/api ./internal/auth ./internal/typedexecutor ./cmd/phebs ./spike/p6a
# The deliberately duplicated, synthetic key digest must appear in DETAIL.
# An empty log or a switch back to terse logging would mask real regressions.
if ! grep -Fq 'duplicate-fixture-digest' "$root/server.log"; then
  echo "missing PostgreSQL constraint detail for the log control" >&2
  exit 1
fi
# Keep authentication canaries out of server diagnostics, including the
# malformed identity and expected email collisions at default log verbosity.
if grep -Fiq -e 'collision-canary@example.org' -e 'private-marker' -e 'private-test-value' -e 'correct horse battery staple' \
    -e 'NeverPersistThisSearch' -e 'integration-password' -e 'client-secret' -e 'phebs_legacy-shaped.token' -e 'rotated-legacy-key' "$root/server.log"; then
  echo "authentication fixture leaked to PostgreSQL diagnostics" >&2
  exit 1
fi
