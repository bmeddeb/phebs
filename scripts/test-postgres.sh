#!/usr/bin/env bash
# Integration-only cluster. Never run SQL against a database from the caller's environment.
set -euo pipefail
umask 077
for tool in postgres initdb pg_ctl psql openssl surreal git; do
  command -v "$tool" >/dev/null || { echo "missing integration dependency: $tool" >&2; exit 1; }
done
postgres --version
[[ $(postgres --version) == *" 18."* ]] || { echo "PostgreSQL 18 required" >&2; exit 1; }
unset PGSERVICE PGSERVICEFILE PGOPTIONS PGHOSTADDR PGDATABASE PGUSER PGPASSWORD PGSSLMODE
root=$(mktemp -d /tmp/phebs-pg.XXXXXXXX)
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
printf 'fixture %s phebs_runtime\nfixture %s phebs_migrator\n' "$(id -un)" "$(id -un)" > "$root/db/pg_ident.conf"
pg_ctl -D "$root/db" -l "$root/server.log" -o "-k $root -p $PGPORT -h 127.0.0.1 -c ssl=on" -w start
openssl rand -hex 24 > "$root/password"
psql -X -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d postgres <<SQL
CREATE ROLE phebs_migrator LOGIN;
CREATE ROLE phebs_runtime LOGIN PASSWORD '$(cat "$root/password")';
SQL
databases=(
  phebs_readback phebs_transfer_cancel phebs_midtransfer phebs_cutover phebs_rollback phebs_partial phebs_transfer
  phebs_backup phebs_export phebs_restore phebs_interrupted phebs_server_fault phebs_profiles phebs_boot phebs_contract phebs_owner phebs_other phebs_repos phebs_queue phebs_plan
  phebs_recovery phebs_jobs phebs_history phebs_retry phebs_stale phebs_wake
  phebs_users phebs_local phebs_first phebs_oidc phebs_keys phebs_browser phebs_bearer phebs_credentials phebs_auth_upgrade
  phebs_acl phebs_visibility phebs_typed phebs_typed_nav phebs_typed_exec phebs_typed_interrupted
  phebs_events phebs_event_http phebs_event_prune phebs_event_bearer
  phebs_service phebs_service_fault phebs_service_delta phebs_service_legacy phebs_service_view
  phebs_service_holding phebs_service_transition phebs_projection_point
  phebs_service_history phebs_service_exhaust phebs_service_pending
  phebs_call_leaf phebs_call_coverage phebs_call_fanout phebs_call_revision
  phebs_call_conditional phebs_call_summaries phebs_call_eligible phebs_call_page
  phebs_call_repair phebs_call_unit phebs_call_stale phebs_call_partial
  phebs_call_reactivate phebs_call_v1 phebs_call_v2 phebs_call_max
  phebs_call_invalidation_{1..5} phebs_call_race phebs_call_lease
  phebs_call_protobuf phebs_call_thrift phebs_call_fault phebs_call_replay
  phebs_proof_{immutable,invalid,expiry,restart,read,rollback,race}
  phebs_ret_{cost,jobs,gen,cat,legacy,typed,derived,pins,upgrade,trim,stage,publish,workspace,preimage,partition}
  phebs_evidence phebs_replay phebs_ev_reverse
  phebs_ev_merge phebs_ev_atom phebs_ev_staged phebs_ev_pin
  phebs_ev_batch phebs_ev_guard phebs_ev_race phebs_ev_delete
  phebs_ev_sweep phebs_ev_replacement phebs_ev_stale phebs_ev_occurrence
  phebs_ev_lifecycle phebs_ev_downgrade phebs_ev_retired phebs_ev_repair

  phebs_publication phebs_pub_commit phebs_pub_recovery
  phebs_generation phebs_gen_runner phebs_gen_recovery
  phebs_gen_delete phebs_status phebs_enum phebs_lease phebs_commit phebs_checkpoint
)
for db in "${databases[@]}"; do
  psql -X -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d postgres -c "CREATE DATABASE $db"
  psql -X -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d "$db" <<SQL
REVOKE ALL ON DATABASE $db FROM PUBLIC;
GRANT CONNECT ON DATABASE $db TO phebs_migrator, phebs_runtime;
CREATE SCHEMA phebs AUTHORIZATION phebs_migrator;
GRANT USAGE ON SCHEMA phebs TO phebs_runtime;
SQL
done
# Exercise both paths that serialize on the setup row against a stricter
# database default. The adapter needs a fresh snapshot after the lock wait.
psql -X -v ON_ERROR_STOP=1 -h "$root" -p "$PGPORT" -d postgres <<SQL
ALTER DATABASE phebs_first SET default_transaction_isolation = 'serializable';
ALTER DATABASE phebs_oidc SET default_transaction_isolation = 'serializable';
SQL
# The CLI package boots both engines for recovery, transfer and cutover.
go test -race -p 1 -tags postgresintegration -count=1 -timeout=4m -v \
  -run '^Test(Postgres|StorageSelection)' ./internal/config ./internal/store/postgres ./internal/store ./internal/extractionpublication ./internal/relationshippublication ./internal/api ./internal/auth ./internal/typedexecutor ./cmd/phebs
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
