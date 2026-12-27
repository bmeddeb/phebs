# Configuration and repository connections

[← User guide](../MANUAL.md)

This guide owns accepted configuration, authentication, connector, sync,
webhook, watch, and orphan-cleanup behavior. The exhaustive commented schema is
[config.example.yaml](../config.example.yaml).

## Configuration reference

The operator supplies one YAML file. Unknown fields, type mismatches and
invalid values stop startup.
`server.data_dir` must be a literal path without glob metacharacters.
Every referenced environment variable in a secret field must exist and be
non-empty; this applies to legacy API/webhook secrets, bootstrap passwords,
OIDC client secrets, PATs, inline App keys, and Git HTTP credentials. A
missing variable stops startup rather than silently weakening authentication.
With PostgreSQL or supervised SurrealDB, a server started with `-config`
can reload `connections` and `revisions` on `SIGHUP`. Use one complete YAML
mapping. To clear the inline list, write `connections: []` explicitly.
This leaves [managed connections](#managed-connections) in place. Restart
for changes to any other YAML section, including `storage`.
Administrators can check `GET /api/reload-status` for the accepted
generation, discovery, cleanup retries and revision edits. Use
[Edit revisions](OPERATIONS.md#drafting-revisions-on-the-repos-page)
on **Repos** to validate and export a single repository’s mappings.
For direct browser saves, list the exact repository name under
`managed_revisions`, remove any inline `revisions` entry for that repository
and restart. Existing inline mappings are never imported automatically.
An accepted revision change schedules work for the affected repositories.
For reload and backup details see
[OPERATIONS.md](OPERATIONS.md) under *Reloading configuration*.

### Config file permissions

The config file can hold API keys, OIDC client secrets, webhook secrets, and
connection tokens, so phebs refuses to start when the config file grants group or others any read, write,
or execute access — any group/other permission bit set (`mode & 0077 != 0`). The
check
applies to `serve`, `backup`, and `restore` whenever `-config` names a real
file; embedded bytes and defaults skip it. Keep the file owner-only:

```sh
chmod 600 phebs.yaml
```

Operators who knowingly run with looser permissions (e.g. a shared config
mounted into a container) can downgrade the refusal to a logged warning with
`--allow-insecure-config-perms`.

```yaml
server:
  addr: "127.0.0.1:3070" # loopback listen address (default)
  data_dir: "~/.phebs"   # all state lives here (default)

auth:
  cookie_secure: true       # default; set false only for plain-HTTP local use
  session_lifetime: 12h     # absolute lifetime; sessions idle out after 30m
  # api_key: "${PHEBS_LEGACY_API_KEY}"  # migration only

sync:
  cleanup_orphans: false  # delete repos no connection claims (default off)
  poll_interval: 15s      # job-runner cadence; lower for snappier watch mode

indexing:
  verbose: false          # opt-in parent/child index progress logs

diagnostics:
  jobs: false             # bounded queue lifecycle receipts for every worker
  candidates: false       # index handoff and candidate-operation receipts
  extraction: false       # preflight, scheduler, outcome, and operation receipts
  extractor_details: false # fixed pack counters; requires extraction: true

connections:
  - name: my-conn         # required; unique; [a-z0-9-]+
    type: github | gitlab | gitea | git
    # ... see per-type fields below

# Optional: seven additional refs per repo; HEAD is implicit.
revisions:
  github.com/acme/api:
    release-1: refs/heads/release/1
    v1.4.0: refs/tags/v1.4.0

# Optional: one exact service scope per repository.
analysis_units:
  github.com/acme/monorepo:
    name: payments
    primary: [services/payments/src]
    supporting: [contracts/payment.proto, services/payments/go.mod]

# Optional: one explicit normalized multi-service authority per repository.
service_catalogs:
  github.com/acme/monorepo:
    kind: operator
    id: platform-catalog
    version: "2026-08-04.1"
    path: /etc/phebs/service-catalog.json
```


| Key                                         | Default          | Notes                                                                                                                                                             |
| ------------------------------------------- | ---------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `server.addr`                               | `127.0.0.1:3070` | loopback by default; explicitly configure a private proxy-facing address for deployment                                                                           |
| `server.data_dir`                           | `~/.phebs`       | `~` expands; created if missing                                                                                                                                   |
| `server.security_headers`                   | `true`           | hardening response headers (X-Content-Type-Options, X-Frame-Options, Referrer-Policy, CSP); set `false` only when a reverse proxy manages these headers instead    |
| `auth.api_key`                              | *(empty)*        | legacy migration key only; its SHA-256 hash is imported into the DB, and omission removes the legacy row; it does not make an empty configuration unauthenticated |
| `auth.cookie_secure`                        | `true`           | `Secure` session-cookie attribute; set `false` only for intentional plain-HTTP development                                                                        |
| `auth.session_lifetime`                     | `12h`            | absolute lifetime, Go duration from `15m` through `720h`; fixed idle timeout is 30 minutes                                                                        |
| `auth.trusted_proxies`                      | `[]`             | trusted reverse-proxy hop CIDRs, including the direct peer, allowed in `X-Forwarded-For` resolution for per-client auth throttling; never include client networks |
| `auth.bootstrap_user`                       | *(none)*         | optional one-time first local administrator; requires `email` and a password of at least 12 bytes                                                                 |
| `auth.oidc`                                 | *(none)*         | one OIDC provider; requires issuer/client/secret/redirect URL; HTTPS except loopback tests; `accept_bearer_tokens` admits provider access tokens (JOSE `typ` `at+jwt`) at `/api/mcp` only, requiring a non-empty `bearer_audiences` without the `client_id` and a prior browser OIDC login for the account |
| `sync.cleanup_orphans`                      | `false`          | see [orphans](#orphans-and-cleanup)                                                                                                                               |
| `sync.poll_interval`                        | `15s`            | Go duration; job pollers wake with ±50 % jitter around it                                                                                                         |
| `sync.resync_interval`                      | `1h`             | re-sync cadence for remote connections; `"0"` disables                                                                                                            |
| `indexing.verbose`                          | `false`          | restart-bound opt-in for repository-prefixed index phases, explicit whole-search `go_git` mode/offered/batch/fallback counters, and `zoekt-git-index` stdout/stderr; child lines are split after 64 KiB and failure diagnostics retain only the newest 1 MiB |
| `indexing.typed_scope_reservations`         | `true`           | T47.2d corrected typed-scope partition reservations, default since PHEBS-36: each typed partition is weighed by its validated typed-scope record count (minimum one) under a distinct extraction policy identity, so SCIP field partitions on real repositories get a usable budget. Changing it re-extracts every repository once; `false` restores the historical policy identity byte-exactly as the rollback |
| `diagnostics.jobs`                          | `false`          | restart-bound bounded JSON lifecycle receipts (`claimed`, `started`, `done`, `yielded`, `requeued`, `failed`, or `released`) for every durable worker queue |
| `diagnostics.candidates`                    | `false`          | restart-bound index-to-candidate handoff plus one bounded candidate-operation receipt with decision, phase timing, plane counts/bytes, typed-input posture, and logical spool peak |
| `diagnostics.extraction`                    | `false`          | restart-bound extraction pointer/strict-open preflight, ordered scheduler/deferral, durable-outcome transition, phase, and final bounded operation receipts |
| `diagnostics.extractor_details`             | `false`          | adds only fixed aggregate gRPC, Thrift, and Kafka counters to extraction-operation domains; requires `diagnostics.extraction: true` |
| `webhook.secret`                            | *(empty)*        | enables `POST /api/webhook`; `${ENV}` expanded, fails closed on unset vars                                                                                        |
| `audit.retention`                           | `2160h`          | audit events older than this are pruned twice a day; `"0"` keeps them forever                                                                                     |
| `analytics.retention`                       | `8760h`          | local usage events older than this are pruned twice a day; `"0"` keeps them forever                                                                               |
| `proof_bundles.retention`                   | *(disabled; effective `0`)* | positive Go duration expires proof bundles after their latest materialization, deleting the bundle and exactly its `proof-bundle:<bundle_id>` evidence pins but no extraction evidence; the independent evidence sweep may later reclaim newly unpinned superseded evidence when otherwise eligible; omission or `"0"` keeps bundles and pins indefinitely |
| `lifecycle.enabled`                         | `true`           | runs bounded owner-separated v1/v2 catalog, dark catalog-v3, search-generation, generation-schedule, and terminal-job maintenance and reports its source-free state through the administrator status; `false` disables automated collection but keeps hard-watermark admission and every root/pin/lease/tombstone fence |
| `experimental.provisional_proto_extraction` | `false`          | development-only opt-in for the validation-gated readers described below; declarations/operation consumers retain provisional lineage                             |
| `experimental.provisional_thrift_extraction` | `false`         | development-only opt-in for the T19 Thrift declaration and Go-consumer readers described below; same provisional repo/path lineage posture                         |
| `experimental.provisional_thrift_field_extraction` | `false`   | independent development-only opt-in for T22's thriftrw and Apache Thrift field-reference reader over a committed root `index.scip`; neutral proof/report/MCP/UI surfaces remain experimental-dark |
| `experimental.provisional_kafka_extraction` | `false`          | development-only opt-in for the T23 Kafka topic-evidence packs described below; abstention-dominant by design, same provisional repo/path lineage posture         |
| `experimental.typed_scope_reservations`     | `false`          | deprecated (PHEBS-36): superseded by `indexing.typed_scope_reservations`; ordinary serve ignores `false`, and `true` is refused together with an explicit `indexing.typed_scope_reservations: false` |
| `permissions`                               | *(none)*         | presence enables permission-aware search (see [Permission-aware search](./OPERATIONS.md#permission-aware-search)); omit to keep every authenticated user seeing everything       |
| `connections[].url`                         | *(required by type)* | generic Git accepts remote clone URLs, absolute local paths, `file://`, or a quoted exact `~/...` path; local wildcards are never expanded                      |
| `managed_connections`                       | *(disabled)*     | [Approved sources and bindings](#managed-connections) for the administrator connection editor. Requires a file-backed server and a restart. |
| `revisions`                                 | `{}`             | repo name → `rev:` selector → full `refs/heads/*` or `refs/tags/*`; at most 7 additional refs per repo (8 including implicit HEAD)                              |
| `managed_revisions`                         | `[]`             | Exact repository names whose revision mappings administrators can save from Repos. Requires a restart and a file-backed server. |
| `analysis_units`                            | `{}`             | repo name → one strict service scope; omitted repositories keep whole-repository behavior; restart after changing it                                           |
| `service_catalogs`                          | `{}`             | repo name → one explicit normalized `committed` or `operator` catalog file; exact replacement is reconciled at startup and after indexing; see [Service catalogs](#service-catalogs) |
| `release_selection`                         | *(package default)* | directory of signed `PackRelease` records (empty: the release package's own `packs/`, see T48.6) plus their ed25519 trust anchor, the artifact directory they reference, and operator revocations; the only path into the ordinary/released admission set, read once at startup; see [Signed pack-release selection](#signed-pack-release-selection-t482-t484) |

### Historical publication retention

T35.2 supersedes T30.6m with fixed owner-specific policy, and T35.3 implements
the first bounded collectors behind one boolean rather than operator-tunable
age/count/byte values. Strict config validation still rejects guessed keys such
as `publication_retention` or `retention.historical_publications`.
`lifecycle.enabled` defaults true; false disables automated collection but
does not disable 90% hard-watermark admission, live roots, proof pins, active
leases, tombstones, or the independent
`proof_bundles.retention` lifecycle. The latter remains narrower: a positive
lifetime removes an expired immutable bundle and
its exact `proof-bundle:<id>` pins. Bundle expiry deletes no extraction
evidence; the independent evidence sweeper may later reclaim a newly unpinned
superseded run only when that run is otherwise eligible. This key does not
change the T35 catalog/schedule/job collectors.
Administrators can inspect the fixed 16-KiB-bounded
`GET /api/lifecycle-status` or Settings projection; it copies in-memory
aggregate state only and exposes no cursor, repository, generation, path,
retained content, or raw error.
The `catalog-v3-generations` owner is independently listed and reports
only source-free scan/delete/backlog state plus exact retired logical bytes and
physically deleted root/member bytes for its latest turn. These counters are
zero for owners that do not publish those metric kinds. There is no v3
retention configuration key and no valid candidate auto-promotes. T41.9
registers v3 state workers and selector-aware directory/search adapters. V3
work runs for an explicit `service_catalogs.<repository>.runtime: v3`
transition and, after the irreversible selector floor exists, to maintain the
complete holding target needed by a safe v2 transition. The candidate remains
non-authoritative until the complete selector CAS.

T30.6n bounds job-history reads and repairs startup migration without deleting
job history, and it adds no configuration key. The 100-row response cap,
257-row physical scan window, 1,024/2,048/256-character target/error/claimant
caps, 256-row stale-reap batch, and active-row migration refusal are frozen
safety contracts rather than operator-tunable retention controls. T30.6o
shipped the authorization-first status shell and its original 52-component
registry; T40.7 added `evidence_chunk` and T40.10 added
`extraction_domain_root`. T46.1 retired all Investigation and change-planning
components, the Investigation run-job history component, and the Investigation
artifact pin namespace. The current registry has 11 owners and 28 components:
21 core and seven derived. The unconditional
`unbounded_historical_publication_retention` warning is reported in
`X-Phebs-Warning-Code` on every endpoint response, including
authorization and internal errors, while successful bodies also carry
`warning_code`. The core collector populates 21 SurrealDB components with
bounded aggregate per-table or per-pin-namespace row totals.
T30.6r completes the remaining seven derived components and, where the
operating system supplies the supported descriptor-bound filesystem-capacity
primitive, both installation data-volume metrics
under the fixed budgets described below. Unsupported platforms retain typed
unavailable capacity with a localized cause. Per-component physical-database
attribution stays explicitly unavailable.
The populated byte metrics remain logical encoded outcome-receipt bytes,
canonical proof-content bytes, and canonical caller-receipt bytes. Ordered `logical_encoded`,
`canonical_content`, `canonical_receipt`, `apparent_file`, and
`physical_database` byte kinds are non-combinable accounting contracts, not
selectable configuration. The `proof_bundles` owner exposes the existing
`proof_bundles.retention` control, while `lifecycle.enabled` controls only the
T35 automated collectors as a group.
Its `default_state` and `accumulating` posture follow the effective configured
lifetime: zero reports disabled/accumulating and a positive duration reports
enabled/nonaccumulating. A positive lifetime deletes the expired bundle and
exactly its `proof-bundle:<bundle_id>` evidence pins but no extraction evidence;
the independent evidence sweep may later reclaim newly unpinned superseded
evidence when otherwise eligible. Owner-specific T35 ages, counts, byte kinds,
and watermarks are fixed decisions rather than additional configuration keys.
The fixed 4,096-report/4,124-scan aggregate allocation and
64-KiB response ceiling are implementation safety contracts, not configuration
keys. Registry indices 0–7 receive 147 report slots plus one sentinel; later
indices receive 146 plus one. The core collector therefore receives 3,074
report and at most 3,095 scan identities; the seven derived components receive
1,022/1,029. The store accepts report allocations from 1 through 147 only
with exactly one private scan sentinel and enforces the same core aggregate
ceiling. The core collector uses at most five readiness/catalog checks and 22
bounded row-range queries; four derived authority selections use at most nine
more client calls, for a 36-call retention-status ceiling per authorized
request. Failures
remain localized as unavailable metrics and emit at most one `not_ready` or
`query_error` log event per failed component. The retention collector reuses
the `evidence_chunk` and `extraction_domain_root` schema and adds no inventory
index, backfill, writer-generation bump, sync-tick work, writer work, or
retention lifecycle change. T30.6r populates the final seven derived components and,
where the operating system supports the descriptor-bound filesystem-capacity
primitive, the installation total/available metrics. Its four authority
selections use at most nine store client calls; the one batched caller fence
performs at most 584 server-internal point reads—four for each of at most 146
authorities—plus its marker check. Incremental filesystem work is fixed at 163,840 entry
observations, 4,096 charged stats, 64 MiB of manifest metadata, 256 queued
caller directories, and five simultaneous structural descriptors:
at most three collector-retained handles plus up to two Go/platform directory
iterator duplicates or rooted traversal internals. Every returned raw name
consumes the observation budget. Names are otherwise names-only; only
recognized names receive explicit descriptor-rooted `Lstat` checks. These
limits and the 256-name directory batch are implementation safety contracts,
not configuration keys. T30.6r localizes at most nine diagnostics,
bringing the complete status-path event ceiling to 30; neither is configurable.
The stat ceiling includes explicit descriptor-rooted `Lstat` checks,
conservative open-time `fstat` charges, and one conservative slot per name-batch
(`Readdirnames`) call for the Windows error-classification `File.Stat` fallback.
The 147-report/148-scan maximum slots allocate the response envelope rather than promise
universal exactness. The 4,096-stat ceiling covers the regression-gated lean
maximum allocation; recognized residue, nested stages, or the independent
64-MiB metadata limit may still localize a lower-bound or unavailable metric.
The metadata allowance is aggregate I/O, not a heap meter: one caller manifest
at a time may retain up to 32 MiB of raw bytes beside its bounded decoded pair
structure.
`server.data_dir` selects the directory whose managed
subroots and filesystem capacity are observed; it does not change component
allocations or turn unreadable/partial inventory into exact zero. These are
per-request ceilings; concurrent authorized requests multiply them because
the surface adds no retention-specific cache or concurrency gate. T30.6n–T30.6r
add no deletion, change no owner lifecycle, and add no retention configuration.
On an operating system without the supported filesystem-capacity primitive,
total and available bytes remain explicitly unavailable while component
inventory continues.
Resolver/caller canonical byte metrics have a separate platform fence: they
require the supported rooted nonblocking regular-file opener and remain typed
unavailable where it is absent, while physical component inventory continues.
A future bounded historical-publication policy requires a new ADR and
configuration contract; omission and numeric zero are not reserved as
destructive/default aliases for such a future key.


### Analysis units

`analysis_units` names at most one service scope for an exact repository. It
does not discover services, run a build, follow dependencies, or widen the
scope automatically:

```yaml
analysis_units:
  github.com/acme/monorepo:
    name: payments
    primary:
      - services/payments/src
    supporting:
      - contracts/payment.proto
      - services/payments/go.mod
      - services/payments/index.scip
    typed_index:
      kind: scip
      path: services/payments/index.scip
```

`primary` requires at least one exact file or directory. `supporting` may be
empty and is reserved for explicit declarations, generated sources,
module/workspace metadata, attribution inputs, and typed-index artifacts. Both
lists use complete repository-relative Git paths. They are sorted
independently for identity, so YAML order does not change the digest.

Names are non-empty tokens of at most 128 bytes using letters, digits, `.`,
`_`, and `-`. A scope admits at most 128 combined path entries and 64 KiB of
combined path bytes. Repository keys are at most 1,024 bytes and must be valid
mirror names. Paths must be non-empty, clean UTF-8, slash-separated, relative,
and free of control characters. Empty or `.` paths, absolute paths, `..`,
backslashes, duplicates, and ancestor/descendant overlaps across either list
fail startup. A directory selection includes its regular-file descendants at
every indexed revision; no unlisted sibling is implied. A selected path that
is missing or resolves to a symlink, gitlink, or other special entry in HEAD
or any allowlisted revision refuses the complete replacement.

The stable `analysis-unit-v1` digest is SHA-256 over a domain separator plus
canonical JSON containing the schema, repository, unit name, sorted primary
paths, and sorted supporting paths. Source commits and revision selectors do
not enter that stable unit digest. On a successful index, phebs atomically
stores the unit state beside the exact indexed HEAD and allowlisted revision
set. A name or path change therefore queues a replacement even when HEAD is
unchanged; removing the entry queues a replacement that returns the repository
to unscoped state.

For a configured repository, `phebs-focused-index` receives only these
selected immutable blobs and status reports
`search_index_posture: focused`. The same exact scope must exist at HEAD and
every configured `rev:` lane; the unit digest remains stable while the
generation digest changes with the ordered revision set. Phebs never falls
back to whole-repository input when a focused build refuses.

Existing repository-root `index.scip` input is not relabeled as scoped; status
continues to report `typed_index_posture: repository-root-unbound` unless
`typed_index` explicitly names it. The only supported kind is `scip`, and its
path must be an exact `supporting` entry; selecting a parent directory does not
implicitly designate a typed index. The designation does not change the stable
unit digest because the artifact path is already part of semantic scope, but
it does change candidate-generation identity. A missing, special, stale, or
out-of-unit designated artifact refuses the focused typed-input publication.
Every SCIP document must also resolve inside the unit; phebs never falls back
to a repository-root `index.scip` for a focused repository.

Changing or removing `typed_index` keeps the semantic unit digest stable but
invalidates the previous candidate pointer and any current evidence carrying
the old candidate receipt. Code navigation and typed evidence remain
unavailable until the index → candidate → extraction chain publishes the new
designation; phebs never serves the old typed artifact during that interval.

Candidate planning records the committed unit membership of every planned
input and refuses stale or mismatched scope before extraction starts. Local
contract, field, topic, consumer, attribution, and implementation
readers replay only unit records and publish under the exact repository,
indexed HEAD commit, unit digest, and evidence domain. Changing the unit at the
same commit therefore cannot reuse or supersede evidence from the prior unit.
Repository-overlay caller candidates remain separately labeled planning input
for T30.6; they do not widen focused search or local evidence.

There is currently no production/test search split or Go-test overlay setting.
An exact `*_test.go` path admitted by the configured unit remains in focused
search. Candidate v4 stamps ordinary records with
`source_lane: base|go_test`; an exact `_test.go` suffix wins even under a
generated, mock, fixture, or `testdata` path, and every other ordinary
candidate is `base`. For repositories with a committed non-empty analysis unit,
focused local evidence now consumes only `base`; coverage and bounded receipts
report the excluded source-file count and declared bytes. Focused SCIP field
readers still validate the complete designated typed artifact, then remove
exact `_test.go` documents before source reads or joins and report their
excluded document/definition/occurrence counts. Repositories with an empty unit
digest record the lane but retain shipped whole-repository extraction
behavior. T30.6h will consume the retained lane classification for caller-leaf
planning. The source lane is not semantic unit scope, does not change the
stable unit digest, and is not a search configuration surface. There is no
setting that overrides the path-derived classification.

Repositories absent from `analysis_units` retain whole-repository indexing and
extraction. Their exact evidence scope has an empty unit digest, and their
legacy root `index.scip` behavior remains available. Migrated historical
whole-repository publications remain readable by their original commit and
empty-unit identity, but never satisfy a focused lookup.


### Service catalogs

`service_catalogs` selects at most one normalized
`phebs-service-catalog-v2` JSON authority for an exact repository. This is an
explicit ingestion boundary, not discovery: phebs does not scan directories,
run a build, read deployment configuration, or invoke an authority adapter to
invent services. The JSON file contains the complete accepted, proposal,
conflict, rejected, membership, optional override, and unowned projection.
One map entry therefore cannot express two competing base authorities or an
implicit precedence order.

Both source kinds use an absolute, clean path to a non-symlink regular local
file. The path is not a secret field and does not expand `${ENV}` or `~`.
The explicit `id` must equal `authority.id` in the JSON:

```yaml
service_catalogs:
  github.com/acme/monorepo:
    kind: committed
    id: build-catalog
    path: /srv/phebs-catalogs/acme-monorepo.json

  github.com/acme/other-repo:
    kind: operator
    id: platform-catalog
    version: "2026-08-04.1"
    path: /srv/phebs-catalogs/other-repo.json
    runtime: v3
```

`runtime` is closed to `v2` and `v3`; omission means `v2`. The `v3` value is
the explicit operator opt-in for the segmented catalog/state/search/
relationship runtime and requires provisional protobuf or Thrift extraction;
without one of those relationship-capable packs, configuration validation
refuses a requested v3 transition because no complete relationship target can
be built. After the first selector commit, startup also refuses if all
relationship-capable packs are disabled, including when YAML requests v2:
reversal and later mutation still require the complete holding authority. A
complete v3 candidate alone never changes product reads. Phebs keeps serving
the selected v2 authority while it builds and verifies every v3 target, then
changes all service-aware consumers at one durable selector CAS. Removing
`runtime: v3` performs the inverse operation:
v3 remains selected until a complete v2 target is rebuilt and verified, so a
missing or stale reverse target refuses instead of falling back or moving only
one pointer. Once the compatibility floor exists, an explicit v2 target is
accepted only when its immutable catalog can also reconstruct the holding v3
authority needed for a later safe mutation; a v2-valid shape outside the v3
envelope refuses before the selector changes.

Each selected runtime records a monotonic repository-local revision and the
exact catalog, state summary, search generation, and relationship root. A
restart accepts only a selector whose complete target still validates; a
corrupt or incomplete selected target stops startup before HTTP or MCP serves.
In-flight reads final-confirm the same selector revision after their ordinary
authorization and authority fences; compatibility-mode v2 reads final-confirm
that the selector is still absent. The store keeps layered irreversible
compatibility floors. Writing the first selector raises the T41.9 floor so an
older binary cannot ignore the selection. Opening the data directory with
T41.10 or later also raises the source-generation floor once that migration
commits, even when no selector exists and even if later startup work fails, so
the immediately preceding binary cannot misread the versioned v3 source
identity. Backup and restore carry and
revalidate the same selector and floors; neither operation changes the
evidence release posture.

A `committed` catalog's JSON uses the repository's exact indexed HEAD commit
as `authority.version`; configuration omits `version` because the indexed
commit supplies it. The normalized JSON is a selected projection of that
commit, not a catalog file recursively required to contain its own Git commit
ID. The selected bytes are still operator-supplied: T33.2 verifies the declared
HEAD fence and canonical byte immutability, not that the bytes exist in or
equal a blob from that commit. Reading an in-repository blob remains a separate
automatic-authority-adapter decision. An `operator` catalog uses the explicit
configured opaque `version`, which must equal its JSON authority version. A
selected catalog may carry the one optional versioned operator override defined
by the JSON contract. Reusing an authority/override version with different
canonical catalog bytes is refused.

Before publication, phebs streams the exact indexed commit's regular-file Git
tree once. Every catalog membership and unowned placement must resolve to at
least one regular file. Each regular file must be covered by an accepted
membership or an explicit unowned placement, never both. Proposal, conflict,
and rejected memberships retain provenance and must resolve, but they do not
become accepted authority; a proposal-only file must therefore also remain
explicitly unowned. File mode, blob object ID, and path enter the census
digest. Symlinks and gitlinks are not regular census members and cannot
satisfy a selected placement.

The catalog, source commit/census, and provenance form one immutable generation
stored in SurrealDB. A separate monotonic current revision records each actual
pointer transition. Invalid JSON, admission-limit refusal, a census gap, stale
HEAD, missing input, same-version byte change, or store failure leaves the
prior complete authority unchanged. Repositories reconcile independently at
startup, so one refusal is logged without preventing unrelated repositories
from publishing. A completed index run retries its repository's catalog after
the existing candidate handoff. An exact v2 retry rereads only the bounded
selected JSON and strict store rows; it does not repeat the Git census.

When no `service_catalogs` entry exists, an already indexed
`analysis-unit-v1` state imports deterministically as one accepted service.
Its existing name becomes the service key/display name, the exact v1 digest is
preserved, primary/supporting paths and an exact typed designation become v2
roles, and every other regular file becomes an exact unowned record. The
legacy repository/index state remains side by side and readable; a failed v2
replacement cannot relabel it. The unchanged 12,000 distinct-path admission
cap applies, so a legacy import with too many exact unowned files refuses while
the existing v1 pipeline remains authoritative. If both authorities exist,
removing the repository's `service_catalogs` entry makes the next reconcile
publish the deterministic v1 import as a real new current-pointer transition;
the prior v2 generation remains immutable but is no longer current.

Each current catalog also reconciles one independently fenced lifecycle row per
service key. A service-local desired digest binds the key's incarnation and
changes for its exact source or own record/memberships, not for a sibling-only
catalog edit. Accepted services begin
`unavailable` until an exact active generation is published; later exact
transitions may be `current` or `stale`, conflicts stay explicit, and rejected
or omitted prior keys retain removed tombstones. Re-adding a removed key mints
the next incarnation and never inherits its prior active identity. Catalog and
state publication are consecutive transactions: a crash between them makes
state reads unavailable until the exact startup/index retry repairs the point
summary; it never serves a mixed catalog/state view.

T33.4 registers authorization-first read surfaces over this state. HTTP
`GET /api/services?repository=...` returns a service-key-ordered page and
`GET /api/service?repository=...&service_key=...` returns exact detail; MCP
provides the identical `list_services` and `get_service` projections. List
pages default to 50 and cap at 100. Removed tombstones are excluded unless
`include_removed=true`; optional `status` and `disposition` filters are closed
to the catalog/lifecycle enums. List rows expose membership, role, and distinct
path counts but no paths. Exact detail alone returns successors and membership
triples, bounded by 128 distinct paths, 64 KiB of distinct path bytes, 640 role
records, and the existing 4,000 aggregate-successor ceiling. Both transports
cap responses at 1 MiB and cursors at 16 KiB.

Each inventory request scans and verifies at most 500 service-key-ordered rows
through the existing repository/key seek index, applies the optional filters
in memory, and returns at most 100 services. A sparse filter may therefore
return an empty page with a nonempty continuation. Follow the cursor until it
is empty; an empty page does not prove that no later service matches. This
bounded scan avoids both a retained-tombstone-wide filter query and new
write-time status/disposition indexes.

Repository authorization runs before filters, cursors, catalog/state counts,
or memberships. Missing, deleting, and hidden repositories therefore share one
not-found result. A cursor binds the permission projection, query/order/filter,
catalog generation/revision, summary digest/revision, and last service
key/incarnation; any authority, lifecycle, permission, or removal/re-add
transition refuses continuation. Building a page or detail strict-decodes the
admitted catalog once; the final response fence rereads only the catalog
pointer and state summary. Neither surface reads Git, blobs, shards, or source
content. The capability-gated repository → Services directory now consumes
these same bounded projections, retains its exact request in the hash route,
and labels paths and successors as source-free catalog metadata. It adds no
configuration key and never makes a runtime-relationship claim. T34.3 owns
real active physical generation transitions, and T35 owns retained-generation
GC.


### Signed pack-release selection (T48.2, T48.4)

`release_selection` is the only path into the ordinary/released admission set.
Omit the block, or leave `path` empty, and phebs uses the signed records shipped
in its own release package, if there are any (see
[Release package default](#release-package-default-t486)). A development build or
any binary without that layout admits no released pack and adds no pack work.
`package_default: off` keeps every install dark without reading anything. Toggling a
provisional `experimental:` extraction switch is never a route into this set:
those switches register experimental-dark extractors, which a released record
later governs and replaces rather than joins.

```yaml
release_selection:
  path: /etc/phebs/pack-releases
  artifacts_path: /etc/phebs/pack-artifacts
  keys:
    - id: release-signer
      public_key: "base64-ed25519-public-key"
  revoked: []
```

`path` is a directory of signed `PackRelease` JSON records. It must be
absolute, clean and unpadded, so a selection never resolves against the process
working directory. `keys` is the ed25519 trust anchor: each `id` must match
`[A-Za-z0-9._:/-]{1,256}` and be unique within the ring, and each `public_key`
must decode to a 32-byte ed25519 key. The ring is never populated from a
record's own key material. `revoked` is the operator's suspension and rollback
control, documented under
[Pack-release status, expiry, suspension and rollback](./OPERATIONS.md#pack-release-status-expiry-suspension-and-rollback-t484).

`artifacts_path` is the directory holding the card, manifest and validation
artifacts the admitted records reference. It must be absolute, clean and
unpadded, and a non-empty `path` requires it. At the same startup boundary it
is censused once — one flat directory of regular files, at most 1,024 entries,
at most 1 MiB per artifact and 64 MiB in total — and the referenced-artifacts
root digest and the resolver each record is checked against are derived from
the bytes actually present, never from an asserted value. The field is inert
while `path` is empty, so an artifact directory can be staged before its
release records arrive. The directory must be flat and non-symlink; each regular file has a bounded release identifier
as its single-segment name, with no spaces, newlines or path separators.
Binding derivation is skipped for a wholly withdrawn selection; an unavailable
artifact directory cannot defeat suspension or revocation.

#### Release package default (T48.6)

A published release package lays out its runtime beside its signed records:

```text
<package>/runtime/phebs
<package>/packs/selection/*.json
<package>/packs/artifacts/*
```

When `path` is empty, startup resolves the running executable, following
symlinks, so a link such as `/usr/local/bin/phebs` still finds its package. It
then looks for `packs/selection` in the parent of the executable's directory.
If that directory is present, the records load exactly as a configured `path`
would. `packs/artifacts` is the artifact census, and the trust anchor is the
in-tree release key ring, not a configured `keys` list. Startup logs one line
naming the package directory. `revoked` still withdraws packs.

```yaml
release_selection:
  package_default: off   # "auto" (the default) or "off"
```

| Case | Result |
| --- | --- |
| `path` configured | the configured selection and `keys` govern; the package is ignored |
| no `packs/selection` beside the executable | dark; one directory stat, no other read |
| `packs/selection` present, `packs/artifacts` missing | startup refuses |
| either directory is a symlink or not a directory | startup refuses |
| a record signed by a key outside the in-tree ring, or a tampered record or artifact | startup refuses |
| `package_default: off` | dark; no executable lookup and no read |

Every record still binds the exact running executable and the complete artifact
census. A package therefore admits only packs signed for the binary it ships.

Strict parsing refuses an unstable or half-configured gate before startup ever
reaches it:

| Refused while parsing | Why |
| --- | --- |
| `path` relative, `.`/`..`-bearing, or padded | it would resolve against the process working directory |
| `path` set with an empty `keys` | no record could ever be admitted, so the gate is configured but inert |
| `path` set with an empty `artifacts_path` | no load could ever be bound to the artifact bytes actually present |
| `artifacts_path` relative, `.`/`..`-bearing, or padded | it would resolve against the process working directory |
| `keys[i].id` empty, outside the identifier grammar, or duplicated | the trust anchor would not be a stable identity |
| `keys[i].public_key` not base64, or not 32 bytes | not an ed25519 verification key |
| `revoked[i]` empty, outside the identifier grammar, or duplicated | a revocation must name something a signed record's `release_id` could actually carry |

Startup then reads the directory once, at this admitted boundary, and never on
a request, sync, or per-query path. Every record present must verify, so a
malformed or non-canonical record, an unknown or foreign signing key, a
mismatched digest, an unsupported schema or
component version, a non-regular or symlinked `*.json` entry, an oversized
record, more than 1,024 directory entries, or two records naming one pack at
the same `release_version` refuses startup rather than being skipped. That is
deliberate: an unverifiable record claiming a higher `release_version` could
otherwise suppress the record that legitimately governs its pack.

Per pack, the record with the highest `release_version` governs. Only a
governing record that verifies, is unexpired and applicable, and carries the
`released` lifecycle status is admitted — and only when its pack identifier is
bound to a fixed in-tree recipe compiled into this binary. A verified released
pack with no bound recipe is an unresolved release inconsistency and refuses
startup rather than silently admitting nothing, so a released authorization can
never outrun its implementation. A governing record in any other status, or
a governing released record whose validation has expired or whose approval
lies in the future, withdraws its pack instead of refusing the server; a
superseded record's expiry has no effect. See
[Pack-release status, expiry, suspension and rollback](./OPERATIONS.md#pack-release-status-expiry-suspension-and-rollback-t484)
for the statuses, what each permits, and how a withdrawal is observed.

The load bindings are never asserted by a record or by configuration: at the
same admitted boundary phebs derives them from present fact. The running binary
contributes its exact 40-hex source commit, its executable digest, its
toolchain digest, and the content digest of its in-tree pack-recipe registry;
`artifacts_path` contributes the referenced-artifacts root and the artifact
resolver, both computed from the bytes actually present. A governing `released`
record must name exactly those values; a record signed for another binary,
toolchain or artifact set refuses startup with an unresolved-reference or
digest-mismatch cause rather than loading approximately. A fixed in-tree recipe
is necessary but admits nothing without its applicable verified selection.

### Independent protobuf Atlas admission (T49.3)

Select `phebs.protobuf.contract` to admit `proto-contract` alone (`@5.0.0` since
claim 1.1.0, PHEBS-50) through
the signed release path. It enables protobuf declaration discovery/detail in
Atlas and its HTTP/MCP tools; caller, implementation, field and Impact evidence
remain unavailable unless independently admitted. No experimental switch is
needed. Production signing is pending the existing unavailable Linux key; the
compiled binding alone is not a production release.

Caller Map separately carries the same declaration extractor for its discovery.
Selecting both parses the declaration domain once. Withdrawing standalone Atlas
preserves that discovery while Caller Map remains admitted; withdrawing Caller
Map preserves standalone Atlas. Thrift and Kafka retain their own selections.
Every selected record must match the new binary's actual implementation identity.


### Independent caller-comparison admission (T50.2)

Ordinary comparison requires an applicable signed
`phebs.grpc.caller.comparison` claim and the independently admitted
`phebs.grpc.caller.go` recipe. The former selects no extractor by itself.
Withdrawing either withdraws ordinary comparison; withdrawing only comparison
keeps Caller Map available. The first supported claim accepts two protobuf
endpoint identities and rejects Thrift/mixed pairs as unavailable before
publication reads. This restriction also governs mixed released/provisional
configurations when the comparison claim is admitted.

Provisional protobuf/Thrift switches retain the explicit experimental comparison
path. Neither ordinary Caller Map nor Atlas admission enables comparison alone.
T50.3's separate quality/operating result and production signature remain pending;
this binding and its test keys do not constitute a production release.

### Caller Map activation and recipe admission (T47.3)

Caller Map's ordinary configuration is a signed `release_selection` record for
its recipe identity `phebs.grpc.caller.go` ("Exact Go gRPC callers" in
[PROTO_GRPC_PACK_CARDS.md](../PROTO_GRPC_PACK_CARDS.md)); it has no separate
configuration key. The recipe keeps the T47.2a Go / gRPC-Protobuf caller
algorithm (`grpc-caller` 1.6.0, schema `t20-caller-v1`) and uses the distinct
released admission version `1.6.0-released.1` (T47.5). Its fixed in-tree
extractor set carries protobuf declaration discovery with the caller
extractor, because resolved callers are attributed through
repository-committed declaration lineage, so a released Caller Map does not
depend on the experimental protobuf umbrella being switched on.

Activation follows the exact registered extractor set, never a request or a
query: Caller Map is enabled exactly when at least one caller-adapter domain
is registered, whether admitted through the experimental-dark switches or
through a verified signed record under `release_selection`. This supersedes
the T48.4b startup-matrix statement that Caller Map discovery needs a
provisional switch.

What a released Caller Map serves, and what it does not:

- **Caller Map** and the **Contract Atlas** discovery it is selected through
  (`contract-caller-map`, `contract-atlas`, and the MCP operation-search and
  caller tools). The Atlas surface is not yet narrowed to the operations
  Caller Map needs: a released Caller Map exposes the whole declaration
  catalog its declaration extractor produces. Narrowing it to the necessary
  discovery subset is owned by Epic 49, whose Atlas-wide promotion stays
  independent.
- **Not** the experimental evidence products. Proof bundles, Contract Impact,
  Thrift-field references, Kafka topic usage and compatibility are served
  only while a provisional extraction switch is on, because those switches
  are their only admission.
- **Not** caller comparison. Comparison is admitted only by the protobuf or
  Thrift provisional switch, and never by Caller Map's activation. Once
  admitted, it compares whichever caller adapters are registered, so either
  switch beside a released Caller Map also compares the released gRPC
  callers. [Epic 50](../BACKLOG.md) owns comparison's production promotion
  and any narrowing.

The compatibility decision for existing configuration is that nothing is
silently reinterpreted as released authority:

- The `experimental.provisional_*` switches keep exactly their current
  meaning: they register experimental-dark extractors, never released ones.
- When a released record later governs a domain one of those switches
  registered, the released recipe replaces the dark registration for that
  domain; no configuration key is renamed, deprecated, or promoted.
- `release_selection` remains the only path into released admission.
- Published experimental generations cannot become released evidence. The
  released caller admission version changes both the candidate policy and
  caller extractor-set/generation digests. Existing read fences refuse an old
  publication, and startup reconciliation queues replacement before retiring
  incompatible authority. Existing immutable source and publication rules
  govern the newly generated result; the extraction algorithm is unchanged.

The in-tree recipe is bound, but ordinary activation still requires an
applicable signed Caller Map record verified against the running binary and
artifact directory. An absent, expired, revoked or suspended selection admits
no released caller. The proposed integration-qualified card, manifest,
validation and unsigned template are under `spike/t475/release`; they are not
a production signed selection. Ben's 2026-10-17 acceptance amendment permits
bounded integration-test qualification without completing the optional blind
label round; it supplies no independent precision/recall result.

Rollback and revalidation reuse the release lifecycle exactly: the operator
revokes a `release_id` through `release_selection.revoked`, or a suspension
or expiry withdraws the pack, and the bounded `pack_id=cause` startup log
line documented in
[Pack-release status, expiry, suspension and rollback](./OPERATIONS.md#pack-release-status-expiry-suspension-and-rollback-t484)
makes the withdrawal observable. Restart revalidates from the directory, no
older record replaces a withdrawn one, and the dark path stays available for
development. Missing, stale, or failed generation input keeps its visibly
unavailable read states described in
[Product workflows](./WORKFLOWS.md#evaluating-a-separated-idlsource-monorepo).

The declaration identity follows the T49.1 contract: Caller Map matches the
frozen single-declaration-repository lineage family of
[PROTOBUF_DECLARATION_IDENTITY.md](../PROTOBUF_DECLARATION_IDENTITY.md) §7,
and a canonical identity is a prefix-disjoint family owned by a separate
ticket — Caller Map never silently reinterprets one family as the other.

Steady-state cost: zero additional work per query, request, sync tick,
retry/no-op, or publication transition — the extraction, resolver, caller
and publication services and the exact readers, cursors, citations, and
source/generation fences are unchanged. Startup and restart add one boolean
projection of the already-constructed registry, one closed OR of two
existing configuration booleans for comparison, and one closed OR of the four
provisional switches for the proof service: no new lock, no
cache-invalidation path, no file read, hashing, child process, or bounded
memory and disk cost. Activation remains gated until T47.5 promotion, with
the T47.4 operating acceptance separate.

### Signed protobuf field references (T51.2)

An applicable verified `phebs.protobuf.field.go` claim `1.0.0` selects only the
committed Open-API protobuf field reader `1.4.0-released.1`. It requires a
repository-root committed `index.scip` declaring scip-go0.2.7/UTF8, proto3,
protoc-gen-go1.36.11/protoc5.27.1 generated headers and exact matching source
and descriptor field identities. The headers describe committed inputs;
they do not attest a generator execution. Missing SCIP remains an explicit gap;
unsupported or conflicting inputs refuse without partial facts.

The pack exposes `find_proto_field_references` and `find_field_references`
through HTTP/MCP, exact citations and immutable proofs. Use the exact
SCIP-package lineage from permitted field evidence; a declaration lineage is a
different family. Field 0 and Thrift require separately enabled provisional
support. This recipe supplies no automatic identity bridge, consumers, Impact
or compatibility product. Existing signed-selection expiry/revocation and
restart behavior applies. T51.3 operating qualification and production signing
remain pending; registration supplies no unsigned activation.

### Authentication

Authentication is always required for the UI, application API, and MCP. A
fresh installation has three supported enrollment paths:

1. **Interactive setup:** configure neither `bootstrap_user` nor OIDC. Copy
  the ephemeral setup token from the local startup log into the UI's
   first-run form. The first account is an administrator.
2. **Bootstrap user:** provision the first administrator from config:
  ```yaml
   auth:
     bootstrap_user:
       email: admin@example.com
       display_name: Phebs Admin
       password: "${PHEBS_BOOTSTRAP_PASSWORD}"
  ```
   The password is used only when the first user is created and is stored as
   an Argon2id hash. Remove the block afterward; changing it does not rotate
   the existing password. If users already exist and the configured email is
   absent, startup fails instead of creating a surprise administrator.
3. **OIDC:** configure one provider and use **Continue with SSO**. The first
  verified OIDC identity becomes administrator; later identities are regular
   users. The provider therefore owns enrollment policy for this single-tenant
   deployment.

Browser sessions persist in SurrealDB or PostgreSQL across restarts. The cookie is
`HttpOnly`, `SameSite=Lax`, `Secure` by default, and stores only a random
token whose SHA-256 hash is persisted. Unsafe cookie-authenticated requests
also require the per-session `X-CSRF-Token`, which the UI supplies.
Auth, API, MCP, documentation and metrics requests renew active sessions.
Concurrent folder reads extend the 30-minute idle timeout without changing
the session contents or extending the absolute lifetime. Public UI pages
and assets leave sessions untouched.

Login/setup
attempts reserve a per-client slot before password work (8 credential failures
per 5 minutes), and Argon2id work is globally capped at four concurrent hashes;
overload fails with `429` instead of growing memory without bound. By default
the client is the direct peer. Behind a reverse proxy, list every trusted proxy
hop CIDR, including the direct peer, under `auth.trusted_proxies`; forwarded
headers from all other peers are ignored, and trusted chains are walked from
the nearest proxy outward.

#### API keys and legacy migration

After signing in, open **Settings**, name a key, and copy the returned
`phebs_<id>.<secret>` token immediately; the secret is shown once and only its
SHA-256 hash is stored. Send it as `Authorization: Bearer <token>`. Keys are
individually revocable and their last-use time is recorded. Key creation
accepts an optional `expires_at` RFC3339 timestamp, which must be in the
future; an expired key fails authentication. Omitting `expires_at` (or sending
`null`) creates a key that never expires, and existing keys without an expiry
keep working unchanged. Key listing,
creation, and revocation require a CSRF-protected browser session; bearer keys
cannot mint replacements or revoke sibling credentials.

Named API keys are read-only. The `capabilities` JSON field remains for wire
compatibility and is always an empty array in current key metadata. Omit it
or send `[]` when creating a key; a nonempty selection is rejected. Existing
retired capability values are cleared on upgrade. Keys still inherit only
their owner's permitted read scope, never administrator or repository access
on their own. Browser-session mutations remain governed by their existing
CSRF, authorization, and ownership checks. Existing token secrets and hashes
never appear in key listings or `GET /api/auth/keys`; Settings shows a newly
created token only once. The copy action announces success after clipboard
completion, or keeps the token visible with a manual-copy instruction if
clipboard access fails. Copy the token before leaving or reloading Settings.

Existing `auth.api_key` deployments continue to work during migration. At
startup phebs imports only that key's hash as `Legacy config key`. Create a
named key for each client, deploy those tokens, then remove `auth.api_key`;
the next startup deletes the legacy key row. The legacy principal has no user
identity, has an empty capability set, and cannot manage named keys or perform
product mutations itself. An administrator can revoke the legacy key
through the API with `DELETE /api/auth/keys/legacy-config`; anyone else
receives the same not-found response as for any out-of-scope key id. The
revocation survives restarts: re-syncing an unchanged `auth.api_key` does not
resurrect a revoked key. Rotating the configured key clears the revocation,
and removing `auth.api_key` deletes the legacy row at the next startup.
Once this version has opened the store, a generation-named database event also
keeps that boundary fail-closed across an older binary reopen. The previous
legacy writer cannot replace the reserved row identity or recreate a deleted
legacy row, so its configured legacy bearer remains unavailable; current
binaries can still rotate, remove, and explicitly recreate the credential as
described above.
Existing named keys retain their tokens, hashes, identity, expiry,
revocation, and read behavior while retired capability values are cleared.
The startup migration records its exact generation and skips the key-table
backfill after completion. An older binary that encounters a later or unknown
capability-migration generation fails closed without overwriting that marker.

#### OpenID Connect

```yaml
auth:
  oidc:
    issuer_url: https://idp.example.com
    client_id: phebs
    client_secret: "${PHEBS_OIDC_CLIENT_SECRET}"
    redirect_url: https://phebs.example.com/api/auth/oidc/callback
    scopes: [groups]  # optional extras; openid/profile/email are automatic
```

Register the redirect URL exactly at the provider. Discovery happens during
startup and failure stops the server. The authorization-code flow uses PKCE,
state, and nonce, verifies the ID token and access-token hash when present,
and requires `email_verified=true`. Identities bind only to issuer + subject;
email equality never links an OIDC identity to an existing local or OIDC
account, and collisions fail closed. Anonymous authorization-flow
sessions expire after 10 minutes, starts are rate limited, and starting a new
flow never clears an already authenticated browser session. Issuer and
redirect URLs must use HTTPS except for loopback testing: discovery and the
JWKS travel over the issuer URL, and over plain HTTP anyone on the network
path could substitute their own signing keys.

When upgrading from v0.3.28, you can remove `allow_insecure_http: false`
from `auth.oidc`. Leaving it in place has no effect. If you used `true`,
switch non-loopback issuer and redirect URLs to HTTPS and remove the key
before starting the server. The server rejects `true` even with OIDC disabled.

#### OIDC access tokens for MCP clients

With `accept_bearer_tokens: true`, agents that already hold a provider
access token authenticate at `/api/mcp` without a per-agent phebs API key:

```yaml
auth:
  oidc:
    # ...browser-login fields above...
    accept_bearer_tokens: true
    bearer_audiences: ["https://phebs.example.com/api/mcp"]
```

The audience list is required: name the identifiers this Phebs MCP resource
is known by at the provider — its endpoint URL, or a name the provider issues
access tokens for. Do not list the `client_id`: ID tokens carry it as `aud`,
and config validation refuses it. There is no default.

At `/api/mcp` a `Bearer` token with the JWT `eyJ` prefix is verified against
the provider's JWKS (signature, issuer, expiry; RS256 and ES256 are both
accepted), must declare itself an access token (JOSE `typ` `at+jwt` or
`application/at+jwt`, case-insensitive; an OpenID Connect ID token or a token
without a `typ` is refused even from this issuer), must carry one of
`bearer_audiences` in `aud`, and
must resolve to a local user through the issuer+subject binding created by
a prior browser OIDC login. Without that binding, disabled users, wrong
audiences, and expired or foreign-signed tokens are all 401. Bearer tokens
never fall back to a session or an API key, keep the usual per-user
repository visibility, audit and analytics attribution
(`AuthMethod: "oidc_token"`), and authenticate nothing outside `/api/mcp`.
Browser sessions and API keys behave as before everywhere.

### Managed connections

To let administrators add, edit and remove connections from **Repos**, add
`managed_connections` to the private server YAML and restart an ordinary
server started with `phebs serve -config server.yaml` on PostgreSQL or
supervised SurrealDB.
For example, replace the sample repository and path with the ones you
intend to offer, and supply `GITHUB_TOKEN` to the server process.

```yaml
managed_connections:
  enabled: true
  sources:
    - name: work
      type: github
      repos: [acme/api]
      token: "${GITHUB_TOKEN}"
      exclude:
        archived: true
    - name: catalog
      type: git
      url: /srv/git/catalog
```

Each source name is an alias for one fixed target, discovery scope,
set of exclusions and optional credentials. Defining a source alone starts no sync.
An administrator can select any approved alias and see its target,
including an absolute local path, and its scope. Credentials stay on the
server. Approve only sources suitable for this installation's
[repository visibility policy](OPERATIONS.md#permission-aware-search).
Without `permissions`, all authenticated users can search indexed repositories.

- Use the provider fields below for GitHub, GitLab, Gitea or Git. For managed
  sources, remote URLs require HTTPS. Keep credentials in the provider
  fields. Omit URL user information, queries, fragments and percent escapes.
  Use repository names such as `acme/api` in selectors. Selectors and
  exclusion patterns reject URLs, `@`, `$`, control characters and blank values.
- A local Git source must name one clean absolute path, optionally with
  `file://`. Omit home shortcuts, wildcards and the filesystem root.
  Set `watch: true` only on a local Git **binding**. Leave it off the source.
- A binding pairs a unique connection `name` with a `source` alias. For
  hosted repositories, `exclude_archived`, `exclude_forks` and `exclude_repos`
  can add to the source exclusions. They cannot override them. Use up to
  32 additional `path.Match` globs of 256 bytes each on repository paths,
  for example `acme/legacy-*`. A single `*` does not cross a slash.
- With editing enabled, specify 1–256 sources. Source aliases and binding
  names use 1–64 lowercase ASCII letters, digits or hyphens. Each binding
  list (YAML and browser) holds up to 256 entries. Connection names must be
  unique across inline `connections`, `managed_connections.bindings` and
  browser entries. That is also their order of precedence for fetches.

The operator owns the sources, inline connections and YAML bindings.
The editor lists only browser bindings. Changing any part of the
`managed_connections` YAML requires a restart. Keep every source alias
referenced by an active binding. An unknown alias or overlapping ownership
prevents startup. See
[Managing connections on the Repos page](OPERATIONS.md#managing-connections-on-the-repos-page)
for previews, direct saves and the handoff back to YAML.

### `type: github` connections

```yaml
- name: github-personal
  type: github
  token: "${GITHUB_TOKEN}"   # PAT; omit for public repos only
  orgs:  [my-org]            # all repos of each org
  users: [bmeddeb]           # all repos owned by each user
  repos: [owner/name]        # explicit repos
  exclude:
    archived: true
    forks: true
    repos: ["*/*-mirror"]    # glob on owner/name
```

At least one of `orgs`/`users`/`repos` is required. The token is sent as a
bearer to api.github.com and injected into git fetches per-invocation — it is
never written into mirror config or the database. Rate limits are honored
automatically (the sync waits out `Retry-After` / `X-RateLimit-Reset`).

A `users:` entry naming the token's own account includes that account's
private repos: GitHub's public user listing omits them, so phebs additionally
lists the token owner via the authenticated endpoint and unions the two (a
fine-grained PAT restricted to select repositories still gets all public
repos). Other users list public repos only; private repos elsewhere are
reachable via `orgs:` or explicit `repos:` entries.

#### GitHub App auth

Instead of a PAT, a github connection can authenticate as an App
installation (higher rate limits, per-install scoping):

```yaml
- name: gh-app
  type: github
  app:
    id: 12345                  # the App's ID
    installation_id: 67890     # the installation on your org/account
    private_key_path: /etc/phebs/app.pem   # or private_key: "${APP_KEY_PEM}"
  orgs: [my-org]               # optional — omit selectors to sync every
                               # repo the installation was granted
```

`app` and `token` are mutually exclusive. Each sync run exchanges the App's
key for a fresh ~1-hour installation token (RS256 JWT, no cached state), so
tokens never go stale. Installation tokens have no user identity: `users:`
entries list public repos only under App auth. Without any selectors the
connection syncs exactly the installation's granted repositories.

### `type: gitlab` connections

```yaml
- name: gitlab-work
  type: gitlab
  url: https://git.example.com  # self-hosted base URL; omit for gitlab.com
  token: "${GITLAB_TOKEN}"      # PAT; omit for public projects only
  groups: [team/platform]       # all projects of each group, subgroups included
  users:  [dev]                 # all projects owned by each user
  repos:  [solo/tool]           # explicit projects by full path
  exclude:
    archived: true
    forks: true
    repos: ["*/*/sandbox-*"]    # glob on the full project path
```

At least one of `groups`/`users`/`repos` is required. Unlike GitHub, GitLab's
user listing is requester-scoped, so a token's own private projects appear
without special-casing. The token authenticates the API (bearer) and git
fetches (HTTP basic as the `oauth2` pseudo-user, injected per-invocation) —
it is never written into mirror config or the database. Rate limits are
honored automatically (429 `Retry-After`). Repos are named
`<host>/<full/project/path>`.

### `type: gitea` connections

```yaml
- name: gitea-forge
  type: gitea
  url: https://gitea.example.com  # required: base URL of the instance
  token: "${GITEA_TOKEN}"         # PAT; omit for public repos only
  orgs:  [acme]                   # all repos of each org
  users: [dev]                    # all repos owned by each user
  repos: [owner/name]             # explicit repos
  exclude:
    archived: true
    forks: true
    repos: ["*/*-mirror"]
```

`url` is required (there is no canonical hosted Gitea); at least one of
`orgs`/`users`/`repos` too. Listings are requester-scoped, so a token sees
its accessible private repos. The token authenticates the API
(`Authorization: token …`) and git fetches (HTTP basic, token as username,
injected per-invocation) — never persisted. Repos are named
`<host>/<owner>/<name>`.

### `type: git` connections

```yaml
- name: any-git
  type: git
  url: https://example.com/repo.git    # any clone URL: https, ssh, scp-like
```

Private HTTP(S) remotes use transient Basic auth:

```yaml
- name: private-git
  type: git
  url: https://git.example.com/team/repo.git
  http_auth:
    username: "${GIT_HTTP_USERNAME}"
    password: "${GIT_HTTP_PASSWORD}"
```

Both fields are required. Credentials are passed to each Git process and are
never written to the repo row, API, logs, or mirror config. HTTP URL userinfo,
query parameters, and fragments are rejected; migrate any
`https://user:password@host/repo.git` configuration to `http_auth`. SSH URLs
may retain a username such as `ssh://git@host/repo.git`, but not a password.

Local repositories use a quoted home-relative path, a plain absolute path, or
a `file://` URL. A home-relative path is portable across workstations:

```yaml
- name: my-project
  type: git
  url: "~/src/my-project"
  watch: true            # see [Connecting repositories](#connecting-repositories), watch mode
```

Phebs resolves that path through the account running the server and gives it
the stable repository identity `local/src/my-project`; Git and persisted clone
metadata receive the absolute path. Only exact `~/...` paths are supported.
There is no shell expansion or filesystem discovery: `~other/repo`,
`file://~/repo`, `~/../repo`, and paths containing `*`, `?`, `[`, or `\` fail
configuration admission. Use one connection per exact local repository.

Existing absolute and `file://` paths retain their historical full-path
identities, such as `local/Users/ben/src/my-project`. Changing an existing
connection from an absolute path to `~/src/my-project` intentionally creates
the portable identity; the previous row then follows the normal orphan and
`sync.cleanup_orphans` policy.



## Select the storage backend

Omit `storage` to use the supervised SurrealDB 3.2.0 child on local
SurrealKV. Existing configurations retain that default. Install the pinned
`surreal` executable on PATH. Explicit `storage.backend: surrealdb` accepts
no PostgreSQL settings.

[v0.3.30](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30) supports
PostgreSQL 18 for one Linux amd64 Phebs process with a dedicated database
on the same host. Use separate migration and runtime roles.

Use a persistent local directory. Git, indexes, manifests, workspaces and the
installation marker still need local disk. Backend changes require a restart.
Changing this field on an existing installation cannot transfer its data.
Use the [offline procedure](OPERATIONS.md#single-node-postgresql-server)
for installation, backup, recovery and migration.

For a private socket with peer authentication, map the operating-system
account to the allowed database role for each command. Restrict the socket
directory to its owner. Omit both TLS fields.

```yaml
storage:
  backend: postgresql
  postgresql:
    host: /run/phebs-pg
    port: 5432
    database: phebs
    max_conns: 6
```

For TCP, see the [complete TLS example](../../deploy/postgresql/phebs.yaml).
Use a single hostname matching the certificate, a trusted absolute PEM
`root_ca_file` up to 1 MiB and a `password_env` containing the **name** of
an environment variable. Supply only the credential for the current role.
Keep the mode 0600 config, trust root and environment outside Git. A DSN
or inline password is invalid. Set `max_conns` to 1–64. Reserve one
additional owner connection and another for a live backup. Use loopback
TLS on the same host and check [measured costs](../../PLAN.md#phebs-96-postgresql-operating-cost-comparison)
before using TCP. Exact accounting is unavailable with PostgreSQL.

## Connecting repositories



### Sync lifecycle

At boot, phebs ensures one pending sync job per configured connection. A sync
resolves the connection to repo rows, mirrors each
repo into `$DATA/repos/<host>/<path>.git`, and chains an indexing job per
synced repo. Re-syncs are incremental (`git fetch --prune`).

Beyond boot, syncs happen when:

- a **watched** local repo's HEAD moves (see below);
- the **re-sync cadence** fires (`sync.resync_interval`, default `1h`, `"0"`
disables): every remote connection is re-synced, collapsing overlap into
one pending successor — local repos are covered by boot and watch instead;
- a **push webhook** arrives (see below);
- you press **Reindex** in the UI or call `POST /api/reindex` (re-index only);
- phebs restarts.



### Push webhooks

`POST /api/webhook` turns code-host push events into targeted fetches — the
changed repo is fetched and reindexed without waiting for a poll, and without
re-listing the host:

```yaml
webhook:
  secret: "${WEBHOOK_SECRET}"   # required to enable the endpoint
```

Point a GitHub (or Gitea — it sends GitHub-compatible headers, verified live)
webhook at `https://your-phebs/api/webhook` with content type
`application/json` and the same secret. Payload signatures
(`X-Hub-Signature-256`) are verified in constant time; the endpoint does not
exist unless a secret is configured, and it ignores pushes for repos phebs
doesn't know. `repository` and `installation_repositories` events (repo
created/deleted/renamed, App grants changed) re-sync the remote connections
so membership catches up. GitLab webhooks use a different scheme and are not
yet supported — the re-sync cadence covers those.

### Watch mode (local repos)

`watch: true` on a local git connection—absolute, `file://`, or quoted
`~/...`—makes phebs poll the resolved repo's HEAD and each configured
allowlisted ref (every ~3 s), then re-sync + re-index whenever one moves.
**HEAD commits, branch switches, and allowlisted branch/tag moves trigger
reindexing; uncommitted working-tree edits and non-allowlisted feature branches
do not.**

Watched mirrors **follow the branch you have checked out** — switch to
`feature`, commit, and search reflects `feature`. A detached HEAD (mid-rebase,
bisect) keeps the last good index until you land somewhere.

End-to-end latency is roughly `watch tick (≤3 s) + poll_interval + index time`. With `sync.poll_interval: 1s`, a commit is searchable in ~1–2 s.

At startup the boot sync covers every connection; the watcher's first tick
only queues another sync when the mirror does not already match the source.
A commit on top of an indexed repository is indexed as a zoekt delta: only
the changed files are rebuilt, and unchanged shards are shared with the
previous search generation. A full rebuild still happens for the first index,
after many deltas or tombstones (compaction), when a delta cannot be applied,
and for an administrator **Reindex**.

### Orphans and cleanup

A repo no connection claims (you removed the connection or narrowed its
filters) is flagged **orphaned** on the Repos page and in `/api/repo-status`.
By default orphans are kept. Set `sync.cleanup_orphans: true` to delete their
rows, mirrors and index shards after discovery confirms ownership. Review
[cleanup and retries](OPERATIONS.md#checking-reconciliation-and-recovering-a-reload)
before enabling deletion. Every startup audits repo
rows, mirror configs, and shard metadata even when deletion is disabled. It
scrubs legacy URL credentials, hides invalid/unsafe legacy rows, and repairs
DB/shard revision mismatches by forcing a new index. Any audit, quarantine, or
repair failure stops startup so unverified state is never served. Destructive cleanup remains gated by `cleanup_orphans` and only
touches validated, non-symlinked paths under the data directory.

## Managed typed-index contract (T45.2)

Managed indexing remains unavailable in ordinary runtime: this ticket defines
an internal contract, not a configuration switch, worker or HTTP/MCP endpoint.
The accepted initial profile is Bazel/rules_go/scip-go. Its sealed reduced
configuration stays `linux/arm64`, with skip-tests/skip-implementations and
generated documents omitted. Execution admits the live Linux host, `arm64` or
`amd64`. Existing
committed-SCIP navigation keeps its behavior. T45.3 must supply the generated
lane and canonical ordering before generated coverage can advance; T45.4 owns
the executor and T45.5 the routed reader.

A managed build executes repository-controlled build logic. It is not a pure
source extractor, and ordinary repository visibility never grants execution.
Future API adapters must pass authenticated administrator authority separately
from request JSON and load authoritative HEAD, repository incarnation, source
generation and current operator profile epoch from trusted server state.
No browser input can provide executable paths, shell commands, environment,
rc content, cache locations, credentials or tool identities. Profiles are
operator-owned; every tool/image/config/resource/prehydration identity is
bound. Profile replacement requires an atomic durable epoch increment even
when values repeat (A→B→A); request retries retain their exact idempotency key.
The executor must recheck authority at transitions and before publication.

Profile and request JSON use exact schema field spelling/order and explicit
fields, including empty optional values; whitespace is accepted. Unknown,
duplicate, omitted, case-aliased or malformed fields refuse. Profile metadata
is bounded to 16 KiB, requests to 8 KiB and source-free progress to 512 bytes.
Do not put raw tool errors, source, credentials or paths in progress reasons.
Reported elapsed time can exceed the 300-second limit when describing a
watchdog refusal; this never increases the execution budget.

The measured execution envelope stays fixed:

| Resource | Limit |
|---|---:|
| Memory | 4,533,092,352 bytes |
| Scratch | 4,573,403,136 bytes; 262,144 inodes |
| Tasks / descriptors | 294 tasks; 128 descriptors per process |
| CPU | 200,000 / 100,000 microseconds (2 CPUs) |
| Wall | 300 seconds |
| Worker output / SCIP | 16,777,216 / 2,285,819 bytes |

Scratch requires ext4 with verified direct I/O and request-private custody;
network egress and remote/shared caches stay denied. Ambient system, home and
workspace bazelrc discovery is disabled. The sole optional copied rc is the
exact resolved line `build --compilation_mode=fastbuild` plus newline, with a
bound SHA-256; imports, extra configuration, command substitution and overrides
refuse. Tool and launcher paths and argv recipes are Phebs-owned.

Planning checks tool-process quiescence before reclaiming the private Gazelle
compiler cache. A graph that never creates that cache has nothing to reclaim;
absence is accepted only beneath a canonical existing directory ancestor.
Aliases, dangling links and unexpected entries still refuse. An absent cache
is not created, and an existing cache retains its inventory and deletion limits.
Neutral preparation post-run sealing requires the host completion receipt bound
to the exact returned result and configured run/executable/image identities.
Container removal is a host observation; a worker result cannot attest it.

The immutable prehydration manifest retains the reviewed importer ceilings:
16 MiB of metadata, 50,000 files, 20,000 directories, 256 MiB per file and
2 GiB total. It is digest-bound and rejects unsafe/duplicate/file-directory
colliding paths. These are validation bounds, not evidence that every shape
fits execution capacity. Before either Bazel planning or member execution, T45.4 must reserve capacity, copy
and verify every declared file and mode into new private immutable inputs,
reject undeclared files/links, verify tools/image/rc and actual policy, and
produce trusted preparation evidence. `ValidatePreparation` checks that bound
evidence; a caller-supplied boolean is not proof of filesystem or containment
facts. This contract performs no copy or sandbox launch itself.

Every workspace, input copy, cache, server/worker state and output path derives
from the exact request digest beneath `typed-index/attempts/`. Lifecycle must
inventory that custody on success, refusal, cancellation and restart. A planned
successor binds its exact original request and sealed package-load map; changing
any source, profile, tool, universe or idempotency field invalidates that link.
Disabled contract admission returns before decoding, hashing or inventory;
there is no default poller, startup scan, child or publication work.

The prospective executor's bundle also binds its fixed executable
`phebs-typed-worker` entry and non-executable `typed-host-tools.json` metadata
(at most 1 KiB). The latter uses schema `phebs-typed-host-tools-v1` and a
`mkfs_sha256` digest. It cannot select a host path or command; native preparation
still verifies the compiled formatter path. These local contracts do not enable
an executor or replace verification of the private input copy.

For neutral native preparation, the offline input check binds the test binary
to both executable bundle entry paths before staging, and remote dispatch
rehashes both staged helpers before spending its one shot. The final cmd helper
remains a separately verified postrun substitution.

If neutral native preparation stops with supervisor exit 125 and
`site=allow_live`, the supervisor rejected the live allowance before reading
controls or starting a worker. The next diagnostic distinguishes a boot-ID
read or mismatch, time-namespace stat or mismatch, BOOTTIME read, and
allowance-window refusal with fixed, value-free tokens. A token identifies the
failed check, not the underlying host cause. Preserve the spent stage and
its records; another native attempt requires a fresh ID and scoped decision.
The fresh attempt's own supervisor live check is the clock-domain admission
gate. A host check or a separate container cannot prove the next container's
clock identity.

In the prep-12 neutral attempt, `site=allow_nsdiff` meant that the supervisor
read the expected boot ID but its container time-namespace device or inode
differed from the sealed host identity. It stopped before controls or worker
admission and produced no result or receipt. Docker 29.5 enables private
container time namespaces by default on supported kernels; the observed VM
ran Docker 29.5.2 without a `time-namespaces` override. This is the likely
host cause, not a reason to weaken the required common clock domain. Docker's
daemon-wide `features.time-namespaces=false` is a candidate host setting; it
requires a separate host change and verification before another native
attempt. The spent stage was later freed by exact guarded cleanup; its sealed
STOP evidence remains retained.

The dedicated neutral VM now has that exact feature set to `false`. Its
replacement config passed `dockerd --validate`, one Docker restart succeeded,
and the daemon reports the override with no containers present. The spent
prep-12 attempt was not rerun; a fresh attempt must still pass its own
supervisor clock gate.

Native acceptance and preparation no longer read a Colima profile. Set
`PHEBS_TYPED_NATIVE_TRANSPORT=ssh` and `PHEBS_TYPED_NATIVE_SSH_TARGET` to the
dedicated user and host, with that host key already in `known_hosts`. On the
execution host itself, set `PHEBS_TYPED_NATIVE_TRANSPORT=direct`. Either mode runs
`sudo -n python3` (or `python3` when direct and already root). The host is the
live Linux machine: `x86_64` seals `amd64` and `aarch64` seals `arm64`. CPU
count is the live processor count and must be at least 2. MemTotal must be at
least 4,533,092,352 bytes. Docker listens on `/var/run/docker.sock` at API
v1.47, and `features.time-namespaces` stays `false`. Preflight requires
seccomp's builtin profile. AppArmor remains mandatory when the daemon
advertises it. A daemon that advertises seccomp and `name=cgroupns` is
admitted. `observe` writes
`deployment.json` from that live host. An exact `Content-Length` body stays
exact. A chunked body is accepted under the same 1 MiB cap, and both
encodings together are refused. The worker cgroup quota stays 2 CPUs
(`200000/100000`). The historical reduced profile remains
`phebs-typed-profile-v1` with `GOARCH=arm64`. An amd64 host seals
`phebs-typed-profile-amd64-v1` instead and refuses the arm64 profile.
Tool builds use `GOAMD64=v1` on amd64 and `GOARM64=v8.0` on arm64. Scratch,
wall, output, task, and descriptor limits are
unchanged. Keep stage directories and collected receipts on durable storage;
a failed attempt stays retained.

Prep-13 then reached a valid supervisor report but stopped at the later
`inspect_stopped` check with exit 125 and no fd2 site token. Its exact report
reason was not retained. For future stopped-inspection refusals, the error
names the first failed predicate and, on a nonzero supervisor exit, reports
only an allowlisted stop reason and optional sampling stage. Unknown strings
become `unknown`; the check remains fail closed. Prep-13 remains spent, with
no result or receipt; its stage was later freed by exact guarded cleanup and
its sealed STOP evidence remains retained.

Prep-14 then stopped at the reported `worker_start` reason, with no result or
receipt. Its exact child-start syscall was not retained. The staged bundle's
root-owned `0700` directories and `0500` helper could not be traversed or
executed by the sandbox worker's UID 65534. Future native preparation stages
make only the read-only bundle view worker-visible (`0555` directories and
executables, `0444` other files) before sealing the stage; the private stage
root and host package stay owner-only. The spent prep-14 stage was later
freed by exact guarded cleanup; its sealed STOP evidence remains retained.

Prep-15 passed those access checks and reached the worker, but the worker
returned 125 and the supervisor reported `worker_failed`. No result or receipt
exists; the exact worker step was not retained. For future attempts, a terminal
error includes `worker_site=<fixed token>` only when the valid supervisor report
contains one exact worker refusal frame. Missing or malformed frames report
`unknown` without copying worker stderr. The spent prep-15 stage was later
freed by exact guarded cleanup; its sealed STOP records remain retained.
Another attempt needs a fresh ID and scoped decision.

Native acceptance checks the fixed system formatter separately from staged
inputs: the standard `mkfs.ext4` alias may resolve to its canonical, root-owned
`mke2fs` file, whose bounded bytes must match the sealed digest. Staged input
aliases still refuse. Workspace and host scratch may use distinct existing
filesystems only when each independently admits its unchanged complete budget;
neutral preparation alone does not establish controller acceptance.

### Immutable bundle contract (T45.3)

The managed contract defines a Phebs bundle over bounded SCIP members, exact
package-load coverage and document/symbol routing controls. It is not a new
configuration switch or an enabled provider. Incomplete attempts retain a
terminal manifest but have no publishable current root. The executor must
recheck current source, profile and tool authority in its durable publication
transaction; the contract's pointer proposal alone does not publish anything.

Generated bytes have a reserved `.phebs-generated/<package-unit-hash>/` path,
exact digest and size, and source/request/profile/tool/plan/action provenance.
Raw Bazel output paths are not source authority. The bundle refuses missing,
corrupt, stale or substituted generated bytes and repository namespace
collisions. Until bounded custody and routed reading are connected, the reduced
runtime posture continues to omit generated documents and charge their payload.

The existing `phebs-typed-profile-v1` contract fixes generated documents to
`omit` and rejects generated plans and bundles. The prospective
`phebs-typed-profile-v2` contract explicitly selects `sealed`; it retains every
skip policy and measured resource cap. This contract distinction does not
install a profile or enable generation.

Member canonicalization preserves symbol identity, ranges, roles and ordered
text while sorting unordered records. It refuses conflicting metadata. The
retained proto and fan-out public SCIP files contain conflicting metadata for
blank-identifier symbols, so the new provider's compatibility gate remains open;
committed-SCIP navigation and the earlier accepted REDUCE decision are unchanged.

The neutral post-run role seals `typed-host-tools.json` into the FINAL bundle
using the preparation config's verified fixed formatter digest. An already
present selection or host-tool metadata entry refuses. The default profile
install expects epoch 0 and proves successor 1. A reviewed reseal can explicitly
set `-typed-preparation-profile-epoch=N`; the store CAS requires predecessor
`N-1`. Before CAS the role verifies the predecessor profile and full seed
predicates, refusing desire, cancellation, restore markers or other controls.
The role independently checks successor `N`, exact source and all
seed predicates before export. Preserve prior receipts and use a fresh native
acceptance ID with the new seed, inventory and profile hashes.

Future native acceptance failures use `native_acceptance_failed/<fixed site>`
for the called boundary. Only fixed local engine seed-import errors refine that
site; library errors keep the generic engine boundary. These tokens do not carry
raw errors or response bodies. Preserve spent receipts without retrospectively
assigning a cause, inspect owned custody separately, and use a fresh ID.

A fresh neutral acceptance engine creates only the compiled `t454` namespace
and `neutral` database before importing its authenticated seed. The bootstrap
requires exactly two OK rows within its five-second,16KiB response bounds;
full source/profile/epoch/history/growth checks still run after import.

`OPTION IMPORT` suppresses result rows, so HTTP200 with `[]` is accepted.
Null, malformed/non-array responses, ERR rows and response overflow still
refuse. HTTP success alone never replaces the full imported seed predicates.

Native scratch preparation writes actual zeros across the fixed preallocated
backing image before formatting, retaining the same capacity, physical-allocation
and time bounds. A fresh image adds 4,573,401,088 host writes before the existing sync while
the existing preparation lock is held; a complete cold plan/execute attempt adds
two such passes. Ready empty reuse adds none. The fixed 64KiB buffer does not
bound kernel dirty-page memory or write/sync latency. Cancellation checks occur
between writes. Unsupported allocation realizations still refuse execution.

Exact scratch retirement checks ownership and geometry independently from the
execution allocation ceiling, so an overallocated owned image can be retired
through the normal locked loop/mount/daemon checks. Ambiguous formatting or
foreign/replaced custody still refuses. Cleanup does not turn a failed native
receipt into a pass; record its outcome separately and use fresh run IDs.

An overallocated image still makes native execution fail even when exact cleanup
removes it successfully: cleanup returns `ErrCustody` after retiring that image.
Record resource absence separately from the failed execution result. Initialization
and successful retirement do not waive post-worker allocation checks.

Native observation and recovery use a pinned inspection loader for the exact
input's private main container journal and optional pending journal. Startup
checks their canonical metadata and exact retained identity before stale-job
reaping. Unknown, malformed, mismatched or pending-only custody remains held;
publication and workspace deletion keep their strict journal refusal until
native cleanup proves absence. No daemon request occurs during this metadata
census. Native acceptance receipts additionally record closed observation-site
tokens and `emergency=completed` or `held`, independently of the primary refusal.
These fields do not replace the required native-absence and workspace-drain
proofs, and spent receipts retain their original fields.

The native acceptance child also retains a closed `failure_site` for its
post-publication schedule, duplicate-coordinator, replay and growth checks.
A successful child has no failure site; a stopped child names only the fixed
check, never its private error. A later settled database snapshot does not
convert an earlier STOP into a pass. Fresh acceptance identifiers and all four
native cases remain required after a harness change.

A duplicate typed coordinator acknowledges its exact current settled schedule,
including a failed terminal outcome, without reactivating work. It rechecks
source, intent, live-root and current-pointer authority and validates the full
schedule. This acknowledgement does not turn a failed execution into a success
or authorize publication; generic, superseded, noncurrent and malformed
schedules still refuse.

The neutral production-helper acceptance suite passed success, cancellation,
shared absolute-wall expiry and hard-death recovery with fresh preparation27
and profile epoch5. Source-free original receipts are retained in
`spike/t454/neutral_acceptance_7.json`; all four cases require native absence,
owned workspace drainage, engine join, growth release and no replay. This
neutral acceptance proof does not enable or register a provider.

The executor, scheduler/lifecycle and generated-navigation adapter now have an
internal runtime composition. Ordinary `serve` keeps it disabled; there is no
new configuration switch or managed-indexing endpoint. Neutral native canary
and dry-run have passed without publication and with exact reuse and joined
cleanup; their source-free originals live at `spike/t454/neutral_checked_8.json`.
Fresh frozen target-corpus correctness/cost validation still gates Bazel
registration. Additional managed providers follow that closure.

The shared worker-output limit remains16 MiB. A successful result that exceeds
the remaining output allowance can use a bounded lossless gzip envelope;
fitting results and failure frames retain their original format. Both the
physical shared output and each decoded result stay bounded. Compression does
not change the shared wall limit or bypass plan, source, tool, caller or SCIP
validation.

T45.7 adds internal Go module/`go.work` and existing-artifact inputs behind the
same managed publication contract. Ordinary startup still installs no managed
provider: there is no new configuration switch or functioning generation control.
Bazel remains first for detected/configured Bazel repositories. The2026-10-03
sequencing waiver permits this work before the remaining Bazel corpus gate; it
does not turn that gate into a pass or enable any provider.

The module input requires an explicit `go.mod` or `go.work`, at most four exact
module roots and512 explicit packages, pinned Go1.25.0/scip-go0.2.7, and offline
immutable inputs. Recursive/wildcard selection, replacement directives, ambient
Go flags and dependency downloads are refused. Package files and internal imports
must match the sealed plan. Existing-artifact import copies authenticated SCIP
bytes into managed immutable custody, checks declared producer and source commit,
and requires exact document coverage and explicit root mappings when normalizing
paths. Global definitions must match the source commit even when symbol metadata
is absent; dependency references may retain external versions. A declared producer
is provenance, not proof that its executable ran. Both inputs retain raw artifact
hashes in the attempt receipt and use the existing publication, canary/dry-run,
restart and exact-reuse contracts. No generic command provider is supported.

For the pinned module tool, sibling workspace references using local version `.`
are normalized only when an admitted module's exact commit-bound definition is
present in the returned members. Missing definitions refuse publication. Import
artifacts and external dependency versions are not rewritten by this adapter.

Local neutral single-module, two-module workspace and artifact-import rehearsals
pass publish, canary/dry-run, exact lease reuse and restart checks. Their original
binary identities and scoped cleanup are recorded in
`spike/t457/native_inputs_1.json`; these results do not enable a provider or
establish a target-corpus performance envelope.

The MED-505 amd64 admission candidate includes two digest-pinned static rules_go
bootstrap tools built reproducibly from its pinned SDK and dependency sources.
They replace repeated tool bootstrap during execution. A refreshed SDK can also
carry reproducibly built standard-library archives for the exact default
linux/amd64 v1 cgo mode, with empty tags and normal linking. Other CPU variants
and modes refuse
that library set. Standard-library source listing, package typechecking and SCIP
still run under the same limits; the source-build SDK path remains available
without precompiled archives.

The MED-505 amd64 admission candidate uses the exact Go1.25.7 SDK to satisfy
the frozen reference repository's minimum version. Arm64 retains Go1.25.0;
the driver and scip-go executables retain their independent Go1.25.0 build
pins. SDK selection remains offline and exact: no automatic Go download or
ambient host toolchain is used. Bazel's canonical rules_go SDK repository is
fixed to `/inputs/tools/go`; its generated BUILD/version/root metadata must
match the worker's embedded copies. Repository MODULE and lock bytes are not
rewritten, and no user-selectable override path is accepted. Refreshed amd64 bundles must bind the new
SDK/sysroot bytes in new inventory/profile digests; the normal source-bound
profile/epoch transition still applies. See
[`med505_amd64_admission_v2.json`](../../spike/t457/med505_amd64_admission_v2.json)
for material provenance and pending installed-qualification status. The larger
amd64 JVM/two-processor experiment did not close the native deadline gate and
is not selected. Current native startup/action environments retain the original
bounded operating values. Historical
rehearsal records below describe their original tool identities.

Module and import profiles target Linux `arm64` or `amd64`. The architecture is
sealed in the profile configuration and must match the worker host; module
commands use `GOARM64=v8.0` or `GOAMD64=v1` accordingly. Each architecture has
its own pinned Go SDK (amd64 1.25.7, arm64 1.25.0) and scip-go 0.2.7
executables; the historical amd64 pins remain recorded in
`spike/t457/native_tool_pins_amd64.json`. A profile carrying the other
architecture's tools is refused. Bazel tool pins are also per architecture, but
its C toolchain sysroot is sealed per architecture. Historical amd64 gcc-13
archive and tool-inventory identities are recorded in
`spike/t457/amd64_sysroot_1.json` and `spike/t457/amd64_tool_inventory.json`.
Their original wrapper compile and single, workspace, and import native
rehearsals passed on this x86_64 host; the receipt is
`spike/t457/amd64_native_rehearsal_1.json`. The arm64-locked Bazel cohort
stops before launch; the receipt is `spike/t457/amd64_bazel_rehearsal_1.json`.
A separate `native-linux-amd64-rules-go-059-v1` profile admits the measured
amd64 pins. Its receipt is `spike/t457/amd64_native_profile_1.json`. The
sealed sysroot can be reassembled from the parts in
`spike/t457/amd64_sysroot_parts.json`. Offline rules_cc admission stopped
because those releases still require Bazel Central Registry modules; the
receipt is `spike/t457/amd64_bazel_next_1.json`. Vendoring the resolved
closure stopped at a 112,257,936-byte repository cache; the receipt is
`spike/t457/amd64_rules_cc_vendor_1.json`. The sealed offline set for the
amd64 profile is rules_cc 0.2.14 with protobuf 33.4 at
`/var/lib/phebs-typed-sysroot/rules-cc-0.2.14`. Its receipt is
`spike/t457/amd64_rules_cc_offline_1.json`. The frozen 249,496-byte public
archive was absent at the earlier search, when `RunNativeCompatibility`
required a Linux arm64 worker with uid 65534. That search receipt is
`spike/t457/amd64_public_archive_stop_1.json`. The same archive is now
placed at `tools/corpus/remote-apis-sdks.tar.gz` from an external host
attachment. Its receipt is `spike/t457/amd64_public_archive_found_1.json`.
At placement, `RunNativeCompatibility` required a Linux arm64 worker with
uid 65534; this host did not match, and that receipt is
`spike/t457/amd64_native_compat_worker_stop_1.json`. The function now
admits Linux arm64 and amd64 workers with uid 65534. This host's ordinary
uid 1000 does not match that sandbox uid. That receipt is
`spike/t457/amd64_native_compat_arch_1.json`. A uid 65534 invocation
on this host then stopped because `/scratch/workspace/lib/lib.go` is
absent. That receipt is `spike/t457/amd64_native_compat_uid_1.json`.
Compatibility plan, source and SDK checks now admit both Linux modes and
require the selected plan architecture to match the worker. Typed responses
carry that selected architecture; this validation does not establish a
successful cohort run.

## Code navigation indexing Settings (T45.8b)

Administrators can open **Settings → Code navigation indexing**, select a
repository and read its exact indexed HEAD. File's unavailable precise
navigation panel links administrators directly to that repository's Settings
section. Ordinary users see the unavailable navigation message without an
indexing action.

Providers appear Bazel first, followed by Go module/workspace and existing
artifact. Availability requires an installed managed runtime and that
repository's admitted profile. T45.10 adds the explicit `managed_scip` local
installation described below. Without it the cards remain **Unavailable**.
An available provider card means a trusted profile is registered; the selected
repository must independently match its installed source, profile epoch and
universe before planning or enqueue is available. Native compatibility and a
successful generation are established by execution, not the provider card.

When available, target, configuration and resource profiles are server-owned
names shown read-only. The resource profile is `native-amd64-bounded-v1` or
`native-arm64-bounded-v1`, matching the installed profile architecture.
Settings accepts only those two names. Select **Generate navigation**, **Canary** or **Dry run**,
then **Review indexing plan** to review the exact commit and request authority.
This is a request preview; native package planning starts after the separate
explicit enqueue action. Canary and dry run validate without publication.
Only a complete successful generation replaces current precise navigation.
There are no raw command, flag, path, environment, credential or resource
controls.

The status surface distinguishes absent, current, stale, planning, indexing,
validating, publishing, failed and canceled. Active work refreshes the selected
repository every five seconds, including queued work after coordinator completion.
A read failure retains the last confirmed state and continues automatic checks
while that state is active; refresh remains available. Early queued-work failure
is terminal. Missing collected job history remains unavailable. A
stale/restored source never displays old attempt progress as work on new HEAD.
An unconfirmed enqueue offers **Retry exact request**, reusing its original
request digest and idempotency key. Source/profile changes reject that request;
refresh and review a new request before enqueueing again. Raw worker output and
private paths are withheld.

A failed, canceled, completed or superseded purpose can run again on the same
commit and profile. **Review indexing plan** previews the next run of that
purpose: a new request digest that starts a fresh attempt once you enqueue it,
while earlier runs keep their records. While a request of the same purpose is
still planning, indexing, validating or publishing, review shows that request
instead, so a second click never starts a duplicate. **Retry exact request**
after an unconfirmed network response still resends the original digest and
never starts another run. The existing limit of 64 retained requests per
repository still applies; when it is full, a new run is refused.

The administrator HTTP contract is under `/api/code-navigation-indexing`:
`GET /providers`, `GET /status?repository=…`, `POST /plan` and `POST /enqueue`.
Both POSTs use the existing authenticated CSRF boundary and audit target.
Enqueue binds the preview's expected revision, request digest and idempotency
key to server-owned exact source/profile/universe authority. A preview does not
queue work. Status reads do not initialize source identity or inspect native
files. The T45.6 remaining Bazel corpus gate stays waived, not passed; this
workflow establishes no supported target scale or release posture.

### Install a managed SCIP runtime (T45.10)

This is an explicit Linux amd64/arm64 operator installation. Existing committed
SCIP navigation remains available without it. It uses the existing offline
provider recipes, administrator-only API, sandbox, complete publication checks
and lifecycle owner. It accepts no shell command or raw tool flag and does not
enable generated SCIP as extraction evidence.

Provision the exact native Docker image, offline tool/dependency bundle and
fixed root-owned scratch namespace from the existing managed-index executor
recipe first. Native loop/ext4 preparation requires the existing machine
privileges, and the current executor requires effective UID/GID 0 for each
scratch preparation/cleanup; provisioning the directory alone does not enable
an unprivileged runtime. Docker socket access alone is insufficient. Startup neither
downloads tools nor creates/repairs these prerequisites. An unavailable daemon,
wrong image or incomplete retained custody refuses before registration.

Use a service-owned private 0700 installation directory with a single-link 0600
`installation.json`. Provide a distinct existing service-owned 0700 publication
workspace with its empty 0600 `.phebs-index-publication.lock`. Neither directory
may contain the other. Each repository has one private 0700 subdirectory with
single-link, service-owned 0600 `profile.json` and `inventory.json`, plus
`bundle/` containing the inventory's offline inputs. Path components may not be
symlinks. Controls use canonical JSON field spelling/order and explicit fields.

The manifest's layout is:

```json
{"schema":"phebs-managed-scip-installation-v1","workspace":"/var/lib/phebs-scip-publications","socket":"/var/run/docker.sock","image":"sha256:<native-image>","repositories":[{"source":{"repository":"github.com/example/repo","incarnation":"<server-incarnation>","generation":"sha256:<server-source-generation>","commit":"<indexed-HEAD>"},"profile_epoch":1,"universe_digest":"sha256:<target-universe>","profile_digest":"sha256:<profile-json>","inventory_digest":"sha256:<inventory-json>","directory":"repo"}]}
```

The placeholders must be replaced with the trusted offline provisioner's exact
controls; the example is not an executable installation. `source` is the store's
`GetTypedSource` authority. The bundle's selection must bind that same source.
Use the existing provider provisioning contracts to seal the target/package/
document selection and tools; the loader does not generate a selection or
certify that repository code compiles. `profile.json` must be canonical JSON so
its file SHA256 equals its decoded identity. Inventory hashes identify exact
bytes. All profiles select the same image and the server's native architecture.

Set the manifest's exact SHA256 in server YAML and restart. The manifest path
must be a clean absolute path without `:` or control characters:

```yaml
managed_scip:
  manifest: /var/lib/phebs-scip-installation/installation.json
  sha256: sha256:<exact-installation-json>
```

Startup authenticates private controls, the daemon/native image, complete
retained executor custody, every selected source blob against immutable Git
(including regular/executable file mode), and expected profile epochs. It then
installs missing/successor profiles and registers existing workers, the lifecycle
owner and routed navigation reader. Equal restarts preserve epochs, desired
requests and publications. A repository whose current source no longer matches
its installed source — sync advanced its HEAD, or it was removed — is withdrawn
with a logged diagnostic and stays unavailable until a new installation binds
the new source, while startup continues. Any other epoch or profile mismatch
refuses startup, and updating only the manifest hash cannot rebind source. Restored intent requires revalidated controls
and a successor epoch. An interrupted installation prefix completes idempotently
on a later restart; its failing startup installs no enabled runtime.

Use **Settings → Code navigation indexing → Review indexing plan**, then
explicitly enqueue generation. Only installed providers appear available.
Changed HEAD/profile authority makes the repository unavailable, and the worker
independently refuses stale inputs. Failed work retains its bounded failure
state and publishes no partial index. Navigation keeps its exact source fences.

This first registry admits at most eight repositories, 32 KiB of manifest bytes,
32 MiB of aggregate inventory-control bytes, 50,000 aggregate inventory files
and 2 GiB aggregate offline input bytes. Each profile/file/inventory/attempt
retains its existing smaller limits. Serial installation source validation has
one five-minute deadline. These explicit installation bounds do not establish
the 5,000-service/12-GB target. Historical exact-control ceremony launches refuse
this configuration instead of accepting unaccounted work.

### Operation Impact release selection (T54.2)

The stable operation view requires its own verified
`phebs.contract.impact.operation` claim version1.0.0, bound to
`build_operation_impact_report@contract-impact-operation-v1`, and the actual
released protobuf Caller Map recipe: `proto-contract@5.0.0` (since PHEBS-50) plus
`grpc-caller@1.6.0-released.1`. Selection uses the existing signed release
manifest and verification path; there is no new YAML loader or key location.

Missing, expired, revoked, suspended or mismatched claims keep the HTTP route,
MCP tool and `contract-impact-operation` capability absent. Provisional flags
cannot substitute for either release dependency. Withdrawal of a separately
selected Atlas product does not remove the declaration reader already admitted
by Caller Map. Other field, comparison, WIRE and Topics selections do not
activate or expand operation Impact. The retained experimental v2 Impact
surface remains independently governed by its existing experimental setting.

See [Exact operation Impact view](OPERATIONS.md#exact-operation-impact-view-t542)
for endpoint identity, paging, citation and uncertainty behavior. Production
activation/signature and the independent composed quality/operating gates
remain separate from this registration implementation.

### Change Impact release selection (PHEBS-41)

The composed change-impact claim `phebs.protobuf.change-impact`, claim version
1.0.0, is bound to
`build_contract_change_impact@contract-impact-report-v2+buf-<version>-<policy>`.
It is admitted only when all of these hold:

- the released Buf WIRE claim `phebs.protobuf.wire.buf` is selected, and its
  checker started;
- the released protobuf field recipe `phebs.protobuf.field.go` is selected;
- no provisional extraction switch is on.

It then serves:

- `POST /api/check_contract_compatibility` and the MCP
  `check_contract_compatibility` tool (capability `contract-compatibility`);
- field and proposed-change Contract Impact reports (`GET` and
  `POST /api/contract_impact_report`) and saved report reads (capability
  `contract-impact-change`).

Field reports also read released Thrift field references when a Thrift field
recipe is selected. The operation entry of `/api/contract_impact_report` answers
503 and names `/api/operation_impact_report`. Name-matching consumer evidence
is never served.

A missing, expired, revoked or suspended claim or dependency keeps these routes,
the tool and both capabilities absent. The release package ships this claim
on by default; `package_default: off` keeps it dark with the rest. With a
provisional switch on, the experimental proof surface serves these routes
instead.

### Thrift declarations from embedded IDL (PHEBS-47)

The Thrift Contract Atlas claim `phebs.thrift.contract` 1.1.0 (`thrift-contract`
1.2.0) also declares the IDL that thriftrw-generated Go code embeds, for
repositories that commit the generated code but not the `.thrift` files (for
example an IDL in an unpopulated submodule). A file named `<dir>/<dir>.go`
whose first line is `// Code generated by thriftrw vX.Y.Z` is read when no
committed `.thrift` file sits at its `ThriftModule.FilePath` (or ends in
`/FilePath`); a committed file always governs. Its embedded IDL is declared
only when `sha1(Raw)` equals `ThriftModule.SHA1`; otherwise the file is one
`embedded_idl_digest_mismatch` gap. The declarations' subject and lineage are
the Go file, the scope follows the usual rule applied to `FilePath`, and each
citation reads the Go string literal's own bytes. The Thrift Caller Map
(claim 1.2.0) binds thriftrw/YARPC callers to these declarations through the
same hash-verified provenance as committed files.

### gRPC callers through the embedded protobuf descriptor (PHEBS-49)

gRPC Caller Map claim 1.1.0 (with the protobuf caller comparison and
operation Impact claims at 1.1.0) no longer needs an authored
`generated-from-snapshot.json` for protoc-gen-go-grpc clients. A client file
no snapshot mapping or invocation root governs is related to a committed
`.proto` when the protoc-gen-go descriptor in its directory, named by the
client's `// source:` path, is equivalent to exactly one declared `.proto` at
that path or ending in it. Equivalent means the same package, syntax, imports,
`go_package`, messages, enums and services. The resolver catalog (pack 1.7.0)
decides this once per catalog build. Generated code built from a `.proto` that
has since changed, several equivalent committed copies, and generated code
whose `.proto` is not committed stay explicit abstentions. A snapshot mapping
still governs any file it names. No configuration is involved.

### Protobuf declarations from the embedded descriptor (PHEBS-50)

`proto-contract` 5.0.0 (protobuf Atlas claim 1.1.0) also declares the
`FileDescriptorProto` protoc-gen-go embeds in a `*.pb.go` (not
`*_grpc.pb.go`), when no committed `.proto` at the descriptor's name, or
ending in it, is equivalent under the comparison above: when the `.proto` is
not committed (grpc-go vendors grpc-proto's generated code, for example), and
also when every committed copy is stale. Those declarations use the same
predicates and detail as a committed file, with the `*.pb.go` as subject and
lineage and the descriptor literal as citation. A repository can then show a
committed and a generated-only declaration of the same service, under
different paths and lineages; phebs does not merge them. gRPC Caller Map claim
1.2.0 (with comparison and operation Impact at 1.2.0, resolver pack 1.8.0)
binds a client whose descriptor no committed `.proto` matches to that
generated declaration. The candidate view is `proto-contract-paths-v2`. No
configuration is involved.

### Thrift callers through struct fields declared in another file (PHEBS-48)

Thrift Caller Map claim 1.3.0 (with the comparison and operation Impact claims
at 1.3.0) also resolves a call made through a struct field whose declared type
is a generated Thrift client type, when the struct is declared in another file
of the same directory and package clause. A typical case is a wrapper struct
declared in `constructor.go` and called from a sibling generated file. The
resolver catalog (pack 1.6.0) records these fields once per catalog build. A
struct name declared in the scanned file itself always governs. A name
declared twice in the package (build-tag variants) contributes nothing, and so
does a directory with an over-limit or unparseable client source. If the
projection's bounds are hit, nothing is recorded for that catalog. gRPC
callers are unchanged. No configuration is involved.

### Thrift calls through a locally declared client interface (PHEBS-56)

Thrift Caller Map claim 1.4.0 (with the comparison and operation Impact claims
at 1.4.0) reports a call it cannot type, such as one through a struct field or
parameter whose type is an interface declared in the caller's own package, as
an explicit `unsupported_receiver_flow` abstention naming the candidate
operation. Before, such a call was reported only when its file imported the
generated client package itself. A thriftrw/YARPC client sits in
`<module>/<service>client`, and callers usually import only `<module>` for the
request types, so that import now counts too. Nothing new is resolved. The
resolver catalog (pack 1.9.0) names the rule, so every caller leaf is rescanned
once after the upgrade. gRPC callers are unchanged. No configuration is
involved.

### Callers through a local interface one generated client satisfies (PHEBS-56)

gRPC Caller Map claim 1.3.0 and Thrift Caller Map claim 1.5.0 (with their
comparison and operation Impact claims) resolve a call made through a struct
field, parameter or variable whose type is an interface declared in the
caller's own file, when every method of that interface has the same parameter
and result types as the method of exactly one generated client type in the
repository. Types are compared as written, through each file's imports, so
`opts ...grpc.CallOption` must be declared as the generated client declares it.
An interface that no client, or more than one, satisfies keeps the call an
explicit abstention, as does one declared in another file, one that embeds
another interface, and a generic one. The resolver catalog (pack 1.10.0) now
records each generated method's signature, so every catalog is rebuilt and
every caller leaf rescanned once after the upgrade. No configuration is
involved.

The same release stops the Thrift module-import rule above from reading files
generated by thriftrw or thriftrw-plugin-yarpc. In claim 1.4.0 each generated
server's dispatch into its own handler (`h.impl.Method`) was listed as an
abstention for its operation; those rows are gone, and abstentions in
hand-written code are unchanged.

### Inherited Thrift operations and large generated clients (PHEBS-51)

Thrift Caller Map claim 1.6.0 (with its comparison and operation Impact
claims) resolves a call to a method an Apache Thrift child client inherits
through `extends`, such as gohive's `ThriftHiveMetastoreClient` calling
`fb303.FacebookService` methods. Both proofs must hold: the child service's
declaration says `extends Parent` or `extends scope.Parent`, and the generated
child client struct has exactly one field, an embedded pointer to the parent's
generated client, whose package its import proves. Inheritance is followed one
level only; a method the child declares itself is not inherited, and
thriftrw/YARPC clients do not inherit.

The same release (with gRPC Caller Map claim 1.4.0) parses mapped generated Go
sources up to 10 MiB for the resolver catalog, up from 4 MiB, so a large
generated client such as gohive's 6 MB `hive_metastore.go` is described
instead of withheld as `generated_source_too_large`. Observation still records
a source over 4 MiB as a `source_limit` gap, and Caller Map still abstains on a
hand-written caller source over 4 MiB. The resolver catalog (pack 1.11.0) is
rebuilt and every caller leaf rescanned once after the upgrade. No
configuration is involved.

### Thrift Caller Map release selection (PHEBS-42)

The Thrift Caller Map recipe `phebs.thrift.caller.go`, claim version 1.0.0, is
the Thrift twin of `phebs.grpc.caller.go`. Its fixed in-tree extractor set is
`thrift-contract@1.2.0` plus `thrift-caller@1.6.0-released.1`. The caller
algorithm is `thrift-caller` 1.6.0 unchanged; the released admission version
fences experimental Thrift caller generations exactly as the protobuf recipe
does. A verified signed record selects it; there is no YAML switch.

It serves Caller Map for `protocol=thrift`:

- Go callers of clients generated by the Apache Thrift compiler, attributed
  through the repository-committed `.thrift` declaration. Each generated file
  needs one direct mapping in the committed repository-root
  `generated-from-snapshot.json` (see
  [Product workflows](./WORKFLOWS.md#evaluating-a-separated-idlsource-monorepo));
  without it a call is an explicit abstention. A resolved caller is served
  under the operation the mapped declaration declares for the same service
  and method, which is the spelling Contract Atlas shows, even when the
  generated Go package differs (for example `hiveserver` generated from
  `HiveServer.thrift`). A generated method the declaration does not declare is
  an `operation_not_declared` abstention;
- the existing exact Caller Map, progress and citation routes, the MCP
  `list_operation_callers` and `read_operation_caller_citation` tools, and the
  `contract-caller-map` capability. Its declaration extractor also lights
  Thrift declarations in Contract Atlas, as the protobuf recipe does.

Since claim 1.1.0 (PHEBS-46) it also serves Go callers of thriftrw +
`thriftrw-plugin-yarpc` generated clients, through the generated client's
`Interface` (held from `New(...)` or as an `Interface` value), without any
mapping file. The resolver catalog relates the client to its `.thrift` file
only through thriftrw's embedded provenance, verified by content hash:

- the client's `<Service>_<Method>_Helper.Args` calls name one thriftrw
  package, located through the repository's `go.mod` modules, whose one
  thriftrw file embeds `ThriftModule{Package: <that import path>, FilePath,
  SHA1}`;
- exactly one `.thrift` file with declared operations sits at `FilePath` (or
  ends in `/FilePath`) and has that content SHA-1.

The Thrift method keeps its IDL spelling (`MethodName()`), so the Go method
`Echo` is served under `…/echo`. A hash mismatch or several matching files is
an explicit abstention; a client whose thriftrw package cannot be found is not
described; an explicit `generated-from-snapshot.json` entry for the client
file governs it.

It does not serve:

- Kitex or fbthrift clients, or thriftrw/YARPC clients whose `.thrift` is not
  committed with a matching SHA-1 (for example an IDL in an unpopulated
  submodule), or methods inherited through Thrift `extends`;
- name-matching `thrift-consumer` evidence;
- caller comparison or operation Impact for Thrift by itself. Each is its own
  claim (see the two sections below).

A missing, expired, revoked or suspended record admits no released Thrift
caller; the protobuf Caller Map is unaffected. The release package ships the
recipe on by default, and `package_default: off` keeps it dark with the rest.
Steady-state cost is the protobuf recipe's: one more registered extractor
pair, with no new worker, cache, lock, timer, index or schema.

### Thrift caller comparison release selection (PHEBS-44)

The claim `phebs.thrift.caller.comparison`, claim version 1.0.0, releases the
existing exact caller comparison for Thrift-to-Thrift endpoint pairs: an old
and a replacement Thrift operation, each named by its Contract Atlas identity.
It carries no extractor. It is admitted only beside the current released
Thrift Caller Map recipe (`phebs.thrift.caller.go`), as the running
extractors; a verified signed record selects it, and there is no YAML switch.

It serves, for `old_protocol=thrift` and `replacement_protocol=thrift`:

- the authenticated `/api/compare_operation_callers` route, the MCP
  `compare_operation_callers` tool, the Caller comparison view and the
  `contract-caller-comparison` capability;
- the same neutral classes as the protobuf comparison (`old_only_evidence`,
  `both_evidence`, `new_only_evidence`, `unresolved`), at occurrence or unit
  level, built only from Thrift Caller Map evidence.

Under any released comparison claim a pair is compared only when both
endpoints share a protocol whose own claim is released. Mixed protobuf and
Thrift pairs answer 503, and so do protobuf pairs unless
`phebs.grpc.caller.comparison` is also selected; the protobuf claim likewise
refuses Thrift pairs unless this one is selected. Operation Impact for Thrift is
its own claim (see below). With only provisional
switches on, the experimental comparison compares any pair, as before.

A missing, expired, revoked or suspended record, or a withdrawn Thrift Caller
Map, admits no Thrift comparison; the protobuf comparison is unaffected. The
release package ships the claim on by default, and `package_default: off`
keeps it dark with the rest. Steady-state cost is one map lookup and one
protocol comparison per request; no new worker, cache, lock, timer, index or
schema.

### Thrift operation Impact release selection (PHEBS-45)

The claim `phebs.thrift.impact.operation`, claim version 1.0.0, releases the
operation Impact report (`contract-impact-operation-v1`, shape
`operation_callers`) for one exact Thrift endpoint. It carries no extractor and
is admitted only beside the current released Thrift Caller Map recipe
(`phebs.thrift.caller.go`), as the running extractors; a verified signed record
selects it, and there is no YAML switch.

It serves, for `protocol=thrift`, the authenticated
`/api/operation_impact_report` route, the MCP `build_operation_impact_report`
tool, the operation Impact view (reached from a Thrift operation in Contract
Atlas or Caller Map) and the `contract-impact-operation` capability. The report
is one unmodified exact Thrift Caller Map page with the conclusion
`evidence_present`, `exact_empty` or `unavailable`; field, change,
implementation, WIRE, matching-call and saved-report sections stay
`not_in_supported_shape`.

Each endpoint protocol is served only under its own claim: Thrift under this
one, protobuf under `phebs.contract.impact.operation`. A protocol whose claim
is not selected answers 400 before any caller read. A missing, expired,
revoked or suspended record, or a withdrawn Thrift Caller Map, admits no Thrift
report; protobuf operation Impact is unaffected. The release package ships the
claim on by default, and `package_default: off` keeps it dark with the rest.
Steady-state cost is one protocol check per request; no new worker, cache,
lock, timer, index or schema.

### Independent committed Thrift field recipes (T52.3)

The signed release-selection registry has independent
`phebs.thrift.field.apache` and `phebs.thrift.field.thriftrw` recipes, each
claim version `1.0.0`. A verified record may select either generator or both;
adding a registry recipe alone activates nothing. No additional YAML switch
or generator installation is required. Production signing remains pending
until the production key is available.

The initial committed input recipe is root `index.scip` from scip-go0.2.7
with UTF8 document coordinates and exact immutable Go source bytes. Apache
requires one supported0.14.1 compiler header and exact field-tag/SCIP binding;
its references remain `derived`, `source_binding=none`. thriftrw requires one
supported1.34.0 header and the existing embedded Raw/SHA1, IDL, generated
field/wire-ID and SCIP binding; its references remain `exact`,
`source_binding=module_digest`. A header declares an input property and does
not prove a generator ran. The header must name thriftrw itself. Files
from thriftrw plugins, such as the `types_yarpc.go` that
`thriftrw-plugin-yarpc` writes beside each YARPC package, come from another
generator and are skipped, not refused (since `v0.3.1`). No managed indexing
or declaration-family bridge is implied.

Both selections share `scip-thrift-field` and one extraction pass. Its reader
version attests the selected set: `1.4.0-released.apache.1`,
`1.4.0-released.thriftrw.1`, or `1.4.0-released.apache-thriftrw.1`.
Suspending or revoking one recipe preserves the other's admission and changes
that version. Ordinary reconciliation must publish the new selected-set
generation before it is readable; retained former-set proofs become
unavailable without rewriting their custody bytes.

`experimental.provisional_thrift_field_extraction` retains its historical
reader only when no signed Thrift field recipe governs that shared domain.
Other explicitly enabled provisional domains remain independent. A signed
Apache selection cannot inherit unsigned thriftrw evidence through this switch.

### Settings and session recovery (2026-10-19)

A failed or invalid authentication-status read offers **Retry authentication**
without a full page reload. A new sign-in/setup/sign-out action supersedes older
client responses and aborts obsolete action requests so a late response cannot
replace a newer browser session cookie. Server work already accepted is not
rolled back; the server continues to enforce authentication and CSRF.
Changing the authenticated user or administrator role clears private page state,
including any displayed one-time key, and rechecks instance capabilities. A
normal refresh for the same user and role preserves Settings state. Copy a new
key before leaving Settings or changing sessions; listings never reveal it.

**Create key** waits for the initial key list. A completed creation preserves
a different next key name typed while its request was pending. **Retry API keys** and
**Retry lifecycle status** repeat only their failed read. Confirmed revocation
removes the matching newly-created key's displayed token; revoking another key
does not remove it. These UI checks do not admit a managed indexing installation
or complete production signing.

### T47.5 signed Caller Map package (2026-10-20)

The [experimental Linux amd64 release](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) now includes this ticket's
production-signed selection. Follow `INSTALL.md` in that archive: use its
matching `runtime/phebs`, complete unchanged `packs/artifacts` and explicit
`release_selection` trust anchor/record directory, then restart. The
[receipt](../../spike/t475/release/linux-20261020/receipt.json) names exact records and
expiry. Revoke the governing release ID and restart to withdraw it. The
package retains existing source/generation/citation authorization, bounds,
qualified scope and gaps. It leaves startup dark when selection is absent.
Published artifacts do not deploy into an existing instance or establish new
accuracy, runtime-use, absence, scale, Linux capacity or T42 readiness claims.

### T49.4 signed Protobuf Atlas package (2026-10-20)

The [experimental Linux amd64 release](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) now includes this ticket's
production-signed selection. Follow `INSTALL.md` in that archive: use its
matching `runtime/phebs`, complete unchanged `packs/artifacts` and explicit
`release_selection` trust anchor/record directory, then restart. The
[receipt](../../spike/t494/release/linux-20261020/receipt.json) names exact records and
expiry. Revoke the governing release ID and restart to withdraw it. The
package retains existing source/generation/citation authorization, bounds,
qualified scope and gaps. It leaves startup dark when selection is absent.
Published artifacts do not deploy into an existing instance or establish new
accuracy, runtime-use, absence, scale, Linux capacity or T42 readiness claims.

### T50.3 signed caller comparison package (2026-10-20)

The [experimental Linux amd64 release](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) now includes this ticket's
production-signed selection. Follow `INSTALL.md` in that archive: use its
matching `runtime/phebs`, complete unchanged `packs/artifacts` and explicit
`release_selection` trust anchor/record directory, then restart. The
[receipt](../../spike/t503/release/linux-20261020/receipt.json) names exact records and
expiry. Revoke the governing release ID and restart to withdraw it. The
package retains existing source/generation/citation authorization, bounds,
qualified scope and gaps. It leaves startup dark when selection is absent.
Published artifacts do not deploy into an existing instance or establish new
accuracy, runtime-use, absence, scale, Linux capacity or T42 readiness claims.

### T51.3 signed Protobuf field references package (2026-10-20)

The [experimental Linux amd64 release](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) now includes this ticket's
production-signed selection. Follow `INSTALL.md` in that archive: use its
matching `runtime/phebs`, complete unchanged `packs/artifacts` and explicit
`release_selection` trust anchor/record directory, then restart. The
[receipt](../../spike/t513/release-drafts/linux-20261020/receipt.json) names exact records and
expiry. Revoke the governing release ID and restart to withdraw it. The
package retains existing source/generation/citation authorization, bounds,
qualified scope and gaps. It leaves startup dark when selection is absent.
Published artifacts do not deploy into an existing instance or establish new
accuracy, runtime-use, absence, scale, Linux capacity or T42 readiness claims.

### T52.3 signed Apache Thrift and thriftrw field references package (2026-10-20)

The [experimental Linux amd64 release](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) now includes this ticket's
production-signed selection. Follow `INSTALL.md` in that archive: use its
matching `runtime/phebs`, complete unchanged `packs/artifacts` and explicit
`release_selection` trust anchor/record directory, then restart. The
[receipt](../../spike/t523/release/linux-20261020/receipt.json) names exact records and
expiry. Revoke the governing release ID and restart to withdraw it. The
package retains existing source/generation/citation authorization, bounds,
qualified scope and gaps. It leaves startup dark when selection is absent.
Published artifacts do not deploy into an existing instance or establish new
accuracy, runtime-use, absence, scale, Linux capacity or T42 readiness claims.

### T54.3 signed direct-operation Impact package (2026-10-20)

The [experimental Linux amd64 release](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) now includes this ticket's
production-signed selection. Follow `INSTALL.md` in that archive: use its
matching `runtime/phebs`, complete unchanged `packs/artifacts` and explicit
`release_selection` trust anchor/record directory, then restart. The
[receipt](../../spike/t543/release/linux-20261020/receipt.json) names exact records and
expiry. Revoke the governing release ID and restart to withdraw it. The
package retains existing source/generation/citation authorization, bounds,
qualified scope and gaps. It leaves startup dark when selection is absent.
Published artifacts do not deploy into an existing instance or establish new
accuracy, runtime-use, absence, scale, Linux capacity or T42 readiness claims.
