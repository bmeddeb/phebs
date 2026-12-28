# phebs roadmap

This is the current sequencing view. Unscheduled draft acceptance criteria live
in the [active backlog](./BACKLOG.md), completed implementation history lives in the
[completed backlog](./BACKLOG_COMPLETED.md), and architecture decisions live in
[PLAN.md](../PLAN.md).

## Release and next work

- **Shipped.** [v0.3.30](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30)
  renews all 16 signed evidence packs. The [single-node PostgreSQL track](#single-node-postgresql-before-p6)
  is complete. SurrealDB remains the default.
- **On main.** All seven parts of the
  [runtime configuration plan](https://github.com/bmeddeb/phebs/issues/220#issuecomment-7707035846)
  have merged. Servers started with `-config` can [reload connections and
  revision mappings on SIGHUP](./guides/OPERATIONS.md#reloading-configuration)
  on supervised SurrealDB and [PostgreSQL](https://github.com/bmeddeb/phebs/pull/259).
  Reload now updates [discovery and local watchers](https://github.com/bmeddeb/phebs/pull/260),
  [retires removed connections](https://github.com/bmeddeb/phebs/pull/261),
  reports [progress to administrators](https://github.com/bmeddeb/phebs/pull/262)
  through `GET /api/reload-status`, and schedules [only the repositories whose
  revision mappings changed](./guides/OPERATIONS.md#checking-revision-changes).
  On the published v0.3.30 package, PostgreSQL configuration changes still
  require a restart.
- **Revision reload acceptance.** [PHEBS-115](https://kite.meddeb.me/phebs/browse/PHEBS-115/)
  landed in [#264](https://github.com/bmeddeb/phebs/pull/264). The
  [maintainer follow-up](https://github.com/bmeddeb/phebs/issues/265)
  covers local mirror freshness and retries. The same integration test
  checks additions, renames and offline removals through the queue and search
  on both stores with the HEAD commit unchanged.
- **Repository administration.** [PHEBS-119](https://kite.meddeb.me/phebs/browse/PHEBS-119/)
  adds [revision editing on Repos](./guides/OPERATIONS.md#drafting-revisions-on-the-repos-page).
  YAML owns revisions by default. Operators can enable direct browser
  saves per repository.
  [PHEBS-120](https://kite.meddeb.me/phebs/browse/PHEBS-120/) adds an opt-in
  [connection editor](./guides/WORKFLOWS.md#managing-connections) for
  approved sources. The operator controls the host, repository scope,
  local path and credentials for each source.
- **Large-repository freshness.** [PHEBS-116](https://kite.meddeb.me/phebs/browse/PHEBS-116/)
  found a [search outage during reader loading](./BACKLOG.md#search-outage-after-publication)
  on Dave with v0.3.30 and SurrealDB. After the one-file update,
  the first hit arrived 4m 02s after import began. Evidence settled at
  4m 32s and the catalog was current at 6m 08s. For roughly 110 seconds,
  ordinary searches returned HTTP 409. The first query starts
  the load, even after an idle period. The previous version is unavailable.
  Code inspection shows that users who can see the updated repository
  can lose search across their other repositories too, even with a
  `repo:` filter. The test used one repository.
  On main, [PHEBS-122](https://kite.meddeb.me/phebs/browse/PHEBS-122/)
  and [PHEBS-118](https://kite.meddeb.me/phebs/browse/PHEBS-118/) keep
  the [last verified HEAD searchable](./guides/OPERATIONS.md#whole-repository-publication-handoff)
  through normal selector and commit changes. Results identify the commit
  served while the new reader loads. Further freshness work can examine
  bounded parallel hashing and a single verified read per shard. Also trace
  the 99–107 unattributed seconds on cold runs and the 91–101 seconds
  between settled evidence and a current catalog. A numerical target remains open.
- **Scheduled maintenance.** [PHEBS-110](https://kite.meddeb.me/phebs/browse/PHEBS-110/)
  targets March 12, 2027 for the next renewal. All v0.3.30 records expire
  on March 20, 2027 at 23:59:59 UTC.
- **Horizontal scaling.** The [three-host tests](./BACKLOG.md#p6-three-host-results)
  and [full monorepo comparison](./BACKLOG.md#p6-full-monorepo-results)
  are complete. [PHEBS-134](https://kite.meddeb.me/phebs/browse/PHEBS-134/)
  addresses service availability during standalone updates. The next
  [P6B experiment](../PLAN.md#remaining-p6-work) removes the full direct
  index from the coordinator. [P6A](#on-demand)
  awaits measured contention or an ownership need. Deployment remains
  unscheduled.

## Historical planning notes

The dated plans and measurements below preserve earlier decisions. Their
“Now” and “Next” headings refer to the work at the time of each entry.

**Execution host baseline (2026-10-06):** all future rehearsals, ceremonies,
and reruns of earlier workloads target the current Ubuntu Linux amd64 machine
with 14.89 GiB measured physical RAM. The former Darwin/arm64 and 24-GiB
requirements are superseded; old signed evidence keeps its original host
facts. T42.H1 records the baseline, and T42.H2 is the next host prerequisite:
Linux custody/process/pressure adapters and new resource-bounded admission
must pass here before execution. Missing Linux support is implementation work
on this machine. The 120-GiB available-disk prerequisite remains. This change
establishes no rehearsal, ceremony, scale, or release result.

T42.H2a is the first implementation slice: bounded Linux native process-tree,
resident-memory and executable-path observation in T40's collector, shared by
T42's existing gauges. Resident memory uses kernel page-table rollups rather
than approximate stat/statm counters. Custody, session/orphan cleanup, pressure
filesystems and prospective measured resource admission remain open; this slice
alone does not make a rehearsal or ceremony ready. Its finite Linux normal/race
and real T42 gauge checks pass; broader legacy platform/dispatch gates remain
qualified in the owning backlog record. Linux input/tool/signer/dispatch custody
follows native accounting.

T42.H2b adds Linux sealed direct-input custody as the next prerequisite:
anonymous kernel-protected bytes, read-only descriptors and scoped joined use,
with a separate payload-memory reservation required beyond process RSS. It
keeps the existing Darwin namespace contract exact and adds no ceremony entry
point. T42.H2c owns Linux direct-tool provenance and protected image binding;
session/descendant teardown, pressure adapters, prospective plan versions and
aggregate resource admission remain open before complete readiness.

T42.H2c supplies Linux direct-tool custody: exact reference-built Go images,
a sealed SurrealDB version probe, and a separate held-object process matcher for
anonymous images. Historical pathname refusals stay exact. Retained uncertain
probe custody remains unusable until joined/drained cleanup succeeds; successful
observations are not loader/helper or full toolchain admission. T42.H2d next
owns signer/namespace custody. Git/Go SDK/helper and fixed-system recipes,
session/hard-death integration, pressure adapters, new plans and aggregate
resource/readiness admission remain open; no ceremony entry point is enabled.

T42.H2d supplies Linux signer, namespace and returned-evidence custody: the
exact ceremony claim, one-shot key generation with real `/usr/bin/ssh-keygen`
derivation and comparison, private-namespace retention, candidate sealing and
authenticated returned evidence run on Linux amd64 behind widened build tags,
and only the exclusive promotion rename is platform-specific. Fixed-system
admission keeps two distinct seams — resolved-path equality for the external-tool
observer and the stricter literal-path rule for the system-tool holder — while
Linux Git/Go/SurrealDB child probes refuse before any path resolution, scratch
directory or execution. Darwin behavior, sealed plans, receipts and retained
evidence bytes stay exact, and the platform gate admits only `darwin/arm64` and
`linux/amd64`. Git/Go SDK/helper and fixed-system recipes, session/descendant
hard-death integration, pressure/allocation/restore adapters, new Linux plan
versions and aggregate physical/effective-cgroup resource/readiness admission
remain open; no ceremony entry point is enabled.

T42.H2e admits the shared Git and Go child-probe observation recipe on Linux
amd64, so the public external-tool observer now runs one identical closed recipe
on both frozen hosts instead of refusing every Linux version probe. The oracles
stay structural and role-bound: Git must resolve an exec-path whose core image
hashes equal to the selected image, so a delegating shim cannot bless an
unrelated helper, and Go must equal the verifier toolchain exactly. SurrealDB
deliberately keeps its single admitted Linux route — the sealed custody from
T42.H2c — and the public path refuses that role before resolving, hashing or
executing anything, rather than issuing a second, weaker identity for the same
bytes. Linux admission is a fail-closed role allowlist, so an undecided future
probed role refuses rather than being silently observed with no platform
decision. Fixed-system roles, the resolved `/bin/sh` seam and the
`external-executed-file-v1` provenance are unchanged, and `validateExecutionHost`
remains the separate freeze-platform fence, so no Linux plan can be frozen from
this. Git's remaining exec-path helpers and Go's GOROOT/SDK locations stay
unadmitted on both hosts, so an observed identity is neither a launch recipe nor
dispatch authority. Native session/descendant hard-death supervision, isolated
pressure/allocation/restore adapters, new Linux-bound plan versions and
aggregate physical/effective-cgroup resource/readiness admission remain open; no
ceremony entry point is enabled.

T42.H2f integrates native session and descendant hard-death supervision with the
Linux custody primitives. The Linux private-session census and the inherited
preparation drain no longer launch `/bin/ps -Ao pid=,stat=`; they enumerate one
session from a single bounded native `/proc` directory census plus one `getsid`
per host PID, reading a `/proc/<pid>/stat` state and one confirming `getsid` only
for PIDs that already match the session. That retires the retained T40.13r
failure class on this host rather than working around it, since the census child
is setuid-root and a coherent task-all-info observation met the same `EPERM`, and
a supervision path that launches a child could make that child a member of the
session it was proving empty. `PrivateProcessSessionMembership` and its
confirmation semantics — double session-identifier confirmation, defunct
filtering between them and identity-token equality before and after — now live in
one shared `darwin` or `linux` file rather than being restated for Linux, with a
per-platform defunct adapter because Darwin narrows one short-BSD status while
Linux narrows one `stat` state to three native dead states. The Darwin runtime
path stays byte-exact, so V1–V32 evidence, sealed plans and receipts are
unchanged, and the shared fence test now executes on Linux instead of only
cross-compiling for Darwin. Its finite Linux normal/race selectors and a
twenty-repetition boundary pass; the inherited `spike/t4013` toolchain failure,
one retained zero-margin Linux sampler flake and the two retained `spike/t421`
Linux failures stay qualified in the owning backlog record. No launcher authority
and no session teardown
authority follows. The legacy `ps`/`pgrep` sampler cluster and the sampler's
`/bin/ps` fallback are retained off the production Linux path rather than claimed
removed. Git exec-path helper manifest and Go GOROOT/SDK location recipes,
isolated pressure/allocation/restore adapters, new Linux-bound plan versions and
aggregate physical/effective-cgroup resource/readiness admission remain open; no
ceremony entry point is enabled.

T42.H2g bounds the two delegation locations the admitted Linux Git and Go
observations could not see. `ObserveExecutionGitExecPathManifest` measures the
exec-path one selected Git core image reports and censuses it structurally —
each entry classified by Lstat type, symlink target, size, permission bits and a
64-byte header screen — requiring exactly one regular native `git` that hashes
byte-equal to the selected image and at least one bare-sibling symlink delegating
to it, so neither a directory of unrelated helpers nor a lone copied core
satisfies the recipe. `ObserveExecutionGoSDKLocation` measures the GOROOT and
GOTOOLDIR one selected Go image reports for itself under `GOTOOLCHAIN=local`,
binds the pair rather than either field alone, and requires the on-disk `VERSION`
marker and a second `go version` probe to both equal the verifier toolchain
release. Both share one bounded Linux census layer that refuses instead of
truncating, sorts explicitly because `ReadDir` returns kernel order, and
length-prefixes every canonical field. Neither hashes a tree: only two paths are
ever read in full on the Git side and one on the Go side, so the 172-entry
exec-path and the 15,026-file SDK stay bounded at 196 and 26 metadata
inspections respectively, and the SDK is never walked. Neither observation adds
a field to `ExecutionToolIdentity`, so an observed identity remains neither a
launch recipe nor dispatch authority, and both stay unadmitted on Darwin. No
launcher authority, session teardown or dispatch admission follows. The Linux
immutable-flag input-custody model, isolated pressure/allocation/restore
adapters, new Linux-bound plan versions and aggregate physical/effective-cgroup
resource/readiness admission remain open; no ceremony entry point is enabled.

T42.H2h prepares linux ownership observation and protected-input boundary.

T42.H2i prepares linux byte observation and allocation seams.

T42.H2j prepares prospective aggregate linux memory calculation.
This is bounded source preparation; actual Linux admission/readiness remains open.

T42.H2l implements the fixed-root Linux physical/effective-cgroup observer.
Its source/model, scoped static and both Linux compile-only checks pass; native proof remains
deferred until Ben's office return. Complete ancestry, source-owned reservations,
prospective versions and actual admission/readiness remain separate gates.

T42.H2n repairs the inherited source launch-inventory check and closes the
epoch config's managed-installation exclusion. Both supported host-source
inventories remain exact; no runtime site, plan limit or native gate is widened.

T42.H2k implements the distinct owned read-only Linux input-tree loan next.
Its fixed helper copies inside a private namespace, closes writers, protects the
mount and joins before publication. Source/model checks proceed on the Mac;
real namespace acceptance and ordinary tool/plan integration remain pending.

T42.H2m implements a separate root-owned isolated Linux pressure filesystem.
Existing operator privilege and exact formatter admission remain prerequisites;
unprivileged input namespaces cannot mount this block filesystem. Source/model
checks do not establish native geometry, pressure/restore execution or readiness.

## Current product posture

**Release posture (2026-12-21).** The Linux amd64 package for
[v0.3.30](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30) ships from
[`9799d15c`](https://github.com/bmeddeb/phebs/commit/9799d15c8675abceec0062cf399b0648fab76e1e).
[PHEBS-109](https://kite.meddeb.me/phebs/browse/PHEBS-109/) renewed the 16
default-on records for Atlas, callers, comparisons, impact, field references,
Kafka and Buf WIRE. The package passed integration gates and upgrade,
backup, restore and rollback from v0.3.29 on both backends. Source builds
need a signed selection to enable these claims. External validation remains
`NOT_ESTABLISHED`. See the [upgrade and expiry guidance](./guides/OPERATIONS.md#pack-release-status-expiry-suspension-and-rollback-t484)
for the deadlines and release IDs.

PHEBS-68 and PHEBS-74 closed the OIDC and configuration compatibility
follow-ups. PHEBS-71–73 completed the faster-update work under PHEBS-64
and PHEBS-70, covering bounded catalog cleanup, partition reuse and
readiness reporting.

PHEBS-72 re-stages authenticated neutral partition facts through the current
evidence sink, skipping parser execution for unchanged complete inputs. Its
bounded native delta and return execute one of three parsers and reuse two,
while retaining fresh citations and complete publication. Source reads,
evidence staging, resolver and relationship work remain measurable stages in
PHEBS-73. Auxiliary cache bytes inherit committed-generation retention.

PHEBS-73 supplies prospective combined-result v2 attribution. Separate readiness
milestones and unique current-generation executor reuse accompany unioned
handler/deferral intervals with explicit unattributed time. Bounded reporting,
catalog-progress and native reuse tests form the PHEBS-64/70 acceptance record.
The working target is changed-partition parser work and bounded catalog
progress. The absolute freshness budget remains undecided, and historical
combined-scale results retain their measured claims.

**Historical scheduling snapshot (2026-10-18, T48.1a).** merged main through
[PR #128](https://github.com/bmeddeb/phebs/pull/128) contains the scheduled
independent Mac implementation and presentation leaves. The
[current inventory](./BACKLOG.md#t481a-current-inventory) supersedes the
remaining-work and branch/integration statuses in earlier dated dispatch notes
below, while retaining their historical facts and qualification scopes.

T42.H2q is split into PR-sized prerequisites so qualified work can integrate
under Ben's standing green-PR merge instruction. H2q.a owns the fixed reachable
neutral Go layout and controlled PID1/detached-leaf lifetime proof; its native
qualification passed at `f9f8f314` with zero skips (160.27s lifetime, 344.20s
compile), preserved failed receipts and independent review with no findings.
H2q.b follows with the complete protected SDK/module/
source reference-build owner and all remaining parent acceptance criteria.
Neither scope waives full H2, resource/readiness, freeze or execution gates.
The corrected H2q.b actual-author confirmation at `71761b33` passed with zero
skips in 684.85s, protecting 56,370 entries / 971,238,165 logical bytes with
original-input namespace masks, complete byte/BuildInfo equality, actual joins,
empty sessions and exact cleanup. Its retained first failure and source-free
[receipt](../spike/t42h2q/protected-reference-linux-20261020.json) preserve the
qualification boundary. Normal/race, static, supported arm64 compile-only and
independent source/custody/cost review pass. Next is the distinct Linux author
consumer/source owner, then executor/pressure/restore and aggregate admission;
this component issues no complete H2/readiness/freeze authority.

H2q.c's root-pinning correction passed all seven focused/static/documentation/
compile-only gates at `a7d3963d`, with actual joins, empty sessions, zero skips
and independent source/custody/cost review without findings. Its
[receipt](../spike/t42h2q/root-pin-linux-20261020.json) preserves the first lint
failure and corrected evidence. Final evidence review precedes integration;
the pending H2r.a route diagnostic must adopt this ordering before qualification.

H2r.a adopted the correction and passed its first required native controller-FD
route diagnostic at `83bdc7a3` in 175.92s with zero skips, joined roots/empty
sessions, clean TMP and independent source/custody/cost review without findings.
Its [receipt](../spike/t42h2r/controller-git-route-linux-20261020.json) keeps the
diagnostic boundary explicit; final evidence review precedes integration. Next
is H2r.b standalone Linux serial author/source ownership, followed separately by
shared-controller/live-server binding and the remaining H2 gates.


H2r.b's standalone actual Linux author/source owner is integrated through
PR #153 (`5e4cb0bd`). Its first required native run at `722c772b` passed in
957.80s with zero skips: three complete 2,031,604-leaf inventories, exact 4/3/3
Git, canonical responses, terminal completion, actual joins and empty sessions.
Independent final review verified 107 raw hashes and 13 source hashes without
findings. The [receipt](../spike/t42h2r/standalone-author-linux-20261020.json)
retains failed pre-gates and narrow joined byte observations. Next is H2r.c.a's
shared-controller author launch, then c.b protected epoch inputs and c.c actual
live-server borrow composition. These PR-sized subgates retain every parent c
AC and issue no complete H2/readiness/freeze or ceremony authority.


H2r.c.a's shared Linux parent/author transport qualified at `d87fa724` with
normal/race, real bounded shared PB/DA/PC transitions, exact 4/3/3, unrelated
producer continuation, actual pin-refusal settlement, static/docs and Linux
arm64 compile-only gates. Independent source/custody/cost review has zero
findings; the [receipt](../spike/t42h2r/shared-author-linux-20261020.json)
retains failures and joins. Evidence review/integration precedes c.b protected
epoch inputs, then c.c actual live-server composition; parent H2r remains open.


PR #154 integrated c.a at `a93fe4f3` after final zero-finding review of 59 raw
and six source hashes. The topic branch and integration worktree are retired.
Current Linux work is c.b protected epoch inputs; c.c actual live-server borrow
composition and every broader H2/readiness/freeze gate remain pending.

c.b's corrected `f10b5aa5` passes all fourteen serial pre-native gates and
zero-finding source review. Required bounded native input ownership passes in
190.42s with eight protected inputs, four writable roots, five ordered listeners,
actual joins/empty sessions and clean teardown. Its
[receipt](../spike/t42h2r/epoch-inputs-linux-20261020.json) preserves failures and
exact bindings; evidence review/integration precedes c.c. Full reference-author
and live-server composition, prospective Linux memory reservations and all
broader H2/readiness/freeze gates remain pending.

PR #155 integrated c.b at `290e1518` after final zero-finding evidence review;
branches and the integration worktree are retired. Current work is c.c's actual
Linux live-server/author composition, including whole held-loan lifetime, native
workspace/session/image binding and the source-owned prospective resource policy
recorded in PLAN. Full c.c native acceptance and every broader H2/readiness/freeze
gate remain pending; historical plan and meter contracts stay exact.

c.c's first exact `2754d208` native stopped at resource admission after all
three actual reference comparisons joined successfully. Policy v1's complete
10,504,626,176-byte requirement exceeded the observed 8,633,675,776 available
bytes; no author/server operation started. The retained
[failure receipt](../spike/t42h2r/live-borrow-admission-failure-linux-20261020.json)
earns no composed pass. Prospective v2 tightens whole-root RSS to 4 GiB without
reducing the workload, payload charges or kernel/cache/host slack. Joined-error
propagation and actual-closed cleanup corrections still need exact source gates,
independent review and the same full native acceptance.

Exact `9ee06e75` passed its 22 pre-native gates. A later confirmed shutdown
classification race needs a bounded current-anchor correction before the next
full native run: retain expected unreaped roots in the whole census without
claiming their executable image. Prospective private policy v3 retains v2's
4-GiB bound and complete workload. c.c/PR #156 remains unqualified until the
correction's focused gates, independent review and full native acceptance pass.

Exact `909abcea` then failed its full native attempt during author A before an
accepted response, after three successful reference comparisons and successful
v3 resource admission (8,357,285,888 required / 8,975,831,040 available bytes).
No server launched. The
[author failure receipt](../spike/t42h2r/live-borrow-author-failure-linux-20261020.json)
binds 52 source hashes and five raw control files; its failed fixture remains.
The first resource/census/classifier predicate is unknown. Source review
confirmed joined sampler/control errors still poison valid image loans through
cleanup; a separate finite author/nested-Git census-to-reap race also needs
bounded qualification and source-owned lifecycle synchronization. Cleanup and
private first-refusal/actual-Wait diagnostics are being corrected. No unchanged
full-native retry or composed pass is authorized by the pre-native gates.


Current full native acceptance remains open: exact `a45536f7` passed initial
memory admission, then retained a grpc-caller typed-partition facts3/2 refusal.
A 19.32-second read-only production extraction replay reproduces it and stages
all 56 applicable partitions under the existing corrected typed-scope policy.
The historical per-partition semantic oracle also needs a prospective correction;
a configuration-only change cannot close the gate. PR #156 stays draft, with
all historical evidence and runtime bounds preserved.

Prospective V6 implementation now binds allocation/config/policy and the
current partition oracle, preserving historical V1–V5 and the formal V5
default. The
[bounded record](../spike/t42h2r/live-borrow-typed-extraction-v6-bounded-linux-20261021.json)
passes 178 normal and 178 race nodes, static/cross-compile/docs gates and clean
source/cost review. It explicitly retains unresolved caller attribution and
accounts for repeated source reads. Fresh full native acceptance remains open;
no H2/freeze completion is inferred.

The subsequent exact `9bc9e426` full native attempt failed first-server
`health-a` after 1,394.960s, following three protected comparisons and initial
memory admission. Its
[retained failure](../spike/t42h2r/live-borrow-detached-read-failure-linux-20261021.json)
records a read-time proc disappearance and unknown inner custody. The narrow
detached EXIT-metadata classifier correction requires bounded real-kernel
qualification before another full run. PR #156 remains draft and unmerged;
the V6 cold-extraction path was not reached.

The 2026-10-23 MED-495 physical-B follow-up binds native preimage lookup
operands to scalars so the existing full unique-index lookup replaces repeated repository-wide scans.
V11 remains a failed full qualification with retained raw evidence. Native
planner/result, fence/accounting and source review gates precede any new exact
admission; no deadline, payload, RSS or custody gate changes. MED-496's full
checkpoint/successor acceptance remains open.

T42.H2s.a (MED-496's first prerequisite) retains the actual Linux tracer root
Wait facts separately from composite operation errors. Native checkpoint restart
refuses before terminal mutation while root-first survivor, EM/control retirement
and successor ownership remain unimplemented. This source preparation is
isolated from the running `f8f00f40` c.c qualification on maria. c.c acceptance
and independent review still precede integration; no readiness/freeze advances.

T42.H2s.b adds an isolated real-kernel root-first custody control: original
creation identity, current adopter parent, positive survivor RSS and held image,
strict incomplete-census refusal, genuine root Wait and separate adopter reap.
Its test-only subreaper changes no runtime host setting or admission. Runtime
survivor charging, EM/control retirement and successor implementation remain
open under MED-496; maria's separate c.c run remains unchanged.

T42.H2s.c implements source-owned survivor-cohort sampling and terminal
measurement retirement. A real external-adopter control charges the orphan's
positive RSS once while retaining its actual parent and strict source proof.
The whole meter unions current ancestry with authenticated cohort candidates;
ordinary tree validation stays strict. Native checkpoint entry remains closed
pending actual finish, successor recipe and recovery composition. These bounded
controls do not close MED-496 or its separate c.c integration dependency.

T42.H2s.d prepares strict Linux native terminal finish: original SIGKILL
Wait plus actual cleanup joins, without hiding accounting/transport siblings
or expiry. Actual multi-threaded root/child actor controls qualify the lower
mechanism. Native checkpoint entry remains closed pending successor recipe,
post-kill creation/exec and full checkpoint/recovery qualification; the parent
c.c dependency remains open.

T42.H2s.e prepares the explicitly authenticated EM02 checkpoint/recovery
measurement contract and paired foreground/index runtime V3. Its seven/one
points match existing source workspace boundaries; historical EM01/V2 remain
exact. This protocol component is not yet selected by native constructors.
Launcher debit, policy and actual successor/source-transfer composition remain
next, with native checkpoint entry closed and MED-496 acceptance still open.

T42.H2s.f adds isolated real-kernel post-root-death FORK/initial-stop/EXEC
controls through production dispatchers, including exact held images, positive
RSS once and actual parent reap/HUP before descendant retirement. These manual
shell/sleep mechanics change no runtime policy, Surreal safeguard, Maria input
or checkpoint gate. Actual source-owned successor composition remains next.

T42.H2s.g prepares one launcher engine binding for the existing output debit,
endpoint and bootstrap, plus recipe-aware runtime continuity. Bounded wire
controls preserve EM01 selection and prepare EM02's exact reservations inside
the unchanged ceiling. Native EM02 selection, prospective policy and actual
checkpoint/successor composition remain open; no native entry is enabled.

T42.H2s.h fixes two recovery workspace checks that silently omitted Linux's
native-owned workspace. Prepared native recovery now selects its required
existing samples and fails closed on missing evidence. Bounded HTTP/native-walk
controls do not select a checkpoint policy or prove a successor; actual native
composition and MED-495 qualification remain open.

T42.H2s.i prepares one source-issued native recipe/policy identity across
coordinator, admission, trace and launch choices. Historical v11 bytes and
EM01/V2 selection stay exact. Bounded normal/race, static and supported tagged
compile gates pass with source/cost review clear; a closed checkpoint descriptor
is preparation only. Epoch four and native checkpoint entry remain unavailable.
Actual successor composition and MED-495/MED-496 acceptance remain open.

T42.H2s.j implements the source-selected Linux checkpoint and
fourth-epoch path through an unexported qualification constructor. Ordinary v11
and historical prepared v12 remain exact. Real terminal/cutover ownership,
ordered listener release, repeatable run-bound checks and completed endpoint
points must compose with actual successful samples. Bounded controls cannot
replace the opt-in native composition run, which requires a newly admitted exact
image/profile. Its source-bound bounded record passes normal/race, real protocol,
static/docs and four supported dual-tag compile gates with independent review
clear; the full composition was not executed. Full MED-495/MED-496 acceptance
stays open.

**2026-10-27 MED-496 diagnosis:** V20's first retained recovered-read failure
has nil decoded record ID after the outer current-digest fence, not established
persisted-row absence. Fresh strict single-token SDK Runtime, callback timing,
query-view, lifecycle and codec controls precede any behavior attribution. The
next scoped candidate adds only optional same-query closed reader diagnostics;
full qualification, original-attempt proof and all custody/accounting/RSS gates
remain open. No new installation or full run is implied.

**2026-11-04 MED-496 native checkpoint pass:** V24 at exact source
`0493be25` (T42.H2s.p, plan V7) passed
`TestLinuxEpochRequiredNativeCheckpointLiveBorrow` on dave in 6,595.77 s. All
four server epochs and three author revisions ended with actual Wait and
empty sessions. The epoch-three-to-four checkpoint succeeded with an actual
prior hard-death Wait and successor Wait. V23's epoch-four Recovered refusal
does not recur. The engine is the surrealkv#428-patched SurrealDB 3.2.0, not a
stock release. One host and one run grant no scale, readiness, freeze,
MED-497 executor/profile or ceremony claim. See the
[source-bound record](../spike/t42h2r/native-checkpoint-pass-v24-dave-linux-20261104.json).

T42.H2t.a implements MED-497's bounded Linux executor prework and original-parent
custody. The inner must independently derive its protected reference lineage;
serialized identity and controller-only proofs cannot issue its profile. Full
formal Linux entry remains closed. H2m pressure preparation's root0700 versus
unprivileged linked-root handoff remains a separate required boundary, followed
by prospective Linux profile/plan admission and MED-498's operational pressure
composition. No bounded prework control closes MED-495/MED-496/MED-497.
Its thirteen final bounded gates passed with independent source/cost/oracle
review clear. The exact protected-executor native body was compiled only;
actual composition and complete profile acceptance remain open.

T42.H2t.b now implements the required root-pressure-owner to unprivileged
workspace descriptor handoff. It needs a genuine root executor actor with its
own protected source/image owners, independently verified target inputs and
actual child/helper/cwd/control retirement. Source preparation does not install
or admit that broker, execute privileged composition or close formal profiles.
Its corrected bounded checkpoint passes thirteen final commands, with connected
normal/race each passing 566 nodes and one inherited frozen-Darwin/arm64 skip.
Static/docs and four supported tagged compiles pass; genuine native composition
and full MED-495/496/497 acceptance remain open.

T42.H2t.c now selects the source contract for the actual author inside the
descriptor-bound pressure workspace. A new target bootstrap/private namespace
must preserve exact credentials, source/image ownership and the original Wait;
private helpers retain host runtime access and original input masking. The
genuine producer-7/phase-2 author operation retains its enclosing live graph.
A separate prospective healthy-derived-root retirement policy bounds physical
inventory, backing and work before removal, preserving failed or unknown roots.
Source implementation and source gates are staged on the ticket branch; fresh
native admission, the full positive and full MED-495/496/497 acceptance remain
pending. The new capacity arithmetic establishes no 4-GiB fit, complete
formal profile or MED-495/496/497 acceptance.

Ben's 2026-10-22 instruction authorizes integrating PR156 and PR164–167 as
reviewed implementation checkpoints while cleaning maria after verified archival
transfer. It supersedes their full-native integration hold only. V10 remains a
failed full qualification; MED-495 and MED-496 acceptance remain open, native
checkpoint entry stays closed, and no readiness/freeze/scale gate advances.

MED-495's next correction replaces full-shard hashing through retained mmaps
with bounded reads from the same descriptor before mmap. Full byte validation,
held current/prior readers and source/generation/accounting fences remain;
ctime and full-mode checks strengthen mutation refusal. A bounded real-shard
diagnostic confirms substantially lower mapped residency, without establishing
whole-workload fit. Review and source gates precede exact new-source admission
and one fresh maria qualification under the unchanged 4-GiB bound. MED-496
checkpoint/successor composition continues independently while that run executes.

MED-495's v12 attempt passed the physical-B prefix, then failed at logical
handoff. Offline replay identifies earlier repeated materialization exceeding
the unchanged resolver-byte ceiling; its first cancellation cause is unknown.
The correction reuses the admitted bounded Git batch reader per actual build
and retains private failure stages. Bounded review/tests and commit/push do not
replace fresh full qualification or enable MED-496 checkpoint entry.

The subsequent v13 source `bfcfb559` failed at return Health/ReturnA after the
physical and logical calls returned nil. Its generic unjoined trace refusal
does not establish a causal defect; retained owners and absent recorded PIDs
do not prove clean teardown. A diagnostic-only follow-up labels private refusal
branches, clears stale current-task context and separates return assertions.
No predicate, admission bound or public error changes. Focused review/gates and
scoped commit/push grant neither a rerun nor full MED-495/MED-496 acceptance.

Next: [Linux office handoff #124](https://github.com/bmeddeb/phebs/issues/124)
mechanism qualification → remaining T42.H2 consumer/executor/resource admission
→ T42.2v restored launch → complete readiness → T42.2o fresh freeze → separately
authorized execution → T42.3 posture. Installed managed SCIP (T45.7/T45.10) still
needs admitted compiler/sysroot/offline inputs and actual installed navigation/
teardown proof; T45.9 still needs the eligible 5,000-service/12-GB target and
host. T45.10a's presentation acceptance is complete independently.

T42.H2r.c.c exact `c92ea2de` next stopped at initial memory admission before
operational author/server launch: a derived 94,277,632-byte deficit under the
unchanged policy, after three joined reference comparisons. A one-shot
preparation-heap collection/scavenge precedes fresh admission prospectively;
all payload charges and limits remain. Per-component diagnostics are retained
on future runs. Payload growth remains unattributed, and finite-child custody
and full composed acceptance stay open.

The finite-child research now has a positive fixed Go-tree result with genuine
root/application DA waits and live-parent reaps, including a real no-exec
lifetime matching the pinned SDK's pidfd-support helper shape. Its [receipt](../spike/t42h2r/finite-go-tree-mechanism-linux-20261020.json)
retains the earlier failed attempts and exact limits. Production trace/census
synchronization, generic missing-barrier refusal and full native composition
remain open in #156; this bounded result does not advance H2/readiness/freeze.

The prospective v4 implementation now binds actual Start/trace/Wait to held
resource ownership and serializes current-death classification and real reaping
with the complete sampler. Bounded own-image kernel controls passed 84 normal
and 84 race nodes without skips, with the tagged diagnostic control, lint/vet,
docs/glossary/whitespace, supported 64-bit compilation and clean source/cost
review. The [bounded record](../spike/t42h2r/event-trace-v4-bounded-linux-20261020.json)
retains earlier failures and the original memory/deadline gates. Full composed
native acceptance remains open in draft #156; H2/readiness/freeze do not advance.

The actual `67434d94` full composition then stopped at author A after protected
rebuilds and fresh memory admission passed. Its first refusal is a controller
pidfd live-before check; the original poll count/mask/errno are unavailable and
EINTR remains unproved. Actual author Wait/join/session closure was recorded;
no server launched. The [failure record](../spike/t42h2r/live-borrow-controller-poll-failure-linux-20261020.json)
retains the exact fixture and source archive. PR #156 is draft with a failed
local native status; narrow diagnostic/interruption handling and fresh complete
qualification remain pending.

That correction prefix passed its actual classifier/close-reuse controls, but
its bounded Git-parent trace failed root Wait with a Z leader and still-traced
nonleader. The [record](../spike/t42h2r/event-trace-v4-git-parent-failure-linux-20261020.json)
retains the exact failed prefix; race/later gates remain unrun. No full native
or integration advance follows.
The first v5 mechanical control reached partial-Z refusal and actual group
terminal evidence, but failed its transient-map assertion before genuine root
Wait. A test-only observation correction retains that failed prefix and the
exact Wait0 oracle; bounded qualification and full composition remain open.
The distinct delivery-stop continuation needs an explicit native-only fixed
two-thread interpreter control and actual SIGKILL Wait/joins, preserving the
separate Go natural-Wait0 check and all production admission boundaries.
The final prefix then passed normal but failed its unchanged Go-parent race
context. Its cause remains unproved. Source-owned queued gate acquisition
removes a separately identified polling handoff gap within the same existing
two-second turn budget; cadence, strict predicates and real joins stay exact.
No complete affected-gate or full-composition pass follows yet.
The next stress prefix captured a concrete interrupted trace pidfd poll after
queued-gate controls passed. Share bounded same-context EINTR continuation for
normal trace work; existing cleanup loops discard only that interrupted attempt
and reach their existing wake/tick. Earlier causes stay unproved, all other
fences stay strict, and source qualification remains pending.

The corrected v5 bounded mechanics now pass 121 normal and 121 race nodes,
two native controls per mode, three unchanged Go/Git repetitions per mode,
tagged lint/vet, docs/glossary/whitespace and supported 64-bit compilation,
with no skips and clean source/cost review. Two explicit negative-test lint
comments are the independently verified functional carry; the earlier lint
failure remains retained. The [v5 record](../spike/t42h2r/event-trace-v5-bounded-linux-20261020.json)
binds these results. Fresh exact-source full native composition remains open;
PR #156 and parent H2/readiness/freeze do not advance from bounded tests alone.


Exact `e934dd6e` then passed all three protected comparisons, fresh v5 memory
admission and author A's genuine Wait0/empty session, but failed cold indexing
after 2,194.315s. The joined whole meter reported a completed sampled RSS sum
above the unchanged 4-GiB limit; exact bytes, first meter and process/class
attribution were not printed. No trace/census refusal or OOM is established.
The [cold RSS failure record](../spike/t42h2r/live-borrow-cold-rss-failure-linux-20261020.json)
retains source/raw bytes, the failed fixture and subsequent accounting failures.
A separate wrapper hash-prefix predicate was false despite the exact prefixed
policy digest in stdout; it does not supersede the native failure. The native
failure logger now prints already-saved joined whole/server snapshots without
re-probing. Memory attribution/optimization and fresh full acceptance remain
open; the logging change authorizes no unchanged rerun or limit relaxation.
The two focused diagnostic controls pass normally and with race; tagged vet/
lint, docs/glossary and whitespace also pass, with clean independent review.
These are diagnostic checks only; no memory or full-composition pass follows.


Prospective private resource policy v6 now selects a source-owned serial Zoekt
HEAD recipe. A fixed optional authenticated tool-binding token is issued only
after the genuine Linux held-resource check; child bootstrap validates the
existing three-server producer/phase contexts. The index boundary requires the
complete original HEAD argv and inserts one `-parallelism=1` before the final
repository. Current bindings, including the required token, are compared before
every parent permission. No caller knob, new FD6/Workspace scope, ordinary/
Darwin behavior change or historical formal V1-V5 recipe reinterpretation is
introduced. The full workload, 4-GiB RSS envelope, payload charges, cadence and
deadlines stay exact; longer indexing can still refuse. This reduces overlapping
shard builders but does not identify the old culprit or prove memory fit.
Refusal/canonical/continuity normal/race and broader source/review/native gates
remain pending; neither private v6 nor diagnostic qualification closes c.c.

Subsequent v6 bounded qualification (2026-10-20) passes all fourteen serial
gates: focused normal/race controls, full dispatch normal/race, affected Linux
normal/race, launch inventory, tagged vet/lint, supported other 64-bit compile
targets, docs/glossary and whitespace. Actual roots return zero with empty
sampled sessions and unchanged source; independent source/cost review is clean.
[`serial-index-v6-bounded-linux-20261020.json`](../spike/t42h2r/serial-index-v6-bounded-linux-20261020.json)
binds this bounded prefix. The later owning qualification prose receives fresh
docs checks. Fresh immutable preparation and complete native composition remain
the next gate; neither memory fit nor c.c completion follows from bounded tests.

Exact `f365c9b8` then failed the full native gate after 3,001.3825s.
Three protected comparisons and fresh v6 initial admission passed; the first
refusal was `event/identity` at a registered Git leader's EXIT event, with
fresh SID1065407 differing from required SID1059268. Its exact command and
original parent were not retained. The flow stayed unjoined, so neither a
joined RSS conclusion nor complete cleanup is available. The
[session-identity failure record](../spike/t42h2r/live-borrow-session-identity-failure-linux-20261020.json)
preserves source/raw/fixture bindings. A prospective private v7 keeps automatic
Git maintenance enabled but requires foreground execution, authenticating exact
`gc.autoDetach=false` and `maintenance.autoDetach=false` controls for the closed
Linux server contexts. Historical COUNT3 recipes and strict identity/image/RSS
checks remain exact. The selected child rejects command-line policy overrides
before Start; serial HEAD indexing continues. Bounded real fetch/automatic-task
and refusal/race/source gates are being qualified before any fresh full run.
Background maintenance is a mechanism hypothesis, not the failed Git command's
attribution. Full composition and all later H2/readiness/freeze gates remain open.

Subsequent v7 bounded qualification passes all fourteen serial gates:
93 focused normal and 93 race nodes, 613 complete-dispatch nodes per mode,
131 affected Linux nodes per mode, launch inventory, tagged vet/lint, the
three other supported 64-bit compile targets, docs/glossary and whitespace.
No functional failure or skip remains. Four real-fetch controls prove
foreground automatic work with genuine Wait0, strict concurrent census and
root/accounting closure; counts overlap rather than naming unique cases.
Both earlier fixture failures are retained. The first was an ambiguous shell
placeholder. The later generic EXEC refusal remains unattributed because its
executable was unavailable. Equal-content host Git/core objects have different
inodes; the fixture now selects its exact core. Only test image selection
changed; production matching stayed strict. The
[bounded foreground record](../spike/t42h2r/foreground-git-v7-bounded-linux-20261020.json)
binds exact source and raw evidence. Fresh immutable preparation and complete
native composition remain mandatory; no memory fit, readiness or freeze follows.

Exact `d0f8469b` passed fresh protected comparisons and, after Ben freed host
RAM, actual v7 admission (8,900,177,920 available / 8,499,294,208 required
bytes). Author A genuinely joined with Wait0. The full run nevertheless failed
in cold-to-warm after 3,042.842s. Both joined sampler prefixes became unavailable;
no positive sampled RSS breach was recorded, which is not a complete RSS-fit
claim. The whole gauge retained `context deadline exceeded`; that sample uses a
two-second budget while the cold phase deadline is four hours. The generic
notification label also covered failed operations, so the initiating failure is
unattributed. Saved raw controls and exact source remain retained. Prospective
private diagnostics distinguish operation-return, whole and server notification,
first refused sample boundary/substage, and the already-captured joined
inspection failure/body. These diagnostics add no probe, retry or deadline.
Bounded qualification, independent review and fresh complete native acceptance
remain mandatory; c.c, H2, readiness and freeze remain open.

A later required mechanical signal control refused its pre-reconciliation
worker witness. Source inspection found that its wrapper could reconcile the
worker after an earlier non-Z preflight but before the test recorded that
witness. The observed running/untraced worker is consistent with this source
race; the exact failed event order was not retained. The fixture now requires
its actual partial-Z/live-mm/held SIGUSR1 and terminal-refusal witnesses before
its first reconciliation call. The existing eight-second context, one-ms
cadence, exact tracer/image predicates and real SIGKILL Wait/HUP/DA closure stay
mandatory. Failed prefixes remain retained; fresh affected gates are required.

Corrected bounded qualification passes 215 normal and 215 race nodes, plus
three actual signal controls per mode, with zero skips. Tagged vet/lint, the
three other supported 64-bit compile targets, docs/glossary and whitespace
pass. Independent source/cost reviews are clear. The extra complete historical
package command remains incomplete at its eight-minute codec-test timer after
409 passing nodes; it is neither a package pass nor an attributed baseline
regression. The earlier required signal-control failure and its unknown joins
remain retained. Two abandoned failed full-run fixtures are now preserved by a
fully byte/metadata/hardlink-verified forensic archive, with original identity
facts and unchanged outside raw/source controls; this grants no restored inode,
lease, original Wait or cleanup authority. Fresh full composed native acceptance
remains required before integration; H2/readiness/freeze remain open.


The later `304b2b8d` full native attempt failed after 3,448.923s at cold workspace
measurement (HTTP409), after three protected comparisons, initial RAM admission
and author A's genuine Wait0/join/empty session. Its exact diagnostics are
preserved; later unavailable samplers establish neither RSS fit/breach nor clean
custody. The missing Linux engine guard and explicit traced stop/measure/resume
coordination are being implemented under prospective private v8, with existing
points, clocks and numeric bounds retained. Bounded controls and independent
review precede fresh full native acceptance; PR #156 remains draft.

The engine correction's bounded record now passes 98 native tracer, 80 EM01
and 25 store-guard nodes in each normal/race mode without skips. Static gates
and independent source/cost reviews pass. Native positive tests use fixed
pthread creation/join boundaries; fatal-exit lost creation history still
refuses. The failed fixture is verified-forensically archived, recovering
20.27 GB while preserving raw/source evidence and unknown runtime custody.
Fresh complete native acceptance remains required before merging PR #156.


Maria's subsequent `f8f00f40` full run passed source/tool comparisons, held-input
admission and author completion, then failed physical-B at sampled aggregate
RSS 4,422,742,016 bytes against the unchanged 4-GiB constraint. Raw/source and
failed fixture remain preserved. Ben directs its correction: private v10 uses
an authenticated index-child-only `GOGC=50` recipe to reduce GC slack while
preserving historical policies, complete workload and all bounds. Initial
isolated index windows show a 560.85-MiB RSS reduction but deliberately time
out; complete index comparisons, bounded gates, independent review and fresh
full composition remain required. PR #156 remains unqualified for integration.


The v10 correction's complete isolated index builds now both Wait0 over all
2,031,604 files and 89 shards, with a 455.38-MiB (16.34%) lower sampled peak
index RSS and equal sections except generated build ID/time metadata. Bounded
normal/race, static, supported compile and docs gates pass; independent source
and cost review is clear. This is still not whole-composition fit: a fresh full
native execution and its actual custody/terminal accounting remain mandatory.

Production artifact/signature/publication closure for T47.5, T49.4, T50.3,
T51.3, T52.3 and T54.3 remains pending the existing unavailable production key
and the exact owning production decision. Scoped results and unsigned drafts
remain intact. T25–28's recorded outcomes and the T58 not-releasable decisions
are complete for their scope; optional labels and future polish add no current
Mac dependency. No additional independent Mac implementation leaf is scheduled
in this snapshot. This reconciliation changes no runtime or release posture.

**Mac bug audit follow-up (2026-10-18, T57R.4 / #130):** Ben's new audit
request found denied browser-storage startup crashes, late auth-status writes
and premature clipboard success. The bounded presentation repair is independent
of #124 and changes no backend or release authority. Its owning backlog/PLAN
record supplies the regressions and current gates; the Linux, managed-SCIP and
production-signing holds above remain exact.

**Search/file Mac audit follow-up (2026-10-18, T57R.5 / #132):** the new
bounded repair keeps search selection on its result identity, prevents borrowed
repository revisions and stale symbol probes, validates line links, waits for a
revision before copying permalinks and names the read-only source editor.
Normal native idle frames remain exact. This
changes presentation/navigation only; #124, managed-SCIP target/installation
proof and production signing remain pending.

**Repository/service Mac audit follow-up (2026-10-18, T57R.6 / #134):** slow
repository status reads now finish before another automatic poll begins.
Service directory and scope-bar navigation refuse crossed identities, and a
new scope cannot borrow the prior scope's generation or obsolete completions.
Bounded native browsing, retry and back/forward checks pass with unchanged idle
pixels. Linux #124, managed-SCIP proof and production signing remain pending.

**Caller Map/Atlas Mac audit follow-up (2026-10-18, T57R.7 / #136):** bounded
navigation repair removes redundant Caller Map reads, rejects obsolete caller
comparison completions, binds Atlas catalog/detail to current URL identity and
adds exact failure retries. Existing source/citation and partitioned authority
checks remain strict. Linux #124, managed-SCIP proof and production signing
remain pending; validation labels and ceremonies add no integration dependency.

**Impact/Topics Mac audit follow-up (2026-10-18, T57R.8 / #138):** obsolete
Impact and Kafka reads cannot restore old evidence/errors or redirect after
navigation. Saved Impact bundles and topic usage echo their requested identity;
saved failures have exact retry, operation handoffs follow history, and invalid
optional topic decoration cannot crash citations. Bounded integration remains
the merge bar. Linux #124, managed-SCIP proof and production signing stay pending.

**Settings/authentication Mac audit follow-up (2026-10-19, T57R.9 / #140):**
obsolete authentication actions cannot overwrite newer client session/CSRF
state. Invalid status fields refuse with an exact retry; user/role changes reset
private presentation and capability ownership. Settings waits for initial key
inventory, retries its failed reads independently and removes matching revoked
one-time secrets. Linux #124, managed-SCIP proof and production signing remain
pending; bounded integration supplies the Mac merge bar.

**Audit/analytics Mac audit follow-up (2026-10-19, T57R.10 / #142):**
audit offsets advance by raw received rows after overlap deduplication; failed
pages and analytics reads retry exactly and abandoned reads are discarded.
Invalid admin JSON refuses before rendering, the latest-day tile names its
UTC bucket date, and the wide audit table supports keyboard scrolling. Bounded
integration supplies the merge bar; Linux #124, managed-SCIP proof and production
signing/activation remain pending.

**Code navigation/history Mac audit follow-up (2026-10-19, T57R.11 / #144):**
route-owned history, blame and commit reads discard abandoned results and retry
exactly. Commit diffs follow resolved immutable metadata and its first parent;
crossed/malformed response identity refuses before rendering. Source lookup and
patch scrolling support the keyboard. Bounded integration supplies the merge
bar; Linux #124, installed managed-SCIP proof and production signing remain
pending.

**All-ticket execution (2026-10-17, Ben-directed):** resolve actual dependencies
and finish remaining work using three isolated agent lanes plus the lead. The
current inventory is the T48.1 all-ticket table in [BACKLOG.md](./BACKLOG.md).
It schedules Epics 25–28 and records the Mac handoff for backend implementation.
First wave: independent protobuf Atlas admission, receipt catalog portability
(T57R.3), and the dependency audit; the completed audit lane then takes T25.1.
The lead prepares T50.1 comparison contracts/gold cases and serializes spine/Git
changes. Roll ready leaves forward as their interfaces and tests are verified.
Production signing stays pending the existing unavailable key; it does not block
contract/implementation preparation. Linux-native admission/execution, installed
SCIP inputs and other products' independent quality results remain real gates.
Optional Caller Map/Atlas labels, the waived T45.6 target gate, fixed Thrift
typedef code and closed gRPC syntactic lookup are not new work dependencies.
No historical failure is relabelled and no main merge, release or scale execution
authorization is inferred. Expensive host tests run serially.

**T49.3 protobuf binding (2026-10-17):** the independent declaration-only
recipe and signed-selection isolation tests are implementation-complete on
its ticket branch. Normal/race, exact-root/authz/paging, MCP and static checks
pass. T49.4 qualification/UI closure follows; production signing still waits
for the existing key. Caller Map discovery and Thrift remain independently
admitted, and labels remain optional.

**T50.1 comparison preparation (2026-10-17):** freeze the supported two-endpoint
protobuf/gRPC comparison contract and exact source/unit gold cases on the
implemented T47 identity. T50.2 stable admission can follow those reviewed
interfaces without waiting for the production key. T50.3 still owns its direct
quality/operating result and signature; no comparison release follows from
Caller Map/Atlas's integration-test amendment.

**T57R.3 portability closure (2026-10-18):** fixed staged operator catalog
paths preserve production SourcePath authority across checkouts. Native and
scoped canonical comparisons pass across fresh roots; eight reviewed Catalog
values update and 118 baselines remain untouched. This closes the portability
implementation on its branch; full-matrix history and production signing retain
their recorded scope.

**T57R.1 Mac-native closure (2026-10-18):** all three formerly failing Darwin
component checks pass once on unchanged `aa5cf579`, with no skips. Actual gate
samples are normal at 73% used, below 75% resume; original fixture deadlines and
assertions remain intact. Base/cleanup/all-owner test times are 11.07/128.51/
232.54 seconds. Joined helper/store/session/EOF and empty fixture TMPDIR checks
pass. [The finite outcome](../spike/t57r1/mac-native-composition/README.md)
closes that Mac follow-up only; no full package/race matrix, Linux #124,
pressure/whole-phase/readiness, ceremony, scale or production-signing gate is
advanced. Production and test code are unchanged.

**T28.1 source preparation (2026-10-18):** pinned permissive licenses and
all scoped metadata/ACL/application bytes are verified before recognition.
Labels, separate denominators and contract decisions must freeze before the
first reader run. No production recipe or manifest GO is claimed.

**T50.2 comparison admission preparation (2026-10-18):** its independent signed
claim plus released Caller Map now select the shared exact comparison service
on the ticket branch. Joint authority/cursor/citation fences are reused;
unsupported endpoint pairs refuse early. Focused normal/race/MCP/static checks
pass. Actual quality/operating promotion and signing remain T50.3, not inherited
from Caller Map or Atlas.

**T51.1 field inputs (2026-10-18):** a source-labelled public population and
separate authored controls now have reviewed, actual committed evaluator SCIP
inputs, explicit descriptor/lineage witnesses and prospective finite thresholds.
The first measurement follows this checkpoint; production registration and
operating/signing closure remain distinct.

**T51.1 finite qualification (2026-10-18):** the unchanged public14/56 and
separate authored17/7/12 gates pass, including exact descriptor/definition/
citation witnesses. Independent review and bounded checks are complete. T51.2
stable production input/surface isolation can proceed; operating and signing
remain separate, with no broad generator or semantic-write accuracy claim.

**T51.2 field admission (2026-10-18):** the isolated signed recipe, exact
committed-input checks and source/version/authorization fences are implemented
and reviewed with bounded normal/race/store/MCP tests. Mixed explicit provisional
surfaces remain available; no identity bridge or other product is promoted.
T51.3 operating and production signing remain separate.

**T48.5a raw evidence (2026-10-18):** implementation and bounded real-root,
legacy-byte, final-fence and release-domain checks pass on its ticket branch.
The browser exposes exact native authority without inventing legacy runs;
unadmitted retained domains refuse before storage. Main integration remains a
separate decision.

**T25.1 embedded docs preparation (2026-10-18):** authenticated build-snapshot
Markdown/SVG/YAML, exact links and explicit repository-only fallback are
implemented with normal/race/auth/static and four-appearance browser gates
passing. Canonical deterministic comparison and final integration remain open;
this does not add a release or anonymous documentation surface.

**T25.1 documentation browser (2026-10-18):** authenticated embedded docs,
strict links/content boundaries, native keyboard/a11y and twelve canonical
captures with fresh-fixture comparison are implemented and reviewed on the
ticket branch. Repository-only destinations are explicitly labelled; no excluded
history or fixture bytes are embedded. Main integration remains separate.

**T49.4 Atlas closure (2026-10-18):** signed disposable-key native HTTP/MCP/
UI/revocation and eight reviewed canonical frames pass on the ticket branch.
Current partitioned authority, unavailable planes, capabilities and narrow layout
are repaired. Shared scope-help accessibility is tracked separately as T43R.6;
production signing remains pending the existing key. No accuracy/scale or
full-page accessibility claim follows from the scoped integration result.

**T27.1 inputs (2026-10-18):** the document-schema spike has independently
reviewed, digest-pinned labels and public derivation before reader code or
execution. The bounded reader and two deterministic passes follow; this is
isolated spike preparation, with no production pack or live-schema claim.

**T27.1 bounded reader result (2026-10-18):** both frozen 119-case passes,
534 exact facts/citations and public derivation agree. The JSON whitespace
review finding is corrected and independently re-reviewed; normal/race/static
checks pass. The spike is complete on its branch for neutral fixture contract
conformance only. No production integration or runtime-schema claim follows;
future production work requires a separately specified ticket.

**T50.3 comparison inputs (2026-10-18):** independent agent source-only review
accepts the immutable twelve-artifact checkpoint before indexing/predictions.
Five selected public source sites and four outside-pair negatives have frozen
labels, supplied unit composition and finite thresholds. Actual evaluation Git
bindings precede scoring; measured quality, local operating results and the
production signature remain pending. No Linux/scale result follows.

**Caller Map / Atlas sequencing override (2026-10-17, Ben-directed):** bounded
integration tests suffice for these products and their release bindings. The
owning amendment at the start of Epic 47 in [BACKLOG.md](./BACKLOG.md) supersedes
older label-dependent release holds, mandatory ceremonies and extended or
repeated operating rehearsals in this roadmap. The 1,583-unit Caller Map and
657-unit protobuf declaration labeling rounds are optional quality research;
neither blocks T47.3–T47.5 or T49.3–T49.4.

Next: close the actual registration/release gaps with focused ordinary-startup,
real-store, authorization, exact source/generation, paging/citation, HTTP/MCP
parity and release-verification/withdrawal integration tests. Reuse passing
coverage and the existing T47.4 operating result. Record integration-test
qualification honestly in release artifacts; do not invent independent accuracy
or measured capacity. No new release is activated by this policy. Epic 42 and
the separate managed SCIP, pilot and scale programs retain their own scope.

**T47.5 implementation checkpoint (2026-10-17, Ben-routed Mac handoff):**
the fixed released recipe now uses a separate caller admission version, so
existing candidate/caller generation fences prevent experimental publication
reuse. Bounded integration, real-store, signing/withdrawal and focused race
checks pass. The scoped card/manifest/validation and unsigned template are
prepared under `spike/t475/release`; production signing on the Linux key host
and ticket integration remain open. No independent caller accuracy or new
operating/scale result is asserted.

The clean-build real-binary smoke check refused at the existing signer because
its Go build omitted `vcs.revision`; no server launched and the disposable key
was removed. Ben confirmed the Linux signing key/host is currently unavailable.
The draft retains the refusal and awaits an actual VCS-stamped clean build and
production signature; the verifier and source requirements are unchanged.

**T47.5 VCS build correction (2026-10-17, PR #81):** the pinned toolchain's
Git-root detection ignores worktree `.git` files. The new `make release-binary`
path and `make release` build clean worktrees through an exact-commit temporary
standalone local clone and verify real embedded VCS metadata before publishing
the image. Bounded integration tests pass; the earlier refusal stays retained.
Production signing still waits for the existing Linux key, with no new key or
runtime-verifier exception.

**T47.5 VCS prerequisite closed (2026-10-17):** source `0384da45` produces the
real clean, correctly stamped image in 7.202 seconds. A 10.299-second disposable-
key check passes actual signing/self-verification, authenticated ordinary
Caller Map HTTP/MCP exposure, revocation and clean shutdown. The source-bound
receipt is `spike/t475/release/receipts/vcs-build.json`; original failed evidence
stays exact. Only production signing on the unavailable existing key and ticket
integration remain open; no production signature or release is claimed.

**PR #81 integration authorization (2026-10-17):** Ben requests merge of the
reviewed Caller Map admission and VCS build preparation. Fresh bounded
integration, focused race and static checks pass; direct review finds no
blocking issue. Production signing remains pending, so T47.5 release closure
is still open. Next implementation is the remaining protobuf Atlas binding in
T49.3/T49.4 using bounded integration tests; labels are optional.

**Caller Map production priority (2026-10-09, Ben-directed):** after immediate
SCIP operational availability, Epic 47 targets a supported Caller Map release
for repositories within current admitted limits. Ben explicitly keeps
large-monorepo claims gated rather than making the Epic 42 scale ceremony a
prerequisite for this smaller release. T47.1 records the contract and current
gaps; T47.2 freezes and independently validates the selected identity and input
recipes, split into T47.2a (docs-only freeze of the Go/gRPC committed-index
recipe tuple and the prospective caller-quality preregistration) and T47.2b
(corpus sealing with license/provenance records, independent labels and
measurement); T47.3 separates ordinary runtime registration from provisional
extraction switches; T47.4 measures security, lifecycle and operating limits;
T47.5 performs the exact-artifact promotion and product closure. Current
limits are safety ceilings, not measured production capacity. Each Go/gRPC or
Go/Thrift recipe earns support separately. Caller-quality evidence and a
caller-specific release record remain mandatory; the existing dark posture
does not change through this planning decision. Epic 42 continues as the
separate Linux/scale track, and the retained pilot, generated-SCIP evidence
hold and unrelated experimental packs retain their own authority and gates.

**Caller-quality amendment (2026-10-10, Ben-directed):** the corrected T47.2b
three-repository derivation passed all 26 module runs and preserves exact
symbols, including version-skew caller gaps. Ben is the sole human validation
owner/reviewer for this prospective round; results will disclose that limit.
Call sites and declaration attribution are in scope; logical-service edges
are unavailable without a unit snapshot. Relaxed thresholds and sampling are
drafted for Ben's approval before sealing. Source enumeration, scoring
projection, commitment and blind labels remain; T47.4/T47.5 are separate.
T48.4c's already-merged artifact bindings require no replacement implementation.

Ben approved the unchanged quality bar and 97-site/small-census sampling rule
on 2026-10-10. Approval fixes this prospective round's parameters before any
scoring; enumeration, projection, artifact/seed bindings and source review
still precede sealing, and Ben's blind labels precede prediction disclosure.

**Sealing-input preparation (2026-10-10):** the §4 source enumeration
(`spike/t472/universe/`, 24,221 byte-coordinated sites over the frozen derived
commits, reconciled to the census), the §5–§6 frames plan (recall 11,376 in 11
strata, attribution 60 in 3 strata, excluded-kinds ledger accounting for all
non-sampled sites) and the §3 scoring projection and eligible-unit ledger
(`spike/t472/caller_scoring.py`) are implemented and tested, with the §10
preregistration binding bundle naming every still-missing identity
(`spike/t472/bundle/`). Two recall-exclusion source judgments and the
attribution coordinate await Ben's confirmation in the plan's
`review_required`; the seed, candidate identities, blind labels and run
receipt remain unbound. No sample drawn, no label manufactured, no score
produced, nothing published; T47.4/T47.5 stay separate.


**Preparation correction (2026-10-10):** the nine review findings supersede
the preparation counts and rules above. Every Go call expression remains in
the source-only recall population (498,793 sites; 978 imports explicitly
excluded), and 74 individual client interfaces retain four repository×role
strata. Candidate citation/predicate/operation joins, independent unresolved
truth and declaration-lineage edge scoring, complete-family uncertainty
gates, per-stratum processing gates and strict artifact/bundle validation
are corrected without changing the approved parameters. Regenerated
schema-v2 artifacts and the exact fresh review/gate record live in
`spike/t472/REVIEW_PACKET.md`. Ben's source confirmations, candidate frames,
genuine beacon/seed, blind labels and receipts remain unbound; the branch
adds no merge, seal, score, activation or release authority.

**Source-processing capture (2026-10-11):** T47.2k's integrated optional
receipts were exercised by T47.2l's fresh run g at `f0da8d18`. It converged
and reconciled all 7,685 regular Go sources from explicit completed-scan
outcomes, with eleven Go symlinks accounted separately. The narrow operational
summary is in `spike/t472/candidate_run_processing_20261011g.json`; private
source receipts and the live custody are retained. This closes the missing
processing-ledger prerequisite from run e. T47.2b's blind labels, remaining
preregistration bindings, scoring and seal, plus T47.4/T47.5, remain open.

**Blind-label preparation (2026-10-11):** Ben confirmed both remaining
source/frame judgments; T47.2m binds them to the unchanged source populations
and supplies a private source-only reference packet and blank row templates.
The round-specific run-g bundle binds genuine processing outcomes and retains
24 missing fields. No actual draw or human truth was produced. A real caller
proof export and complete considered/withheld call-site ledger remain unbound;
current roots and source-scan outcomes cannot substitute for them. Those
candidate artifacts precede complete frame/seed preparation and blind labeling.
T47.2b acceptance, T47.4 and T47.5 remain separate.

**Candidate bindings (2026-10-11):** T47.2m was integrated/pushed at Ben's
request. T47.2n exports run g's exact caller proof privately and binds a
complete 498,793-site decision ledger from a real-store replay whose chunks,
results and assertion attributes match run g. The ledger distinguishes
unvisited sites from observed withholding. A new bundle retains 22 missing
fields; private candidate frame/ledger material stays separate from labels.
Legacy work counters remain explicitly unavailable and no proof-store write
occurs. Frame/randomness preparation, human truth, commitments, protocol seal,
scoring and T47.2b acceptance remain open; no further integration follows.

**Caller Map bindings (2026-10-11):** review found that T47.2n bound the
extraction base lane (zero resolved callers) rather than what Caller Map
serves. T47.2o binds the live Caller Map read of every declared operation,
reconciled one-to-one to the complete caller-leaf publication: 231 resolved
and 708 unresolved candidate sites. The decision ledger comes from a
byte-identical replay of the leaf scan: 939 reported, 344,034 withheld and
153,820 not considered. The new bundle keeps 22 missing fields. Frame and
randomness preparation, human truth, commitments, seal, scoring and T47.2b
acceptance remain open.

**Round frames plan (2026-10-11):** T47.2p records the exact candidate frame
counts and stratum sizes for run g. The planned samples are precision 206,
unresolved 261 and abstention 1,003, alongside the unchanged recall 1,045 and
attribution 74. Populations stay private and digest-bound, and the frames
bundle keeps 22 missing fields. Ben's seal, the beacon draw, blind labels,
independent ledgers, commitments and scoring remain. Ben decides whether the
unscored abstention frame is labeled.

**Sealing packet (2026-10-11):** Ben dropped the unscored abstention frame.
T47.2q records that in the protocol and plan, adds `seal.py` (seal, gist-bound
NIST seed, frozen draw), and prepares `spike/t472/SEALING_PACKET.md`. Ben's
seal, gist publication and the beacon ceremony come next.

**Sealed and drawn (2026-10-12):** the run-g protocol is sealed. The gist
predates activation, and the seed came from NIST pulse 1979674. The draw
reproduced the sealed counts. Ben now labels 1,583 blind, source-only units
and builds the independent resolution and declaration ledgers. Then come the
label commitment, unsealing and scoring.

**Production path status (2026-10-12, Claude lead):** this records the
remaining gates from experimental-dark to production for the first products,
and who owns each.

- **Caller Map (Epic 47).**
  - Done: the T47.2 round is sealed and drawn; T47.3 provides ordinary
    registration; T47.4 exploratory groundwork covers cold start, restarts,
    hard death, interruption recovery, an incremental update under concurrent
    paging, backup/restore, collection and member denial on the real binary;
    T48.3 supplies the drivers.
  - Remaining, Ben: label the 1,583 blind units and commit the labels; then
    unseal and score.
  - Done 2026-10-14: Ben froze the T47.4 operating class, and acceptance passes
    every limit on binary `9781c3cc`, with HTTP equal to MCP on all 399
    endpoints.
  - Remaining, agent: the T47.4 acceptance run and the T47.5 signed release,
    which needs Ben's signing key and the validation result. The groundwork
    now also covers memory pressure (a 400 MB cgroup) and a parent-only hard
    death. The latter exposed a stranded-store release blocker, fixed on
    2026-10-12 by binding the store child to phebs on Linux.
- **Atlas declaration discovery (Epic 49).**
  - Done: T49.3 gives Atlas exact partitioned reads, with denial proven on the
    real binary; T49.1b has the independent universe, oracle, protocol and
    tooling.
  - T49.1b is sealed and drawn (2026-10-13): 657 units on Ben's review
    sheet.
  - Remaining, Ben: label them. Then the agent compares and adjudicates. Release selection (T49.3 remainder) and T49.4
    follow a passing round.
- **Thrift declarations (T49.2/T49.3).**
  - Released 2026-10-14: `rel-phebs.thrift.contract-1.0.0` (`thriftdecl`
    1.1.2), measured against the pinned Apache Thrift compiler. Round 3:
    declarations 100%, field IDs 100%, reference state 99.86%.
  - It serves Contract Atlas over HTTP and UI; consumer and caller sections
    are named unavailable. See the Thrift protocol §13.
  - 2026-10-14: 1.0.2 serves Atlas over MCP as well, with MCP equal to HTTP,
    in the five-release selection `spike/t494/release` for binary
    `75803641`.
- **Compatibility (Epic 53).**
  - Done: T53.2 fixed the Linux sandbox. T53.1 has 29 independent goldens
    covering all 15 WIRE rules.
  - Finding: Buf reports string and message singular↔repeated changes as
    breaking, although protobuf documents them as wire-compatible. Buf errs
    only in the safe direction (it never calls a break compatible), and the
    disagreement is pinned in the goldens.
  - Done: T53.2 adds a standalone verdict surface
    (`check_wire_compatibility`, HTTP and MCP). It carries no field
    evidence and is admitted only by the dark switches until T53.3 binds the
    claim.
  - Done: T53.3 slice 1. The claim card, the real-history population (571
    judged units), the independent oracle, the runner and the protocol are
    built and unsealed.
  - T53.3 sealed round **failed** at 96.48% agreement, against 99%. It
    had zero permissive verdicts and full parity.
    - 9 misses were a `COMPILE` pass-through defect, now fixed.
    - 11 come from Buf comparing message types by name. A post-fix
      diagnostic reaches 98.06%, still below the bar.
  - T53.3 round 2 **passed** the narrower no-false-compatible claim on a
    fresh vitess/istio population: 1,525 units, 0 permissive over 104 real
    breaks, 0.33% undisclosed errors, and parity on every unit.
  - **Released 2026-10-12:** `rel-phebs.protobuf.wire.buf-1.0.0` is signed
    with Ben's key. The real release binary admits only `wire-compatibility`
    with no experimental switch, and revocation is proven. The release
    expires on 2027-01-10. See protocol §11.
  - 2026-10-14: re-bound as 1.0.1 into the five-release selection for binary
    `2467bd17` (`spike/t533r/release`), so one binary serves every released
    claim.
  - Remaining, agent: bind the input identity after Epic 49.

- **Kafka producer (Epic 55).**
  - Done: T55.1 site coverage passes (762/762 production sites). T55.2
    registers the producer plane on its own: a released producer serves only
    producer topic usage, with the consumer plane named unavailable.
  - **Released 2026-10-13:** `rel-phebs.kafka.producer-1.0.0` is signed with
    Ben's key. On the release-only real binary the served census equals the
    independent oracle through cold start, restart, hard death and
    backup/restore. Member scope and revocation are proven. Topic usage now
    reads partitioned production roots. See protocol §9.

- **Kafka consumer (Epic 56).**
  - Done: T56.1 site coverage passes (640/640 production sites).
  - Done: T56.2 independent consumer registration. Released Kafka planes
    are served on their own, and each unreleased plane is named unavailable.
  - **Released 2026-10-13:** `rel-phebs.kafka.consumer-1.0.0` and producer
    1.0.1 ship as one selection for binary `41da6187`. Each plane's census
    equals the oracle through the lifecycle, and revoking the consumer alone
    leaves the producer served. See consumer protocol §9.

- **Topics (Epic 57).**
  - Done: T57.1 composes the two released planes into one topic inventory,
    which the per-spelling detail could not answer because it requires the
    caller to already know the spelling. Both planes are always reported
    separately: an unadmitted plane is `unavailable` at the plane row, on the
    census and on every topic row, while an admitted plane that found nothing
    is `none`, a measured zero. Each admitted plane names its own frozen
    site-coverage card and its explicit non-claims.
  - The composition is an immutable `list_kafka_topics` bundle with an
    omitempty annex, paged over the persisted bundle, so a later page costs one
    reauthorized bundle read and never a corpus rescan. Retained v1 bundle bytes
    are unchanged.
  - Done: T57.2 slice 1 serves it over HTTP — `GET /api/list_kafka_topics` and
    `GET /api/topic_inventory/{id}` with the `kafka-topic-inventory` capability
    — admitted only by the provisional extraction switches. A binary admitted
    solely by released Kafka planes still serves only `find_kafka_topic_usage`,
    so the T55.3/T56.3 release evidence keeps describing the served surface.
  - Done: T57.2 slice 2 exposes the same composition over MCP as
    `list_kafka_topics` and `read_topic_inventory`, through a dedicated option
    rather than the proof interface, so a released Kafka plane cannot list them.
    No third payload contract was needed: the house pattern for a composed,
    non-assertion read is a bespoke typed output like the relationship and
    catalog tools, not an `investigation.Envelope`.
  - Done: correcting that exposure found a T57.1 honesty defect. An admitted
    plane nothing had published reported `served`, and its rows reported a
    measured zero, so a proto-only deployment claimed both Kafka planes were
    served. Both vocabularies now carry `unpublished`, distinct from
    `unavailable`.
  - Done: T57.2 is closed as HTTP + MCP, and the UI moves to T57.4.
  - **Released 2026-10-13:** `rel-phebs.kafka.topics-1.0.0`, the combined
    claim, ships with producer 1.0.2 and consumer 1.0.1 for binary
    `dc7632ee`. It serves only beside both released planes.
    - Round 1 on the production seven was census-exact but row-vacuous:
      production Go spells no literal topic.
    - Round 2 on a fresh, locked 10-repository population matched 41 of 41
      topics against the oracle union in every phase.
    - Revoking Topics alone, or either plane, withdraws it. See Topics
      protocol §9.
  - Done (pending CI baselines): T57.4 adds the inventory view to `/topics`,
    gated on `kafka-topic-inventory`, with URL-addressed bundles and paging,
    the four plane states kept distinct, and fail-closed validation. The four
    `kafka-topics` receipt baselines must be refreshed from the CI image.
  - Receipt follow-up (2026-10-17, Mac): the four-baseline hold above is
    closed using the unchanged pinned CI rendering image locally. All four
    Topics comparisons and eight desktop/mobile keyboard journeys pass;
    the other 122 baseline files stay byte-identical. The complete matrix
    remains red at 25 passed/107 failed: 106 unrelated screenshot differences
    and one Settings palette-readiness deadline. This grants no full receipt
    or hosted CI pass; the owning T57.4 backlog record retains the limits.
  - Receipt recovery (T57R.2, 2026-10-17, Mac): the complete fresh-data
    pinned-renderer matrix now passes 135/135 with zero retries and unchanged
    pixel threshold. Settings readiness, current v2 relationship validation,
    deterministic usage fixtures and public-asset session isolation are repaired;
    Ben explicitly flagged the backend Mac handoff. Of 106 reviewed changed
    PNGs, 90 were stale baselines and 16 accompany the fixture/validator repairs;
    20 controls remain byte-identical. The owning backlog and
    `ui/receipts/t57r2.json` retain provenance, costs and limits. This does not
    establish a hosted CI pass or close the separate focused pipeline diagnostic.
  - Not claimed: runtime topic activity, complete topology, production-scale
    topic rows or an independent human review.

- **Go RPC syntactic consumer/registration (Epic 58).**
  - Done: T58.1 authors
    `docs/GRPC_CONSUMER_QUALITY_PROTOCOL.md`, an unsealed prospective
    site-coverage round in the T55.1/T56.1 shape, with GD1–GD16 freezing the
    shape vocabulary verbatim against the shipped `grpc-consumer` extractor.
  - Decided: the claim is site coverage only, expressly not operation or service
    identity, so T13.1's deferred accuracy bar does not attach. The population is
    a fresh blind list, independent of both the T55.1 Kafka lock and T47.2's
    run-g population. Generator identity stays the `_grpc.pb.go` filename
    convention with no code change, and versions are recorded as observed in the
    corpus rather than gated at runtime.
  - Finding: because the extractor is two-pass and repository-scoped, the unit
    must be one repository at one pinned commit rather than T55.1's per-file
    blob — a lone file has no stub index and would score entirely out of domain.
  - Recorded limit: this round cannot claim T55.1's independence, since KD1–KD10
    predated the Kafka recognizer while `grpcgo` shipped before GD1–GD16 were
    written. It measures spec conformance, and the proposed mitigation is a
    separate author for the oracle, forbidden from reading the extractor.
  - Decided: the round runs on the macOS development host over depth-1 clones,
    not the Linux ceremony host. §2's no-history-expansion rule means no
    full-history clone is needed; measured depth-1 sizes on four large Go
    repositories outside the population are 136–396 MiB, putting eighteen
    members at roughly 4–8 GiB against 93 GiB free. The 2026-10-13 machine tracks
    settle it: T58.1 is Mac-track work, while the Linux track owns the rehearsal
    corpora, release signing and T58.3. The draft's earlier 30–60 GiB figure is
    withdrawn, and so is its later claim that Linux-hosted T42.2 measurements
    needed protecting — that policy assigns those darwin tests to this machine.
  - Done: Ben approved and closed the 18-name population list on 2026-10-14,
    including `etcd-io/etcd` with its T47.2 `grpc-caller` overlap disclosed and
    accepted, so any etcd result must be restated as not independent of Epic 47's
    caller corpus. `spike/t581/lock_corpus.py` clones it at depth 1 under the one
    pre-declared drop rule and writes the lock, running no phebs code, extractor
    or oracle, so the lock precedes measurement. The lock holds **13 members and
    5 drops** at exact commits, 225 stubs, 43 symlinks inventoried and never
    parsed, 1.7 GiB total on this macOS host.
  - Finding: the 5 drops split into two **structural blind spots** of the domain,
    not bad luck in the list. `thanos-io/thanos` and `argoproj/argo-cd` do carry
    real gRPC stubs, but in the older combined `*.pb.go` form; GD1 recognizes only
    the `_grpc.pb.go` suffix, so such a repository indexes nothing and every call
    site in it is silently out of domain — no row, no gap, no abstention.
    `tikv/client-go`, `goharbor/harbor` and `projectcontour/contour` keep their
    contracts in external modules, which the repository-scoped index cannot see.
    §1's non-claims now state that a passing score is scoped to repositories
    vendoring modern split stubs in-tree and says nothing about the rest. The
    characterization came after the mechanical drop, changed no selection, and
    re-added nothing.
  - Done: preregistration is complete — Ben chose the separate-author oracle and
    froze the thresholds before any count was seen, so no open decision remains.
    The lead-owned machinery is built: the enumerator (13 units, 53,721 `.go`
    files, 225 stubs), the exporter (one row per fact, never per assertion, with a
    seal guard that refuses to touch the population before §7), and the scorer
    with 22 cases. Production-role agreement is scored, not merely disclosed; the
    oracle classifies no roles, so per-role figures inherit the extractor's own
    labels and say so.
  - Done: the separate author delivered the oracle, and the separation immediately
    earned its cost — it caught a defect in the frozen spec, where GD4's pattern had
    a capturing inner group so "the second capture" denoted the dot segment rather
    than the method. Nine ambiguities are adopted as §3 amendments before scoring,
    and generic method instantiation becomes the third named blind spot beside
    combined-style stubs and external-module contracts. Out-of-domain candidates are
    aggregated per unit rather than enumerated, since GD7+GD10 would otherwise emit
    millions of rows for a count §6 is the only consumer of.
  - Done: the oracle's pre-seal pass ran over the locked population without the
    extractor — **34,089 scored sites**, 114 times the frozen 300 floor, so §2's
    stop rule does not fire. It also quantified the blind spot: 2,870,212
    out-of-domain candidates, **84.2 for every scored site**, and four members
    supplying 78.9% of scored sites while `kubevirt/kubevirt` contributes 12 from
    9,680 files with zero resolved calls. Both are disclosed in §3.
  - **Sealed and scored 2026-10-14: passes.** Public gist
    `3579639d9dae054906b5f5cac236752f`, published before the export ran.
    **34,089 of 34,089** scored sites — 100% coverage, 100% state agreement, zero
    inversions, zero call/registration swaps, zero spurious rows, zero misses, and
    every one of the five code roles at 100%, so nothing needed adjudicating. The
    scorer was mutation-controlled before the result was believed: a one-byte span
    shift gave 1 miss + 1 spurious, a flipped predicate gave 1 swap and failed the
    round, and a deleted row gave 1 miss.
  - What it does not establish: GD1–GD16 were authored from the shipped
    implementation, so this is **spec conformance, not accuracy** — a perfect score
    is what a faithful implementation of a faithful transcription is expected to
    produce. Identities were recorded but not scored, the three structural blind
    spots stay unmeasured, and the disclosed pre-seal breach travels with the
    result. T58.3 owns registration and any measured promotion.
  - Not claimed: nothing is enumerated, scored, sealed or predicted, so this
    grants no quality, coverage, release or scale result, and it is not a T11.1
    retry — that round stays terminally closed with `GATE2-V2 NOT_ESTABLISHED`.

  - T58.2 Thrift finite assessment completed2026-10-18: **NO-GO**. Two identical
    fresh streams cover125labelled sites and22assertions. Eleven supported
    candidates match, but six unsupported positive promotions and one missing
    ambiguity-candidate list fail the unchanged contract. Inputs/oracle/reader
    remain exact; no tuning/rerun. T58.3 Thrift registration/promotion is not
    releasable on this name-based reader. No runtime/exact identity or population
    accuracy claim follows; all owned measurement groups joined and scratch is
    removed.

Everything human-gated is listed above. Agent work proceeds on ungated
tickets in the meantime.

**Independent production promotions (2026-10-09, Ben-directed):** Epics 48–58
give every current experimental evidence pack and composed product surface a
named production path. Epic 48 implements the currently design-only signed
release enforcement and shares validation/operating machinery; each other
epic owns its own scope and measured decision. Priority is SCIP availability,
then Caller Map (47) with the declaration identity/discovery subset of Atlas
(49), then caller comparison (50). Protobuf fields (51) and compatibility
(53) follow their input/declaration prerequisites; Impact (54) follows the
specific released caller/field/verdict inputs it claims. Apache/thriftrw
fields (52), RPC syntactic consumer/registration evidence (58), Kafka producer
(55) and Kafka consumer (56) have independent recipe gates; Topics (57)
composes only admitted Kafka planes. A producer result never promotes the
consumer. The first tickets landed: T47.2a, T49.1a and both T48.2 slices froze
their contracts and built the shared release verifier and startup admission
gate; T48.4a/b/c documented the shared operating surface, pinned the startup
and discovery matrix, and supplied the machine-derived release load bindings.
T47.3 built the ordinary Caller Map configuration and registration path,
with activation gated until T47.5. The next are T48.3 and T49.1b; prepare
independent contracts/corpora while shared runtime enforcement is built, but
serialize expensive host execution and Git/spine edits. Production support
starts inside
measured limits with headroom; existing safety ceilings alone are not an
operating result. No capability waits on an unrelated pack or an unclaimed
large-scale workflow, and no new status is granted by this plan. The full
dependency and pack-ownership matrix is in the Epic 48 backlog section.

phebs ships as a self-hosted, single-node Go application with:

- Git repository synchronization, zoekt search, repository browsing, SCIP code
  navigation, and Git history;
- local authentication, revocable API keys, optional OIDC, permissions, audit,
  OpenAPI, and stateless MCP;
- supervised local SurrealDB state, bounded index-builder children, backup and
  restore, and deterministic release tooling.

The contract-intelligence, Caller Map, Thrift-field, and Kafka evidence stacks
are implemented but remain experimental/default-dark. Investigations and
Change Workbench are retired under T46.1: PHEBS provides evidence; change
organization, investigation workflow, human dispositions, and decisions belong
in Cortana. MCP has no product write tools. Epic 30's neutral service cohort flows through
ordinary sync, focused indexing, extraction, resolver, caller-leaf, and
complete-publication workers. Their retained external validation result is
`NOT_ESTABLISHED`; they do not establish runtime use, completeness,
compatibility, migration completion, decommission safety, or extraction
accuracy.

The current service model is intentionally bounded: its monolithic catalog,
state convergence, and relationship authority admit at most 4,000 services and
are not the selected shape for the new 8,000-or-more requirement. The product
direction remains microservice-first. Repositories share physical source/index
generations; services are first-class catalog, search, relationship, and
workflow scopes over those generations. Epics 40–42 now evolve the physical
pipeline and logical authority independently before one combined scale gate.

The declared product design target includes Bazel-managed Go monorepositories
with at least 5,000 logical services and source trees in the 12-GB class. The
exact dimensions are 5,000 simultaneously accepted service incarnations in
one exact repository/catalog generation and at least 12,000,000,000 declared Git
blob bytes across unique regular source paths admitted by one frozen HEAD
indexing profile, with generated, vendored, test, excluded, gitlink, and
external-repository treatment reported separately. The larger neutral
headroom target remains 10,000 accepted services over the
two-million-eligible-Go-path physical profile. Current per-file, per-member,
per-partition, per-generation, request, cache, and worker ceilings remain
fail-closed safety boundaries; none silently narrows that product target.
Epic 45 is the planned Bazel-first managed SCIP-generation program. It retains
the committed root and focused unit-bound one-blob readers as compatibility
paths. T45.1a first merges a source-free closed harness, Phebs-owned driver
launcher, immutable offline prehydration import, minimal spike identities, and
one Bazel-native configured-target/package/document planner; only a PASS may
authorize T45.1b's target feasibility run. Later tickets add out-of-process
providers, immutable member bundles, exact completeness manifests,
regenerate-on-restore ownership before routed reads, and a current-HEAD-only
administrator Settings workflow. Epic 45 establishes no supported scale or
release claim and does not modify the active Epic 40–42 ceremony sequence; its
target feasibility spike requires separate authorization if run before Epic 42
closes. T45.8a may land one earlier static
administrator Settings boundary with Bazel first and visibly unavailable; it
performs no request or action and does not advance the provider/API/execution
sequence.
T45.8b now supplies the administrator managed-index operator API and routed
Settings workflow on its ticket lineages. Exact request preview, CSRF/audit,
source/profile revision fences and idempotent enqueue share the existing worker;
queued schedules stay active after coordinator completion. Recorded exact
purposes cannot start a second attempt; plan explains the immutable limit while
exact enqueue transport retry remains available. Active polling survives transient
read errors. Ordinary serve remains capability-dark. Presentation fixtures exercise controls,
not installed-provider authority. T45.9 is the next evidence-integration decision
and separately bounded neutral/target closure; the remaining T45.6 corpus waiver
is never a validation PASS and no release or scale claim advances here.
T45.9 selects STOP for generated-bundle evidence admission: managed navigation
cannot replace committed SCIP evidence input or its coverage/citation authority.
The decision slice checks that boundary with neutral navigation controls and
real Git input; complete neutral and separately authorized target closure remain
open, including composition with the T45.8b presentation lineage. Ordinary
managed providers remain unavailable and the design-target dimensions remain
5,000 accepted service incarnations and 12,000,000,000 admitted source blob bytes.
The next neutral prerequisite composes the real operator API/store and physical
two-member navigation with the production resolver, plus the existing Settings
HTTP client against a real handler. Fixture-authored SCIP and client transport
checks do not establish native generation, rendered authenticated Settings,
complete neutral acceptance or the separately authorized target closure.
The T45.9 Linux command-gate prerequisite isolates engine-version stdout from
stderr warnings without changing strict identity checks or exact aggregate
output admission, and corrects the platform-specific supervisor refusal oracle.
Its Linux typed gate, affected normal/race and static/docs gates pass;
independent exact-source/cost review finds all severity counts zero. The new record is
`spike/t459/linux_command_gates_1.json`; the retained neutral
API/client FAIL receipt is unchanged. Native cold generation, full neutral,
rendered authenticated Settings and separately authorized target closure remain
unestablished, with ordinary providers unavailable and the T45.6 waiver not PASS.
The next T45.9 prerequisite tests fresh managed Publish through the actual
coordinator job runner and native generation scheduler, preserving the separate
T45.7 direct proof and all native bounds. Exact implementation
`e5a08c865ab15b75dc5c4a912c502f8410633b1f` passes a fresh privileged workspace
rehearsal with actual cold/warm cross-member navigation, stale cached reads
refused and fresh in-process controller census without native replay. Its
source-free record is `spike/t459/native_coordinator_1.json`; this tiny fixture
has zero accepted services and 176 admitted source Git blob bytes. Affected
gates pass and exact-source review is clean; broader Linux lint retains 13
baseline-identical T42.1 warnings. Two independent all-path evidence/cost
reviews of exact candidate `c2300f68` find all severity counts zero.
Complete native/neutral,
pressure/lifecycle, native restore regeneration, rendered
Settings and separately authorized target closure remain open. Pending target
binding authorizes no target run.
The next T45.9 prerequisite proves the fixed 176-byte neutral workspace's
cancellation, original 300-second watchdog expiry and hard-controller-death
recovery under a separate closed test schema. Exact implementation `b6be304f`
passes all three fresh native cases and the reused coordinator/consumer
regression; supporting machine gates and pre-dispatch reviews pass. The record
is `spike/t459/native_faults_1.json`; two independent final reviews of exact
candidate `6efc50ae` cover all eight changed paths with all severity counts zero.
Failed-owner cleanup is proven, while actual pressure/lifecycle,
native restore, rendered Settings, complete neutral closure and the separately
authorized target remain open. Production and historical Bazel gates stay exact;
this fixture establishes no product-scale envelope or target authority.
The next T45.9 prerequisite adds actual capacity-backed pressure/hysteresis and
successful-current protection/retirement to that neutral workspace proof on a
fresh fully allocated 4-GiB loop/ext4 volume. The same production gate charges
the full future owner budget through projected 80/90/77-percent refusals and
recovery. Real lifecycle Ticks preserve navigation at actual 90-percent use,
then exercise publication-pin refusal, guarded repository deletion, collecting
prefix startup and bounded drainage. Exact implementation `42d5b07b` passes
in 63.30s with one original allowance/two native phases, 1,211 selected turns
and two honest parent tombstones; the unchanged coordinator regression passes
in 42.69s. Affected machine/static/docs gates and corrected-source review pass;
two independent final reviews of exact candidate `8dcc3849` cover all seven
paths, retained evidence and costs with all severity counts zero. The source-free
record is `spike/t459/native_pressure_lifecycle_1.json`; verified ordinary teardown
removed only fresh roots and stopped the test profile. Initial test-oracle,
driver-cost, archive-packaging and stale-cache lint failures remain retained.
This selected deleted-repository proof changes no production bound and does not
claim ordinary runner cadence, successor replacement, native restore, rendered
Settings, complete neutral or separately authorized target closure.
The next T45.9 prerequisite covers actual native generation after the public
v9 backup/restore, with unavailable restored authority, retained-tool/source
revalidation, a fresh profile epoch and equivalent routed content. The original
workspace is drained before restore, then the fresh publication is separately
drained through production lifecycle. Exact implementation `025325c3` passes
in 205.56s with fresh profile/native identities, identical content, four phases
and two original allowances; drains take 1,198/1,196 selected turns with one
parent tombstone each. The reused native coordinator passes in 76.76s, affected
gates and source/driver review pass, and exact cleanup stops the personal
profile. The source-free record is `spike/t459/native_restore_1.json`; final
source/evidence/cost reviews of exact candidate `3739fe6c` cover all six changed
paths with all severity counts zero. This record-only seal changes no compiled
or harness input. Rendered Settings, complete
neutral acceptance and separately
authorized target closure stay open; production behavior and limits are unchanged.
The next T45.9 prerequisite composes rendered authenticated Settings with the
production HTTP mux, real TLS sessions/CSRF/authorization/audit and operator
API/store. It covers pure previews, exact lost-response retry, nine durable
states and polling recovery, re-run preview/cancellation/source fencing,
restore-state clearance, administrator File links and eight functional
responsive appearances. Cross-member UTF-16 navigation uses fixture-authored
sealed bytes, with no native generation or public restore in this fixture.
Unchanged current UI inputs bind `8fbf1051`; system Chrome/Node and existing
Playwright are qualified without canonical Noble pixels or presentation edits.
Exact implementation `88ab0f4f` passed eleven rendered checks, all nine states
and eight appearances, with zero unexpected browser errors and joined teardown.
Linux navigation/HTTP-client, focused Darwin normal/race, compilation/vet,
pinned lint, module and syntax gates passed; two independent seven-path source
reviews report all severity counts zero. Complete asset provenance and the
source-free record are in `spike/t459/settings_browser_1.json`; cleanup observations
with unretained raw outputs are qualified separately from retained browser/host
results. Full Darwin command-package probes hit cumulative six- and fifteen-minute
alarms. The serial command also recorded an unrelated T42.2 cleanup-test failure
after 600.03 seconds before its later AllOwners alarm; the initial omission is
corrected, with no cause or base reproduction inferred. That package remains
unestablished. Final independent exact-candidate `de0eb9ee` reviews cover all
eight paths with every severity count zero; this record-only seal changes no
compiled or harness input. This does not close complete
neutral or separately authorized target acceptance or change ordinary dark
providers, the T45.6 waiver or scale/release posture.
Three external low oracle comments are confirmed and corrected at `2014caff`;
fresh static gates and rendered execution pass with applied theme/density,
exact eleven deliberate errors and four enqueue audits. Separate receipt
`spike/t459/settings_browser_2.json` binds that source and retained guest
asset/cleanup results, preserving receipt 1 and all acceptance limits.
The next bounded T45.9 prerequisite connects authenticated rendered enqueue to
the production serve runtime and actual native publication, followed by current
and cross-member reads, warm no-replay, source fencing and bounded cleanup.
Exact source `c1ba670d` passes six native bridge checks, one lookup/report,
31,011-ms warm reuse, stale refusal and joined 1,197-turn selected-owner cleanup.
Independent identity-bound operator teardown and the legacy rendered regression
pass; failed attempts and earlier broad command failures remain qualified in
`spike/t459/settings_native_1.json`. Scoped machine and pre-dispatch reviews pass;
final independent exact-candidate `50559254` source/evidence and cost reviews
cover all ten paths with every severity count zero, preserving all tested inputs.
The single-Publish tiny neutral
bridge does not close complete neutral or separately authorized target
acceptance, successor replacement, T45.6 or any scale/release boundary.
The subsequent review identified fixture-authored HTTP wiring in that retained
source. Corrections now use existing production constructors and add an
idempotent accepted-enqueue control, typed-owner HTTP check, shared redaction
and tunnel self-checks. Ordinary nil admission owners match production. Fresh
native and legacy runs and a new source-bound receipt are required; the old
receipt and review bytes remain historical. This does not prove full serve or
automatic lifecycle cadence.
The corrected bridge remains **STOP / not merge-ready**: `516a6f3b` stopped at
its generic report gate, and the one fresh diagnostic confirmation at
`12f47126` returned `custody_held` with unverified phase fields. The original
cause and fresh native completion remain unestablished. The exact new binary's
legacy renderer, scoped Linux gates, pinned lint and source/input reviews pass;
`spike/t459/settings_native_2.json` records both STOPs. A post-run SSH loss
required an inspection-only restart and authenticated removal of one native
scratch residue; the later empty process/container/loop census does not certify
original teardown. Failed SDK custody remains retained and the VM is stopped.
The bounded confirmation is consumed; no third native attempt or merge occurs.
Independent exact-candidate `b3876e4e` source/evidence and cost reviews cover
all thirteen paths with zero findings. The record-only seal preserves the
executed inputs; native acceptance and merge readiness remain open.
The next T45.9 prerequisite preserves closed original-failure and
cleanup-failure operation labels in the existing private phase report. It adds
no retry, new allowance or privileged execution. Existing execution models
must prove successful labels remain empty, simultaneous errors remain joined,
and guard/no-replay rules hold. This prepares reliable attribution; neither
retained native STOP has an established underlying cause, and a later rehearsal
still needs a fresh prospective bound and exact-source/input review.
The diagnostic prerequisite passes full Linux normal/race models and scoped
static/documentation gates at `f05621b0`, with independent zero-finding reviews;
`spike/t459/native_failure_attribution_1.json` records its limited PASS. It runs
no privileged native or browser fixture and preserves both prior native receipts.
The next native attribution rehearsal and full T45.9 acceptance remain open.
That rehearsal uses `PHEBS_TYPED_NATIVE_TRANSPORT` (`ssh` or `direct`) and, for
ssh, the closed `PHEBS_TYPED_NATIVE_SSH_TARGET` with the supplied ssh config.
Its fixture daemon socket is `/var/run/docker.sock`. The retired Colima alias is
not a parameter. Neither retained STOP is explained, and no allowance is spent.
Docker 29 clears the reported AppArmor profile after creation, and `/dev/shm`
now uses the existing 16,777,216-byte ceiling with 1,024 inodes. A direct
rehearsal on this host then passed all eight Settings bridge checks.
Exact source `5797fee6fd4257dee968e02324e30b56862386d1` binds that pass in
`spike/t459/settings_native_3.json`: the helper and fixture were rebuilt at
that commit, plan and execute exited 0, and teardown left only the host
scratch lock. Complete T45.9 acceptance remains open.
`spike/t459/closure/closure.json` completes the neutral closure over the
retained receipts. The target closure names the frozen public corpus
`github.com/bazelbuild/remote-apis-sdks` at
`d5824b1a2286806b07efd030aa3a139c4f540157`: 128 paths, 1,079,184 source bytes,
and 0 accepted services. Its outcome is `below_design_target`. The neutral
envelope remains 0 accepted services and 176 admitted source bytes. The
5,000-service and 12,000,000,000-byte design target stays unmet.
Ben's 2026-10-08 immediate SCIP priority opens T45.10: an explicit trusted
`managed_scip` installation connects normal startup to the existing native
executor, administrator controls and routed navigation. Installed providers and
exact repository/source/profile availability are fenced separately. The first
registry is explicitly bounded and preserves existing execution/publication
policies. Current-host installed generation/navigation, review and integration
remain open; missing images, offline inputs and privileges are not waived.
This changes Epic 45 sequencing only and advances no scale, release,
generated-evidence or ceremony claim.
T45.10a admits both native resource-profile names in Settings, so an available
amd64 installation can be planned and enqueued from the documented Settings
path. It adds no execution capability. Installed generation, images, offline
inputs, privileges, review and integration remain open.
T45.10a presentation acceptance is complete on2026-10-18:895 UI unit tests,
19 native browser cases, eight fresh frame comparisons, keyboard/narrow layout,
console and16 accessibility audits pass. Historical Noble goldens remain exact;
this closes neither installed generation nor any scale or release gate.
T45.1a's reviewed neutral harness gate is now PASS at source
`f7faae99d20f19279bb52c9987045204fa0bb39f`, with exact native containment,
controller-death recovery, planner/oracle, driver equality, and cleanup evidence
in `spike/t451a/results.json`. This is a branch acceptance record; T45.1b
remains gated on accepted integration and separate target execution authority.
It also requires a reviewed neutral launcher-compatibility prerequisite before
any target command: T45.1a directly tests only mode 31 with an empty request
environment, which cannot serve scip-go's `go/packages` caller. The prerequisite
must pin and admit the required type-loading mode and bounded scrubbed
environment, test real `packages.Load`/scip-go through `GOPACKAGESDRIVER`, retain
the exact planner/admission checks, and freeze fresh identities. A protocol
refusal is harness failure, not target feasibility evidence. T45.1a driver
equality covers only the ordinary alias's two-package closure; its other
fixtures establish planner/oracle coverage, not broader driver equality.
The correction at `7f3f34ede2150646740c8c062bebf8df4a9cfd09` passed fresh
native and non-native gates plus independent review; its separate evidence in
`spike/t451a/review-results.json` retains exact driver bytes and leaves the
original acceptance artifacts unchanged.

Ben merged PR #14 at `c4eac8e5fe3f3fe58e6991abd6ad1d94dad88051`.
T45.1b's separately versioned neutral compatibility prerequisite passes two
cold real-client runs and independent review, with receipts bound by
`spike/t451b/neutral-results.json`. Its authorized public corpus is Apache-2.0
`bazelbuild/remote-apis-sdks`. That native toolchain differs from the neutral
profile and still needs compatibility proof. Corpus selection is not target
execution, a reproduction of the unavailable private failure receipt, or a
scale pass. Three native-neutral attempts stopped during planning, first on an
owned-fixture dependency mismatch and then on cached-archive type loss caused
by the blanket downloader block. `spike/t451b/native-neutral-results.json`
binds these harness STOPs and cleanup; both original repair/reruns are used.
Ben's subsequent one-repair/one-run allowance produced attempt 4 after host
proof and independent review. Planning, real typed clients and neutral SCIP
output are retained, but process-observation permission denial and final
quiescence refusal leave a harness STOP, not native-neutral PASS. Its source-free
projection is `spike/t451b/downloader-repair-results.json`; final source/cache
checks remain incomplete. Cleanup is complete and the dedicated VM is stopped.
The extra allowance is consumed; further repair or execution needs Ben's
approval. Public runs, current Phebs admission and T45.1b's feasibility decision
remain open.

The subsequent approved diagnostic-only attempt 5 also stopped: its neutral
planning build reported exhausted space, while the observer captured a process
named `process-wrapper` in zombie state during the diagnostic reads. The name
does not authenticate an executable; sampled storage peaks do not distinguish
byte from inode exhaustion. Final quiescence/cache inventory passed, but no
sealed plan, typed client or SCIP result was retained. The source-free record is
`spike/t451b/process-diagnostic-results.json`. The sole diagnostic allowance is
consumed, cleanup is complete and the dedicated VM is stopped. Independent
returned-evidence review found no issues; no rerun or public execution is authorized.

A later approval permits one zombie-handling repair, failed-planning storage
diagnostics and one native-neutral attempt 6. Native profile v2 alone raises
scratch inodes to 262,144; all other caps and protected inputs remain fixed.
Host proof and independent review precede execution; cleanup, returned-evidence
review and stop follow. Public cohorts remain unauthorized.

Attempt 6 returned `HARNESS_STOP` after planning and both clients completed.
The observer's first refusal diagnostic records `comm=compile`, state `R`;
18 errors leave observation unavailable. Final quiescence/workspace/cache
checks passed, but the native-neutral gate did not. The source-free record is
`spike/t451b/zombie-cap-results.json`. Cleanup is complete, the dedicated VM is
stopped and the allowance is consumed. No rerun, repair or public execution is
authorized; T45.1b feasibility remains open.

**T45.2 reduced contract (2026-09-27).** Ben accepted T45.1b REDUCE and
PR #19 merged. Exact merged-tree admission at `78d0a683` passes all three
unchanged sealed SCIPs; proto generated navigation stays unavailable. The
source-free replay is `spike/t451b/merged-admission-results.json`. The pure
`internal/typedindex` contract now binds trusted administrator/source/profile
state, tool/config/bundle/resource identities, profile epochs, exact planned
successors and private custody requirements under the measured reduced caps.
No executor or public API is registered. T45.3 is next: its explicit ACs now
require the generated-document lane and canonical SCIP ordering. T45.4 owns
actual verified copies and execution; T45.5 owns routed navigation. No extra
target run, cap change, merge or push accompanies this local implementation.


**T45.3 local implementation (2026-09-27).** The bundle, generated-document and
canonical-member contracts passed independent correction review and local gates on the ticket
branch, ready for Ben's code review. T45.4 remains the next executor
step. Read-only replay exposes conflicting blank-identifier metadata in the
retained proto/fan-out members, which the mandatory conflict refusal preserves.
T45.6 must resolve that provider compatibility gate before registration. No
historical evidence, pinned tool, execution cap or runtime registration changes.

The local executor now has an independently reviewed authenticated worker
handoff, with exact-source Linux race validation. The executable dispatch and
complete controller/provider runtime remain unfinished; no fresh target run or
production registration follows from these unit gates.

Returned-worker protocol admission and canonical finalization are also locally
reviewed and tested, with audit receipts under existing limits and legacy byte
compatibility. Native execution success and durable publication remain separate
controller gates; this does not make the provider available.

T45.3's follow-up now enforces reduced-profile omission at plan and bundle
admission. Only the explicit prospective v2 profile admits sealed generated
documents; old v1 identities, skip policies and measured caps remain unchanged.

The owned Bazel worker now implements independently bound cold plan/execute,
exact tools and resolved rules_go verification, and bounded raw/generated output.
It remains unregistered pending host result/bundle integration, complete executor
custody/lifecycle and the separately authorized native correctness/cost gate.

**T45.4 local prerequisites (2026-09-27).** Source-only repository epochs and
incarnations preserve exact reuse while fencing source ABA; the dedicated
scheduler class reserves the existing controller allowance plus the unchanged
measured container envelope and permits one process-wide typed slot. The
Phase 2-only containment promotion has new owned helper/schema identities.
It is not the historical approved helper and has not been run natively.
Durable typed requests, DIO/input custody, lifecycle/publication/restore and
native validation remain open before runtime registration.
The private Linux prehydration copy prerequisite now verifies actual immutable
bytes/inodes and retains pressure refusal across retries. It has no registered
caller; lifecycle, aggregate reservation and native executor validation remain
separate gates. Durable typed request/stage/current controls and manifest-v9
precious-only backup/restore have also passed scoped independent review. No
managed worker or provider is registered; these are local prerequisites.
The prospective host scratch owner now passes scoped review and safe process
regressions, while privileged native proof, exact formatter/profile binding
and full lifecycle/reservation remain required.
Immutable publication custody and cross-process reader pins have also passed
scoped review; these primitives do not register a reader or generated source.
Store retirement now has bounded global/root census, exact current/desired/live
protection and irreversible worker fences, including full lease-descriptor
binding. Physical custody reclamation and runtime registration remain open.
Durable private attempt manifests and receipt persistence are also reviewed;
store binding now passes independent real-store and backup/restore gates.
The bounded attempt drainer also passes independent Linux regression gates.
Physical reservation, store/native cleanup integration and native proof remain open.

One durable per-lease growth holder and indexed retained-control quotas now pass
independent review and real store/accounting gates. Store metadata does not prove
physical headroom or cleanup; controller/startup/lifecycle integration stays open.

Actual private-root capacity observation and complete one-attempt workspace
budgeting are also reviewed. They add no runtime worker or native proof.

Bounded host base/journal observation now also passes independent review and
safe Linux gates, with no native mutation or inferred cleanup authority.

First-growth admission now binds observed workspace/host allocation roots under
existing provisioned locks and preserves shared pressure state. Independent review
and parent safe Linux gates pass; this still registers no executor or provider.

Six-table recovery census and coherent obsolete-attempt inspection are now
reviewed, including actual bounded database query plans. They do not supply
filesystem or native cleanup authority; controller reconciliation remains open.

Expected helper/formatter identities now bind through the existing immutable
inventory, without redundant profile fields or a new tool selection. Actual
private-copy and native execution proof remain separate integration gates.

Immutable sandbox controls now bind a closed third readonly mount and exact
phase/attempt seal. Retained-journal recovery can clean the original container
without surviving input/control files; bounded nofollow journal reads and byte
limits pass independent review and host/Linux checks. Runtime/native integration,
Linux filesystem race validation and native/controller integration remain open.

Workspace phase snapshots are now immutable, exact-authority checked and pinned
for live consumers. Interrupted stages remain held and drainage recognizes only
four closed names. Independent review and parent Linux checks pass; controller
and worker wiring plus Linux filesystem race validation remain open.

Startup now has an independently reviewed retained-quota check using the existing
capped database indexes. Exact 64-row quotas remain valid while new growth keeps
its stricter boundary; controller integration and native proof remain open.

Coherent cross-control inspection is now independently reviewed: all six kinds
retain historical custody checks, while current and active desired pointers
reject collecting parents. Actual database, race, vet and lint checks pass;
this does not grant current admission, cleanup or native readiness.

The unregistered preparation controller now reconciles store/workspace custody,
binds actual capacity before durable growth, and records verified input custody.
Independent review and actual Linux/database checks cover interrupted writes,
obsolete authority, changed bases and refusal to repeat staging. Worker execution,
recovery/lifecycle, native proof and Linux race remain open.

The sealed configured planner/helper now lives under production ownership with
neutral fixtures/default roots confined to tests. Exact source parity and
independent code/cost review pass; intermediate bounds do not replace final
plan admission. Worker dispatch and native/provider validation remain open.

Both native invocations now share one absolute wall and aggregate output
allowance. Independent review corrected timeout-evidence loss; parent host/Linux
checks and affected race/vet/lint pass. Native common-clock and cold-replay proof,
Linux race and complete controller sequencing remain open.

Post-drain store collection now atomically rechecks exact child snapshots and
protected references before bounded cleanup. Independent review and real database,
race, index/accounting and vet/lint gates pass. The collecting parent tombstone
remains quota-accounted; physical drainage, obsolete-tombstone policy and runtime
lifecycle integration are separate requirements.

The sealed native launcher is now under production ownership, preserving the
closed request/environment, driver reconciliation and source/export validation.
Independent exact-source parity and code/cost review plus portable/race/vet/lint
gates pass. Its opt-in native downloader proof remains unrun; actual owned
worker dispatch and native/provider validation remain required.

Actual Linux/arm64 race validation now passes for the complete workspace,
sandbox and preparation-controller unit packages, including cross-process pins
and the real database fixture. The parent independently repeated the check with
unchanged source and verified empty test custody. It reused existing compiler
bytes with unchanged host Go; native clock/privileged/cold/target gates remain open.

Empty collecting-parent expiry now requires permanently obsolete source/profile
authority plus absence of every selected control/scheduler reference. Independent
review and real database ABA, race, index/accounting and64-root quota recovery
gates pass. Still-admissible canceled roots retain replay protection; missing or
uncertain authority remains held. Physical drainage and runtime lifecycle wiring
remain mandatory and are not inferred from these database checks.


Strict native backup replay now recognizes the exact new precious typed schema;
its real backup regression no longer lets ordinary fallback hide missing recipes.
Derived exclusions and unavailable-on-restore authority remain unchanged.

Owned binary internal dispatch now preserves authenticated worker controls,
production-accounting refusal and immediate supervisor exit. Neutral command
checks pass; this does not register a provider or prove privileged execution.

The complete unregistered controller now composes preparation, two phases under
one absolute allowance, returned-evidence admission, immutable publication and
exact current/owner CAS. Independent review and host/store/Linux/race checks
cover failure prefixes, stale replacement, joined cleanup and post-settlement
release. Startup performs coherent bidirectional custody checks; early ambiguous
custody remains held. Scheduler/lifecycle registration, safe disposition of those
early prefixes and actual native/common-clock/target validation remain open.

The scheduler and bounded lifecycle compositions now pass independent source/cost
review and parent host/store plus complete actual Linux race gates. Cross-lease
history is fenced atomically before growth; settlement reconciles the old lease
after heartbeat join. Restart recognizes exact collecting crash prefixes, and
cleanup uses fresh physical-root absence with at most16 store mutation operands
per batch. Unknown early custody stays held; retained roots preserve backlog
cadence. No runtime registration occurs. Privileged native/common-clock/cold
target validation and the remaining provider workflow still gate availability.



Neutral preparation progress (2026-10-02): `neutral-prep-21` passed native
planning/build/projection capture and independent host reassembly at source
`4611a38d1053f4d087bd393a237f9ba9e6f5d7e0`, with complete exit0 and clean
container/scratch/loop/mount teardown. The corrected host-only post-run chain
at `5139f2dc45896af0367160a90400cebc011b22b0` bound that original host receipt,
sealed the FINAL inventory/profile/selection identity chain, verified retained
neutral source authority and profile epoch1, and exported the pristine seed.
Its test group/exporter, isolated engine and port closed. Independent review
and scoped normal/race/static/documentation gates pass. This closes neutral
preparation only: production-helper acceptance, native controller/recovery
proof, registration, target execution and scale/release claims remain open.


Native production-helper acceptance (2026-10-02): all four fresh
`neutral-acceptance-7` cases passed at compiled source
`960b2051a6a9295cd3beff6f6f9299da9c5ba948`, using native preparation27
and the real-store epoch5 successor. Success proves publication, exact settled
coordinator acknowledgement and no replay; cancellation, shared absolute-wall
expiry and hard-death recovery prove no publication or replay. Every case
proves growth release, native absence, owned workspace drainage and engine join.
The source-free receipts and host terminals are retained in
`spike/t454/neutral_acceptance_7.json`. Earlier spent STOP receipts remain exact;
verified duplicate retirement preserved complete host custody and did not
convert old database pointers into a drain claim. These bounded neutral cases
close this native prerequisite only. Runtime registration, target execution,
ceremony, scale and release claims remain separate gates.

The T45.4 runtime composition now connects the existing executor,
coordinator/scheduler, lifecycle owner and T45.5 adapter behind a trusted
installation seam. Ordinary `serve` leaves it nil. Fresh neutral native canary
and dry-run now pass with exact no-publication, reuse and joined cleanup proofs
at `spike/t454/neutral_checked_8.json`. Frozen target-corpus correctness/cost
replay remains required before Bazel registration; T45.7 follows that closure.

The fresh `91d2c594` root-host corpus lineage remains incomplete: ordinary
refused workspace-capacity admission before dispatch; proto stopped during
execute final cost-witness authentication; fanout remains unexecuted. The
source-free records in `spike/t454/ordinary_stage_capacity_stop_91d2c594.json`
and `spike/t454/proto_host_cost_stop_91d2c594.json` preserve both failures.
The prospective Linux harness now retains closed final-observation sites,
with unchanged authentication, sampling and resource limits. Focused checks
and independent review pass; fresh native correctness/cost proof is still
required, and Bazel remains unregistered.

The exact `ec16a206` final-observation Linux models pass with joined cleanup.
Fresh proto input assembly and staging also pass, but post-stage capacity
admission refuses before native dispatch. A later read-only observation records
current workspace byte projection rounding to 80 percent, while scratch and
inode checks pass, in `spike/t454/proto_stage_capacity_stop_ec16a206.json`.
The failed stage and prior failed receipts remain failed; native corpus
correctness/cost and registration are still open.

After verified duplicate-input retirement, a fresh `ec16a206` proto successor
passes capacity admission at projected workspace 79 percent and scratch 66
percent, then stops in execute at final worker discovery. Its source-free
record is `spike/t454/proto_host_cost_stop_ec16a206.json`; the failed subcheck
and errno remain unknown, and sampling does not authenticate completion.
Independent source review separately finds that the harness counts validated
zombies as live workers despite production quiescence excluding those
nonwriters. A narrow prospective census correction now validates every unique
child's state, lifetime and ancestry and excludes only coherent zombies;
missing, denied or changed records still refuse. Focused normal/race and Linux
compilation/vet pass; actual Linux models, exact review and fresh native
correctness/cost proof remain required. Bazel stays unregistered;
ordinary and fanout native corpus gates and cross-cohort comparison remain open.

The exact `8987db23` correction subsequently passes independent source/cost
review, its joined offline build and all nine selected actual Linux model
families, retained at `spike/t454/worker_census_linux_model_8987db23.json`.
Ben requests integration and push of this reviewed runtime checkpoint.
Frozen target-corpus correctness/cost closure and capacity remain open;
Bazel remains unregistered and T45.7 still follows that closure.

An admission attempt at exact `f7900e69` stops before any cohort because the
runner cannot reach Colima profile `phebs-t451a`. No attempt identifier is
spent. The record is `spike/t454/remote_host_admission_stop_f7900e69.json`.

Native transport uses SSH or direct execution and seals the live Linux host.
`x86_64` admits `amd64` and `aarch64` admits `arm64`; the observed CPU count
must be at least 2. Worker limits stay exact. The earlier ARM64-only stop is
superseded by `spike/t454/host_geometry_admission.json`. The corpus gates
remain unexecuted. Bazel stays unregistered.

This x86_64 host now runs Ubuntu Docker 29.1.3 with the frozen worker cgroup
quota, but its kernel has no AppArmor and the info response is chunked, so
no deployment is sealed and no cohort runs. The stop is
`spike/t454/amd64_apparmor_kernel_stop.json`. The chunked info body is now
accepted under the same 1 MiB cap, and the live deployment is sealed at
`spike/t454/amd64-deployment.json`. Preflight now admits this daemon's
seccomp and `name=cgroupns` pair. No cohort has run. An amd64 host now
requires the explicit reduced successor `phebs-typed-profile-amd64-v1`;
the historical arm64 profile stays exact and is not reused here.

Sequencing override (2026-10-03): Ben waives the remaining T45.6 target-corpus
correctness/cost gate and authorizes T45.7 continuation. This supersedes the
T45.7 closure hold above. The corpus gate is waived, not passed; ordinary,
proto, fanout and their comparison remain unestablished, and historical STOPs
retain their original results. The waiver itself changes no registration or
runtime availability and establishes no scale or release claim. Additional
providers still satisfy T45.7's own acceptance criteria and the existing
authentication, immutable-publication and execution boundaries.
T45.7 implementation shares authenticated plan/execute and immutable publication
for explicit Go module/workspace selection and existing-artifact import. All three local provider rehearsals pass publish/canary/dry-run and exact reuse,
including workspace cross-member symbol identity; exact implementation `0510765f`
has zero source/cost review findings. The retained receipt is
`spike/t457/native_inputs_1.json`. All descriptors remain unavailable and ordinary
runtime installation remains nil. Work stays on its ticket branch; no
presentation track, main integration or target-corpus claim changes.
The `amd64` C sysroot is now sealed at
`sha256:2f2ec79d40bb602c2c957ffa2f4be62ec2709a53e28060c57e5d5664a7f8dcde`
in `spike/t457/amd64_sysroot_1.json`. A host gcc-13 wrapper compile returned 7.
The admitted amd64 tool inventory is `spike/t457/amd64_tool_inventory.json`.
`spike/t457/amd64_native_rehearsal_1.json` records single, workspace, and
import publish/canary/dry-run passes on this x86_64 host. The sealed Bazel
9.0.0 binary starts, and `spike/t457/amd64_bazel_rehearsal_1.json` records
`STOP` because the frozen cohort still admits only the arm64 pins and the
public archive is absent. `native-linux-amd64-rules-go-059-v1` now admits
the measured amd64 pins without changing that arm64 profile. Cohort
execution remains unlaunched. Offline rules_cc admission then stopped:
tags 0.1.1 and 0.2.0 still require Bazel Central Registry modules, including
protobuf 27.0, and the cohort downloader blocks that registry. The receipt
is `spike/t457/amd64_bazel_next_1.json`. Vendoring that closure then stopped:
the blocked downloader cannot read rules_cc 0.1.1, and the networked
resolution is 27 modules and a 112,257,936-byte repository cache. The receipt
is `spike/t457/amd64_rules_cc_vendor_1.json`. The amd64 profile's offline CC
pin is rules_cc 0.2.14 with protobuf 33.4. That vendored set lets
`bazel build //:hi` finish with `bcr.bazel.build` blocked. The receipt is
`spike/t457/amd64_rules_cc_offline_1.json`. Cohort execution remains
unlaunched. A search of git history, the host, and the agent store did not
find the frozen 249,496-byte public archive. `RunNativeCompatibility` still
requires a Linux arm64 worker with uid 65534. The receipt is
`spike/t457/amd64_public_archive_stop_1.json`. An external host attachment
then supplied those exact bytes at `tools/corpus/remote-apis-sdks.tar.gz`.
The found receipt is `spike/t457/amd64_public_archive_found_1.json`. This
host is Linux amd64 uid 1000, so `RunNativeCompatibility` was not called.
That worker receipt is `spike/t457/amd64_native_compat_worker_stop_1.json`.
linux/amd64 is now admitted for `RunNativeCompatibility`; the arm64
profile is unchanged. This host is still uid 1000, so the function was
not called. The receipt is `spike/t457/amd64_native_compat_arch_1.json`.
A later uid 65534 invocation on this amd64 host stopped while opening
`/scratch/workspace/lib/lib.go`. The driver child did not start. The
receipt is `spike/t457/amd64_native_compat_uid_1.json`.

The local routed reader now validates current-bound routing controls, lazily
verifies selected members and reads sealed generated bytes under active pins.
Legacy query semantics and explicit Ingest counts match the monolithic oracle;
independent member caches have bounded memory, concurrency and invalidation.
Independent review, full portable normal/race and actual Linux filesystem/adapter
race checks pass. Runtime resolver composition and T45.4 registration gates remain
open; generated bundles still supply no SCIP-derived evidence.

The concrete store-to-reader adapter now passes independent source/cost review
and parent host/store plus actual Linux race checks. It uses strict read-only
intent/current selection, preserves restored source identity, fences exact HEAD
and custody at open and final query, and retains legacy navigation only when no
provider intent exists. Available queries use20 bounded SDK reads and zero
writes; no authority cache or production registration is added. Native/provider
registration and generated-evidence gates remain open.

Local worker prerequisite (2026-09-27): a versioned adapter for the exact pinned
scip-go0.2.7 preserves all blank-declaration metadata while assigning deterministic
document-local identities only after proving no references across the complete
member set. Unknown/ambiguous/referenced cases and local collisions refuse;
generic canonical conflict rules remain exact. Independent review, normal/race,
vet/lint and read-only retained-file checks pass. Raw evidence stays unchanged;
proto's generated path still requires sealed mapping. Durable receipt and worker
integration remain open, with no provider registration or native run.


Managed request-v2 now binds publish/canary/dry-run and a deterministic retry
key to exact planning authority. All publication/current boundaries refuse
nonpublish authority independently; authenticated controls and historical census
preserve purpose. Parent normal/race, real-store and actual Linux checks plus
independent source/cost review pass, with legacy v1 bytes unchanged. The local
checked workflow now completes both cold phases and final validation without
publication, records an exact purpose-bound summary, and reuses it across leases
without new input lookup, copying, growth or children. Checked status rejects
foreign relations and hides success after source/profile changes. Parent
host/store and actual Linux controller/runtime/lifecycle race, vet/lint and
independent cost review pass. Native proof and registration remain open;
canary/dry-run availability is not claimed.


Trusted pure Bazel provisioning now builds canonical presealed selection from
explicit roots and independently reviewed planner evidence, sharing the worker's
source/target checks. Bounded preflight reports inventory posture and declared
profile policy separately from unobserved runtime compatibility. Parent provider
normal/race, host/Linux vet/lint and independent source/cost review pass. These
operations perform no target/tool execution and do not enable the provider.







## Now

**T42.2v restored-launch recovery, 2026-09-22:** signed
`t42r1-neutral-4` completed the pressure sequence and verified its archive
import, then stopped during the restored fifth-server launch. The private
failure record names no finer guard. Phase twelve used about 92 minutes of its
four-hour allowance; neither timeout nor archive corruption is established.
The four failure logs were copied byte-identically to owner-only
`/private/tmp/t422-neutral4-failure.Bbv9Lf`; the retained APFS image was
normally detached and its exact operational root removed. The controller
handoff and public freeze records remain. T42.2v now adds bounded private
launch-stage attribution, then requires a real restored-successor rehearsal,
cause correction, review, exact gates, fresh freeze and complete ceremony.
No scale pass or release claim follows from neutral-4.
The first disposable V3 pressure rehearsal stopped at its initial ballast
transition before restore; its exact failed image was reviewed and cleaned,
with source-free log and plan retained at
`/private/tmp/t422-pressure-rehearsal-failure.ZvbXep`. The next rehearsal
uses V4 and must reach the restored successor before this gate advances.
That complete-output V4 rehearsal also stopped at the first ballast target:
the immediate pre-allocation APFS Used sample was 8,192 bytes above the
accepted quiet endpoint, then returned to it after exact allocation. The
unchanged 4,096-byte target/delta check refused. Its exact failed image was
normally detached after owner-only evidence retention at
`/private/tmp/t422-v4-pressure-failure.Xvbfj6`. A bounded read-only rejoin of
the quiet baseline before the sole mutation is under test; it is not a V4
rehearsal pass or permission to freeze. Its rerun passed the first target
exactly and stopped at the second on an 8,192-byte excursion in the fresh
pre-allocation sample. The correction extends bounded read-only baseline
rejoin to each mutation while retaining fresh Before/After target, delta and
receipt checks with unchanged tolerances. A 2026-09-23 read-only audit found
both earlier failed image paths absent and no matching mounts; the source-free
rehearsal records remain retained. The next rerun passed the full pressure
sequence and stopped at the backup entry guard because the rehearsal
restarted epoch four without the backup capability production binds. The
rehearsal now matches production. The next rerun passed backup and restore
and stopped at restored-successor archive binding: the final-body rebuild
omitted V4 optional observations. Both rebuild sites now include them and the
client final-body declaration matches production field order; no further
rerun has started.
The subsequent `cae2c9d8` rehearsal passed restored launch and health, then
expired at archive completion: fresh extraction run provenance changed the
caller manifest root despite equal semantic generation and pair content.
Ben selected prospective V5 continuity, requiring authenticated actual roots
and an equal full-manifest commitment excluding only run provenance and the
self digest. V1–V4 remain exact; production manifest identity does not change.
The correction is a review candidate, not a gate pass. The failed mounted
image is under explicit preservation hold; no automatic cleanup or rerun is
authorized by this change. The committed V5 candidate is undergoing downstream
preflight coverage. Native fixture/query and the extended freeze race gates
passed, but the new full V5 receipt tests exposed contradictory physical-delta
lifecycle accounting: the cleanup-enabled phase requires at least three turns
while its reader validator requires exactly two and no deletions. Native
joined metrics also omit physical-retention and selector-cleanup observations.
Ben authorized the prospective V5 accounting-composition correction. Native
log/HTTP evidence now composes exact cleanup and reader subtotals, preserving
V1–V4. Focused normal/race, independent source/cost review and selected full
receipt/signing verification pass; the latter completed in 1160.990s with V3/V5
test-signed package verification and refusal checks. These are modeled test
receipts, not a ceremony pass. V5 launch activation is implemented; the
integrated protected server build, remaining machine/rehearsal gates and any
new freeze remain open.
The disposable V5 rehearsal from `e2c6ced6` passed backup and restore but
stopped after 13,044 seconds at archive completion: tail was ready on poll six,
then owner drainage refused before final F. Retained timing and active-owner
evidence point to the ordinary 30-second control timeout; the exact ACK was
not retained. The V5-only original-phase-deadline correction at `1ebef8f1`
passed focused normal/race, vet, lint, module, docs and glossary gates, and
exact-source review found no issue. The failed image remains preserved; its
mounted custody leaves about 82 GiB free against the 120-GiB preflight minimum.
A new full rehearsal, integration and any fresh freeze remain open.
The unsealed V5 archive tail is being amended to require the selected
relationship's current restored inputs and a V3 relationship schedule that is
absent or successfully settled before owner drainage. An absent current
pointer and an invalid or dangling pointer are distinct; the latter refuses.
The reviewed phase
deadline remains only a
bounded owner join after readiness; V5 does not require relationship digest
change. Its selected read adds bounded scalar authority checks and revised
inspection accounting while V1–V4 stay exact. The failed image and all
remaining gates retain the posture above.
The next V5 rehearsal (`82b53044`) passed all of that, including archive F
and phase-13 collection, then stopped on the first phase-14 query: a cold
whole-repository search cache takes 16.5–42 s to fill on the 19.49-GB
generation, beyond search's 10-second query wall. A V5-only phase-14
search warm now completes both cache fills once before the corridor; the
corridor itself is unchanged. Review and a full rehearsal remain required.

**T42.2u exact formal-executor binding, 2026-09-21:** attended identifier
`t42r1-neutral-2` is permanently retired. It stopped before a validated
authorization handoff at source-free preparation stage `profile_executor` and
cleanly removed operational process/volume custody; no signer claim, freeze or
ceremony began. The deterministic cause is a complete-image mismatch: the
formal full-cache build was stamped `v0.2.1-0.20260921224439-591afedc014e`,
while the protected one-commit/tagless reference was stamped
`v0.0.0-20260921224439-591afedc014e`. T42.2u closes the preparation gap by
excluding ambient main-module cache naming, supplying one explicit protected
candidate producer, and making disposable signed readiness verify that exact
immutable controller candidate. The affected normal/race, static,
documentation and independent uncommitted-tree reviews are green at every
severity. A complete normal package was baseline-red only on the inherited
launch-inventory assertion reproduced unchanged at exact base; no T42.2u path
failed and no process survives. The immutable correction is now the
exact-commit review candidate. Next: independently review and integrate it, build
the candidate from final exact main, and pass one exact-candidate disposable
`reject-authorization` readiness before any fresh identifier is selected. No
retry, freeze, execution, release or scale/SLO claim is authorized.

**T42.2t exact-main readiness closure, 2026-09-21:** exact integrated source
`69d82fc8b4e54941c64a5397a787a09fd592b292` passed the disposable signed
`reject-authorization` readiness gate in 2,680.348 seconds. Its validated live
handoff bound the canonical V4 plan and protected executor; the intended timely
native status-one refusal returned no operational package. Retained owner-only
evidence verifies, bootstrap custody is empty, the operational root is absent,
and no matching process, mount or port-65499 listener survives. Preserve both
the retired `t42r1-neutral-1` controller root and the new readiness custody;
never reuse that identifier. Next: record this source-identical documentation
closure, rebuild a fresh protected executor and controller from final exact
main, and independently review the new freeze preparation before selecting or
burning another identifier. No formal ceremony, execution, release or scale/SLO
claim follows.

**T42.2o canonical V4 plan seal, 2026-09-21:** exact clean source
`f0809ebbeee70c8a1fc8df67c7cb253224120c18` authored the 171,630-byte
`spike/t421/plan-v4.json` at
`sha256:acfa4a98ba025d580ef1c3153e5929745b2807b2a9e8a4c6ae2ae819902daeb8`;
a second clean worktree was byte-identical and retained V1/V2 artifacts remain
exact. Next: integrate this reviewed artifact record, run exact-main preflight,
create the authenticated V4 freeze, and stop for independent freeze review.
No ceremony execution, release or scale/SLO claim follows.

**T42.2n pressure-continuation correction, 2026-09-17:** exact `03c26e90`
passed prerequisite gates and exact review, then its signed readiness run
passed through `pressure_90` and stopped before mutating the `pressure_75`
ballast. The retained inode stayed at the prior 45,732,614,144-byte size. The
guard had required the whole filesystem-capacity sample to remain identical
across owned database/lifecycle work. The correction keeps exact ballast and
inode custody but refreshes `Used/Available` for both later targets and final
removal while retaining current target/headroom checks. The named continuation
regression pins capacity drift plus both directions of ballast-allocation
drift. Two independent-review attempts at `295aa529` remain partial because the
production file timed out; their final-removal, test-triage and symmetric-drift
findings are corrected. The focused regression passes twenty normal and ten
race repetitions; the complete pressure selector passes in 77.761/908.723
seconds normally/under race, and static/documentation gates pass. Each of three
fixed continuation/removal checks now performs one scalar comparison instead
of three—six removed and three remain—with no new I/O, lock, timer, retry,
child or allocation. One broader normal package attempt hit the unchanged full
V3 receipt constructor's default ten-minute alarm; race did not start, and the
pressure race selector alone exceeds that default. Exact retained roots are
`/private/tmp/t422-signed-readiness-3045607136`,
`/private/tmp/t422-readiness-03c26e90.sXcevi`, and
`/private/tmp/phebs-t422-3525296018`; `/dev/disk5s1` remains mounted at
`/private/tmp/phebs-t422-3525296018/t422-pressure-3601212463/mount`, and no
process survives. A corrected immutable commit, complete review,
longer-allowance package gates and a fresh visible-terminal readiness matrix
remain before T42.2n acceptance; seal and ceremony stay gated.

**T42.2n pressure-failure custody disposition, 2026-09-17:** Ben explicitly
authorized cleanup before the next rehearsal. Compact failure logs,
authorization handoff and public signing records remain at
`/private/tmp/t422-retained-failure-03c26e90.Lh6Tct`; the 392-KiB directory
contains no private key. The exact failed image detached normally without
force, and its operational root, clean detached checkout and disposable
signer/bootstrap custody were removed after clearing only the protected
bootstrap's `uchg` flags. No matching process, worktree or mount remains;
205,212,064 KiB, approximately 195.7 GiB, is free. The failed result, incomplete
full race gate and fresh visible-terminal readiness matrix remain open; cleanup
authorizes no retry, acceptance, seal or ceremony.

**T42.2n APFS shrink-settlement correction, 2026-09-18:** exact clean
`f7986acb` signed readiness passed through `pressure_90` and stopped in
`pressure_75` only after its single shrink reached the exact
30,281,199,616-byte logical/allocated target while matching APFS capacity
remained stale beyond the five-second settlement bound. The retained volume
later reported the exact 75-percent target. The correction extends only the
existing strict read-only settlement window to thirty seconds at the unchanged
50-millisecond cadence, with no repeated mutation or relaxed custody,
authority, target, phase-deadline, admission or ordinary-runtime behavior. The
failed mount remains retained and no process survives. Focused gates,
independent review, outstanding complete acceptance and a fresh visible-terminal
readiness run remain required; no retry, cleanup, acceptance, seal or ceremony
is authorized.

**T42.2n failed shrink custody disposition, 2026-09-18:** Ben authorized
cleanup while reserving rehearsal execution for his terminal. Verified compact
failure/healthy logs, authorization handoff and public signing records remain
at `/private/tmp/t422-retained-failure-f7986acb.ei9oU4` with no private key.
The image detached normally without force; the exact operational, checkout and
signer/bootstrap roots were removed after clearing only known bootstrap
`uchg` flags. No matching process, worktree, image or mount remains and
206,050,272 KiB, approximately 196.5 GiB, is free. Review and complete
normal/race package gates remain open; Ben must start the final exact-candidate
signed readiness command in his terminal.

**T42.2n exact-candidate package and review closure, 2026-09-18:** exact clean
`d682aa58b56a7fa6aa031da2058548e63a494bd3` passed the complete normal package
in 3,417.373 seconds and, after one honestly retained 10,800.883-second failed
race attempt, the unchanged complete race package in 17,466.461 seconds under
the corrected allowance. The intervening failed cancellation selector passed
twenty focused race repetitions. Normal/race log SHA-256 values are
`748d88183448734ea34e26007bd225e9522a2ae3ef1485bfd36db6e63d5d5b6b` and
`b94590d736e3287118d471c6999484829503071a47ba0ad37a05743dafca0d72`.
No matching child or port-65499 listener survives. Focused OCR review bound the
exact production patch after the direct repository attempt timed out, completed
with zero findings, and retained JSON at
`sha256:77ac3ac9d5f770e9793891cd63f055e894c51ce8120f4a8e10e3ea898478aa33`.
Module, compile-only, vet, pinned lint, documentation, glossary, format, shell
and whitespace gates pass. The final complete signed readiness matrix remains
user-terminal-only and mandatory; until it passes with exact clean teardown,
the branch is not mergeable and no acceptance, seal, freeze or ceremony is
authorized.

**T42.2n thirty-second readiness failure, 2026-09-18:** the user-terminal
`d4318be7` readiness attempt failed in 7,056.693 package seconds at
`pressure_75` with 31,000 ms recorded. No matching rehearsal process or
port-65499 listener remains; the mounted image and private logs are retained.
Post-stop volume use is 61,476,372 bytes below its frozen target, despite
rounding to 75 percent. The previous exact-settlement/delayed-accounting-only
diagnosis is withdrawn; the failed in-run samples were not saved. The private
diagnostic now preserves the existing four ballast records, with failed and
unattempted status, from the joined epoch-four owner. No pressure or receipt
predicate is relaxed; receipt capacity contiguity remains a separate open
constraint. Candidate gates, independent review and user-terminal readiness
remain required. No merge, retry, cleanup, seal or ceremony has occurred.
The diagnostic-only patch's focused normal/race, static/docs and one-file OCR
checks pass; full changed-source package/readiness gates have not been rerun.
Resolve pressure reconciliation and receipt continuity before the next full
terminal rehearsal.

**T42.2n sampled-drift diagnostic continuation, 2026-09-18:** native pressure
acceptance and receipt continuity share the same non-ballast-stability premise.
The retained post-stop residual fell 61,472,768 bytes relative to the aligned
anchor; both native predicates reject that sample, but in-run movement remains
unrecovered. Existing samples now retain extrema, first/last, change count and
largest observed step, plus raw `Bfree`, without another sample or relaxed rule.
This narrows a later diagnostic but does not prove release granularity or owner.
Any contract relaxation needs prospective supersession. Pin the terminal cwd
before the next bootstrap; do not start another full run, cleanup or merge from
these diagnostic changes alone.
Focused normal/race and static/docs checks pass; one low output ambiguity is
fixed and OCR re-reviewed. The settlement-loop OCR review timed out and is not
approval. Full OCR coverage, contract resolution and readiness remain open.

**T42.2n authorized disk disposition, 2026-09-19:** the failed `d4318be7`
image detached normally and its exact operational, detached-checkout and
signer/bootstrap roots were removed. Verified compact private evidence remains
at `/private/tmp/t422-retained-failure-d4318be7.mcOMaH`, without the ephemeral
key; the prior DB/APFS state is no longer available for inspection. Approximately
90.73 GiB was recovered, leaving 196.07 GiB free. Other worktrees and evidence
remain untouched. Cleanup is not signed teardown/readiness; existing review,
contract and candidate-gate blockers remain and no rehearsal or merge occurred.

**T42.2n sampled quiet-suffix gate, 2026-09-19:** the isolated 96-GiB APFS
selector passed four 150-second/3,001-sample windows with zero non-ballast or
`Bfree` movement and passed the frozen 80/90/75 mutations. This rules out an
untouched-volume lag in that sampled interval, not the real store layout. The
retained failed run performed 33,769 owned lifecycle deletions before pressure;
prospective V3 now requires a 150-second, 4,096-byte-tolerance quiet suffix
after that cleanup and before the first ballast mutation, retaining exact
receipt continuity and one-shot mutation predicates. Only pressure-80 moves to
25 minutes and only its ordinary-watcher admission grows by 100 attempts;
historical V1/V2 and ordinary runtime remain unchanged. Focused checks pass;
static review and fresh signed readiness still block merge and T42.2o.

**T42.2n live-layout stabilization correction, 2026-09-19:** the exact
`64f2f455` readiness attempt reached pressure-80 after passing phases zero
through seven, but its live store/APFS accounting made 74 changes over 12,288
bytes during 10,255 samples, returned to its initial value, and exhausted the
25-minute phase before any ballast mutation. That stop gives no evidence for a
longer deadline. Prospective V3 now uses a 150-second anchored
endpoint-stability check with the same 4,096-byte tolerance; intermediate
movement remains diagnostic, every sample stays inside the frozen pre-pressure
envelope, and a persistent shift still refuses. Frozen geometry, mutation
predicates, receipt continuity, deadlines, V1/V2 and ordinary runtime remain
unchanged. The failed image stays in custody; focused, exact-tree,
independent-review and fresh readiness gates remain open.

**T42.2n `64f2f455` custody disposition, 2026-09-19:** authorized cleanup
preserved a checksum-bound compact private record at
`/private/tmp/t422-retained-failure-64f2f455.e8RZlS`, then detached the exact
image normally and removed only its operational, signer, wrapper and clean
worktree roots. No private key, matching process, listener, mount or device
remains; 65.28 GiB was recovered and unrelated custody was untouched. The
first ordinary detach had refused harmlessly while the audit source lock was
still open; no force was used. Disposal is not readiness or signed teardown.
The anchored exact-commit rehearsal and remaining merge gates stay open.

**T42.2p prospective V4 pressure continuity, 2026-09-19:** Ben accepted a
65,536-byte signed per-boundary allowance for both fresh available-capacity and
linked-data-allocation endpoints at 80-to-90 and 90-to-75. It is a selected
16-block policy margin informed by one retained 12,288-byte sampled range and
one retained 8,192-byte boundary movement, not a measured physical bound or a
causal attribution to Phebs, SurrealKV, APFS or another host actor. The separate
61,472,768-byte persistent release remains a refusal. V4 keeps targets and
one-shot add/shrink checks at 4,096 bytes, keeps ballast/data allocation equality
exact, and applies the signed 65,536-byte bound to recovery removal's volume
delta. The anchored quiet gate, envelope, authority, ordering and deadlines stay
unchanged; no endpoint is carried forward and no drift credit accumulates.
Plan/freeze/receipt/pressure-transition domains advance to V4/V4/V4/V2 only
after a complete explicit-V3 routing audit, while V1/V2/V3 bytes remain exact.
T42.2p implementation and review now precede renewed T42.2n exact-tree
acceptance; T42.2o retains its seal/freeze duties but may target only V4. No
further rehearsal, merge, seal, freeze or ceremony is authorized by this
posture.

**T42.2q source-free classification shadow, 2026-09-20:** Ben authorized the
cheapest calibration test against retained ceremony history as a separate
offline track. It consumes only digest-authenticated returned bundles named by
an independently reviewed allowlist, projects closed source-free episodes, and
sends only the bounded decision-point tuple to exact `jev-1.13.0`. Final
outcomes, decisions and human labels stay local. The two scores distinguish an
observation that itself establishes terminal failure from a transient signal
that nevertheless exposes a harness repair requirement. Predictions are
advisory and cannot alter ceremony control, evidence, custody or authority.
The retained inventory has 30 package candidates, while the live corpus may
contain fewer decodable, episode-bearing receipt groups. It is enough for a
held-out usefulness screen, but its statistical independence is not
established and it cannot support an automation-safe calibration claim. Review
of initial exact commit `eff7f78d04618d86c4c415f7d903c8a6b863e2d0` blocked arbitrary-
episode egress, stale content joins, composite-axis
scoring, hidden abstentions, unenforced temporal splits, overbroad V32 dedupe,
late output preflight and a file-open race; the correction is implemented and
independent review of exact source commit `7a00e24f759136dbb664eccd6de899bc986beb00`
found only the stale 20/10 split and undocumented hard-kill sentinel. Both are
corrected, and documentation re-review reports all severity counts zero.
T42.2p review, renewed T42.2n acceptance and T42.2o V4 seal/freeze sequencing
are unchanged.

The frozen live screen authenticated 29 bundles and projected 46 episodes from
25 receipt groups. Exact `jev-1.13.0` scores classified every episode as
`review` under the frozen local thresholds: zero benign, terminal, or repair
candidates. All 22 HTTP-409 episodes were also review-only. The fixed no-action
gate therefore has zero coverage and cannot reach its required five
benign-candidate receipt groups for any human labels.
The operational result is `shadow_no_go`; human calibration metrics were not
performed because they cannot rescue that gate. Calibration, accuracy,
false-benign safety, and a confidence bound remain unestablished. Any later
threshold or question contract requires a separately frozen experiment and a
fresh untouched holdout.

**T42.2r offline error-site census, 2026-09-20:** the per-run population across
the whole ceremony program remains only dozens and is not calibratable.
The next non-gating experiment moves to the cheap pre-flight boundary: a typed,
offline census of Phebs-owned 4xx/5xx constructors reachable from the four
polled status/progress roots. Its first census finds 50 statically resolved
sites plus 37 explicit unresolved boundaries. Those gaps block completeness
and calibration; the resolved set does not justify paid Jev classification or
a volume claim. Static `unnameable_inline` and policy-fixed `real_fault` rows
need no model. Any later model output remains an advisory human worklist and
cannot edit `progressRetryConflictDetail` or influence a ceremony. T42.2p
review, renewed T42.2n acceptance and T42.2o V4 seal/freeze sequencing remain
unchanged.

**T42.2s source-hunk hazard-routing shadow, 2026-09-20:** the next independent
experiment moves to the high-volume pre-flight surface. One exact clean
base/HEAD pair is projected into bounded Go/shell hunks; uncertain shapes stay
local for review, and a separately reviewed commit-and-content allowlist is
required before the dormant classifier can recompute any source. Its closed
prospective payload contains only language, coarse artifact role, change kind,
and exact bounded before/after source excerpts, evaluated by six independent
hazard Nouls. Jev emits probabilities only and cannot select or execute gates.
Any local routing remains additive to mandatory deterministic checks. Source
egress is not authorized by implementation: an independently reviewed exact
schema, question digest, volume, allowlist, and explicit TM-10/TM-15 acceptance
must precede a live call. Evaluation is grouped by independent change lineage,
not hunk count, and can claim only incremental pre-identifier catches and cost.
The T42.2p/T42.2n/T42.2o integration and freeze sequence is unchanged.

**T42.2n session-fixture review correction, 2026-09-17:** the isolated child
fixture passed focused and complete package normal/race gates. Exact-commit
review found one low future-rename hole in its child-selector evidence, so the
child now emits a fixed marker only after all membership assertions and the
parent requires that marker from the bounded joined output. Corrected focused
and complete package gates pass. Static/documentation checks, immutable-source
re-review and the signed native readiness matrix remain open; no seal or
ceremony follows.

**T42.2n terminal machine-gate continuation, 2026-09-16:** the exact
`f229374a` command race suite passed. The custody package then failed because
its membership fixture inspected the inherited Terminal session and received
`EPERM` for a protected `login` process. A test-only correction gives that
fixture its own session using the existing custody helper; production refusal
semantics remain unchanged. Preserve the failed gate and completed passes.
Focused verification, independent review and the remaining exact-source matrix
precede acceptance; signed/native readiness and V3 sealing remain open.

**T42.2n archive diagnostic continuation, 2026-09-16:** the exact `2340ca7c`
signed readiness attempt reached archive publication and failed before restore.
The backup child's output was not retained; the specific rejected predicate
remains unknown. The correction preserves archive error context and joined
backup/restore logs with unchanged aggregate caps and evidence contracts.
Focused normal/race, tiny native positive/failure normal/race, static and
documentation gates pass. Remote-provider OCR timed out; independent
delegated source/test and manual documentation review have no remaining
findings after correction. These are working-tree diagnostic gates, not
immutable acceptance or a signed readiness pass. The failed mounted workspace
remains untouched; no new full attempt, cleanup, acceptance or seal is established.

**Separate disposition update, 2026-09-16:** Ben authorized committing the
reviewed patch (`99ab68b8`) and cleaning this failed run's custody. Compact
private evidence remains; ordinary native detach and exact disposable-root
removal completed, including the ephemeral signer key and clean detached
checkout. No matching process or mount remains, and roughly 205 GiB is free.
The failed result and unknown archive-completion cause remain unchanged. No new
rehearsal, acceptance, integration or seal follows from this cleanup.

**Local checkpoint integration authorization, 2026-09-16:** Ben subsequently
requests merging the full branch through `ac0e4937` into local `main` by
fast-forward. This integrates implementation and diagnostic corrections, not
successful signed readiness or T42.2n acceptance. V3 author/seal, exact-main
freeze and ceremony remain gated; no push or new rehearsal is requested.

**T42.2n acceptance continuation, 2026-09-14:** exact `47c5d95c` passed the
complete command suite in 697.102 seconds, including the previously incomplete
native cleanup fixture in 134.98 seconds. Independent review of its 13 changed
files found no remaining finding. The current follow-up adds bounded refused
preparation cleanup, exact operation-lock removal and plan-source provenance;
actual signed-launcher readiness selectors are a pending test follow-up. Native full-sequence and failure
rehearsals, remaining affected normal/race gates and final exact-source review
remain required before T42.2o sealing. The failed earlier run is not superseded
by fixture success. Reviewed cleanup removed its three classified sparse images
after normal detach; private diagnostics remain. Formal execution remains a
separate later action.

The signed-readiness test follow-up is implemented with genuine held-lease,
orphan, busy-detach and signer-path failure coverage. Disabled/pure normal and
race checks pass. Actual native results and final exact-source review remain
required; a selected failure can pass its refusal test while retaining clearly
identified custody, and cannot establish a healthy launcher or ceremony pass.

The complete store gate exposed a timestamp-ordering assumption in its shared-
member cursor fixture. The correction separates its required oldest root by
the store's one-second precision and passes ten normal repetitions; production
retention is unchanged. Full corrected store normal/race and the remaining
acceptance matrix are still required. Fifteen other affected internal normal
packages have passed.

Exact `29eb0607` subsequently passed complete corrected store normal/race,
all fifteen other affected internal race packages, and complete command
normal/race. The full launcher normal command completed with one stale
diagnostic-only EOF assertion; its correction preserves errors and zero
authority while recognizing the existing clean-scan marker. Ten focused
normal/race repetitions pass. The failed command remains failed; independently
verified preservation of its other terminal results, exhaustive disjoint
launcher race groups, supplemental package checks and all seven native
readiness cases remain before acceptance. No admission limit changes.

The first full V3 race group passed its first three tests, then failed in
signed outer delivery under a two-minute helper context; the signal's exact
cause was not retained. The correction preserves full verification, records
deadline diagnostics and allows ten minutes per helper invocation, with a
100-minute allowance for this five-test race group alone. All other group and
native deadlines remain unchanged. Corrected passage is still required before
V3 admission/sealing.

Race groups two through seven subsequently passed at exact `3a40d415`. Group
eight reached its unchanged one-hour package alarm during a synchronous plan
rebuild. Its failed command is retained; independent review preserves only four
completed top-level passes. The two unfinished tests are being run whole in a
fresh process before unchanged groups nine through fourteen, all still bounded
to one hour per command. Final inventory reconciliation and the corrected V3
race group remain open alongside actual signed native readiness.

The plan-author prerequisite adds an explicit V3 selection through the existing
private create-only writer, retaining the V2 default. The later canonical plan
seal and authenticated live execution freeze remain separate gated operations;
neither has been performed.

The ordinary machine gates subsequently completed at `4fab84ce`: 745 passes
and seventeen explicit skips in each normal/race launcher inventory, plus the
relevant package/static gates and independent review. The first actual signed
refusal case then failed before handoff in 2,811.461 seconds, without reaching
its injection. Preparation-stage attribution is unavailable; operational custody
was removed and no matching process remained. The correction addresses a
separately proven profile-source mismatch: tool provenance must use the held
execution commit while the plan retains its own authoring commit. Affected
checks and all seven actual native outcomes remain open before V3 sealing.

The `df3d850d` healthy signed rehearsal subsequently passed its live handoff
and authorization client but failed after 5,599.25 seconds. Both known launcher
sessions closed without emergency cleanup; the populated mounted workspace
remains. No stopped package or exact phase/cause survived. The missing failure
diagnostic is being corrected before another attempt; elapsed time alone is
not a deadline or resource attribution. V3 acceptance and sealing remain open.

**T42.2 reviewed checkpoint integration, 2026-09-13:** Ben explicitly
requested merging the reviewed component stack before the remaining acceptance
gates finish. Corrected source `3e570c31` has no remaining independent-review
findings; focused normal/race, static, scoped Linux lint, T40.13 race and the
tiny native pressure-refusal regression with cleanup pass. Resumed command,
internal and routine race results retain their actual source attribution.
Historical fixture failures are repaired without rewriting retained evidence.
The active native signer/package normal pair will finish in its detached
checkout; stale-handoff and eight unstarted race groups remain deferred. Full
T42.2l/m/n acceptance stays open: the launcher still stops after AuthorA, and
native metric ownership, complete receipts, package delivery, ordinary output
support and real launcher rehearsals remain required. This checkpoint merge
does not authorize sealing, freeze or ceremony execution. The owning
[backlog record](./BACKLOG.md) preserves completed and pending gates; the
break-era record below remains historical.

**T42.2l/m checkpoints and T42.2n review candidate, 2026-09-13:** the current topic contains
executor/launcher component work beyond the older status rows below, but full
acceptance remains open. Review rejected the unobserved caller counters,
pressure/archive identities and incomplete success/stopped receipt wiring.
Those drafts are preserved outside the compiled checkpoint; the existing
post-AuthorA pending-authority stop remains. Bounded commits cover signed
in-memory packaging, detached native observations and controller acceptance
ordinals. Scoped normal/race checks and the native signed-package fixture pass;
the subsequent T42.2n correction clears the inherited lint findings and Linux
platform boundaries. Static checks, selected normal/race groups and the bounded
native restore components pass. At Ben's request the remaining long commands
were stopped for a break; the full normal/race matrix is incomplete, and three
historical repository failures reproduce at the base. Test processes are
stopped and the logs, scratch and validation lineages are retained. The
checkpoint is committed for Ben's independent review; T42.2n remains open.
These checks do not establish returned-package delivery or a full ceremony. The owning
[backlog record](./BACKLOG.md) lists the remaining native
evidence, receipt and transport work before T42.2n acceptance and T42.2o
reviewed integration into `main`, sealing and exact-main freeze.

**T42.2 V3 capacity correction approved, 2026-09-11:** Ben approved the
128-GiB sampled per-linked-path allocation ceiling and derived nominal margin,
with the physical pressure volume still 96 GiB and all other limits unchanged.
Exact implementation `b6f80e94` closed its selected acceptance gate on
2026-09-12: the 74/25-name race groups produced 95 passes and four explicit
native opt-in skips; module verification, full static, docs and glossary checks
passed. Native archive/restore sampling and later-phase composition remain required
before another long rehearsal. This is not a physical capacity increase,
retroactive pass, full-fit guarantee or freeze.

**T42.2 pressure headroom correction, 2026-09-11:** the subsequent exact
`c7db1d21` rehearsal passed cleanup and pressure-80, then correctly refused
pressure-90 at 104.020 GiB of per-linked-path allocation against 96 GiB.
Filesystem-used ballast targets did not account for the gauge's intentional
hard-link multiplicity. A prospective guard checks both actual byte gauges
against every remaining ballast target before allocation, without changing
limits or measurement meaning. Focused normal/race gates and independent
review passed; the current footprint still needs a separate disposition before a
new rehearsal. Archive/query, executor/launcher acceptance and freeze remain
open. This supersedes the fresh-rehearsal next step in the prior record below.

**T42.2 pressure-rehearsal preparation, 2026-09-11:** the corrected cleanup
and normal-completion source at `e41b48d5` passed both exact-source parent race
groups (84 passes, four explicit opt-in skips), alongside its reviewed scoped
and native composition gates. Module, documentation and glossary checks passed.
Next is the fresh pressure rehearsal under unchanged host/tool admission and
disk guards. Actual pressure, archive/query, full executor/launcher acceptance
and freeze remain open; the older failed results remain failed.

**T42.2 cleanup and completion correction, 2026-09-11:** the second independent
review corrected shared-component drainage, resumable cursor/marker handling
and failed-prefix accounting. Ben subsequently approved prospective V3's
selected phase-nine truthful durable-job backlog rule; all other owners remain
exact/drained and capacity, normalized-byte and historical V1/V2 gates stay
unchanged. Corrected source, skewed-cursor regressions and native composition
must pass before another pressure rehearsal. Earlier failed custody remains
retained; no pressure pass or freeze is established.

**T42.2 input-alignment correction, 2026-09-10:** the pressure rehearsal at
`22c0268b` stopped before pressure during checkpoint's joined-output validation.
Return-A rebuilt extraction/resolver work after first combining A candidates
with B observation authority. The correction binds both inputs before planning,
reuse and publication; resolver limits remain unchanged. Corrected-tree gates
and review precede another native rehearsal. Mounted failure custody remains
retained; no pressure pass or freeze is established.

**T42.2 pressure sequence implementation, 2026-09-10:** authenticated actual
workspace samples and the fixed 80/90/75 parent sequence now use the approved
28 control pairs. Scoped native composition and source review do not establish
full pressure progression; the opt-in full native pressure rehearsal remains
pending, followed by archive/query, whole-executor, launcher and freeze gates.

**T42.2 pressure-window approval, 2026-09-09:** Ben approved prospective V3
epoch-four PC01 capacity 24→28 pairs for before-mutation phase-start sampling.
The narrow correction retains all deadlines, data limits and historical plans;
actual sampling commands and pressure choreography remain the next gate, not
an established rehearsal pass.

**T42.2 resumed completion, 2026-09-09:** the reviewed lifecycle workspace
binding and combined native checkpoint fixture are pushed through `34bef2df`.
The resumed measurement slice collects those actual child samples in the
parent's joined output pass. Phase-boundary and parent-mutation samples, actual
pressure progression, restored archive/query comparisons, whole-executor
measurement, signed launcher and freeze gates remain open. No new rehearsal
or ceremony is inferred from the component pass; the 2% usage-stop floor stays
in force.

**T42.2 byte-measurement approval, 2026-09-09:** Ben approves explicitly
non-atomic sampled byte totals in prospective V3, with numerical limits and
V1/V2 unchanged. Maxima refer to completed custody traversals, not point-in-time
usage or complete instantaneous high-water; linked-path allocated blocks do
not mean unique physical/APFS clone-exclusive usage. Required sample failures
still stop the run, retaining earlier completed maxima. Pressure geometry,
delta/continuity checks and tolerances remain unchanged. Reviewed native
restore and sampled-byte prerequisites are pushed at `f89cf6b1`; actual parent
boundary sampling and offline archive-work bindings are pushed at `8ea09a4b`.
The restored-server startup handoff is the next bounded prerequisite, not an
archive-phase pass. Full sample/checkpoint coverage and cost, remaining phases
and launcher/sealing gates still precede a ceremony command.

**T42.2 approved continuation, 2026-09-09:** the reviewed receipt work is
pushed through `83a51590`; its exact-source expanded race gate passed in
3,549.143s. Ben subsequently approved the three prospective phase-twelve
relationship work terms and backup-only retired endpoint carry, with no new
server work or retry slack. The approved older replay retirement is complete;
verified private diagnostics remain, but its full replay state is gone. Disk
headroom is restored above the existing preflight floor. Native retirement,
backup/restore, coherent whole-custody measurement, remaining phases and final
launcher/sealing gates still precede any ceremony command. The earlier holds
below remain historical records, not new approval requests for these same terms.

**T42.2 completion run, 2026-09-09:** Ben authorizes the remaining implementation,
reviews, rehearsals, commits/pushes and safe housekeeping through freeze, then
the terminal ceremony command. The reviewed branch through `bf77a65c` is
pushed. The exact `2e334505` mounted rehearsal passed cold/warm, then stopped
in physical B with a native SDK reply/decoding refusal whose underlying cause
was not retained; root/session teardown completed and failure custody remains.
The separate tiny ballast check at `acb809de` exceeded its unchanged capacity
delta tolerance on a host below the existing backing-space floor. Reviewed
corrections now retain closed private SDK refusal classes and check that floor
before volume creation; neither failure has been retried. Actual server-process,
catalog-cache, extraction publication-call, resolver successful-return,
relationship build/projector/installed-reference and joined lifecycle observations are implemented,
but do not supply complete whole-work
metrics. Diagnostic archival and retirement of one
older 58-GiB replay is awaiting explicit approval to restore headroom.
A newly identified live-backup
lifetime overlap is awaiting explicit V3 disposition; no existing admission
guard or numeric limit is weakened. A source-proven archive budget omission
also awaits disposition: restored extraction run IDs require a relationship
rebuild, but phase twelve currently permits zero relationship builds/projections.
No ceremony command or freeze is issued
until the complete fifteen-phase/whole-work/launcher gates pass.

**T42.2 update, 2026-09-09:** exact clean `64af8fb6` passed the complete
optional checkpoint rehearsal in 57m49.74s. Cold, warm authority observation,
physical B, logical recovery, return A, stale-lease recovery and checkpoint
restart passed, with the root joined and session empty. This closes the
recurring stale-requeue mechanism gate; it does not complete full work metrics
or the fifteen-phase executor. The joined parent successful-parse collector
is now implemented and component-gated; full native metrics remain open.
The owned empty APFS volume prerequisite passed its corrected-tree native race,
static/documentation and independent zero-finding review gates. The next
working-tree slice binds populated rehearsal custody to that owner and routes
preparation scratch onto the mount; its tiny native detach fixture is not a
bound epoch rehearsal or pressure-mutation pass.
Next: remaining phase/epoch and whole-work wiring, T42.2m launcher/custody
closure, T42.2n exact-tree acceptance and
T42.2o seal/exact-main freeze. That checkpoint record started no further run;
the later completion request above authorizes the now-running mounted rehearsal,
not ceremony execution.

**T42.2 update, 2026-09-08:** the c5b91897 rehearsal passed through return A
and stopped at stale RECOVERED R11 after a complete HIT. First-failure
instrumentation is approved, with no limit or coordination-policy change.
A focused real-runner/selected-SDK diagnostic establishes a successful-handler
heartbeat-cancellation hazard under a supplied scheduling gate, not the
original rehearsal's cause. Its correction, reviewed diagnostic gates and a
fresh immutable candidate precede any decision on another native run.
Checkpoint restart, complete whole-work evidence, seal and freeze remain open.

Ben subsequently approved repairing the reproduced heartbeat cleanup hazard.
Ordinary job/generation completion and unused terminal-heartbeat cleanup now
stop new beats and join the admitted call before cancellation, without extending
its deadline or detaching external shutdown. Component gates and independent
source review passed; the gate record and fresh immutable candidate precede
any native-run decision. No new rehearsal or original-trigger attribution follows.

T31.1 completed on 2026-08-04. Bounded, source-free, component-specific
pipeline receipts now cover generic durable jobs, candidate planning,
extraction scheduling/outcomes, and fixed extractor counters while remaining
outside evidence, proof, and publication identity. Startup analysis-unit
posture reports selected path counts rather than selected path strings. The
diagnostics add no store read, member reopen, directory scan, hash pass, or
child solely for logging, and disabled recovery/repair paths retain no
diagnostic manifest clone. Its first decision-bearing use was T32.2's
whole-monorepo baseline.

T32.1 completed on 2026-08-04. It freezes the microservice program contract and
validation matrix across the source of truth without adding multi-service
runtime behavior or a scale claim. T32.2's authorized whole-monorepo baseline
completed on 2026-08-04. The source-free receipt at
`spike/t322/results.json` records one completed private authorized run; it
establishes no SLO and selects no topology. T32.3's neutral service-authority
and correctness corpus completed on 2026-08-04 with five deterministic Git
revisions, independent membership/search/relationship/currentness oracles, and
complete 1,000/5,000-service load profiles. It selects neither a production
catalog schema nor a topology or target SLO. T32.4's source-free topology and
cost spike completed on 2026-08-04: direct shared whole-repository shards are
the initial v2 topology, service membership is compiled inside the exact
revision-bound zoekt query, and bounded cohorts/P6 remain trigger-gated.
T32.5 completed on 2026-08-04 with a conditional implementation GO: it freezes
the v2 identities, explicit authority precedence, membership roles,
independent current/stale behavior, side-by-side migration, conservative
initial admission caps, and named deferrals without authorizing runtime
registration or release. T33.1's strict canonical service-catalog contract
and T33.2's exact ingestion, census binding, immutable publication,
backup/restore, and v1 migration completed on 2026-08-04. T33.3's independent
desired/active/status/incarnation/tombstone state and bounded repository
summary, T33.4's authorization-first paged HTTP/MCP inventory and exact
detail, and T33.5's accessible service directory and neutral epic demo
completed on 2026-08-05, closing Epic 33. T34.1's immutable repository
source/search generation, T34.2's exact service-query compiler, T34.3's
fail-closed publication migration, activation, and recovery, and T34.4's
shared All code/service product and neutral demo completed on 2026-08-05,
closing Epic 34. T35.1's generation-scoped chunk scheduler, T35.2's pin-aware
lifecycle decision, T35.3's bounded sweep/capacity control, and T35.4's
lifecycle recovery/operator demo completed on 2026-08-05, closing Epic 35.
T36.1's bounded immutable Git reader and source-partition contract completed
on 2026-08-05. T36.2's Go source-observation contract, T36.3's
content-addressed observation publication, and T36.4's authorized progress
and neutral multi-pack demo completed on 2026-08-05, closing Epic 36. T37.1's
namespace-sharded declaration/resolver catalog, T37.2's RPC caller postings,
T37.3's Kafka topic postings, and T37.4's service projections and atomic
relationship roots completed on 2026-08-05. T37.5's exact readers,
comparison, proof/Workbench integration, and neutral demo completed on
2026-08-06, closing Epic 37. T38.1's exact selected-service overview,
T38.2's cross-service explorer, T38.3's service-aware Impact/Workbench
composition, T38.4's strict MCP parity, and T38.5's neutral product closure
completed on 2026-08-06, closing Epic 38. T39.1's neutral correctness,
scale-admission, and recovery gate completed on 2026-08-06. T39.2's authorized
target run stopped on one terminal incremental pipeline failure and completed
its teardown on 2026-08-06. T39.3's independent security/lifecycle gate
completed on 2026-08-06. T39.4 stopped before unsealing because the
evidence/workflow protocols remain unsealed design drafts. T39.5 retained the
no-release decision and closed Epic 39 on 2026-08-06. T39.R1 then closed the
conditional mirror-lock contention prerequisite without authorizing a rerun:
caller execution now receives its unchanged five-minute budget only after the
shared repository lock is acquired.

One later unfrozen private diagnostic was reduced to the source-free retained
[large-monorepo report](../spike/large-monorepo-20260806/REPORT.md). It shows
that direct search can commit beyond 1.6 million regular-file physical owners
while derived observation/extraction work can still fail to converge. It
supplies an engineering direction, not a supported-scale, target-SLO,
accuracy, topology, or release result. On 2026-08-06 Epics 40–42 became the
explicit next program:
T40.1 closed refusal attribution and froze the two-million-owner neutral
envelope on 2026-08-06; T40.2 then detached derived planning from committed
search authority, T40.3 added the bounded source-partition super-root, T40.4
added the non-authoritative hierarchical observation inventory, and T40.5
installed immutable search-generation replacement/lifecycle ownership, and
T40.6 installed restart-safe joint v2 observation authority plus bounded
lifecycle/archive recovery, and T40.7 installed constant-cost evidence-stage
accounting, T40.8 installed sparse candidate/partition controls, and T40.9
closed bounded nonproduct partition results and atomic domain roots on
2026-08-07, T40.10 installed partitioned extraction and atomic domain
authority, T40.11 migrated downstream generations plus their recovery,
archive, rollback, pin, and lifecycle ownership, and T40.12 replayed authorized
product consumers across retained v1 and current v2 roots. Neutral-47 later
passed T40.13's frozen mechanics gate and the 2026-08-30 disposition closed
Epic 40. T41.10 is integrated at main
`d92b6673db6d4b582c2223536fe52358629ae60e`, closing Epic 41 after proving its
8,000 accepted-service floor and 10,000 accepted-service target. T42.1 is
integrated through closure `ea9dd555e5b19a752255fb099ae43721b4df971f`, with
exact implementation
`8ca0d92410e3763b5c6c6664b26dc44ef2773edf`; canonical source-free
`spike/t421/plan.json` is 199,561 bytes at
`sha256:96ba209147858c8f38b922fcaf8766dc6d796051d2e8b0999960ed2e114faf34`.
T42.2 runner implementation is authorized, but the pre-implementation audit
found frozen authority/work-contract conflicts. T42.1r1 correction is approved
with local checkpoint integration explicitly requested despite known-red
complete-constructor acceptance. T42.1r2/r3 are integrated; the separate T42.1r4
namespace/terminal-recovery prerequisite is implemented and component-tested.
T42.1r5's fixture-only follow-up above local checkpoint `1ba00f7d` now passes
complete constructor acceptance, all 62 top-level normal tests, and targeted
race gates. T42.1r6 has closed F/Q native accounting, corrected physical R to
the production current/prior lifecycle with one exact
`41/0/4,063,208/0` serial report under a ten-minute, two-session exact-reader
admission, and bound logical activation residue/recovery to two exact
`0/10/0/0` snapshots with unchanged-search and exact scheduler-row fences; the
real controller call site observes the target only after commit and suppresses
its zero-row replay. Epoch-two report admission is now 5,765.
The V2 stop path requires one same-attempt stale-priority requeue while V1
retains zero; final activation authority accepts clean or exact recovered
attempt-0 success. Return-A relationship marker recovery is now bound to two
filesystem-only five-control snapshots around the exact installed-target and
durably recovered boundaries, for aggregate `C/S/M/W=10/0/0/0`; it performs no
selector read because startup recovery completes while the selected runtime is
still logical B. V2 distinguishes the stable runtime target, claimed schedule
row, and marker-owned output generation/root, and binds the hit to the mixed
return-A-input/logical-B-caller-and-relationship authority. Epoch-three report
admission is now 11,528, while V1 remains exact.
The stale-lease R slice now binds one pre-reap and one post-completion snapshot
of the exact prepared schedule/result mapping. Each reads the binding, target
generation, domain plan, and canonical result plus two independently confirmed
schedule/chunk store pairs, for aggregate `C/S/M/W=8/8/0/0`. The hit requires
the active schedule's stale priority-0 attempt-0 row still running and leased;
recovery requires a settled all-success schedule and that same row priority 2,
done and unleased with stale-reap provenance. The distinct recovery-schedule
generation remains bound to the immutable target generation and predecessor
schedule, while return-A authority remains unchanged. Epoch-three report
admission is now 11,530. Ordinary scheduling/reaping adds only inactive nil
branches; exact mode alone extends the stale window and runs bounded observers
without a global hook, schema, or goroutine.
The prepared-checkpoint hard-restart R slice now binds one old-epoch-three hit
and one new-epoch-four recovered snapshot to the same immutable preparation.
Each reads seven bounded controls and twice confirms the current schedule and
exact chunk, for aggregate `C/S/M/W=14/8/0/0`. The hit requires the attempt-0
priority-0 row running and leased over a durable canonical result while its
completion bit is clear and root/current are absent; recovery requires the same
chunk priority 2, done and unleased with no retry successor, byte-identical
result, restored completion/root/current, a distinct private lease-token
fingerprint from the recovered callback versus the killed-token fingerprint
privately carried by the reaper Hit, and a distinct process identity. The final
row token is clear; its identity is derived from the recovery schedule, the
generation-global partition offset, and attempt 0. Neither raw token nor the
reaper events become R evidence. The reader uses the existing context-bounded
per-plan assembly-lock acquisition and releases it before its confirming store
reads.
Protected return-A authority is unchanged. Epoch-three requests advance to 11,531 with transition
`calls/C/S=5/25/12`; epoch four advances to 6,255 and `1/7/4`. The requeue is
synchronization only. Ordinary work adds one inactive nil branch; V1 remains
exact. `p2C7S4` compactly records the report shape, while `meta=0` only shortens
the zero-cost metadata label for the unchanged plan-byte cap.
The prospective V2 work envelope now also corrects the stale T40 lifecycle
inventory: it requires all sixteen production owners, including the already
registered catalog-v3 and relationship-v3 owners, while retained V1 remains
byte-exact at fourteen. The shared lifecycle receipt validator rejects either
missing row, and the corrected plan remains under its unchanged byte ceiling
through an equivalent compact R-policy grammar. This is contract-only; it adds
no lifecycle turn, runtime read, or collector.

The next prospective V2 slice closes only the pressure-80 R reader. An
exact-only one-shot collector consumes the existing serial `lifecycle.Run`
owner and capacity callbacks after a phase-local fence. It retains cumulative
scalar work for at most 4,096 turns plus the final sixteen source-free rows,
and accepts only a complete sorted cycle with every row `state=ok` and drained,
the fifteen non-job owners exact, `durable-jobs` lower-bound with backlog false,
and every paired capacity exact-normal, including the final sample after the
latest owner. Ownerless or malformed callback streams fail closed. It uses no
`StatusMonitor`, second scanner, persistent state, or source. After a later
controller removes ballast, the pressure reader makes one direct existing
`Gate.Check(ctx, 0)` capacity metadata probe and requires exact collect at 80%;
it runs no second lifecycle turn. Serial callback order authorizes
nondecreasing V2 Unix-millisecond evidence; V1 remains strict and no timestamp
is invented.

The two R reports are each exactly `C/S/M/W=0/0/0/0`. Epoch-four calls advance
`1→3`, epoch-four requests `6,255→6,257`, overall requests
`43,770→43,772`, and `;80=2xC0S0M0W0` leaves the plan at 262,115 of
262,144 bytes. Ordinary mode is unchanged. Only later exact mode constructs
the collector: one mutex, one capacity-one result channel, and no I/O, cache,
child, schema, persistent, source, or other ordinary work. This is not server
wiring. The later controller/runner must fail when lifecycle is disabled, arm
and wake the existing potentially hour-idle runner, and own the ballast and
authority fences, event ordinals, and report path. Deletion and
prepared-residue proof remain open.

The following V2 R slice binds pressure 90 to one zero-native-read report. It
reuses the successful pressure-80 collector and the same production `Gate`,
then makes exactly one direct `Gate.Check(ctx, 0)` after the post-ballast fence.
Only the typed `ErrPressureRefusal` with exact 90% refuse capacity is success;
the positive total must match pressure 80 while used bytes increase and
available bytes decrease. It performs no lifecycle/status read or extra turn,
and cancellation, a different gate, malformed capacity, an untyped error, or
a repeated attempt fails closed. Same-gate identity does not prove this was the
first 90% latch probe.

Its exact `C/S/M/W=0/0/0/0` report advances epoch-four calls `3→4`,
epoch-four requests `6,257→6,258`, and overall requests `43,772→43,773`.
The token `;90=1xC0S0M0W0` leaves the plan at 262,129 of 262,144 bytes.
V1 stays byte-exact; ordinary mode is unchanged. Current controller wiring,
runner parking between pressure 80 and 90, ballast/authority/event/report
ownership, prevention of any intervening `Gate.Check`, and report-failure
latching remain open. This is no phase pass, freeze, execution, release, scale
result, or SLO.

Pressure, archive/restore, and lifecycle R, cumulative phase sums,
final ordinal, replacement freeze, and runner remain open. Overall correction
acceptance and freeze remain open. No T42.2 execution, private rerun, release,
scale pass, or SLO claim is authorized; T42.2 remains next only after the
remaining T42.1 gates close.

The next prospective V2 slice closes only pressure-75 R with three
zero-native-read reports in one exclusive pressure-80→90→75 corridor on the
same production `Gate`: typed refusal at exact 75%, one fresh sixteen-owner
cycle after a pre-start and then per-owner same-total normal sample at most 74%
following remaining ballast removal, and final exact-normal capacity at
most 74%. The cycle keeps fifteen exact/drained owners and permits the truthful
lower-bound `durable-jobs` row to retain backlog; this is receipt-compatible and
does not prove the production runner reached hourly idle. Cancellation, a
missing predecessor, a different gate, raw/untyped errors, malformed or
noncontiguous capacity, callback-order failure, and repeated reads fail closed.
V1 stays byte-exact and keeps pressure-75 R absent.

The reports are each `C/S/M/W=0/0/0/0`, while the existing pressure-75
`L=1..241` remains separate. Epoch-four calls advance `4→7`, requests
`6,258→6,261`, and overall requests `43,773→43,776`. The token
`;75=3xC0S0M0W0` leaves the plan at 262,143 of 262,144 bytes; the next R slice
needs separately justified compaction. Exact mode reuses the existing collector,
callbacks, and gate for two direct capacity probes and one bounded fresh cycle.
Ordinary query/request, sync, startup/restart, retry/no-op, publication,
lifecycle cadence, locks, cache, schema/store, source/corpus/shard reads,
hashing, disk, children, and persistent memory are unchanged because current
controller/server wiring is absent. That wiring must own the exclusive corridor,
runner wake, ballast/authority/event/deletion/residue fences, and report-failure
latch. Archive and lifecycle R, cross-phase sums, final ordinal, replacement
freeze, and execution remain open. No phase pass, merge, freeze, execution,
release, scale result, or SLO is established or authorized.

The final transition-local V2 R slice adds exactly one strict archive-manifest
report and one fresh lifecycle callback-cycle report. Archive reads and projects
only the at-most-1-MiB validated manifest and performs one bounded canonical
re-encode/hash of its decoded value (`C/S/M/W=1/0/0/0`), without reading artifact
bytes. Lifecycle consumes one new
sorted sixteen-owner callback cycle (`C/S/M/W=0/0/0/0`); fifteen owners are
exact/drained and the lower-bound `durable-jobs` row may retain backlog, which
proves no production hourly-idle state. V1 keeps both subtotals nil. Every V2
transition result is now accounted, while product queries remain Q-only.

The exact token `;80/90/75/lc=2/1/3/1xC0S0M0W0;ar=1xC1S0M0W0` positionally
maps `80,90,75,lifecycle_collection` to `2,1,3,1` and `ar` to
`archive_restore`, preserving all prior pressure semantics. Epoch-five
transition calls become 2, control reads 1, requests `8,689→8,691`, and total
requests `43,776→43,778`. The plan exactly fills its 262,144-byte cap. Ordinary
mode and its query/request, sync, startup/restart, retry/no-op, publication,
lifecycle cadence, locks, cache, schema/store, source/corpus/shard reads,
hashing, disk, children, and persistent memory remain unchanged. Controller
binding, archive custody, destroy/empty-target proof, exclusive phase ownership,
report-failure latching, phase passes, cross-phase sums, final ordinal,
replacement freeze, and execution remain open. No merge, freeze, execution,
release, scale result, or SLO is established or authorized.

The subsequent V2 slice replaces the inherited read proxies with complete
checked scoped maxima in the existing work envelope. Per phase, K sums X, T,
F, L, R, Q, and recovery-preparation C+S; M sums the matching F, R, Q, and cold-
preparation member ceilings. H/L add no native reads. The resulting maxima range
from `K/M=19146/589656064` on a one-shot warm/pressure/lifecycle phase through
`448682/942952704` on process restart; product queries admit two F passes plus
Q at `38467/1628855928`. Preflight and teardown remain zero. The exact fifteen-
row table is pinned in code, inherited minima and every non-read safety ceiling
remain unchanged, and all arithmetic refuses overflow.

Equivalent `R:p/l`, checked plan-sum Q-M, and explicit phase-formula policy
tokens save four net bytes, leaving the canonical plan at 262,140 of 262,144.
This is static scoped admission, not total pipeline I/O, measured cost, runtime
meter wiring, or a phase pass. It adds only bounded offline construction work;
ordinary requests, sync, startup/restart, retry/no-op, publication, lifecycle,
locks, caches, stores, disk, children, and persistent memory are unchanged.
Runtime phase/report ownership, failure latching, the final ordinal, replacement
freeze, execution, release, and scale/SLO claims remain open and unauthorized.

The audited final-ordinal slice now gives every live serve process/server epoch
the same accepted exact-read request ceiling, 11,531. The five modeled epoch
maxima are `11,530/5,765/11,531/6,261/8,691`; API and MCP share one sequence
starting at 1, so 11,531 is accepted and 11,532 is refused. A fresh admitted
process resets to 1. The 43,778 ceremony total is the checked cross-epoch sum,
not the live-process cap. The existing 20-byte input guard remains bounded
decimal parsing only. This changes no canonical plan bytes or digest—the plan
stays 262,140 of 262,144 bytes—and ordinary mode remains unchanged. The future
controller must still reset only at the five admitted launches, reject unmodeled restarts,
bind gap-free reports to phase meters, and route/reserve R ordinals. Freeze,
execution, merge, release, scale, and SLO claims remain open and unauthorized.

T42.1r1 validation is closed on exact source
`a2831a172c05fa8ff4852d780dd594509b601173`. Its first aggregate invocation
mistakenly retained a 30-minute allowance and timed out at 1,800.546 seconds in
`TestPlanRejectsNoncanonicalSourceBearingAndMutatedInputs/ceiling` during the
expected frozen-tree hash, with no prior assertion failure and no surviving
process. It remains a timeout, not a pass. The repository-documented
`go test -timeout 60m ./spike/t421 -count=1` then passed all 91 top-level tests
in 1,802.076 seconds. The exact three-test tail passed in 19.904 seconds, and
the exact focused command and affected spike race selectors passed in 4.029
and 584.284 seconds. The later success supersedes only the inadequate allowance.

V1 remains 199,561 bytes at
`sha256:96ba209147858c8f38b922fcaf8766dc6d796051d2e8b0999960ed2e114faf34`.
Two separate-process, unsealed in-memory V2 builds were each 262,140 bytes at
`sha256:23a9daa56be7c7fd870bd729a8c099c0cedcd54ae9963032a07a809b53dbf944`
and passed strict byte-identical round trips. No author, seal, or canonical
artifact was produced. Compilation, vet, pinned lint with zero issues, module
verification, glossary, five explicit shell syntax checks, gofmt-diff, and
whitespace pass. Docs-check reaches only the known UI-owned missing
`ui/receipts/fixtures/service-boundary.png`; cleanup found no Go, test,
SurrealDB, Phebs, or Zoekt process and no port-65499 listener. Independent
review reports critical/high/medium/low `0/0/0/1` for the cost sentence only;
the docs-only correction re-review reports `0/0/0/0`. This validation-only
record changes no runtime or retained artifact. Authoring, sealing, and merge remain open and
each requires Ben's separate explicit request; freeze, execution, release,
scale, and SLO claims remain unauthorized.

On 2026-09-04 Ben authorized V2 authoring/sealing and local integration of the
reviewed stack. The create-only author succeeded from clean source
`1b4456fe791b9e10816989f20fd1cdbcdb96c34c`: `spike/t421/plan-v2.json` is
262,140 bytes at
`sha256:2275b8cadca8f4e76a46db6d943380d1533a41da70a71c7009850e2c0229b422`.
Exact source/supersession bindings, strict round trip, independent second build,
and unchanged V1 identity/round trip pass. Only `source_commit` differs from the
validated preview, preserving its source-identical gates. These facts supersede
the historical author/seal/local-merge holds above; Ben authorized local
fast-forward integration of the sealed artifact and reviewed stack. Independent
artifact/provenance review reports zero findings. T42.2 runner implementation
follows integration; the host/tool execution freeze follows implementation and review, with ceremony
execution still separately unauthorized. This artifact/docs record adds no
runtime cost or scale/SLO claim.

T42.2n's 2026-09-13 completion work connects observed receipt assembly and
signed launcher delivery, including honest stopped cleanup and independent
outer signature/semantic validation. Required native archive and population
observations replace the previously missing evidence. Focused gates and
independent corrections are recorded in BACKLOG; complete exact-tree and real
healthy/custody-failure launcher readiness remain open before T42.2o freeze.
The exact `1539d96f` native rehearsal then stopped at phase seven's 1,000-store-
transaction ceiling after successful selected stale-lease recovery; tail
readiness and clean teardown failed. The current correction removes redundant
current-publication queue work and preserves signal handling through final
accounting cleanup. Retained custody, a new exact-source native pass and full
signed launcher acceptance remain separate outstanding gates; bounds are unchanged.


T42.2 implementation resumed from integrated V2 `9ac960c9` with T42.2a's
fail-closed generation-chunk telemetry on `codex/t42.2a-exact-chunk-reports`.
The observation/catalog, relationship, and partitioned-extraction schedulers
use the existing synchronous report sink and cancellation latch only in T42
exact-read mode. Ordinary and historical T40 reporting remain advisory. Exact
implementation `57198444b3df4dcdf22a51c576952e1064073601` passed full affected
normal/race, compilation, module, scoped vet/pinned lint, glossary and whitespace
gates and zero-finding independent review; docs-check retains only the known
UI-owned missing fixture. The slice is not merged and supplies neither the
private admission/controller/launcher nor a ceremony receipt. T42.2 execution and
T42.3 posture/product review are still required before Epic 42 can close.

T42.2b stacks the real checkout-observation prerequisite on T42.2a. It checks
explicit commit/tree lineage, bounded index inventories and raw file bytes,
including refusal of ignored build inputs. It produces no freeze binding or
tool provenance; exact-reference executable builds and the remaining
profile/controller/launcher work are still required. Both implementation
layers remain unmerged; neither sealed plan is changed or executed.

T42.2c follows with isolated exact-reference builds for the four implemented
Go tools. Binary bytes must match their actual rebuild, with independently
verified module checksums and repeated source/SDK/image checks. It does not
fabricate the absent author/executor commands or issue full tool/profile
admission. All three implementation layers remain unmerged; freeze, execution
and Epic 42 closure are still ahead.

T42.2d adds explicit external image observations for all six V2 roles,
including its added shell. Native header checks, bounded closed version
probes and repeated hashes reuse existing admission primitives; fixed system
image-only roles are not launched. This fourth layer remains unmerged and
issues no full binding. Protected tool/helper dispatch, host/profile admission,
real author/executor/controller, native controls, launcher and rehearsal still
precede freeze. Neither sealed plan changes.

The subsequent full-runner request stopped at V2's exact descendant-image
accounting requirement: existing Darwin snapshots/kqueue cannot establish the
complete event count. Ben must route a separately admitted event observer or
prospective contract design/review. Unfinished wiring was removed; T42.2a–d
and both seals remain intact. Native `-layout NONE` APFS geometry was measured
at exactly 96 GiB, but no full admission, freeze or ceremony passed.

Ben then selected T42.1r7's prospective V3 design/review in `PLAN.md`:
controlled-dispatch admissions are exact, native process/RSS observations
are sampled observations rather than simultaneous peak bounds, and complete
native history remains unestablished.
Scoped custody/detach/removal evidence replaces any global descendant-zero
claim. V1/V2 remain exact; V3-only compact encoding keeps existing byte caps.
This is a draft, not runtime or artifact authoring. Budget derivation, versioned
implementation, complete admission/runner readiness and independent review
remain before separate author/seal, integration, exact-main preflight,
host/tool freeze and execution. No release or scale posture changes.

The 2026-09-05 continuation implements V3's unsealed constructor, accounting
and scoped receipt validators, direct-attempt budget derivation, bounded native
observation gauge and local dispatch primitive. It does not wire production
launches or issue private admission. Actual flow-derived transport/stage bounds,
bootstrap, protected dispatch, complete author/executor/launcher and readiness
remain next; V1/V2 seals and all release/scale caveats are unchanged.
Exact source `2ac77b9d80ea57667c9553cd796710fe9762c769` passed independent
zero-finding review, the full V3 constructor/receipt fixture and affected
normal/race/static gates. Its process/signature/package bindings remain modeled;
full launcher readiness is still open. Docs-check retains the presentation-owned
missing-image failure, without a waiver. The stack remains unmerged.

T42.2f supplies remote accounting coordination through a second bounded
inherited socket while preserving DA01 admission bytes. Pause/checkpoint/resume
does not establish worker or authority quiet. Real immutable tool/input custody
and authenticated production bootstrap remain required before wiring launch
sites; no raw caller-asserted client is enabled. This is not full runner readiness,
author/seal, integration, freeze or execution.
Exact source `676031a9749c7b484e3ba0bac64c9a606a654218` passed independent
zero-finding source/documentation/cost review, affected
normal/race/static gates and retained-byte checks. The existing presentation
missing-image docs-check failure remains; no merge or freeze is established.

T42.2g adds protected private direct-image/fixed-input copies, hashing only
after closing writers and applying native file/directory protection. This is
not full tool/helper/profile admission or production bootstrap. Descriptor
release leaves protected custody intact for the later detach-before-removal
sequence; full launcher readiness and freeze remain open.
Exact source `6e24436e67d01ecde217f1cd38f43bf4eef2e3a6` passed independent
zero-finding review and focused native normal/race, retained V3/inventory and
affected static gates. The existing presentation missing-image docs-check
failure remains; `main`, V1/V2 bytes and the unsealed V3 posture are unchanged.

T42.2h connects the real tool verifiers to protected private direct images,
returning role-bound custody rather than accepting caller-authored identities.
Failed verification retains closed cleanup custody. Copied external observation
is limited to SurrealDB after real Go/Git relocation refusals. Git helpers, Go SDK,
fixed-system roles, full checkout/profile admission, production bootstrap and
launcher readiness remain separate; no merge, seal or freeze is established.
Exact source `3fd88e8225c59be3d6bd102718cf024a6ea6207d` passed independent
zero-finding review, real-reference/Surreal custody normal/race and affected
static/V3 gates. Ben's merge/push request remains held at the inherited
presentation missing-image docs-check failure; local/remote main are unchanged.

The subsequent Ben-authorized fixture handoff supersedes that integration
hold: exact repair `004148eaaac617b972a95bbbe10f277f21dc82b0` has zero review
findings, unchanged sanitized preview HTML, passing pinned-Node focused UI,
documentation/glossary and extra affected race/static gates. The reviewed
partial stack is cleared for the requested fast-forward merge/push; the owning
backlog records results. Full protected admission, production bootstrap,
launcher/author/executor readiness, V3 seal and host freeze remain next, not
passed. Local gates make no hosted-CI, ceremony, release or scale claim.

On 2026-09-05 Ben delegated autonomous orchestration through the next exact
freeze. T42.2i–o now order protected Git and Go build inputs, authenticated
production dispatch with a real small launch/stop rehearsal, real author and
executor, signed scoped-custody launcher, exact-tree acceptance, then V3
author/seal and exact-main host/tool freeze. The owning PLAN and BACKLOG retain
the evidence gates; reviewed integration/push is authorized within this task.
None of those pending gates is passed by this delegation, and ceremony
execution, admission-bound changes, unrelated presentation work, release and
scale claims remain excluded.

The delegated source audits subsequently found a whole-work accounting hold:
full changed service-state transactions submit 513/514 explicit records despite the
frozen 512 maximum, and ordinary native restore can import 1,000-record batches
without exposing the required attempted-transaction prefix. Two independent
reviews found no existing admitted mechanism to close the native import gap;
changing export batch size alone is insufficient. PLAN records the source
counterexample and required restore/instrumentation decision. Reviewed partial
author/control/input work and bounded rehearsal passes remain valid only in
their stated scopes. Full executor/launcher acceptance, V3 seal and freeze are
not ready; no new archive format, engine/tool, weakened metric or higher bound
has been selected to bypass this dependency.

A fresh scope review distinguishes that acceptance dependency from authority:
Ben's autonomous delegation already covers independently reviewed correctness
prerequisites in the owned scale paths. The isolated service-state transaction
headroom correction and a same-format restore feasibility review therefore
continue. The frozen units, ceilings, archive compatibility and member-nine
failure target remain unchanged; neither prerequisite is yet a freeze pass.
The follow-up source audit additionally establishes a logical-B floor of 246
state/scheduler write transactions against its frozen 170 maximum, before
other writers. That separate work-count dependency also requires an actual
production correctness/performance solution; the row-headroom fix cannot
close it and the ceiling remains unchanged.
The headroom correction is now committed and independently reviewed at
`99ab9547710c0f19fb6c4dc7b92e4876c1b0e53f`; its clean detached full-store gate
passed in 1,213.721 seconds. Focused native race and real-hook gates remain open.
The next native-schema batching prerequisite preserves the existing schema
repair and migration order while reducing separate startup write transactions.
Even a prospective no-removal optimization would otherwise leave at least
195 writes against 170. Neither prerequisite establishes complete phase fit.
Exact schema-batch commit `e8dd1d789855509307ffbd5967a7e36be6247a79`
passed isolated native atomicity/self-healing and pure race gates. The next
no-removal slice keeps admitted running/repair layouts and uses actual live-key
proofs at new-plan creation and final commit; implementation/review gates are
pending, with retained-tombstone scan costs explicit. Full accounting, native
restore replay and the complete parent ceremony readiness remain open.

On the same day the [design charter](./DESIGN_CHARTER.md) became the
presentation authority, and Epic 43 ran as its parallel presentation-only
track: twelve charter-gated tickets from audit ledger and semantic tokens
through authority drawers, contract-exact caveats, citation objects, scope
continuity, keyboard navigation, operator cards, and ten-thousand-row
density, closing with a motion pass. It completed on 2026-08-08 — closure
record `spike/t431/CLOSURE.md`, re-critique 37/40 against the 23/40
baseline, zero open blockers, and all T43R.1–5 residue completed after T43R.1
and T43R.2 completed on 2026-08-30 and T43R.3–5 completed on 2026-08-31.
T43R.5 closes under an explicit retained-receipt exception, not a passing
comparison. It
changed no scale-plane runtime or product authority and made no scale or
release claim; T41.2–T41.8 are integrated. T41.8a's catalog-absence and
exhausted-result recovery, T41.9, and T41.10 are integrated, closing Epic 41.
T42.1 is integrated; T42.1r1 V2 is sealed and local integration is authorized.
T42.2 runner implementation resumes after that integration. Source/test
validation is complete; the later host/tool execution freeze and ceremony
execution remain separately unauthorized and unexecuted.

Epic 44 is now active in the presentation track. T44.1 completed on
2026-08-31 at exact implementation commit `287072e` under an explicit
canonical retained-receipt exception, not a passing comparison or baseline
refresh. Its source-highlighting changes do not alter scale-plane runtime or
product authority. T44.2 is next.

T44.2's 2026-08-31 closure audit hardens palette-transition identity, expands
the AA matrix to all five shipped code surfaces, pins the receipt harness to
the default palette and matching lazy-ready specimen, and adds same-mounted
consumer coverage. The complete 753-test UI suite, lint, typecheck/build, and
desktop/390px browser checks pass; the branch adds 114 raw/62 individually
gzipped JavaScript bytes with no dependency or chunk. The retained manifest
remains 32 authenticated routes/130 PNGs with no baseline changes. Its
targeted eight-comparison Settings run stopped during authentication because
the stored session was stale and receipt credentials were absent, so no PNG
comparison ran. T44.2 remains the next presentation ticket pending a clean
retained comparison or a separately explicit exception; neither a baseline
refresh nor completion is claimed.

A later authenticated T44.2 retry against the current branch UI reached all
eight Settings comparisons after receipt setup was corrected to validate the
saved Secure loopback session through Chromium. All four 390px theme/density
variants pass. The four desktop variants differ by 1,200 pixels in light mode
and 1,242 in dark mode, confined to the noncanonical operator identity and two
retained pre-T43R.1 label bands. The Code Navigation region has zero differing
pixels, and the visible palette specimen is pixel-identical to the retained
specimen and already highlighted in every variant. No baseline changed. This
supersedes the authentication blocker only; T44.2 remains open pending a clean
retained comparison or a separately explicit exception.

T44.3 is implementation-complete on a branch stacked above that open T44.2
lineage. It closes the deferred Markdown receipt through an isolated
page-scoped fixture (33 routes/134 PNGs), moves bounded parsing to a one-shot
Worker, binds preview state to exact source identity, and closes Mermaid's
pre-render resource and failed-layout-host boundaries. The complete 774-test
UI suite, lint/build, four new retained comparisons, and desktop/390px browser
checks pass. This does not complete T44.2 or authorize merge/integration;
T44.5 remains the next unimplemented Epic 44 UI ticket after dependency-order
routing.

T44.5 current-main follow-up (2026-10-17, Mac): T44.2/T44.3's implementation is
integrated, and T57R.2's complete fresh-data pinned-renderer matrix now passes
135/135. Header instance icons proceed from that current main, preserving the
five supported code links after T46.1 retired two former surfaces. Audit and
Analytics remain administrator-only; Settings remains signed-in navigation.
The narrow two-row header preserves 44px controls and matching sticky/anchor
offsets. Its independent review and full reviewed receipt refresh remain the
owning T44.5 closure gates; this note claims no new integration or release.

T44.5 implementation closure (2026-10-17, Mac): the ticket branch now passes
both canonical 135/135 matrices over separate fresh data directories, the
reviewed 121-PNG refresh, native 33-case QA and four Tab-order journeys. Header
and capture offsets account for the narrow two-row layout; existing masks,
zero retries and 0.1% tolerance remain unchanged. Full UI CI passes 766 tests;
retained diagnostics and the bounded evidence are in
[the T44.5 receipt](../ui/receipts/t445.json). The branch is ready for review;
integration still requires Ben's request and no validation label is advanced.

T44.5 integration review (2026-10-17): the tablet repository sidebars now use
the shared narrow-header offset and viewport budget. All eight breakpoint
scroll cases and four mobile layout checks pass, with 766 unit tests and the
UI/build/docs gates green. Original canonical evidence remains source-bound;
no PNG is re-authored. Ben requested PR #80 integration. The next Mac receipt
follow-up is cross-checkout portability: pin catalog input paths and verify
from two roots, independently of the pending Caller Map/Atlas labels.

T44.2 Appearance closure (2026-10-18, Mac): eight complete native Appearance
frames now cover both widths/themes/densities; author 10/10 and fresh 8/8 pass
with every pair byte-identical. Scoped accessibility, real keyboard choices,
persistence/invalid-value guards, focused contrast/mounted-consumer tests and
independent review pass. The old desktop frame omits Appearance and the narrow
indexing frame clips it; those exact historical pixels remain unchanged. This
separate native receipt lineage closes the owning visibility gap without a new
full Noble matrix or product UI/bundle change. See
[the T44.2 outcome](../spike/t442/appearance-receipts/README.md). Linux #124 and
production signing remain pending; no validation label is advanced.

T44.2a preview recovery (2026-10-18, Mac): the recorded silent-fallback
observation is closed with an announced unavailable state and explicit
full-page reload. Plain source and palette identity remain truthful; stale
rejections cannot replace the current preview. Focused checks/build and native
author 14/14 plus fresh 12/12 pass, with 12 byte-identical screenshot pairs and
24 clean capture-state accessibility audits. The eight healthy frames also
match the prior native lineage exactly. The guide names ordinary reload state
loss. [The bounded outcome](../spike/t442a/README.md) preserves all historical
baselines. This independent Mac follow-up does not advance Linux #124,
validation labels or production signing.

T44.2b key-copy recovery (2026-10-18, Mac): Settings now waits for clipboard
completion before announcing copied, preserves a labeled read-only field on
failure, and keeps feedback bound to the displayed token. Keyboard selection
and a 44px copy action provide a manual recovery path. The preview's reload
reminder is inline. Focused checks/build and eight selected native flows per
author/fresh pass qualify presentation only; production signing and Linux #124
remain pending. See the [bounded outcome](../spike/t442b/README.md).

T43R.1 completed in the presentation track on 2026-08-30. The adopted type-floor
rule keeps interface text at 11px or larger and permits one named 10px token
only for supplementary, non-interactive machine metadata whose essential
meaning is already present at 11px or larger. The ticket audits the complete
current tree rather than inheriting the historical 138-site count, closes raw
sub-floor values through a source contract, and requires 200% zoom plus 390px
verification. The branch audit found 190 non-decorative static declarations
(191 literal branches) plus one dynamic Brand site; 178 static declarations are
now at least 11px, 12 remain on the closed reviewed token ledger, and the Brand
site is clamped. Source, contrast, the complete 606-test UI suite, lint/build,
documentation, and local responsive browser gates pass. The eight committed
Settings receipts were visually reviewed across desktop/390px, both themes,
and both densities. The full 123-case receipt runner passed against a
disposable authenticated neutral cohort, and its non-retained output was
discarded. Ben explicitly waived the final authenticated retained-cohort
comparison because that cohort's operator password was unavailable; this is a
merge exception, not a passing retained receipt. The ticket changes no product
authority or scale-plane behavior.

T43R.2 completed in the presentation track on 2026-08-30 after rebasing its
unique change onto the integrated type-floor branch. It groups the existing
bounded Commit patch into labelled
file regions, binds displayed identity and statistics only from structured
diff metadata, preserves unmatched/truncated material under neutral labels,
and uses per-file content containment without claiming virtualization. The
ticket changes no Git/API authority or scale-plane behavior.

The stacked T43R.2 branch now passes 610 UI tests, lint/build, documentation,
glossary, whitespace, mechanical design review, and source-free responsive
browser review across both themes and densities at 1440px and 390px. Review
findings around hunk-aware `---`/`+++` classification, terminal-newline
sentinels, status accessibility, and fallback coverage are corrected. The
implementation adds 2,823 raw and 700 gzip bytes across the unchanged
160-chunk JavaScript set and no backend work. Its four existing Commit
baselines remain unchanged. After the retained cohort's operator password
proved unavailable during T43R.1 integration, Ben explicitly named T43R.2 as
the next merge; this is a merge exception, not a passing retained Commit
receipt.

T43R.3 completed in the presentation track on 2026-08-31. Exact implementation
commit `789d926` replaces only
the dirty Workbench same-app link's native `window.confirm` with the shared
house `alertdialog`: the safe **Keep editing** action receives initial focus;
Escape, backdrop dismissal, the close affordance, and cancellation return
focus without changing the URL or draft; and only **Discard edits and leave**
follows the captured exact hash. The browser-owned `beforeunload` warning,
same-revision step movement, clean links, and modified/new-tab activation stay
unchanged. This is not a browser Back/Forward or programmatic-navigation
interceptor and creates no request, mutation, authority, or durable state.
Deterministic desktop and 390px open-dialog routes grow the manifest from 30
authenticated routes/122 retained baselines to 32/130.
Independent review found no navigation race and one medium close-lifecycle
issue; the branch now unmounts the open dialog immediately, eliminating Base
UI's 500-ms closed focus-lock tail. Focused tests pass 35/35; the complete
non-receipt-manifest UI set passes 617/617; lint, typecheck/build, whitespace,
and the mechanical detector pass. The main chunk is +33/+26 raw/gzip bytes and
all JavaScript is +16,300/+5,198 bytes with one lazy chunk added. The targeted
receipt update and clean comparison each pass 9/9, all eight retained PNGs were
visually reviewed, and the 130-baseline manifest contract passes. Source-free
1440px/390px browser QA passes both themes and densities with exact focus and
navigation behavior, 11px actions, viewport containment, zero document
overflow, and a clean console. Independent final review reports no finding.
No receipt exception, merge, or integration is claimed by this roadmap entry.

T43R.4 completed in the presentation track on 2026-08-31. Exact implementation
commit `0ec15f0` moves the catalog surfaces' existing error formatter into one
shared helper and applies it to History's initial/load-more failures and
Analytics failures. One leading `Error:` prefix is removed; values through 512
UTF-16 code units remain exact; longer values retain 511 units plus `…`.
History keeps already loaded commits after a later failure and no longer pairs
an initial failure with the false **No commits** state. Analytics renders no
zero/empty usage claim when its request fails. Abort, generation, request-key,
authorization, and stale-response fences remain exact.

The focused contract set passes 48/48 and the complete UI suite passes 626/626;
lint and typecheck/build pass. Source-free forced-failure browser QA at 1440px
and 390px, light/comfortable and dark/dense, confirms exact 512-unit alert text,
`role=alert`, unbroken-token wrapping, viewport containment, zero document
overflow, and a clean console on both pages. The retained manifest stays at 32
authenticated routes/130 baselines; this failure state adds no route or PNG.
The retained runner's unauthenticated pair passed, but its stored authenticated
state was stale and no receipt password was configured, so 128 authenticated
comparisons did not run and no clean retained comparison is claimed. Relative
to the T43R.3 parent, the main chunk changes by +114/+37 raw/gzip bytes and the
unchanged 161-chunk JavaScript set changes by -106/-131. Independent final
review reports critical/high/medium/low 0. No merge or integration is claimed.

T43R.5 completed in the presentation track on 2026-08-31. Separate commits
`c9c7929`, `06409ea`, and `c23d2ab`, explicitly authorized as a boundary
crossing, add the canonical **Service catalog authority** and **Exact static
relationship** glossary terms, their `service-catalog-v2` and
`service-relationships-v1` predicates, exact catalog/Git surface registrations,
citation wording bound to the actual immutable-root reader contract, and
per-surface provenance language that does not invent one shared Git envelope.
Commits `fa1659a` and `0cbb224` deploy one shared contextual-help control on
Service Directory, Relationship Explorer, File, History, Blame, and Commit;
the Git routes reuse **Implementation evidence**, and Commit retains the
control while loading or failed. The complete 628-test UI suite, glossary
verification, lint, typecheck/build, and targeted authenticated 1440px/390px
browser review pass. Final exact-HEAD review reports critical/high/medium/low
0. Relative to exact main, the complete built asset set is +4,408/+2,225
raw/gzip bytes and adds one lazy shared chunk; a closed control performs no
request and installs no global listener or timer. The canonical retained
receipt cohort is unavailable, while the available live cohort cannot supply
equivalent fixture state. The manifest remains 32 authenticated routes/130
baselines. The eight affected existing routes—Service Directory, three
Relationship Explorer states, File, History, Blame, and Commit—therefore leave
32 theme/density PNGs stale. Ben explicitly waived the canonical retained
comparison on 2026-08-31. This is a receipt-gate completion exception, not a
passing comparison or approval to record noncanonical fixture states. No
baseline update, clean retained comparison, merge, or integration is claimed.

T44.1 completed in the presentation track on 2026-08-31. Protobuf now uses the
installed legacy stream mode and Thrift uses the installed clike core with
frozen IDL words; neither adds a dependency. Relationship and exact-caller
citations share one bounded presentation renderer while retaining their
separate authorization, identity, generation, failure, and chrome contracts.
Input is capped before lazy imports at 65,536 UTF-16 units/1,500 lines;
unsupported, oversized, and failed tokenization preserves exact plain bytes.
Exact-caller state is keyed to the full source/capability identity, aborts an
old read on transition, and rejects late superseded responses. Focused and
complete UI tests, lint, typecheck/build, documentation, browser evidence, and
independent review of exact implementation commit `287072e` are green; review
reports critical/high/medium/low 0. The measured production JavaScript delta
is +893/+298 raw/gzip bytes with no dependency or new chunk.

The manifest remains 32 authenticated routes/130 baselines. Eight
relationship-explorer-service comparisons remain unpassed because the
canonical environment-bound cohort is unavailable and the surviving live
instance cannot supply equivalent repository, service, operator, or
relationship-root state. Ben explicitly waived that canonical comparison on
2026-08-31. This is a receipt-gate completion exception, not a passing
comparison, baseline-refresh authorization, or approval of noncanonical
unavailable/not-found states. No additional baseline update, clean retained
comparison, merge, or integration is claimed.

Epic 30 completed its single-node service-scoped analysis boundary on
2026-08-02. T30.1 froze the commit-bound analysis-unit contract and
recorded GO after proving a focused zoekt child and exact shard-set validation
over a neutral generated corpus. T30.2 now supplies strict repository-keyed
analysis-unit configuration, canonical identity, revision-bound committed
state, same-HEAD rebuild reconciliation, and bounded operator status. T30.3
now ships the focused child, exact shard-set publication, trusted-reader
counters, byte-exact valid focused backup/restore, and packaged-binary parity.
Its 2026-07-29 repair binds each query to the exact repository-local validated
generation, caches validation only while the complete repository-local
bound manifest/member identities agree without repeating a shared-directory
scan per focused repository,
keeps zoekt-admissible selected text through 64 MiB searchable while refusing
every content-policy tombstone before publication, isolates validation from
unrelated repositories, bounds JSON fan-out/top-K retention, retires unused
focused mmaps, gates same-HEAD whole-to-focused results, lets precious-state
backup omit invalid rebuildable publications, rejects sparse restore input,
and pins invalid-claim forced reconciliation. Publication content remains
recovery content rather than semantic identity. Configured status says
`focused`; typed input remains `repository-root-unbound` unless configuration
explicitly designates one supporting SCIP artifact. T30.4 now inserts one durable
candidate-planning stage between indexing and extraction: a streamed HEAD
census produces a strict content-addressed repository/unit manifest and
bounded caller leaves, and no extraction run begins without its current
publication. T30.5 now consumes the unit projection for local contract, field,
topic, consumer, attribution, and Workbench implementation evidence; binds a
designated typed index to its real supporting path; and keys attempts, runs,
coverage, and consumers by exact repository, indexed HEAD, unit digest, and
domain. Legacy whole-repository evidence remains readable only in its empty-unit
scope, and same-HEAD unit changes cannot reuse it. T30.6m now explicitly keeps
exact historical commit/unit/domain publications, retention-quarantined
evidence, attempts, failed candidate-transition residue, caller rows, and
incomplete-generation caller artifacts unbounded; sweep backlog also occupies
capacity until maintenance drains it. Durable pins accumulate according to
their mixed owner lifecycles rather than one global policy. Review grounding
expanded that inventory from nine to twelve grouped owners: terminal history
in all eight job
tables, the 24-table Investigation/Workbench graph, and default-retained proof
bundles also accumulate. Proof bundles already expose a positive-duration TTL,
but it defaults disabled and governs only that owner. Inventorying the job and
Investigation groups records incidental current behavior; it does not select
or justify that growth as a future policy. No neutral evidence
justifies a destructive rollback depth, and a generation count would not bind
bytes across pins, leases, and independent owners. T30.6n now bounds
job-history reads to one 257-record physical-ID window and at most 100 returned
rows, gives `RepoStatuses` a prospective exact-or-unavailable latest-job
projection, and fences active-only first-upgrade repair durably without
scanning terminal history or deleting terminal diagnostics. Its keyset pages
use direct record-range continuation seeks and are weakly consistent with
concurrent random-ID inserts rather than a frozen snapshot. T30.6o now adds
the administrator-only `phebs-retention-status-v1` status shell, complete
52-component registry, fair 4,096-report/4,148-scan aggregate allocation, and
unconditional pre-store-open capacity warning. Every endpoint response carries
the warning header, and successful bodies repeat the code. Its zero-inventory
shell fixture is 19,955 bytes and preserves ordered non-combinable byte kinds
plus the proof-bundle-only retention control; live completed responses vary
with observed numeric metrics and remain subject to the 64-KiB gate. T30.6p
now fills 21 core
Surreal components with bounded aggregate table/namespace totals. T30.6q now
adds one aggregate row total for each of the exact 24
Investigation/Workbench tables. Together they populate 45 components under
3,550 report and 3,595 scan identities. T30.6r now completes the remaining
seven derived store/filesystem components through bounded metadata-only
authority reconciliation. Resolver/caller canonical metrics require the
supported rooted nonblocking regular-file opener and remain typed unavailable
where it is absent; physical inventory continues. Independently, supported
operating systems expose both installation data-volume metrics, while platforms
without the capacity primitive retain typed unavailable capacity with a
localized cause. T30.6q uses
one catalog preflight
that returns at most the 24 allowlisted table names and at most 24 direct
bounded record-ID table scans—25 calls, or 53 together
with T30.6p—with no new index, backfill, or startup reconstruction. T30.6r
adds at most nine further store client calls. Its one batched caller fence also
performs at most 312 bounded server-internal point reads—four for each of at
most 78 authorities—plus its marker check. Incremental directory scans are
bounded to 163,840 aggregate entry observations, 4,096 charged stats, 64 MiB of
manifest metadata I/O, 256 simultaneously queued caller directories, and five
simultaneous structural descriptors—at most three
collector-retained handles plus up to two Go/platform directory-iterator
duplicates or rooted traversal internals. Manifest parsing is serial, with at
most 32 MiB of caller raw bytes live beside its bounded decoded
pair structure. At T30.6r completion, all 52 components had collectors; runtime I/O failures
remain explicitly unavailable or lower-bound, never exact zero, with at most
nine localized T30.6r diagnostics and 54 events across the complete surface.
T40.7 and T40.10 later added two components; T46.1 retired the full
Investigation/Workbench owner, separate run-job component, and artifact-pin
namespace, leaving 28 current components. Current allocation
and operator guidance are in [Configuration](./guides/CONFIGURATION.md#historical-publication-retention).
The stat ceiling includes explicit descriptor-rooted `Lstat` checks,
conservative open-time `fstat` charges, and one conservative slot per name-batch
(`Readdirnames`) call for the Windows error-classification `File.Stat` fallback.
The then-78-report/79-scan slots allocated the response envelope rather than promised
universal exactness. The 4,096-stat ceiling covers the regression-gated lean
maximum allocation; recognized residue, nested stages, or the independent
64-MiB metadata limit may still localize a lower-bound or unavailable metric.
Directories are read in 256-name batches. Every returned raw name consumes the
observation budget. Names are otherwise names-only; only recognized names
receive explicit descriptor-rooted `Lstat` checks.
Concurrent authorized requests independently multiply these per-request bounds
because the surface adds no retention-specific cache or concurrency gate. None
of T30.6n–T30.6r adds deletion, retention configuration, or owner lifecycle
mutation. T30.6a now emits one non-authoritative, source-free, 64 KiB-capped
extraction operation report per
repository job. Shared queue, mirror-lock, pointer, and strict-open work is
recorded once at job level; nested domains carry only frozen generic outcomes
and bounded phase/count/byte/limit diagnostics. Report failure cannot affect
publication or retry disposition, and the recorder adds no corpus pass,
candidate/member hash, publication open, or blob read. T30.6b now persists one
latest-only exact-generation outcome per repository/domain with a bounded
source-free receipt and typed published, unavailable, terminal, or retryable
disposition. Published evidence and outcome commit atomically; nonpublished
outcomes preserve prior publication visibility. Exact settled generations
short-circuit across restart, while any scope, candidate, extractor, inventory,
typed-input, dependency, or candidate-control change invalidates them. A
strict same-semantic candidate repair advances its control revision, clears
only the matching terminal control outcome, and enqueues one extraction
successor. Focused missing SCIP is unavailable before staging; legacy
whole-repository behavior is unchanged. T30.6c now fixes one 15-minute
post-lock aggregate deadline, a 14-minute-50-second cumulative mirror bound,
and clipped five-minute serial domain caps. Never-attempted current
generations run before retryables ordered by their durable attempt time;
deferrals preserve settled peers and record retryable outcomes after mirror
release. Scheduling is capped at 16 domains, 64 KiB of identity, 100,000
staged rows per job, and 25,000 per domain, with no concurrency fan-out.
Verifier follow-up fences nonpublication outcomes against migration, committed
publication, and successor-attempt races; keeps transient strict-open failures
from erasing settled rows; makes terminal refusals visibly fail their queue
job; clears restored control-bound refusals with the candidate pointer; and
yields after a durable settle or new attempt when a persisted never-attempted
deferral remains, without consuming the ordinary failure-attempt budget.
Zero-progress and pre-run retries retain the normal cap. The
identity-generation upgrade causes one disclosed
all-enabled-domain re-extraction per indexed repository before steady-state
no-op cost resumes.

The post-T30.5 repair gate closed two reported integration issues:
whole-repository Search/Stream binds an exact committed shard generation across
asynchronous watcher handoff, and focused local candidate consumption no longer
replays repository-member bytes once per stale domain. Whole publications
carry an exact canonical shard receipt; startup validation is lazy, while a
runtime replacement remains on a receipt-bound static reader and every stale
boundary is a loud error rather than a false empty result. Candidate manifest
v4 commits exact in-unit domain projections and path-derived source lanes:
strict open costs
`B_repository + C_caller + ΣP`, each local replay costs `P_d`, and
repository/caller planes remain unchanged. Both issues retain adversarial
tests, full and race gates, detailed pushed fixes, and evidence-backed closure.

The separate large-monorepo review is complete. It did not overturn the
focused-unit architecture and identified the temporary flattened caller
inventory as the next integration boundary; raising global extraction limits
is not the repair. T30.6 remains that caller-overlay umbrella and is split at
each operational-state, scheduler, candidate-lane, catalog, leaf-artifact,
complete-publication, consumer, and retention seam. T30.6a bounded job
receipts, T30.6b durable exact-generation domain outcomes, T30.6c
aggregate-bounded domain scheduling, T30.6d candidate-v4 source-lane
classification, T30.6e focused local-evidence base-lane consumption, and
T30.6f resolver-catalog lifecycle, T30.6g bounded resolver materialization,
T30.6h direct caller-leaf execution artifacts, T30.6i atomic complete
caller-generation publication, T30.6j authorized exact Caller Map reads,
T30.6k exact caller comparison integration, T30.6l exact Workbench Impact
caller integration, T30.6m historical-publication retention decision,
T30.6n bounded job-history reads and startup migration, T30.6o's status shell,
T30.6p core Surreal collectors, T30.6q's Investigation/Workbench collector,
and T30.6r derived collectors are shipped. T30.7 closes the sequence with one
shared scope panel across Search, Contracts, Topics, Caller Map, Impact, and
Workbench; coverage-certificate v3 durable outcome receipts; exact caller
record counts and bounded partition progress; authorization-fenced HTTP/MCP
scope parity; and the neutral ordinary-worker epic demo. Focused search and
local evidence remain `focused-local`, while complete callers remain the
separately labeled `repository-overlay`; this UI/demo closure adds no physical
test-search overlay, automatic unit discovery, production evidence
registration, or new retention behavior.
The post-implementation review closure keeps retained v1/v2 proof bundles
byte-canonical, accepts the worker's legitimate pre-publication receipt
reasons under retryable outcomes, validates the production exact Caller Map
envelope through strict MCP output, and keeps legal null paths, retained
failures, explicit gaps, and zero/empty product states visible. These are
compatibility, transport, and presentation corrections; the request, worker,
publication, retention, and steady-state cost boundaries above are unchanged.
T30.6g registers the ordered gRPC/Thrift resolver adapters and materializes one
immutable catalog
from the exact candidate/declaration generation. It opens committed `go.mod`,
`layout-snapshot.json`, and `generated-from-snapshot.json` inputs plus each
mapped generated `base`-lane Go source required by resolver pack 1.1.0,
retains explicit unavailable/ambiguous/unsupported states, and never runs a
build, dependency query, generator, mutable checkout, corpus code, or network
request. Candidate and relevant declaration publication atomically fan out
resolver work; startup reconciles and backfills it. A matching process-cached
catalog takes zero candidate/input blob reads or content hashes; stale work is
bounded to five minutes, 100,000 input reads, 512 MiB of input bytes, 128
layout roots, 25,000 generated mappings, 128 generator invocations, 25,000
declaration records, and 16 MiB of declaration paths in addition to the
lifecycle caps. Recovery preserves authority across transient catalog I/O and
same-generation manifest conflicts, while deterministic damaged markers or
malformed store pointers use a durable forced successor before clear. Every
publication also ensures a non-forced successor before creating its marker,
closing the final-attempt crash boundary. T30.6h consumes only the selected
candidate leaf, excludes `go_test` before blob open, and retains direct-v1
results or per-record abstentions in independently durable, non-visible pair
artifacts. Resolver packs advance to 1.1.0 to carry exact generated Go symbol
identity parsed once during catalog materialization under one symmetric
catalog-wide unique-source-plus-descriptor identity budget; an oversized
mapped source becomes a zero-read unsupported input without discarding valid
siblings. SCIP remains outside this
syntax-only leaf generation. Per-pair and aggregate receipts fence result,
abstention, byte, stage, and descriptor bounds, while terminal siblings prevent
complete admission without erasing successful outcomes. Exact `_test.go` suffix
wins in candidate v4; focused local evidence for a committed non-empty unit
now consumes only `base`, while empty-unit whole-repository extraction keeps
shipped behavior and current search continues indexing every admitted test
file. T30.6i now coordinates only the exact admitted successful pair set into
one immutable complete manifest and one store pointer fenced by the live caller
job, repository/candidate/resolver authority, and a repository-local monotonic
publication revision. Exact retries do not advance the revision; every real
publish or invalidation does, including `A → unavailable → A`. Pair bytes and
the manifest become durable before the pointer, marker recovery spans every
crash edge, and process leases delay retired leaf reclamation until the final
reader releases. A cold open validates every referenced leaf once; the warm
path checks store authority and captured file identities with zero content
hashes, mirror lock, candidate replay, tree walk, source read, or child. The
process cache is capped at eight parsed publications and 16,384 pair
references. Evicted cleanup authority retains only a fixed repository-directory
key and exact manifest basename, capped at the same 65,536 current-publication
installation limit (15 MiB maximum raw identity payload), rather than a full
store state or dormant transition slot. Pair-free pointer summaries carry a
writer-owned pair-payload
commitment and actual length; the warm path applies one scalar precheck, no
`P`-element Go copy, and one final server-side pair-metadata hash while retaining
zero leaf-content hashes. Startup keyset-pages eligible
repository repair, and refuses more than 65,536 current publication rows or
manifest-plus-leaf references, 65,536 caller-root entries, or 1 TiB of
declared canonical caller bytes. Backup manifest v5 carries a hardened exact
caller archive under a 4 TiB physical/logical envelope and
bounded omission receipt. Restore validates and installs those bytes but raw-clears imported
caller authority, advances a real imported visibility edge once, and leaves
startup to force-queue reconstruction. T30.6j now consumes that authority for
the public Caller Map only: authorization precedes caller pointer, filesystem,
and cache access; `current`, `missing`, `failed`, and `stale` are explicit;
and only a current exact generation can
produce rows. HMAC cursors bind the authorization projection, full generation,
manifest, pair set, monotonic publication revision, and the store-owned
writer-claim-plus-nonce incarnation that cannot repeat across delete/recreate, so `A → B → A`
fails closed. A process-bounded reverse index is built lazily after an
authorized request, request-scoped leases protect immutable records, and warm
continuations reread only selected rows plus bounded complete-publication
identity-stat sweeps; restart or shared-registry eviction
may perform the existing bounded cold publication validation, never an
unbounded reconstruction. Eight active exact service reads, two citation Git
phases, and two cross-repository cold admissions are the process caps. Stable
cold-validation, semantic-projection, and
index-limit refusals use exact-key bounded negative entries rather than
repeating full scans. HTTP, UI, and MCP share compact request-binding-backed
exact-range citations that
reauthorize and verify commit, path, Git object, blob digest, record, and range
before returning only the cited bytes. T30.6k now uses that same exact engine
for migration comparison in one authorization-first, jointly fenced two-
generation read. Either unavailable side makes the whole page a typed gap
without classifications or a numeric total; a current pair uses one compact
shared-registry binding and a cursor over both complete publication identities.
T30.6l historically composed those exact single- or two-generation caller
snapshots through the then-current Workbench Revision, typed Analysis-scope
gaps, and a final Investigation fence. Completed subordinate streams were
confirmed through a
hidden signed full-incarnation authority token without relisting, minting
citations, or creating a new request binding. Focused-local coverage remains a
separate plane, and checklist identity excludes rotating cursors and citation
tokens. That Workbench composition was retired under T46.1. Exact comparison
creates no completeness, migration-completion, decommission-safety, or bounded
historical-retention claim. T30.6m records the separate explicit unbounded
capacity posture.
A physical test-search overlay,
test-source association, automatic unit discovery, SCIP generation,
pack-specific recognizer expansion, and per-file parser degradation remain
separately reviewed future work. The private operator evaluation is not a
retained source or merge-bar artifact; neutral generated fixtures reproduce
only the accepted behavior classes.

The selected direction is dual-plane. Search, Contracts, Topics, source
browsing, and related implementation use one physically focused service unit
with explicit declaration/generated/module/typed-index supporting paths.
Caller Map and caller-backed Impact use a separate
target-bound, partitioned repository overlay over the same immutable commit.
The focused shard therefore does not need to contain the whole monorepository
to retain a bird's-eye caller view. Merely increasing current extraction
limits or applying a logical path query to a whole-repository shard is not the
scale plan. This is single-node scope work; the distributed P6 fleet profile
remains demand-driven.

The word "partition" has three precise meanings here. The semantic service
unit is the configured product scope. The zoekt builder may split that unit
into size-driven physical shards, but every shard retains one unit digest and
the original revision metadata. A second index-generation digest binds the
complete ordered HEAD-plus-allowlisted revision set. A checksummed visibility
manifest names every expected physical shard by ordinal and content/metadata
digest, so agreeing shards cannot serve when another member is missing. The
same exact configured paths are evaluated at every admitted revision; a
missing selected path refuses the complete replacement, while extraction and
evidence remain HEAD-bound. Repository-wide Caller Map work is split again,
independently, by domain-separated SHA-256 prefixes of normalized candidate
paths. Over-limit hash buckets recursively split by the next bit under frozen
candidate-count and declared-byte bounds; blob identity changes the manifest,
not path assignment. T30.4 freezes the initial depth at two bits and each
artifact at 4,096 records and 64 MiB of declared blob bytes. A bounded resolver
catalog publishes before those
target-bound source partitions run, and no caller generation becomes visible
until every declared partition publishes against the same complete set of
commit, unit, declaration, manifest, catalog, and extractor digests.

Production evidence/pilot gating remains unchanged. T31.1 bounded pipeline
observability and Epic 32 are complete. T32.4 selected direct shared
whole-repository shards for the initial v2 path after the T32.2 direct baseline
completed and all T32.3 neutral topology gates passed; cohorts and P6 remain
trigger-gated. T32.5 then closed the conditional v2 implementation gate, and
T33.1 completed the pure catalog contract, T33.2 ingests it with exact legacy
migration, T33.3 supplies independent service lifecycle state, T33.4 exposes
its authorization-first bounded HTTP/MCP reads, and T33.5 closes the epic with
the accessible directory and neutral ordinary-worker demo. T34.1 publishes
the immutable repository source/search generation, T34.2 supplies the exact
pre-ranking service compiler, T34.3 supplies the v2-only service reader,
atomic activation, final fences, and exact recovery, and T34.4 supplies the
shared All code/service product and neutral demo. T35.1 supplies the bounded
generation scheduler, T35.2 freezes owner-separated lifecycle policy, T35.3
implements bounded sweeping and pressure admission, and T35.4 closes the epic
with deterministic recovery receipts plus bounded administrator status. T36.1
supplies the unregistered bounded immutable Git reader and deterministic
source-partition input contract, and T36.2 supplies the unregistered shared Go
observation schema and four independent protocol projections. T36.3 supplies
the durable content-addressed observation schedule, publication, recovery,
cache/lease, backup/restore, and bounded lifecycle owner; T36.4 closes the epic
with authorization-first progress, operation receipts, exhausted-schedule
recovery, HTTP/MCP parity, and the neutral multi-pack demo. T37.1's
ownership-neutral, namespace-sharded resolver contract, affected-only
member reuse, atomic publication/recovery, and sparse keyed reads are complete;
T37.2's classified, occurrence-exact RPC posting partitions and sparse readers
and T37.3's source-spelled producer/consumer posting partitions are complete.
T37.4's registered bounded workload, placement projection, atomic
repository/service roots, lifecycle owner, and backup/restore are complete.
T37.5 completed on 2026-08-06. T38.1's exact service overview, T38.2's
cross-service explorer, T38.3's service-aware Impact/Workbench composition,
T38.4's strict MCP parity, and T38.5's neutral product closure are complete,
closing Epic 38. T39.1 is complete; T39.2 retained an honest stopped result;
T39.3's independent security/lifecycle matrix is complete. T39.4 retained an
honest pre-unsealing stop; T39.5 retained no release and closed Epic 39.
T39.R1's bounded-serialization repair is complete; T39.2 remains stopped and
no rerun is authorized.
Epics 25–28 remain unscheduled drafts in the [backlog](./BACKLOG.md); none is
the next ticket. Epic 25 is an embedded
documentation-browser nice-to-have. Epic 26 is a spike-first SQL schema-set
evidence proposal:
committed PostgreSQL or MySQL schema-only dumps can independently supply
citable, dialect-separated catalogs; schema and authored-query inputs may
join only through committed sqlc manifests; and migration events remain a
separate history plane with no current-shape claim. A missing schema artifact
is an explicit request-dump workflow state, not permission to infer a model.
Epic 27 applies the same declaration-first posture to schema-on-write document
stores through a strict, employer-neutral committed JSON manifest: it can
produce a citable table/key/nested-field catalog or an explicit
request-schema-export state, while raw private dialects and client-code usage
remain outside phebs. T27.1's contract is implementation-ready but
unscheduled: synthetic fixtures cover the full neutral vocabulary, while one
pinned Apache-licensed Cassandra schema must be hand-derived as an independent
reference without adding a CQL parser or Cassandra pack. Epic 28 revises the
Redis verdict: a universal keyspace model stays out of scope, while a
two-lane spike measures deterministic declaration islands (index, time-series,
stream-group, and ACL declarations) and provable key usage bound through
the exact BSD-licensed Redis 7.2.15 command-metadata pin. Its named
`FT.CREATE`/`TS.*` subset is parsed by bounded, documentation-derived
phebs recognizers without incorporating module code or metadata; script key
lists and ACL patterns retain deliberately narrower semantics. The spike pins
public Asynq and CloudWeGo go-redis/v9 corpora plus Redis ACL fixtures before
execution, and drafts a neutral keyspace manifest only if the measured
declaration gap justifies it. Completed Epic 29 conditionally bound the
former Change Workbench to the store-derived Contract Atlas behind one
development-only flag alongside an already-enabled provisional protobuf or
Thrift extraction lane. That flag did not independently expose the evidence
store, add a route or capability identifier, or permit a simultaneous
synthetic/fixture catalog authority. It let a pilot exercise Workbenches over
real published evidence but changed no production registration. T46.1 later
retired that binding. None of Epics 25–28 is an implicit next ticket; the
completed microservice sequence below is the foundation for the explicit
Epics 40–42 scale program.

## Completed foundation: microservice architecture program

The program goal is not merely to index a large repository. It is to make
services first-class without performing repository-sized work once per
service. An authorized user must be able to search all code or one service,
inspect that service's contracts and supported dependencies, follow
cross-service evidence, compare exact snapshots, and see every ambiguity,
failure, exclusion, stale partition, and unowned path that bounds the answer.

The target steady-state cost is approximately:

```text
repository entries + distinct admitted source bytes + changed partitions
  + emitted observations
```

It must not approach:

```text
service count × repository bytes
```

### Foundation already achieved

| Foundation | What it establishes | What it does not establish |
|---|---|---|
| Whole-repository zoekt path and exact publication handoff | all-code indexing/search exists with immutable revision and shard/store fencing; T32.2 observed one target environment and T32.4 selected direct shards initially | a target SLO, general capacity limit, or guarantee for a different corpus/environment |
| T30 focused analysis unit | exact primary/supporting paths, unit identity, focused shards, backup/restore, and scope-aware results | more than one service per repository |
| Streamed candidate manifest | one bounded HEAD census with deterministic repository, local, and caller partitions | a reusable catalog containing thousands of services |
| Resolver and caller-leaf pipeline | exact declaration catalog, target-bound partition work, complete atomic caller generations, and authorized reads | parse-once source observations or one join shared by every service |
| Coverage, outcomes, and proofs | explicit failed/stale/unavailable states and immutable evidence authority | validated accuracy, complete relationships, or multi-service currentness |
| Retention-status and T31 diagnostics | bounded visibility into accumulated state and pipeline cost without source leakage | bounded deletion/GC or a large-monorepo operating envelope |

### Required system capabilities

| Capability | Required boundary |
|---|---|
| Service catalog | stable logical service keys separate from repository placements; many placements per repository; explicit authority; primary/supporting/shared/generated/typed/unowned roles; many-to-many path membership; conflicts and proposals never silently become truth |
| Repository source/search generation | one streamed census and one selected physical topology per exact commit; all-code search plus service predicates inside the zoekt query |
| Independent service state | desired and active commit/catalog/publication identity per service; one service's success or failure cannot relabel another |
| Shared observations and resolver data | bounded source blobs parsed once per commit/policy; declaration namespaces and target-independent observations partitioned for reuse |
| Cross-service relationships | caller and topic postings joined once by exact contract/topic identity, then projected to zero, one, or many services with unresolved states preserved |
| Scheduling and lifecycle | generation-scoped bounded chunks, commit coalescing, fairness, leases, retry fences, progress, tombstones, pin-aware retention, and disk-pressure behavior |
| Product surfaces | All code/service switcher, service inventory/detail, cross-service impact, comparison, coverage/gaps, operations, HTTP, and MCP parity |

### Validation gates

1. **Target whole-monorepo baseline (complete, T32.2):** the prospectively
   frozen run exercised whole-repository search with provisional packs
   disabled, then candidate/extraction stages one at a time. Its retained
   source-free receipt classifies index, candidate, extraction, relationship,
   and retention outcomes without becoming a target SLO.
2. **Neutral correctness oracle (complete, T32.3):** independently enumerate service membership,
   shared/generated/unowned paths, rename/delete/conflict states, all-code and
   per-service search results, cross-service callers/topics, partial
   publication, authorization, and migration behavior.
3. **Cardinality and cost (initial evidence complete, final replay T39):**
   generated 1,000- and 5,000-service profiles measured direct-search builds,
   readers, descriptors, predicates, no-op comparison, and updates. Catalog,
   scheduler, retention, and GC writers must replay their applicable profile
   dimensions as they ship. These are load tests, not target-corpus SLO
   evidence.
4. **Search-topology equality (complete for the initial path, T32.4):** direct
   whole-repository indexing met the frozen envelope and the neutral oracle,
   so the cohort trigger did not fire. Bounded cohorts must prove equality
   under broad queries, ranking ties, truncation, cold mmap/FD pressure, and
   real generation transitions before any future selection. T34.3 completed
   those direct-path transition/recovery tests; this gate reopens only after a
   named limit fails.
5. **Evidence quality:** every pack separately measures call-site extraction,
   service attribution, and end-to-end service relationship precision/recall,
   processing coverage, and unresolved behavior. `GATE2-V2` remains
   `NOT_ESTABLISHED` until a permitted internal gate establishes a named scope.
6. **Security and operations:** permissions precede service names, counts,
   catalog data, relationships, and proof material; revocation, partial
   failure, restart, restore, stale generations, retention, and disk pressure
   fail closed under bounded work.
7. **Workflow value:** a named migration/impact workflow must beat or
   materially improve the independently captured manual inventory without
   hiding correction, owner-routing, or operating cost.

### Program sequence

- **Epic 32 — contract and validation (complete):** freeze the v2 program,
  measure the target whole repository, build the neutral
  authority/correctness profiles, and select direct shards, cohorts, or a P6
  escalation.
- **Epic 33 — service catalog (complete):** T33.1 supplies the strict pure
  multi-service authority and membership contract, T33.2 supplies exact
  ingestion and v1 migration, T33.3 supplies independent service state, T33.4
  supplies authorized bounded HTTP/MCP reads, and T33.5 supplies the accessible
  source-free directory and neutral ordinary-worker demo.
- **Epic 34 — shared search (complete):** the immutable
  source/search generation, direct physical root, exact pre-ranking service
  predicate, v2-only service reader, atomic activation/recovery, shared
  HTTP/MCP/UI selector and receipt, and neutral whole-repository demo are complete.
- **Epic 35 — bounded lifecycle (complete):** the
  generation-scoped paged scheduler, fair resource pools, repository tokens,
  coalescing, retry successors, and stale-worker fences are complete. The
  root-first owner matrix, protected-pin/lease precedence, independent
  age/count/typed-byte limits, tombstone fence, and 80/90/75% disk-watermark
  posture are frozen and enforced by durable fair cursors, root/lease rechecks,
  bounded catalog/scheduler/job collection, hard-watermark admission,
  deterministic recovery receipt, exact cursor backup/restore, and
  administrator-only source-free status are complete.
- **Epic 36 — shared source observations (complete):**
  bounded batch immutable Git reads, deterministic source partitions, the
  shared Go observation/adapters, exact content-addressed publication,
  authorization-first progress, source-free receipts, exhausted-schedule
  recovery, and the neutral multi-pack demo are complete.
- **Epic 37 — relationship index (complete):**
  the ownership-neutral namespace-sharded declaration/resolver root and exact
  classified RPC caller postings, Kafka topic postings, service placement
  projections, atomic repository/service relationship roots, authorized keyed
  HTTP/MCP readers, exact two-generation comparison, lease-pinned citations,
  proof/Workbench root coverage, and the neutral demo are complete.
- **Epic 38 — microservice product (complete):** the exact selected-service
  overview, source-first cross-service explorer, service-aware
  Impact/Workbench composition, strict shared-service MCP parity, and
  end-to-end neutral product demo are complete. Surfaces remain experimental.
- **Epic 39 — validation and release (complete):** the
  neutral correctness/admission/recovery gate is complete. The authorized
  target gate stopped on a terminal incremental pipeline failure, skipped all
  later phases under its frozen STOP rule, and destroyed derived custody.
  The independent security/lifecycle matrix passes ten named negative-case
  groups without relabeling that stop. The evidence/workflow gate then stopped
  before unsealing because no execution-binding Gate-0 protocol, independent
  gold, or workflow baseline exists. The final decision is `DO_NOT_RELEASE`:
  all packs remain experimental-dark, human continuation is ineligible, and
  that decision authorized no rerun or next implementation ticket. T39.R1
  subsequently moved the unchanged caller execution budget after mirror-lock
  acquisition, closing the contention prerequisite without superseding T39.2.
  The later post-Epic-39 ADR independently schedules Epics 40–42 without
  changing the no-release or no-private-rerun decision.

T32.1 completed the decision/documentation closure after T31.1 diagnostics;
T32.2–T32.4 supplied the source-free target observation, neutral oracle/load
profiles, and direct shared-search selection. T32.5 closed Epic 32 with a
conditional implementation GO and conservative admission/refusal caps below
the largest synthetic envelope. T33.1 implements those caps, strict
authority/membership validation, and canonical identity; T33.2 now binds that
contract to exact source censuses, immutable precious store authority, and
side-by-side v1 migration, and T33.3 now owns independent state. Those caps are
not release limits. Target operating limits, pack accuracy, workflow value,
and any release decision need a separately authorized successor to the stopped
T39 gates; Epics 40–42 establish bounded mechanics and neutral scale evidence
only. Every epic ends in a demoable state.

## Next: two-million-owner and 10,000-service convergence

The next program separates two scale dimensions that prior evidence never
measured together:

| Dimension | Minimum program target | Why it is separate |
|---|---:|---|
| Shared physical repository | at least 2,000,000 regular-file owners | the retained diagnostic had no accepted multi-service catalog and stopped in derived work after search publication |
| Logical service authority | 8,000 accepted floor; 10,000 accepted target; accepted-only 12,500-service comparator, with total records separate | the current 4,000-service catalog, state, and relationship layouts are monolithic; the large-repository run provides no service-cardinality evidence |
| Combined product | at least 2,000,000 owners × 10,000 accepted services | only the combined gate can prove that logical membership does not multiply physical Git, index, observation, or source-storage work |

The intended cost remains:

```text
physical owners + distinct admitted source bytes + changed bounded partitions
  + emitted observations + logical membership/state changes
```

It must not become:

```text
service count × repository bytes
```

### Program sequence

- **Epic 40 — very-large-monorepo derived-pipeline convergence (completed
  2026-08-30):** neutral-47 passed the frozen V32
  mechanics gate with an independently reviewed `completed/continue` receipt.
  Exact source-free refusal attribution,
  the frozen neutral envelope, independent generation-scoped planning,
  hierarchical source/observation roots, immutable search lifecycle, joint
  observation recovery/archive ownership, chunk-proportional evidence append,
  sparse candidate/partition controls, and bounded pure partition-result/domain
  roots, partitioned extraction behind atomic domain authority, and downstream
  recovery/lifecycle/archive ownership and authorized product-consumer replay
  are complete. Take 16 stopped unclassified after observation convergence
  reached extraction planning and the frozen 64-MiB aggregate candidate-member
  input bound refused the exact 792,000,000-byte structural population. The
  bound was mis-derived from semantic extractor-output bytes and is
  unsatisfiable for the already-frozen 489-member shape. The recorded
  reduce-first sequence first adds closed terminal refusal and bounded
  extraction-progress attribution without changing a production bound, then
  separately splits the per-partition and aggregate controls and introduces a
  versioned v2 plan with a measured 1-GiB aggregate while preserving v1 restart
  validity. Serialized extraction throughput must also be measured before any
  Take 17 freeze. No rerun or bound change is authorized by this record.
- **Epic 41 — 10,000-service authority and sparse consumers (completed
  2026-09-02):** T41.1
  froze production-valid 8,000/10,000/12,500 profiles and selected the
  reduce-only aggregate envelope; T41.2 retains v2 semantics in
  a v3 root with dual service/path member views; T41.3 streams exact census
  proof and stores precious root/member rows behind a dark pointer; T41.4 adds
  exact recovery/archive ownership and a fifteenth bounded lifecycle owner;
  T41.5 reconciles and activates shadow state under separate resumable fences.
  T41.6 adds member-local point/page reads, one bounded verified cache, the dark
  segmented service-query runtime, and one-pass relationship state snapshots.
  T41.7 adds authorization-first directory/search transport parity,
  HMAC-bound continuations, and the approved bounded existing-directory
  handoff while v3 remains runtime-dark. T41.8 adds the separately pinned,
  bucketed dark relationship root, sparse service/repository reads, exact
  recovery/archive ownership, and a sixteenth bounded lifecycle owner without
  selecting it. T41.8a corrects whole-repository catalog absence and preserves
  an immutable extraction result across a failed downstream callback. T41.9's
  integrated runtime selector provides atomic registration and reverse
  transition. T41.10's canonical source-free receipt passes the neutral
  10,000-service recovery/lifecycle/product gate and is integrated at main
  `d92b6673db6d4b582c2223536fe52358629ae60e`, closing the epic. No
  constants-only increase is permitted.
- **Epic 42 — combined scale gate and topology decision (V2 sealed; local integration authorized):**
  T42.1 freezes the deterministic combined corpus, independent oracle, typed
  revisions, native failure targets, ordinary-production execution profile,
  reader/archive/pressure transitions, and content-addressed receipt contract.
  A later separately authorized T42.2 may execute cold, no-op, delta, A→B→A,
  interruption, restore, pressure, lifecycle, and product paths through
  ordinary workers. T42.3 then retains single-node direct topology, requests a
  bounded cohort experiment, requests a P6 investigation, or stops according
  to the frozen rule. T42.2 runner implementation is authorized on
  `codex/t42.2-combined-ceremony`, but the readiness audit found an impossible
  logical-only resolver/caller identity transition, ordinary Git costs outside
  the frozen child budgets, and missing recovery-target preparation/cost
  definitions. Ben approved T42.1r1 correction, including census accounting
  and restart-bound logical changes. Its validation and review are complete,
  V2 is sealed, and local integration is authorized. Runner work resumes after
  integration; host/tool execution freeze follows implementation and review.
  V1 remains exact, and neither plan records an execution or gate result.

The scale corpus is first-party and profile-separated. A streaming author
creates external scratch bare-Git generations with fixed identities and A→B→A
transitions; the repository retains generators, independent oracles, schemas,
and source-free receipts rather than the giant generated tree. The physical
profile separates two-million eligible-Go-path and declared-byte pressure from
unique semantic content; the semantic profile separately exceeds the
observation and IDL dimensions; and the logical profiles carry
8,000/10,000/12,500 explicit accepted-service authority with shared fan-out at
most 20. T42.1 composes the 10,000-service target over 2,000,002 structural
physical owners by converting 1,999,999 structural `.go` paths to `.txt` and
retaining ordinal zero as Go. The resulting A authority has 2,031,604 regular
owners, 21,601 eligible Go paths, 10,000 IDL paths, 10,000 accepted services,
and 60,000 memberships without duplicating physical bytes or materializing any
of the 20,316,040,000 possible service/owner pairs. Bazel/Gazelle and bulk
third-party code generators are not corpus dependencies. Runtime-trace datasets
may inform neutral aggregate graph shapes only; they are not source, catalog,
relationship, or correctness authority.

### Decision and claim boundary

- T41.1R1 completed as a repository merge-bar compatibility prerequisite: it moves only
  current synthetic SCIP producers to typed ranges, preserves deliberate
  legacy-read fixtures and retained bytes, and added no production work.
- T41.1 freezes source-free
  8,000/10,000/12,500 accepted-service recipes and selects reduce-only
  aggregate limits plus at-most-512-claim relationship buckets after the
  existing 1-MiB wire failed the maximum 4,000-claim shape. Epic 40 is closed,
  its merge bar is accepted, and it changes no production cap or registration.
- T41.2 implements the runtime-dark pure v3 root and dual bounded
  service/placement member contract on top of T41.1. Exact v2 semantics and
  mapped digests are preserved inside the selected v3 domain; an otherwise
  valid v2 graph above 512 successors on one service refuses v3 admission so
  T41.6/T41.7 retain their selected response/backend bound. Expanded
  generations refuse v2 downgrade, and complete validation proves the two
  views plus inherited prefix claims before a keyed root-plus-one-member read
  is available. It adds no store schema,
  ingestion, census proof, lifecycle owner, activation, or runtime import.
  T41.2 is integrated. Its
  focused/race/vet/static/documentation closure and independent review are
  complete.
- T41.3 adds strict expanded-input ingestion, streamed source-census liveness
  and complement proof, precious content-addressed root/member rows, one
  immutable authority-version claim, and one distinct dark candidate pointer.
  Complete validation and the repository fence occur before the interactive
  transaction commits any pointer; exact restart no-op reads bounded metadata
  and no Git/member state. V1/v2 authority remains byte-identical and no server
  path registers v3. Integration remains separate.
- T41.4 binds exact logical bytes, lifecycle metadata, and root/member edges
  into every dark publication; repairs only complete pre-lifecycle roots;
  validates the whole precious v3 inventory under live backup and after
  restore; and adds one shared-lock lifecycle owner with atomic tombstoning,
  candidate/state-reference/rollback protection, restartable member drains,
  malformed-row isolation, and exact byte status.
- T41.5 reuses generation-scheduler chunks and leases for distinct v3
  reconcile and activation plans. Reconcile withholds the matching summary
  until its final CAS; activation updates at most 512 rows plus that summary
  atomically. Successor publication fences reconcile and supersedes activation,
  terminal repair/continue is bounded, restore preserves precious state while
  clearing plans, and indexed desired/active roots protect historical catalogs.
  The 10,000-service proof bounds every chunk at 512 rows, cold writes at
  10,000 rows, activation writes at 10,000, and one-service deltas at one row.
  T41.3–T41.7 are integrated.
- T41.8 keeps v3 runtime-dark while publishing an at-most-256-KiB control root,
  256 repository buckets, and at-most-512-service ranges. It retains accepted
  references and every nonaccepted placement claim, pins exact catalog and
  extraction authority before publication, makes point reads member-local,
  and adds complete canonical recovery, archive/restore, lease, rollback, and
  bounded lifecycle ownership. It is integrated. T41.8a's catalog-absence and
  exhausted-result recovery, T41.9, and T41.10 are integrated. T41.10's
  retained neutral 10,000-service closure proof closes Epic 41 at main
  `d92b6673db6d4b582c2223536fe52358629ae60e`.
- T42.1 freezes nine extraction domains and 56 exact partitions; the two-byte
  `index.scip`; repository-local candidate/caller and ordinary global caller
  cap replay; thirteen phase states across three exact process epochs;
  reader A/B/delete, archive destroy/restore, and allocation-unit pressure
  evidence; and nested content-addressed receipt authority. Its complete
  fixture is 479,496 bytes, leaving 44,792 bytes below the 512-KiB ceiling.
  Its production replay selected two bounded executor corrections: a partial
  hash leaf cannot expose repository-wide attribution, `Required` records—not
  `Enumerate`-only controls—own the read obligation, and a zero-total partition
  returns the canonical empty result. Every attribution request adds one
  immutable scope branch; partition requests add a cancellation check and short
  existing-corpus-mutex snapshot while removing the invalid repository-wide
  load. They add no lock class, persistent work, or production cap; zero-total
  completion removes an empty digest. Exact clean implementation
  `8ca0d92410e3763b5c6c6664b26dc44ef2773edf` authored canonical source-free
  `spike/t421/plan.json`: 199,561 bytes at
  `sha256:96ba209147858c8f38b922fcaf8766dc6d796051d2e8b0999960ed2e114faf34`.
  An independent second build and strict round trip were byte-identical. The
  complete normal/race and extraction normal/race gates pass, and independent
  exact-commit review reports critical/high/medium/low `0/0/0/0`. T42.1 is
  integrated through closure `ea9dd555e5b19a752255fb099ae43721b4df971f`.
  Those historical gates did not establish executable ordinary-worker phase
  continuity or cost feasibility; the later T42.2 readiness hold is recorded
  in the 2026-09-02 PLAN decision. No combined gate result is established.
- Subsequent ordinary-path validation selected two isolated prerequisites:
  the unmerged T42.1r1 contract correction and the separately approved
  T42.1r2 partitioned-native declaration reader. T42.1r2 repairs a production
  visibility defect without changing staged/sealed writers, legacy readers,
  schema, retained plan bytes, or contract counters. Exact current-root
  assertion/locator fences, strict visibility doubles, real store refusals,
  ordinary-server logical restart and authorized reader checks, an explicit
  existing-catalog upgrade disposition, and independent review are its bar.
  The native 10,000-descriptor replay, store normal/race checks, and corrected
  fresh-data ordinary-server restart/authorized-reader regression now pass;
  the latter took 100.25 seconds and observed one census, no source-blob
  commands, and no index children. The global resolver-pack `1.1.1` cutover
  is now separately approved to rebuild existing incomplete catalogs through
  startup's existing queue-before-clear path. Exact implementation
  `7da08fb67b75087f8501e2d8990bfcba65d41b20` now passes the actual old-binary
  upgrade and subsequent logical restart in 179.87 seconds, with clean
  teardown; full exact-source manual review reports `0/0/0/0`, and separate
  external cutover review finds no issue. Upgrade work is five blob commands
  with no indexing; later logical restart has one census and no blob/index
  work. Ben approved local fast-forward integration through `529cb1d5`.
  Contract validation now resumes on `codex/t42.1r1-contract-correction`;
  no deployment, new freeze, execution, or combined result is established.
  The resumed audit requires predecessor-bound cold/B/return-A schedule
  lineage, independently checked startup timing, and preparation from genuinely
  completed files. Ordinary completed same-target reconciliation reuses the
  settled schedule. Full constructor acceptance and new canonical plan
  authoring remain pending use of the separately implemented boundary below.
- T42.1r3 is independently reviewed and integrated locally through
  `3b16f721783d443b57c76505ec37fa31a8bac5aa`, atop the integrated
  T42.1r2 bytes. It adds a default-inactive in-process completed-generation
  preparation primitive; the T42.1r1 contract draft remains isolated. Real
  completed controls, exact predecessor/root/authority fencing, native
  schedule binding, preservation, cancellation and bounded-cost gates pass at
  exact implementation `0adada19bb06914aea901874a18268802e1ec939`; independent
  manual review reports `0/0/0/0`. The pre-existing UI screenshot remains the
  only docs-check failure. The isolated T42.1r1 draft is rebased onto these
  bytes; genuine completed-constructor wiring and prospective control-read
  accounting remain next. There is no push, new binary transport or
  trigger-arming claim, corrected freeze, or execution authorization.
- T42.1r1's September 3 correction wires genuine native constructor completion
  and same-instance preparation/recovery. The complete acceptance test remains
  blocked as recorded below. Prospective read subtotals distinguish control-file attempts,
  read-only queries, enqueue write attempts and cold artifact/spool visits;
  phase totals include preparation and other scoped inspection work exactly.
  The unchanged caps are not evidence of a complete meter: actual scoped event
  capture and a full non-preparation inspector/cadence bound remain execution
  readiness gates. No production or retained-artifact change, corrected freeze
  or combined result is established.
- The full T42.1 package then passed 54 of 55 top-level tests but failed complete
  constructor acceptance at ordinary RPC namespace lookup: 20,002 distinct
  protocol/import keys exceed its 16,384 cap, including 10,002 no-member-I/O
  misses. Three native physical generations and both result-preserving recovery
  preparations passed before that refusal. T42.1r4 is proposed as a separate
  production prerequisite requiring Ben's approval, preserving caps, corpus and
  exact authority/output. The fixture now also pins existing runtime resident
  limits; no complete pass under those tighter fences is claimed. No unchanged
  expensive rerun, production fix, new canonical artifact, freeze or ceremony.
- Ben subsequently requested commit and local fast-forward integration of the
  current T42.1r1 checkpoint, retaining its known-red constructor. Integration
  is not ticket closure or a waiver of acceptance/review gates, and does not
  approve T42.1r4 implementation, remote push, corrected freeze or execution.
- Ben then approved T42.1r4 on its separate branch from checkpoint `a57a4bd9`.
  Exact-root absence bypass must preserve the namespace-read cap, validation,
  cancellation and positive-member integrity. Both runtime scheduling paths
  need the operational build-policy binding so existing terminal failures can
  recover, without changing artifact policies or exact-current output reuse.
  Validation and independent review remain open; no merge, push or ceremony.
- T42.1r4's affected normal/race and both native full-overlay component runs
  now pass, with no remaining findings in working-tree reviews. The complete
  host-permitted constructor clears native construction but fails receipt
  validation at `pressure_80`: its modeled row retains epoch 2 instead of the
  corrected post-restart epoch 4. Derive the fixture epoch from the phase table
  and test both plan versions before another full constructor run. Preserve
  the oracle, caps and retained artifacts; complete acceptance, exact-commit
  review, integration and ceremony remain unclaimed.
- T42.1r5's separate fixture-only follow-up restores complete constructor
  acceptance in 786.40s. Pressure epochs follow the admitted phase table, and
  exact-input bindings are publicly admitted before native work. Both version
  orders and the final ownership/pressure selector pass under race; all 62
  top-level normal tests pass in 1799.598s. Working-tree source/documentation
  review has no findings; the known UI screenshot remains the only docs-check
  failure. This supersedes the prior constructor stop, not the overall
  correction hold. Production code, the oracle, retained artifacts and all caps
  stay unchanged. No integration or ceremony.
- Later tickets stay dependency-ordered
  and may be refined by preceding retained measurements, but may not broaden
  identity, authority, authorization, or release semantics.
- T40.R1 Take 3 is a verified `unclassified` startup-readiness stop, not a
  convergence result. Take 4 is the only authorized preparation: its v3 plan
  freezes the per-server readiness deadline, meters from process launch, and
  retains a closed source-free startup diagnostic. It still requires a new
  signer and independent plan review before execution.
- T40.R1 Take 4 is a verified `unclassified` response-contract stop, not a
  convergence result. Take 5 is the only authorized preparation: it consumes
  Huma's bounded loopback `$schema` transport field before applying unchanged
  strict application decoding, and pins the real object and array shapes. It
  still requires a fresh commit, signer, and independent plan review before
  execution.
- T40.R1 Take 5 is a verified `unclassified` cold-convergence stop, not a
  convergence or resource-ceiling result. Take 6 is the only authorized
  preparation: it keeps the same two-hour boundary and adds signed, bounded,
  source-free last-stage and progress-change evidence. It still requires a
  fresh commit, signer, and independent plan review before execution.
- T40.R1 Take 6 is a verified `unclassified` two-hour convergence-deadline
  stop at `observation_publication`, with six bounded control changes but no
  retained schedule fraction or change timing. Take 7 is the only authorized
  preparation: it uses a four-hour diagnostic deadline—twice the censored
  interval and half the unchanged eight-hour total ceiling—and adds bounded
  typed progress/timing evidence without changing production behavior. It
  still requires a fresh commit, signer, independent plan review, and explicit
  execution approval.
- T40.R1 `neutral-07` is consumed without execution because it was signed
  against an earlier source commit. Take 8 is the only authorized preparation:
  it selects `neutral-08` and makes the frozen eight-hour parent timeout win
  over a simultaneous meter-finalization failure. The four-hour diagnostic,
  production behavior, and claim posture remain unchanged.
- T40.R1 Take 8 is a verified `unclassified` four-hour cold stop. Its last
  typed observation snapshot occurred at 21m55s with 63/64 partitions
  succeeded; this establishes a later observation gap, not visibility loss at
  21m55s. The terminal four-hour stage/change was a canceled inspection, not
  forward progress. Take 9 is the only authorized preparation: unchanged
  deadlines, `neutral-09`, terminal-only cancellation, a distinct convergence
  server-exit result with pre/in-flight process monitoring, immediate terminal
  selection independent of an already-started bounded synchronous control read,
  teardown drainage before custody deletion, and at most 32
  wall/stage/class/progress-digest transitions plus the last successful
  pending/complete probe. Failed inspections remain timeline-only. The 33rd
  transition fails closed.
- T40.R1 Take 9 is a verified `unclassified` four-hour cold stop. It retained
  63/64 succeeded at 22m25s, then an unchanged observation-progress `status`
  tuple from 22m32s through the deadline; V6 cannot distinguish 409 from 500.
  Successful publication also removed the marker required to project its
  settled schedule, making the final oracle unreachable. Take 10 is the only
  authorized preparation: unchanged ceilings, `neutral-10`, a marker-independent
  settled current schedule, exact bounded HTTP status plus closed reason, and
  the last completed inspection identity/time. It adds no poll or corpus read.
- T40.R1 Take 10 is consumed without convergence execution. Its approved manual
  attempt stopped at the pre-custody host-toolchain recheck, then exposed an
  EXIT-trap scope bug; it produced no observation, receipt, or scale result.
  The transient differing tool cannot be reconstructed because the old error
  was generic and current exact observation reproduces the frozen plan. Take 11
  is the only authorized preparation: unchanged v7 evidence semantics and exact
  Take 10 ceilings, `neutral-11`, a closed tool-name-only mismatch, and literal
  shell-escaped cleanup paths that survive function scope. It still requires a
  fresh exact commit, signer, independent freeze review, and explicit execution
  approval.
- T40.R1 Take 11 is a verified `unclassified` four-hour cold-convergence stop.
  The last successful probe reported 64 materialized, 62 succeeded, and two
  running; seven seconds later progress entered persistent HTTP 500
  `500_projection`, so underlying partition terminality remains unknown. Take
  12 is the only prospective preparation: unchanged ceilings and phases,
  `neutral-12`, retryable mutable-pointer snapshot crossings, context-preserving
  cold validation, one provisional shared/pinned current cache fill, and v8
  closed projection substages. It authorizes no execution, release, Epic
  closure, or progression to Epic 41 without a separately reviewed plan and
  explicit approval.
- T40.R1 Take 12 is a verified `unclassified` four-hour cold-convergence stop.
  All 2,880 probes remained at `repository_index`; three index children and two
  retry reports do not establish the third attempt's final state. Investigation
  proved a ceremony-only blind spot: `/api/repos` cannot expose live or
  terminal index-job state, while existing bounded `/api/repo-status` can.
  Take 13 is the only prospective preparation: unchanged ceilings and phases,
  `neutral-13`, v9 closed projection/status/attempt progress, and immediate
  unclassified `repository_index_terminal` for failed or canceled latest jobs.
  It changes no production path and authorizes no execution, release, Epic
  closure, or progression to Epic 41 without a separately reviewed plan and
  explicit approval.
- T40.R1 Take 13 is consumed without sealed evidence. Its v9 terminal-index
  diagnostic fired, but stopped teardown hit transient macOS `ENOTEMPTY`; the
  fallback removed custody and the prepared manifest after the Go command had
  already returned no observation. Take 14 is the only prospective preparation:
  unchanged v9 evidence and ceilings, `neutral-14`, exact-path retries only for
  `ENOTEMPTY`/`EEXIST`, and a stable-absence fence. The unsealed Take 13 signal
  is not an official classification, and Take 14 remains subject to independent
  plan review and explicit execution approval.
- T40.R1 Take 14 is a verified sealed `unclassified`
  `repository_index_terminal` stop after all three attempts. Exact frozen-corpus
  reproduction proved the child succeeds and isolated a production robustness
  defect: the 250-ms queue poll also derived an 83-ms lease-heartbeat deadline,
  canceling healthy index children. The harness review separately found that
  pressure was host-dependent and stale, transient allocated bytes disappeared
  before the phase fence, and interruption detection recursively rescanned
  derived members. Take 15 is the only prospective preparation: `neutral-14`
  is retired; v10 keeps every corpus, phase, deadline, primary ceiling, rule,
  and nonclaim; runner leases have a five-second heartbeat floor; pressure is a
  bounded 82% custody exercise with a complete collect/normal recovery cycle;
  transient allocation uses constant-cost capacity sampling; and interruption
  reads bounded fixed-depth controls, including observation inventory v2. It
  still requires a fresh exact commit, signer,
  independent plan review, and explicit execution approval.
- T40.R1 Take 15 is a verified sealed `unclassified` four-hour cold stop. A
  production nil-versus-empty copy defect made the valid zero-unsupported
  progress receipt fail projection after 62/64 success; that copy path now has
  real-reader and exact HTTP `[]` regressions. Review of the still-unexecuted
  phases also found that recovery called the production live-backup command
  only after stopping its required server. Take 16 is readiness-only: v11 keeps
  every v10 workload and bound, retires `neutral-15`, takes backups while exact
  servers remain live, measures the recovery command trees, and only then
  stops/restores. The later-phase audit and real-binary readiness bar are now
  complete: semantic cold/backup/restore passed in 105.98s and structural
  A→B→A-return/backup/restore passed in 161.45s. Their production corrections
  cover observation-v2 replacement, exact partition-root resolver input,
  settled-empty authority, generation-exact downstream wakeups, fresh-event
  retry wakeups, bounded Git batch reads, and exact search/extraction restore.
  Freeze remains gated on a clean exact commit, independent plan review, and
  explicit approval; none is implied by readiness.
- T40.R1 Take 16 is a verified sealed `unclassified`
  `convergence_deadline_expired` stop. Its source-free bundle verifies; startup
  and resource ceilings passed, cold stopped before extraction authority, and
  no later phase ran. The deterministic cause is independently re-derived from
  the frozen generator: 2,000,000 records encode to 792,000,000 candidate-member
  bytes in 489 members, crossing the frozen 67,108,864-byte domain aggregate at
  partition 41. T40.9 incorrectly applied a ceiling derived from semantic
  extractor-output bytes to structural candidate-member input. The governing
  disposition is reduce-first in two separately reviewed tickets: closed
  terminal refusal plus bounded extraction status with no bound change, then a
  split and versioned v2 aggregate contract that continues validating prior v1
  plans. Roughly 1,956 serialized extraction chunks also require measured
  cold-window feasibility before Take 17. This record authorizes neither
  ticket's implementation, a Take 17 freeze or execution, T40.13/Epic 40
  closure, a scale/SLO claim, release, nor Epic 41 progression.
- The first Take 16 reduce-first readiness ticket is implemented on its scale
  branch without changing the 64-MiB production bound. Aggregate refusals now
  retain exact closed measurements, deterministic plan-build limits terminate
  on the first execution, an authorization-fenced bounded extraction-progress
  endpoint exposes schedule/current-domain counts, and v12 ceremony evidence
  can stop immediately with the exact closed refusal. The split/versioned
  1-GiB aggregate-contract ticket and serialized-throughput measurement remain
  prerequisites to any Take 17 freeze.
- The second Take 16 disposition ticket is implemented on its scale branch.
  New domain plans are v2 with the 64-MiB per-partition backstop preserved and
  a distinct measured 1-GiB aggregate; persisted v1 validation is unchanged.
  Five full-sized one-partition-per-domain production rehearsals project the
  slowest complete four-domain sample across 1,956 serialized chunks at
  107.503 minutes, within the unchanged cold-window budget. A full-server
  OpenAPI component-name collision found by rehearsal is closed and pinned.
  After merge-bar review, the next permissible fresh ID is `t40r1-neutral-17`;
  execution still requires explicit approval.
- Take 17 stopped honestly on the ceremony's 32-transition evidence envelope:
  healthy typed extraction digest churn consumed the v6-era anomaly inventory.
  V13 coalesces digest-only progress, keeps the fail-closed diversity guard,
  and adds source-free partition timing. Repository-scale measurement then
  found and corrected repeated full-candidate validation per partition; the
  corrected diagnostic projected structural observation plus extraction at
  about 44.6 minutes p95 inside the unchanged four-hour window.
- Take 18 is a verified `unclassified` deadline stop, but its structural cold
  profile is the first sealed two-million-owner end-to-end convergence:
  1,956/1,956 extraction partitions completed with no failure/refusal and
  relationship publication in 3,910,284 ms. Semantic observation planning was
  visibly failed from 115,006 ms through the last successful four-hour probe;
  v13 lacked the terminal classification. Exact-source reproduction separately
  proves selected v2 was still gated by legacy v1's 250,000-record generation,
  which cannot admit the semantic profile's 262,144 unique blobs although v2's
  4,000,000-record contract can. Take 19 readiness removes that hidden v1
  prerequisite, adds bounded v2 planning/refusal progress, and makes failed
  planning terminal without changing a limit, deadline, concurrency, or
  topology. A Take 19 freeze still requires the full merge bar, independent
  review, and separate explicit approval; T40.13 and Epic 40 remain open.
- The Take 19 production-binary rehearsal closed three restore compatibility
  defects (explicit-gap usability, partitioned resolver-authority field
  preservation, and the optional v2 caller upstream schema field) plus two
  post-lifecycle projection false negatives. It then passed semantic
  cold/restore and structural A/B/A-return cold/restore with lifecycle and
  authorized queries in 283.90 seconds. This completes implementation
  readiness only; independent review, freeze, and execution remain distinct.
- The first Take 19 independent review refused freeze on terminal-evidence loss,
  overly broad refusal classification, three production cutover/retry races,
  missing schema/freeze guards, and absent exact semantic fit evidence. The
  code-side remediation now seals typed terminal observation/extraction state,
  pins exact validated refusal identities, preserves retryability across
  mutable windows, settles claimed legacy schedules without a v1 census, and
  guards v2 enqueue against collection. Take 19 remains not freeze-ready until
  committed-source measurement of the exact 262,144-blob semantic route fits
  the unchanged cold/total-wall/RSS/allocation envelope and the corrected
  branch passes independent re-review.
- The exact committed semantic fit run then refused freeze: selected-v2
  observation admitted and published all 262,144 records, but semantic cold
  reached `repository_visibility` only at the four-hour boundary and the
  diagnostic ended at 14,462,200 ms. Resources stayed far below ceilings and
  no typed production refusal appeared. Because timeout evidence did not retain
  final extraction counters, the next step is bounded progress/timing capture
  and measured reduction of the semantic extraction/relationship tail—not a
  blind retry or a deadline/concurrency/limit increase.
- The bounded rerun at `5d776ef5` proved the semantic wall is terminal
  extraction, not an unfinished long tail: at the four-hour boundary the
  264-partition schedule was settled with 226 successes and 38 failures, and
  relationship publication had not begun. Of 290 attempt reports, 32 were
  terminal refusals; executor maximum was 300,002 ms, aligned with the frozen
  five-minute partition deadline. Resources remained far below ceilings. The
  retained record lacks the closed refusal tuple, so the next work is typed
  refusal retention and independent reduce-or-correct review—not a deadline,
  concurrency, bound, or topology change. Take 19 remains unfrozen.
- The partition-refusal attribution prerequisite is now code-complete without
  moving a production bound. Terminal partition execution closes its owning
  stage and diagnostics timing v2 retains a bounded closed refusal projection;
  historical v1 reports remain valid, unknown terminals remain explicit, and
  the aggregate requires exact accounting across at most 32 summaries. The
  ceremony now stops a settled failed extraction schedule immediately while
  preserving exact job-terminal precedence and active-work retryability. The
  next step is a fresh committed-source semantic fit diagnostic followed by
  independent reduce-or-correct review—not a Take 19 freeze.
- A subsequent pre-freeze audit closed a ceremony-only final-oracle mismatch:
  inspection summed all nine enabled domain roots but compared them with the
  IDL-only 49,152-fact/98,304-row aggregate. The complete frozen semantic
  oracle is 180,224 facts and 360,448 rows after its two Kafka producer
  families; finalization also requires all nine domains and zero structural
  evidence. No production behavior or bound moved. Take 19 still requires the
  fresh exact semantic fit diagnostic and independent review before freeze.
- The fresh exact fit at `43052335` stopped early and classified the semantic
  wall: 32 terminal partitions each reached the first one-over facts refusal,
  observed 769 against a 768 reservation. T40.9's 49,152-fact domain envelope
  was derived from the combined IDL population and distributes to 768 across
  the Kafka plane's 64 partitions, while the frozen two Kafka-producer families
  occupy 32 dense partitions. Resources remained below ceilings and cleanup
  completed. Take 19 is not freeze-ready; the next step is a T40.9-owned
  all-dimension result-envelope measurement and independently reviewed
  reduce-or-correct decision, not an isolated fact-limit increase.
- The all-dimension replay is now exact and retained: Kafka producer output is
  131,072 facts, 262,144 rows, 131,072 references, and 101,386,432 encoded
  bytes, with a 3,463,238-byte maximum partition. Equal reservation across all
  64 candidate partitions requires 262,144 facts, 524,288 rows, 262,144
  references, and 256 MiB bytes; these are measurements, not enacted bounds.
  Seven exhausted nonterminal partitions remain independently unresolved.
  Timing v3 closes their domain and deadline/canceled/other attribution with
  fixed duration buckets while preserving v1/v2. Rerun that diagnostic before
  selecting any output-contract or partition-shape change; Take 19 stays
  unfrozen and Epic 41 stays blocked.
- The fresh timing-v3 fit closes that attribution. The schedule settled after
  5,088,005 ms with 226 successes and 38 failures. All 32 nonterminal attempt
  failures were deadlines: 12 in proto-contract and 20 in thrift-contract;
  canceled, other, and unknown were zero. That represents two exhausted proto
  and four exhausted thrift ordinary member partitions after five attempts,
  alongside the unchanged 32 Kafka fact refusals. Proceed only with a reviewed
  controlled diagnostic that combines the measured Kafka output contract and
  domain-specific smaller IDL member packing. Do not raise the five-minute
  deadline or repack every domain globally. Take 19 remains unfrozen.
- The first corrected-contract semantic fit at `1dcf8daf` stopped before
  scheduling: observation completed, extraction entered at 1,455,004 ms, the
  exact job failed twice, and zero of the expected 272 partitions materialized.
  Result-plan v3 reached the store with measured Kafka reservations, but the
  store partitioned-run/publication envelope still enforces v2's
  49,152-fact/98,304-row/98,304-reference maxima. Version that envelope only
  for Kafka v3, preserve historical v1/v2 controls, independently review it,
  and rerun the exact fit. Take 19 and Epic 41 remain blocked.
- The store envelope now dispatches on the exact (`kafka-producer`, v3 plan
  schema) binding: the measured 262,144/524,288/262,144 aggregate is admitted
  only for that pair, every other domain and any absent or historical schema
  keeps v2's maxima, and an oversized publication must prove the binding from
  its retained canonical plan bytes. Historical controls and reads pay no new
  work. Independent review and one fresh complete exact semantic fit remain
  mandatory before any Take 19 freeze.
- Independent review accepts that correction for integration after adding
  schema-forwarding and cross-package v3-contract drift guards and preserving
  T30.4's historical zero-override policy identity. Focused, static, race,
  exact-Node UI, documentation, glossary, and shell gates pass. The full Go
  run retains only the T30.6 and T32.3/T32.4 failures reproduced unchanged at
  `main@8ca176e`; this baseline-qualified result is not a wholly green CI
  claim. A fresh complete committed-source semantic fit and independent
  evidence review remain required before a separate Take 19 freeze decision.
- The post-envelope exact fit at `7632918d` removed the old terminal refusal
  but still stopped extraction at 9,009,505 ms: 232 of 264 partitions
  succeeded, 32 failed, and relationship publication never began. All 162
  failed attempts were deadlines; 117 Kafka failures and every Proto/Thrift
  failure ended below 60 seconds, while the pinned client has a 30-second
  WebSocket request boundary. The retained writer evidence covers only one
  sequential 12,500-fact run, not Kafka v3's actual 131,072-fact run under the
  production two-worker contention. The expected 272 work items also did not
  materialize because the 2,048-record policy is focused-local and this route
  deliberately uses the shared whole-repository candidate generation. Do not
  rerun or freeze. First measure and reduce current-schema evidence-writer
  transaction cost at the exact Kafka shape, and separately version a bounded
  whole-repository execution-partition subrange. Preserve deadlines,
  concurrency, global candidate packing, topology, and historical authority;
  independently review both corrections before a new exact fit.
- The correction loop now has two opt-in failure-point gates. A five-record
  whole-repository Proto fixture reproduces the missing execution subranges in
  0.18 seconds, while a store-only Kafka diagnostic retains the exact actual
  131,072-fact population, 512 production chunks, v3 reservations, and two
  workers but stops on the first append/accounting request failure. Ordinary
  CI skips both. They remove unrelated setup and downstream work from local
  iteration; they do not replace historical/recovery/maximum-shape checks, the
  integrated exact semantic fit, independent review, or a separate freeze.
- The exact scoped Kafka writer run now closes its failure point: after
  2,169,379 ms, 143 of 145 attempted chunks completed before append returned
  one 30,007-ms deadline and one sibling cancellation. All 143 accounting
  reads completed in at most 3 ms; append had 40 at-or-above-30-second phases
  and a 348,077-ms maximum. Peak SurrealDB RSS was 456,048,640 bytes and
  cleanup completed. Optimize the append transaction's per-row shared-run
  counter updates into one chunk-bounded exact charge, preserve atomic replay,
  accounting, publication, recovery, and historical behavior, then rerun the
  same focused gate. Do not raise timeout, deadline, concurrency, or bounds.
- The focused writer correction is now green. `AddEvidenceChunk` preserves its
  transaction and initial extraction-run serialization lock, but replaces up
  to 513 shared counter updates and 768 per-record writes per full chunk with
  exactly two run-row updates, two bounded submitted-ID reads, and three bulk
  writes. Overlap/replay/conflict/one-over/concurrency/publication/recovery/
  historical coverage and the full store suite pass. The retained exact
  after-fix receipt completed 512/512 two-worker chunks and exact 131,072 facts,
  262,144 rows, and 131,072 references in 41,625 ms; every append was below one
  second (262-ms maximum), every accounting read was below one second (3-ms
  maximum), and no request failed. The whole-repository execution-subrange
  correction and combined independent review remain required before one new
  integrated fit; Take 19 remains unfrozen.
- The whole-repository shape correction is now green without repacking the
  shared candidate generation. Proto and Thrift bind the separate
  `whole-repository-execution-subrange-v1` identity at 2,048 records; only
  unitless local sparse execution emits contiguous domain-relative ranges over
  a shared 4,096-record member. Focused local projection packing and historical
  omitted-field bytes remain unchanged. The five-record proof is exactly
  `[2,2,1]`, malformed range authority fails closed, result-plan binding passes,
  and a maximum member becomes two 2,048-record work items. Sparse construction
  scans the member once; execution intentionally rereads the full immutable
  member once per subrange and reserves those bytes explicitly, with no new
  derived payload or changed aggregate ceiling. Both focused corrections are
  now complete; combined independent review remains mandatory before one new
  integrated fit, and Take 19 remains unfrozen.
- The combined post-integration review accepts both corrections for one exact
  committed-source diagnostic. It adds a production `GitSparseSource` proof
  for exact `[2,2,1]` once-only path coverage and three explicitly charged
  shared-member reads. A fresh scoped Kafka rerun completed all 512 chunks and
  exact 131,072 facts, 262,144 rows, and 131,072 references in 41,375 ms with a
  292-ms maximum append, 3-ms maximum accounting read, and zero failures. The
  exact fit now emits schema v4 and requires exactly 272 applicable and settled
  partitions with zero retry exhaustion, so the historical 264-partition shape
  cannot pass even if downstream authority converges. This authorizes only the
  integrated diagnostic and separate evidence review, not a ceremony or
  freeze; Take 19 remains unfrozen.
- The integrated exact diagnostic at `1da4ada7` proves the two corrections:
  selected-v2 observation reached 262,144 records and extraction became current
  with exact 272/272 success, zero failures, and 9/9 current domains. It then
  exposed a new downstream stop. Forty caller-leaf jobs durably settled 192
  outcomes, but only 38 succeeded; 154 are terminal generation refusals (58
  gRPC, 96 Thrift), and relationship authority did not publish. The successful
  artifacts alone contain 100,306 abstentions, 306 over the frozen 100,000
  aggregate cap, while the current schema retains no typed reason for the 154
  refused pairs. The run was stopped at 3,573,161 ms once convergence was
  impossible; no v4 fit/resource record was emitted. Next add typed caller
  refusal retention plus terminal diagnostic projection, then run a scoped
  caller-lane attribution gate before selecting reduction or correction. Do
  not raise either caller limit in isolation; Take 19 remains unfrozen.
- Typed caller refusal retention and terminal diagnostic projection are now
  implemented. Failed exact Caller Map HTTP/MCP responses expose at most 32
  source-free summaries over exact pair outcomes; summary overflow becomes an
  explicit unknown and historical untyped terminal state rebuilds through the
  existing generation recovery. The scoped production-`ExecutePair` gate runs
  in about one second and retains
  `take19-caller-failure-point.json` (`sha256:f320e8f588a4e20e8f553373ae0891d52d2c280c7b13aa10327a1b62cd629304`).
  Zero resolver descriptors yield one abstention per candidate/protocol:
  semantic exact output fails only aggregate abstention count at 524,290,
  while structural exact output has 4,000,002 abstentions and 844,000,368
  canonical/staging bytes, crossing all three aggregate limits. Per-pair
  bounds already fit, so neither a count-only increase nor smaller leaves is a
  valid correction. The next ticket is a versioned compact aggregate
  no-resolver/no-direct coverage representation with explicit coverage/gaps
  and complete publication/recovery/lifecycle review. Take 19 remains
  unfrozen; no exact rerun, freeze, release, or Epic 41 progression follows.
- The compact caller correction now versions new generations as
  `direct-syntax-compact-coverage-v2`. An exact zero-descriptor resolver emits
  one pair/member-bound certificate whose no-direct and explicit gap counts
  partition the complete candidate member; it emits no per-candidate
  abstentions and reads no Git blobs. Descriptor-present execution is
  unchanged, and V1 bytes remain readable while existing reconciliation
  schedules the V2 successor. The scoped maximal-member gate retains
  `take19-caller-compact-coverage.json`
  (`sha256:b0486178f8d4af6fd2be03e72ffa49c1075bbd4cb2fe0043d4c90a6a983e2799`):
  with the maximum legal member name and all four gap kinds, both protocols
  emit one 955-byte record for 4,096 candidates with zero results, abstentions,
  source reads, or out-of-leaf reads; the conservative 16,384-pair generation
  ceiling is 15,646,720 bytes, and both frozen profiles
  fit the new logical-coverage bound. This clears only the scoped caller gate.
  Full validation and independent review remain prerequisites to any
  separately authorized integrated exact diagnostic; Take 19 is unfrozen and
  Epic 41 remains blocked.
- The authorized `t40r1-neutral-19` exact run at source commit
  `6f02dc2ae6c15b400d6d9f358f558e358d3025ea` and plan
  `sha256:e392bacb787c27f5032874831fab35426cd6412f04aab115e695a33f90ff281e`
  advanced in the outer process sequence from structural server execution to
  semantic cold convergence, then stopped on a terminal caller generation
  before publication. Its v14
  executor recorded `caller_generation` / `caller_generation_terminal`, but
  the source-free validator omitted those newly introduced values and rejected
  the stopped observation. No receipt was sealed; teardown destroyed custody
  and private material. The harness-only correction closes the v14 stage,
  outcome, and terminal-transition contract while keeping historical versions
  closed. The consumed run cannot classify the caller cause or validate the
  compact correction or establish structural completion. A fresh reviewed plan and separately authorized rerun
  remain required; Take 19 is unfrozen and Epic 41 remains blocked.
- The authorized `t40r1-neutral-20` exact run at source commit
  `9a9052e74a18abf0bb47f54b08f208a6d4769742` and plan
  `sha256:2813a57a862ed0f498a5522eeb25d4ea616c8e0456cbb4cf13c8da6889e24dad`
  completed structural cold convergence and stopped during semantic cold
  convergence on a terminal caller generation before publication. Its v14
  source-free stopped observation validated and retained the unclassified
  `pipeline/caller_generation_terminal` identity plus successful teardown, but
  receipt construction failed because the stopped-receipt validator omitted
  both caller classifier codes. No receipt, signed inventory, or transfer
  bundle was sealed. The parity closure admits those two codes only for v14 and
  drives the actual terminal recorder through classification, observation,
  receipt construction, and decode. Exact-checkout verification prevents
  retroactive sealing of this consumed run. A fresh reviewed plan and explicit
  authorization remain required; Take 19 is unfrozen and Epic 41 remains
  blocked.
- A focused disk-backed caller-terminal witness now replays the retained
  semantic cardinality—262,145 candidates, 96 leaves, two protocols, and 192
  pairs—after prevalidating upstream authority and supplying the frozen
  fixture's expected empty resolvers. All 192 V2 compact outcomes succeeded;
  admission and publication were current with 192 coverage records, 524,290
  covered candidates, zero results/abstentions/refusals, and 106,856 bytes,
  and the shared reader returned `current`. The source-free record is
  `caller-terminal-witness.json`
  (`sha256:b6d0b265e6b3e2a80698fe54ea2f8a0fab43a0b3ccca871777d674349cfe7be3`).
  This clears the caller executor/artifact/store/publication/reader boundary
  only for an actually empty resolver; it cannot reconstruct Take 20's
  destroyed resolver state or distinguish terminal admission from a
  deterministic authority/publication rejection. Classify that actual origin
  and retain its closed scalars before another full ceremony. No production
  fix, rerun, freeze, scale/SLO, release, or Epic 41 progression follows.
- The one-boundary-upstream witness now builds and publishes the real canonical
  three-member resolver catalog from a disk-backed declaration run and the
  retained candidate projection, then lets production caller resolution open
  both zero-descriptor protocol views. All 192 pairs still admit and publish;
  the shared reader and authorized exact Caller Map return a current,
  declaration-backed, exact zero-row page with durable pair/candidate/coverage
  parity. The source-free record is
  `caller-terminal-upstream-witness.json`
  (`sha256:8409977bd830fe69880b870719e2b1a4cbb6c9648555c4d1b88a668ce2cec5db`).
  Resolver materialization and exact product projection are therefore not the
  failing boundary for this closed empty-resolver state. Production
  partitioned observation/extraction authority and the destroyed Take 20
  failed-read origin remain unproved; move that boundary next. No production
  fix, rerun, freeze, scale/SLO, release, or Epic 41 progression follows.
- The partitioned-authority witness now publishes a real current one-record
  observation-v2 inventory and exact current two-partition empty roots for both
  required caller domains, then replays the retained 262,145-record, 96-leaf,
  192-pair caller shape. Its first run exposed the actual product defect: the
  worker bound canonical upstream authority and published all 192 successful
  outcomes, but the summary retained only the digest, so exact Caller Map
  reconstructed a different historical generation and reported failure. The
  fix shares worker/reader derivation, stores the at-most-64-KiB canonical
  payload once on the publication/summary, keeps only its digest in leaf and
  admission identities, validates exact reconstruction, and repeats compact
  upstream checks at acquire/result fences. Digest-only transitional pointers
  use existing queue-before-clear startup repair. The source-free record is
  `caller-terminal-partitioned-authority-witness.json`
  (`sha256:e2f222bb799e0d10fdbec223e78c75840f64bf41877b90dbe385d1a43fc9790e`).
  It proves authority/classification/receipt parity for its closed controls,
  not physical semantic candidate membership, Take 20's destroyed resolver or
  failed page, scale, or ceremony readiness. The next boundary is production
  physical candidate-plan/provider membership. No rerun, freeze, scale/SLO,
  release, or Epic 41 progression follows.
- The physical-provider witness now installs one real Git-backed candidate-v4
  generation under the production candidate root and replaces the synthetic
  caller plan with `candidatejob.Provider` plus
  `candidate.OpenCallerPlanContext`. The first missing-root refusal was a
  fixture setup omission, not a product defect. The corrected run binds the
  store pointer's manifest digest and control revision, exposes one immutable
  one-record caller leaf, replays it for both protocols, settles both pairs,
  and preserves current exact Caller Map parity. The source-free record is
  `caller-terminal-physical-provider-witness.json`
  (`sha256:e1b73fcc2d783d4d0c90158f7562bb672f1c5726c962b84d2b0c22a77dbd6bd0`).
  It clears the small zero-descriptor physical-provider/member seam, not the
  retained 96-leaf physical distribution, descriptor-present Git-blob path,
  Take 20's destroyed state, scale, or ceremony readiness. Production behavior
  is unchanged. If diagnosis continues, use a provider-only 96-leaf control or
  the descriptor-present execution seam; do not start another ceremony. No
  rerun, freeze, scale/SLO, release, or Epic 41 progression follows.
- The provider-only physical-distribution diagnostic now builds 261,769
  deterministic Git paths through production candidate-v4 and reopens the
  exact store pointer through the narrow production provider. It retains 96
  immutable leaves—32 at six prefix bits and 64 at seven—then replays all 96
  once for gRPC and once for Thrift: 192 leaf reads and 523,538 exact record
  visits with matching replay digests. The source-free receipt is
  `caller-provider-96leaf-physical-distribution.json`
  (`sha256:48e1b1928cb167611577017f155c4b6ced5d858787e3fc58441c877db024cdc4`).
  The earlier 262,145-record synthetic shape does not establish a physical
  leaf count; this deterministic physical path family produces 98 leaves at
  that cardinality. The retained exact 96-leaf rerun measured 47.725s build,
  0.680ms provider open, and 1.879s for both replays, as observations rather
  than ceilings or an SLO. This clears only provider multi-leaf distribution,
  not descriptor-present resolver/Git-blob execution, Take 20's destroyed
  state, scale, or ceremony readiness. Move next through that descriptor-
  present pair-execution seam; do not start another ceremony. No rerun,
  release, Epic closure, or Epic 41 progression follows.
- The descriptor-present physical-pair diagnostic now builds a real seven-file
  Git commit into four candidate-v4 leaves, materializes a current one-
  descriptor gRPC catalog from exact declaration/generated authority, selects
  the one-record consumer leaf through the production provider, and runs
  `ExecutePair` with its default Git reader. The pair reads exactly one
  121-byte consumer blob, emits and rereads one exact `CALLS_OPERATION`, and
  records zero abstentions, compact coverage, or out-of-leaf reads. The
  source-free receipt is `descriptor-present-git-blob-pair.json`
  (`sha256:1952ebce6ed4b0b3dcafa35962b1375a65565b625525ac70551c4f8555d7288e`).
  The retained rerun measured 66.0ms candidate build, 66.8ms resolver build,
  0.426ms resolver open, and 18.0ms pair execute/seal as observations, not an
  SLO. This clears only descriptor materialization, physical leaf selection,
  bounded Git read, direct scan, artifact install, and reread. It does not
  prove worker outcome/admission/publication/product parity, multi-descriptor
  or Thrift behavior, Take 20's destroyed state, scale, or ceremony readiness.
  If diagnosis continues, compose this exact pair through those downstream
  production boundaries; do not start another ceremony. No rerun, release,
  Epic closure, or Epic 41 progression follows.
- The composed descriptor-present diagnostic now publishes current
  observation-v2 plus the exact required gRPC domain root, retains its
  zero-partition `unavailable_prerequisite` state as an explicit usable gap,
  and drives the real managed Git mirror and all four physical caller pairs
  through the production worker. Six turns including the no-op leave four
  successful outcomes, four artifacts, admitted/current complete authority,
  one resolved result, five abstentions, and no refusal or compact coverage.
  The shared reader independently rederives the same canonical upstream
  authority, and authorized exact Caller Map returns one current
  `resolved_caller` row with exact operation, lineage, object, and blob
  identity. The source-free receipt is
  `descriptor-present-product-parity.json`
  (`sha256:a11683cf3a3ab77800de66fec23970182e34df6edd54763c2c683b1588b67ede`).
  This clears the small descriptor-present worker/outcome/admission/
  publication/product seam, not its composition with the retained 96-leaf
  physical distribution, Take 20's destroyed state, Thrift/ambiguity, scale,
  or ceremony readiness. No production path or cost changed. If diagnosis
  continues, combine descriptor-present execution with the retained physical
  multi-leaf shape before any fresh ceremony decision. No rerun, release,
  Epic closure, or Epic 41 progression follows.
- The descriptor-present physical multi-leaf diagnostic now carries 261,769
  caller records through exactly 96 production-built leaves. One real resolved
  consumer lands in leaf 0. Descriptor presence disables the empty-resolver
  compact path, and the production worker then reaches 100,245 exact
  abstentions against the 100,000 generation limit after 38 successful pair
  artifacts. The remaining 58 pairs receive one closed
  `caller_generation_admission` / `caller` / `limit` /
  `caller_generation_abstentions` refusal; terminal admission creates no
  complete pointer. The shared reader and authorized exact Caller Map expose
  the same failed generation, complete 96/38/58 progress, and refusal scalars.
  The source-free receipt is `descriptor-present-96leaf-product.json`
  (`sha256:17512e7d9c8f46c312051bcfaf27a57d08a10df8662e7f70755475f1d596736d`).
  This classifies the scoped caller terminal and selects a reduce-first
  correction, not a higher bound: compact only descriptor-present pairs that
  complete their scan with zero caller or unresolved facts into count-bearing
  coverage; retain result/unresolved pairs in full. Historical schema,
  candidate/gap counts, recovery, publication/product parity, maximum-shape,
  and cost tests must pass before a fresh scoped rerun. No ceremony, scale/SLO,
  release, Epic closure, or Epic 41 progression follows.
- The versioned reduce-first correction and scoped rerun now pass. V3 compacts
  only a descriptor-present pair whose complete exact scan emits zero resolved
  or unresolved caller facts; it emits one pair/member-bound coverage-v2
  record with exact no-direct/gap counts and retains source-read count/bytes.
  Result-bearing and unresolved pairs remain fully materialized. Historical
  V1/V2 bytes remain exact, and existing startup reconciliation queues a V3
  successor before retiring a V2 current pointer. The unchanged 96-leaf
  physical run settled and succeeded 96/96 pairs, admitted/published one
  result, 4,055 abstentions, and 95 coverage records covering 257,713
  candidates, then returned the one exact current Caller Map row with matching
  progress and aggregate scalars. The source-free receipt is
  `descriptor-present-96leaf-product-v2.json`
  (`sha256:43e3a82e1c3897bd62f14150a1c0d9352d396030cc4f0bd1a1959f1f282b029b`).
  The scoped refusal is closed; T40.13/Epic 40, scale/SLO, Take 20, ceremony,
  release, and Epic 41 remain unclosed. Independent review is next before any
  separately authorized fresh-ceremony freeze.
- Independent review then found two V3 receipt-consistency holes and two stale
  V2 witness generators. The correction makes every current compact receipt
  name its reason, rejects source reads/bytes for no-resolver coverage at the
  receipt and store boundaries, embeds zero-fact source bytes in coverage-v2,
  and verifies exact artifact/receipt byte agreement. The partitioned and
  physical-provider opt-in generators now skip as retained V2 evidence;
  unknown future input-only abstention reasons preserve materialized output.
  The documented 96-leaf command now explicitly uses a 70-minute outer test
  timeout around its 65-minute diagnostic parent. No production bound or
  authority claim changes, and no ceremony/release/Epic progression follows.
  The corrected exact 96-leaf rerun subsequently passed 96/96 with unchanged
  current publication/product scalars and byte-identical source-free receipt.
- Independent re-review authorizes one fresh `t40r1-neutral-21` freeze after a
  custody correction. Pre-correction V3 commit `ab5f28f` was exposed through
  pushed `main` from 2026-08-15 18:12:14 to 20:12:06 -0700, superseding the
  earlier “unpushed” statement, but project custody records no deployment,
  startup, ceremony, or durable execution in that interval. Unknown custody
  is fail-closed pending a separately reviewed purge/rebuild; the ceremony's
  creation-exclusive isolated directory is eligible. After this ledger lands,
  freeze must bind the exact resulting `main` commit and corrected 96/96
  receipt `sha256:43e3a82e1c3897bd62f14150a1c0d9352d396030cc4f0bd1a1959f1f282b029b`.
  Execution remains separately approval-gated. Pilot/design-partner need for
  the 96-leaf shape or a charter decision changing the 100,000 abstention
  ceiling invalidates the freeze and requires re-review; no release, scale/SLO
  claim, T40.13/Epic 40 closure, or Epic 41 progression follows.
- `t40r1-neutral-21` executed and stopped at the exact semantic four-hour
  deadline with 266 pending, one running, five succeeded, and zero failed of
  272 materialized extraction partitions. All six observed handlers completed;
  the sixth settlement and concurrent expansion hit SurrealDB write conflicts,
  after which the single repository token never recovered. The correction
  gives every schedule transaction bounded conflict retry, separates reaping
  from expansion, bounds scheduler store calls, reconciles ambiguous
  completion, and stamps fresh V14 freeze dates. A real surrealkv diagnostic
  settled the exact 272/272 one-token shape with zero leaked token or surfaced
  error while recovering 21 expansion conflicts. The fresh exact semantic
  production-path diagnostic at source `abbd218` then completed all 272
  extraction schedules and 272 partition timings, recovered one store
  conflict internally, and emitted no `completion_failed`; it was deliberately
  stopped after that scoped boundary while downstream Caller publication
  inspection continued, so it is not a full-fit pass. Independent review is
  next; another ceremony is not authorized.
- `t40r1-neutral-23` moved the production boundary upstream of the repaired
  scheduler: semantic extraction completed and scheduler-settled all 272
  partitions with no failed or terminal-refused execution. It then retained
  one caller-generation 404 for roughly 3.5 hours. The frozen corpus has Go
  calls to `/neutral.Service/Ping` but no matching operation declaration, so
  the exact Caller Map probe added at `2fb09a0` correctly returned endpoint
  404 only after publication became current and the ceremony misread that as
  pending. An authorization-fenced, declaration-independent, 32-KiB caller
  generation progress route now supplies the exact state and bounded partition
  projection plus digest/count scope authority while Caller Map keeps its 404
  contract. The observer accepts only current all-success authority, retains
  its digest across revalidation, and tests the admitted maximum response shape.
  Neutral-23 remains immutable `unclassified` evidence; another
  ceremony still requires separate freeze review and execution authorization.
- `t40r1-neutral-24` completed all 272 semantic extraction schedules and
  reached current caller authority, then retained a missing relationship root
  until the four-hour deadline. Exact production projection pins two earlier
  deterministic Kafka fences: both fixed logical buckets contain 65,536
  postings against the old 50,000-member limit, and their 147,324,928-byte
  resident charge exceeds the old 128-MiB Kafka fence. The current member
  policy now admits exactly 65,536 while the historical 50,000 policy remains
  readable, and the relationship Kafka charge is 160 MiB within the unchanged
  one-GiB worker class. The scoped Kafka-to-relationship diagnostic published
  all 131,072 postings/projections and complete relationship authority.
  The partitioned schedule binds the exact builder policy so a duplicate
  same-policy reconcile retains a closed refusal while a policy change creates
  a recovery target; historical v2 bindings remain valid. Deterministic Kafka
  limits settle terminally, and an absent relationship root
  now consults bounded source-free schedule progress so active remains pending
  while exhaustion stops immediately. Neutral-24 remains immutable stopped
  evidence; focused/race/docs gates and independent review precede any request
  to integrate and authorize a fresh ceremony.
- `t40r1-neutral-25` passed both cold profiles and structural warm-noop, then
  stopped honestly during structural delta B as unclassified
  `extraction_job_terminal`. Its final extraction schedule was nevertheless
  exact current: 1,956/1,956 successful partitions, zero pending/running/failed,
  and 9/9 current domains. The latest repository-keyed extraction job had
  failed at attempt two, and the observer incorrectly gave that untyped,
  generation-unbound queue projection precedence over the generation-bound
  schedule. The signed tuple reproduces the exact terminal probe digest
  `sha256:d4703c2d327d13d0116fb2795774cb3caf21c8d98ac8c91ab163777bf7c05600`.
  Typed refusals and settled failed schedules remain terminal; an ordinary
  failed job is pending only beside active work, non-authoritative once the
  schedule is fully current and the existing exact downstream authority checks
  can run, and conclusive (typed terminal, confirmed on a second identical
  probe) in every other schedule state so a dead pipeline stops in seconds
  instead of pending to the ceremony deadline. Fresh plans, observations, and
  receipts advance to V15 for that precedence; V14 retains its historical
  job-first classification and validation, receipt coherence checks are
  outcome-restricted, so neutral-25 and every earlier
  signed receipt remain byte- and semantics-compatible. Safety and production
  bounds are unchanged. Neutral-25 remains immutable and does not pass
  retroactively; independent review precedes integration and any fresh
  freeze/execution request.
- `t40r1-neutral-27` again passed both cold profiles and structural warm-noop.
  Structural delta B then advanced from relationship pending to a stable
  generic relationship-control error and stopped at the four-hour deadline.
  The signed V15 package
  `sha256:291336d632150b1c0101da65ab2621f7c410d218a08ef53da1d065c5c2a1a758`
  proves the boundary but cannot select the destroyed private root/schedule
  condition. V16 closes the evidence gap prospectively: relationship probes
  retain a closed current-control/authority/successor class, pair absent or
  mismatching roots with bounded schedule state, invalidate the extraction
  scan once per new root generation, and require two identical samples before
  sealing a non-refusal terminal. V15 and earlier receipt bytes remain exact;
  safety and production bounds are unchanged. Neutral-27 remains immutable
  `unclassified` evidence. Focused/race/docs gates and independent review
  precede any request to integrate and authorize a fresh freeze.
- A stacked production liveness correction closes three lock-wait exposures
  before that fresh request: extraction releases its repository/source lease
  after durable result installation and before publication fencing; artifact
  reconciliation aborts its shared-fence audit after one 250-ms busy
  repository-lock probe; and relationship mutation acquisition uses 25-ms
  probes under a five-second overall deadline so the scheduler can defer the
  same chunk without consuming an attempt and return the repository-wide token
  to another ready stage. Runtime sync cleanup uses the same non-consuming
  ordinary-job deferral on a busy repository probe, while direct startup audits
  remain fail-closed. Deterministic tests cover the exact lock order and
  relationship-to-extraction token yield. This
  is prospective hardening, not a retroactive diagnosis or gate pass;
  independent review and explicit integration/freeze authorization still
  precede a new ceremony identifier.
- `t40r1-neutral-28` passed cold, warm-noop, delta B, and return A on exact
  V16 source `26ca6d7e0375eb82be8731a4a6779a88107b8d86`, then stopped
  `unclassified` during interruption. Its signed source-free package is
  `sha256:ba1a583b08494d932ee1e769161e1e4ee9343720b72d8fc30b26245f98597f5b`.
  V16 retained no interruption substage and its passive ephemeral-control scan
  did not itself trigger new work or prove an active durable worker, so the
  evidence cannot choose a backup, restore, discovery, stop, or restart cause.
  V17 prospectively replaces that ambiguity: after exact-A restore it commands
  A→B, selects one exact B-bound extraction lifecycle start whose current store
  lease is still running, stops there, returns B→A offline, and requires exact A
  after restart. The receipt retains only the closed substage and source-free
  stage/generation/chunk/attempt/wall trigger plus its verified non-running
  post-restart fate. A settled exact-B schedule with no selectable lease seals
  `interruption_trigger_unsatisfiable` without a 90-minute wait, even beside a
  stale prior-revision lifecycle start. V1–V16 bytes and validation,
  V16 relationship classification, every safety ceiling, and every production
  bound remain unchanged. Focused/race/docs gates and independent review
  precede any request to integrate or authorize a fresh freeze.
- `t40r1-neutral-29` is immutable V17 `unclassified` evidence: its verified
  package `sha256:4ba484f9b22902edda41179d0b790cec018c2ecc12fa7baaed66049c8315fcd8`
  stopped at `interruption/active_lease_wait` without selecting a trigger, so
  it cannot distinguish an upstream B stall, an absent extraction schedule,
  or a lifecycle timing gap. V18 keeps V17 historical semantics closed, makes
  the exact current extraction schedule the read-only discovery authority,
  and seals a bounded last exact stage/class/digest when no lease is selected.
  Terminal, deadline, and completed/settled-no-lease outcomes are distinct.
  The readers/cursor/inspector are now pre-armed before A→B, the 250-ms exact
  selector continues while one inspector runs independently, and stale-worker
  uses the same store authority. A fresh-repository production-binary rehearsal
  selected the lease and then exposed a failed B extraction schedule during
  interruption return-to-A; that production stale-authority retry defect is the
  next stacked blocker. Merge, freeze, and execution remain separately
  authorized steps.
- The stacked prior-gate closure now passes the opt-in real production-binary
  rehearsal across semantic interruption/restore, structural A→B→A/restore,
  and deterministic stale-worker fencing in one process. It closes stale
  extraction schedule ownership, retained whole-search reactivation, stale
  caller pointers, restore-time restartable schedule/root residue, and retry-
  shaped current progress validation. Fresh ceremony contracts advance to V19;
  the result is rehearsal evidence only until an exact integrated V19 freeze
  and fresh ceremony pass.
- `t40r1-neutral-30` then passed cold, warm-noop, delta-B, and return-A before
  stopping after interruption restart convergence: extraction `RunID`
  provenance was hashed into resolver declaration-set, generation, and
  manifest authority, rekeying caller and relationship authority for
  byte-equivalent A content. The resolver v2 correction keeps exact RunID
  provenance integrity while exposing a separate RunID-independent semantic
  authority digest to caller and relationship consumers; downstream authority
  v2 closes the independent RunID-sensitive upstream-digest path found by the
  same audit. Its supported resolver v1→v2
  migration retires current resolver/caller pointers and rebuilds through the
  existing candidate startup fan-out; retained v1 evidence stays historically
  valid. Neutral-30 remains immutable stopped evidence. Integration, a fresh
  freeze, and execution remain separately authorized; T40.13 and Epic 40 are
  not closed.
- `t40r1-neutral-31` is immutable V19 stopped evidence at exact source
  `5434bb382182251f356040eee15ac8766e2292d2`. Structural cold settled
  extraction but remained at caller generation until the four-hour deadline.
  A production-binary rehearsal proved the caller pairs and admission were
  complete while the store's private V1-only upstream validator rejected the
  canonical downstream-authority V2 envelope. Caller publication now uses the
  shared V1/V2 validator, and a real store test proves a non-empty V2 authority
  commits and reopens. Fresh schemas advance to V20, whose complete/all-success
  but missing/stale caller projection stops only after an identical second
  five-second probe. Earlier schemas remain historical. Neutral-31 does not
  pass retroactively; integration, freeze, and execution remain separately
  authorized, and T40.13/Epic 40 are not closed.
- The pre-freeze caller audit proved the existing candidate→resolver→caller
  startup chain repairs the exact pointerless failed neutral-31 shape and that
  current caller callbacks replay relationship reconciliation after a transient
  failure. It also found a production maximum-shape mismatch: a valid
  64-domain downstream authority is 138,832 bytes, above the former 64-KiB
  caller-store ceiling. Authority validation, caller identity, and publication
  now share a 256-KiB limit; real-store tests cover maximum V2 and historical
  V1 publication. The installation-wide scalar startup inventory can still
  materialize all pointer summaries at once, so its theoretical 16-GiB
  all-maximum authority envelope is recorded as a separate capacity follow-up,
  not evidence established by the one-repository T40.13 ceremony.
- The pre-ceremony readiness review swept every historical failure class and
  closed six verified blockers before any fresh freeze. Production: the job
  runner's heartbeat now tolerates transient store errors until `StaleAfter`
  (the post-c21 scheduler policy applied to the generic queue), and the repo
  row carries a caller-leaf job projection on `/api/repo-status`. Fresh
  ceremony schemas advance to V21: an active caller job holds every caller
  terminal (a live publisher's requeue window repeats the probe exactly; the
  projection is written by every creation path including the domain
  transactions), a settled-failed caller job with partial pairs is a typed
  terminal instead of a four-hour pend, and the wait records the caller job
  projection under detail-V17 coherence in both wait validators. Harness:
  the V21 relationship semantic digest (v2 label) clears upstream
  RunID/provenance and the six component transition digests so
  interruption-restart re-mints cannot re-key the exact-authority gate,
  while frozen V19/V20 contracts keep their derivation; stale_worker arms
  the rehearsal's mutation-lock + diagnostic-fence order with bounded
  re-selection so `stale_fenced` is reachable; V21 deadline/cancel/
  server-exit stops may retain an unconfirmed terminal probe at the three
  confirmation-window stages (V15..V20 semantics stay closed); and a stopped
  observation validates before custody is destroyed — unsealable stops fail
  closed with custody retained, an executed marker refuses re-execution
  against retained custody, and the ceremony wrapper preserves it for the
  reviewed purge. Recorded follow-up: death upstream of caller-job creation
  (a dead resolver-catalog job) still pends the caller wait. V20 and
  earlier bytes remain exact. Integration, freeze, and execution remain
  separately authorized; T40.13 and Epic 40 are not closed.
- The resolver-plane projection closes that recorded follow-up before any
  freeze: the repo row carries a creation-linked resolver-catalog job
  projection written by the generic queue and all seven domain fan-out
  transactions (coalesce repairs pre-cutover rows), caller-generation
  progress v3 returns it beside the caller projection in the same bounded
  read, and V21 caller classification holds every caller terminal behind an
  active resolver job while sealing `caller_generation_terminal` in seconds
  when the resolver job settled dead before minting the successor — with the
  same active-over-dead precedence and detail-V17 receipt-fence lockstep in
  both wait validators. Death upstream of the resolver job itself remains
  visible through the extraction plane's existing job projection and is the
  recorded residual boundary. V20 and earlier bytes remain exact; nothing
  here authorizes integration, a freeze, or execution.
- The V21 freeze-readiness correction makes the caller stop evidence exact.
  Caller progress v2 includes the repository-keyed live caller-job projection,
  so the harness no longer performs an additional installation-wide
  `/api/repo-status` request on every caller tick. The receipt records digest
  validity, complete pair scalars, at most 32 typed refusals, and job state;
  its terminal/refusal validators use the same mutually exclusive predicates
  as the live classifier. Existing pre-cutover pending caller jobs repair the
  repo projection transactionally when coalesced, and the custody execution
  marker is written atomically only after read-only preflight passes. V1–V20
  receipt semantics remain historical; integration, freeze, and execution
  remain separately authorized.
- Neutral-32 reached interruption recovery verification for the first time and
  exposed a harness/lifecycle retention race, not an unrecovered production
  lease. The restarted server reaped the exact B-bound chunk, then two A
  extraction incarnations and the five-second pressure lifecycle sweep moved
  its retired schedule beyond the retained-two window before the harness
  looked for the row after full convergence. Fresh schemas advance to V22:
  the selected row contributes its exact schedule digest, recovery is verified
  immediately after restart readiness, and an absent chunk is `collected` only
  after two consecutive one-second-separated fenced exact-schedule reads prove
  that digest non-current beside a distinct current successor, and absent or
  closed. Missing-current,
  current/active, moving, mismatched, unreadable, or still-running
  authority continues to fail closed. Restart convergence and the partial-state
  oracle follow recovery; two bounded generation-lifecycle owner snapshots
  retain latest-cycle scanned/deleted/backlog facts without a cumulative claim.
  V17–V21 ordering and receipt semantics remain exact. Neutral-32 stays stopped
  and cannot pass retroactively; integration, freeze, and execution remain
  separately authorized.
- Search, derived observations, extraction domains, service state, and
  relationship roots remain separately visible authorities. A failure in one
  cannot erase or relabel a valid sibling plane.
- Existing per-service/path/fan-out limits and v1/v2 bytes remain exact.
  Aggregate bounds move only in their named measured ticket, with pre-growth
  refusal, maximum-shape, recovery, lifecycle, and steady-state-cost tests.
- Epic 42 freezes individual source transitions and proves convergence; it does
  not measure sustained commit velocity, queue catch-up, or freshness under a
  commit cadence. Those remain target operating evidence for a separately
  authorized successor to the stopped T39.2 operating gate.
- The retained unfrozen private diagnostic authorizes no target rerun. Every
  neutral receipt denies target SLO, supported customer scale, accuracy/completeness,
  release, migration completion, and decommission safety. `GATE2-V2` remains
  `NOT_ESTABLISHED` and `DO_NOT_RELEASE` remains in force.

## Gated product work

The next T40.R1 freeze is fenced by fresh V23 ceremony semantics. A restarted
lifecycle runner completes a process-observed owner cycle before its one-hour
idle; late relationship re-mints are compared through stable semantic
authority and adopted; prepared workspace allocation is charged before the
pressure phase; collection and pressure-entry deadlines are typed; stale-worker
can observe reaper recovery or exact retired collection after a failed
completion write; lifecycle vocabulary
drift fails promptly; authorized-query operational failures retry inside a
closed bound and retain source-free endpoint diagnostics; and archive direct
recovery keeps precedence over every inner cause. V1–V22 execution and
receipt semantics remain frozen. This hardening does not authorize a freeze,
ceremony, release, or scale/SLO/accuracy/completeness claim.

The V23 post-review fence additionally preserves bounded lifecycle progress on
an error owner, seals correlated authorized-query/measurement failures,
restores frozen unauthorized-probe classification, separates substantiated
pressure entry from unclassified pressure recovery, and requires a closed or
corroborated-collected interruption fate rather than accepting reclaimable
`pending`. stale-worker consults exact retention only after
`completion_failed`, and V1-V22 evidence semantics remain unchanged. A fresh
freeze still requires the complete corrected gate; this row authorizes none.

Neutral-33 proved those V23 seal and decision fixes, but exposed an
unsatisfiable interruption proof: it checked before B-schedule supersession
while refusing the scheduler's correct pending-stale, unleased recovery shape.
Fresh V24 accepts that shape only as twice-observed `requeued` evidence bound to
the exact trigger attempt; priority-zero, leased, running, or single-sample
rows still fail closed. V22 and V23 remain historical. No freeze, execution,
release, or scale claim is authorized by this correction.

The subsequent full-ceremony audit found that V24's eight-hour review wall
cannot fund all twelve measured phases and that content-addressed extraction
schedule reuse makes stale-worker's A→B→A transition unschedulable. Fresh V25
uses a twelve-hour ceremony-only review ceiling, predecessor-bound operational
schedule identities, and a measured 72-GiB pre-pressure custody projection
that refuses an unsuitable host before execution. It also validates the full
receipt before custody destruction, retries transient lifecycle/metering
failures inside existing bounds, corroborates heartbeat-loss recovery, and
makes source-free sealing resumable. These are feasibility and evidence
integrity corrections, not a scale pass, SLO, production-bound increase,
freeze, execution, release, or Epic-40 closure authorization.

Neutral-34 then advanced through V24 requeue recovery and exact return-to-A,
but stopped at interruption partial verification on an orphan relationship
`.stage-*` directory. Late relationship fence, extraction-pin, and pre-commit
publish failures now abort their unpublished stage immediately; successful
publish remains immutable and the one-hour lifecycle sweep remains only a
fallback. This closes a production artifact-hygiene defect without changing
the V25 schema, gate clock, authority, scheduler, or release posture.

The subsequent production/harness audit closes the cheap-testable failure
boundaries: full lifecycle cycles retain backlog cadence after any owner error;
all relationship component stages and pre-install pins have immediate bounded
cleanup; V25 source/tool execution closes ambient Git/Go controls; its total
clock starts at executor entry; concurrent Execute/resume is serialized; shell
signals and cleanup refusals retain private state; incomplete preparation does
not authorize deletion; and teardown has a durable resumable checkpoint before
custody destruction. Prospective freeze also checks the exact ceremony
filesystem against V25 pressure growth and atomic evidence operations. V1-V24
remain historical.

The same audit therefore refuses freeze. Process sessions are only in-memory
and a one-shot process inventory cannot prove descendant absence after
SIGKILL/OOM, PID reuse, session escape, or fork/exit churn; a stable reviewed
supervisor/sentinel or equivalent external proof is still required. Frozen host
digests also do not bind each later executed path, private binaries are not
reverified across restarts, and HOME/module/control caches remain ambient. The
shell serializes supported operations, but direct Prepare/Cleanup/Destroy calls
still lack one shared run-root lock and can race custody mutation. The
review host initially failed `go mod verify` on a modified shared module-cache
directory and its V25 72-GiB projection missed the below-80% watermark by about
4 GiB. Explicit cleanup removed the orphan test server and rebuildable Go
caches, restored module verification, and recovered about 45 GiB; the exact
prospective filesystem check still runs at every freeze. The remaining
structural gaps are direct refusals, not bypass candidates.
No freeze, ceremony, release, T40.13/Epic-40 closure, bound/topology change, or
scale/SLO claim is authorized.

T40.13a now closes fail-closed process sampling without changing a public wire
or V1–V24 behavior. V25 accepts only complete 128-KiB/two-second snapshots,
retains one bounded failure cause and count, and validates each accepted row's
kernel start identity, PPID, and normalized class. It keeps only 128 active
descendants and three counters and serializes an in-flight sample against phase
reset. The root binds synchronously before its sole `Wait`; the concurrent
handoff is reconciled before a root-absence decision, and a missing live root
still fails. Startup adds one root kernel read and one initial snapshot; steady
state performs at most one snapshot plus 129 bounded kernel-record reads each
250 ms, with an 8,192-row/8,192-sampled-lifetime phase ceiling and no
production-path cost. The one-second allocation sampler likewise retains one
cause and scalar count. Sanitized command failures retain both sampler
sentinels and cannot substantiate a V25 recovery decision. A `ps` candidate is
not every-fork proof; same-token reuse, escape, and hard-death absence remain
T40.13c.

T40.13b now closes cooperative cancellation and shutdown truth without claiming
durable descendant absence. Signaled/forced command exits and initially
surviving sessions keep a sticky unproven sentinel; incomplete V25 Prepare,
preexisting `.preparing` custody, operator cancellation, external parent
deadlines, and failed real-binary stops retain their controls and diagnostics.
The distinct frozen total-wall cause remains sealable. The shell forwards INT/TERM/HUP to
the tracked Prepare/Execute process group and suppresses cleanup, receipt, and
seal work. Execute publishes no terminal evidence once cancellation or shutdown
uncertainty is observed; if cancellation first becomes visible after deletion
starts, the durable checkpoint and shell operation state remain authoritative.
V1–V24 remain historical, and no production path or public schema changes.

T40.13c now closes durable hard-death descendant supervision for V25 on Darwin
and Linux. A token-bound sibling control is atomically created before the first
operation child; its crash-released controller lock and inherited kernel lease
make descendant drain independent of PID, session, and intermediate lifetime.
Only the owning controller may record drained/terminal state, so a hard-dead
controller becomes live while a descendant holds the lease and indeterminate
afterward, never falsely absent. Exact restart inspection is O(1), finalizer
children stay inside the lease, and teardown deletes custody and proves terminal
drain before retiring supervision. The external prepared/checkpoint controls
remain authoritative until exact retirement is durably confirmed, then are
removed. The supported shell prebuilds direct V25 Prepare, Execute, Cleanup,
and receipt roots; full process-launching regression/rehearsal suites remain
branch gates rather than ceremony-preflight work. On Darwin, four isolated
opt-in gates passed for Go-run transitive inheritance, direct
`zoekt-git-index`, Phebs-to-Surreal hard-death inheritance after sampler
shutdown, and direct Phebs backup/restore roots. These are branch evidence, not
independent proof of every compiler/linker/indexer/restore descendant and not a
rehearsal or ceremony pass. Exact receipt resume may finish terminal retirement,
but any supervision residue after that recovery blocks further publication and
seal. V1–V24 retained bytes and supported CLI flow remain historical; direct
legacy Destroy has stricter symlink and stable/retiring/retired
V25-supervision refusal. Production paths gain no work, and no freeze or
ceremony is authorized.

T40.13d is complete. Every V25 custody mutator now shares one persistent
crash-released run-root lock between direct APIs and the supported shell,
acquires it before custody/output admission, and revalidates bounded exact
plan, prepared, cleanup-control, or checkpoint bytes under that lock. Prepare
also refuses prepared output inside custody or the reviewed module checkout,
and its CLI no longer decodes the plan separately. Execute checkpoints bind
the prepared digest, while a no-checkpoint Resume is read-only unless a final
observation is already settled. Historical V1–V24 bytes and supported paths
remain compatible.

T40.13e is complete. V25 plan bytes now bind source-free digests of every
canonical host-tool path, while Prepare, Execute, and resumed teardown retain
the matching private paths and invoke them directly. Go is rehashed before
each private build command; Git core is rehashed before every source export,
authoring, checkout, and revision command; the exact SurrealDB path and digest
are passed to each private server. The four built private binaries form one
bounded digest snapshot that is rechecked before every serve, backup, and
restore launch; Phebs also rechecks exact SurrealDB identity immediately before
start and exact zoekt, focused-index, and Buf identities immediately before
each child launch. The supported shell retains and
rehashes its exact Go, Git/core, and SurrealDB tools plus all five prebuilt V25
commands across run-lock re-exec. Replacement, symlink, and PATH drift fail
before launch mutation. Full Go/Git tree hashing is fixed to admission and
terminal snapshot checks, never a poll or phase loop; later teardown checks
rehash only four executable files. Historical V1–V24 bytes remain exact.

T40.13f is complete. Fresh V25 prepared authority now digest-binds one
canonical custody-local execution-control manifest. Authoring, source export,
private module/build work, server/recovery launches, and restarts use only its
private HOME/XDG/temp/cache paths and reviewed Git exec path; ambient Go, Git,
HOME, module, temp, PATH, and shell controls are absent. A fresh module cache
is verified and hashed under the existing 100,000-entry/2-GiB tree bound,
compared once after offline builds, and removed with the un-hashed build cache
before runtime. The shell now builds eight exact commands from fresh private
caches, including the returned-bundle inspector added by T40.13g, removes both
caches, reopens one small digest-bound control across lock re-exec, and cleans
only its owned ceremony-root directory.
Historical V1–V24 execution behavior remains unchanged.

T40.13g is complete. A returned package is parsed as untrusted input within
fixed compressed, expanded, entry, type, and per-file bounds before any output
is created. Verification requires a reviewed signer fingerprint or package
digest supplied out of band; the bundled allowlist and sidecar cannot authorize
the package. The authenticated checksum manifest must name exactly its eight
canonical evidence files before they are opened, and the same trust root binds
the frozen plan identity. One owned temporary extraction root is removed on
success, error, or signal.

T40.13h is complete. Existing Ed25519 private/public files must derive the same
canonical public identity before freeze or seal. The three final seal files now
form one authenticated resume transaction: exact manifest and checksum stages
are validated against the frozen run, the checksum signature is authenticated
before publication, and the existing promotion helper syncs each stage and
every parent-directory transition. Zero-, one-, two-, and three-promotion
crashes converge to the same retained bytes; a differing final authority is
never overwritten, while an invalid interrupted non-authority stage is durably
discarded and regenerated. Only the exact ten-file result can verify as
complete.

T40.13i is complete. V25 private controls now share one no-follow regular-file
reader with byte-bound-plus-one admission and stable pre/open/post identity;
their typed decoders require canonical single-value bytes through EOF. The
supported driver uses a ninth digest-bound inspector for exact plan/envelope,
checksum, shell-control, and directory decisions, while live extraction and
custody scans use bounded descriptor enumeration instead of glob/full reads.
Historical V1–V24 plan/evidence bytes retain their prior decoder behavior.

T40.13j's overflow-safe ceremony arithmetic, T40.13k's complete
executor-admission accounting, and T40.13l's cost-first operator gates are
complete. The original T40.13 gate remains open for its clean exact commit,
bounded regressions, independent review, and separate authorization.

The full-gate review of `97576e3319b565ab3af3fb407b7a361e552ee974`
returned `FIX-FIRST` on two boundaries. The remediation now preserves both
operation and aggregation failures at every shared metric merge and preserves
an existing measurement error alongside incomplete meter inventory. It also
supersedes the earlier atomic “exact executed-tool” interpretation: V25 uses a
dedicated, single-operator host whose package, OS, tool, and other same-UID
mutation is explicitly prohibited from preflight through source-free
packaging. The shell driver is the only supported V25 ceremony admission path;
its commands require the fixed host-stability attestation before admission,
while direct `cmd/t4013-*` binaries remain low-level harness/library interfaces.
Path/content/tree checks remain bounded defense
in depth against pre-check and persistent drift; they do not prove kernel-
executed bytes after pathname verification. The Go inventory is only its
committed execution-core subset. The Bash interpreter/builtins and `awk`,
`basename`, `chmod`, `cmp`, `cp`, `date`, `df`, `dirname`, `du`, `env`, `find`,
`grep`, `lsof`, `mkdir`, `mktemp`, `pgrep`, `ps`, `readlink`, `rm`, `rmdir`,
`sed`, `shasum`, `sort`, `ssh-keygen`, `sysctl`, `tar`, `uname`, `uniq`, and
`wc` driver utilities are an enumerated trusted host TCB. Independent re-review
accepted exact clean commit `7696f047e8e936d96887af736c707991f494a94b`
with no critical, high, or medium finding, closing the code/review prerequisite
only. Full bounded regressions, real-binary rehearsals, the full
`internal/store` gate, a fresh unconsumed identifier, and separate freeze and
execution authorizations remain mandatory.
The exact-commit production-path rehearsal then refused the fresh 2.3-GiB
private module cache created by `go mod download all` under the unchanged 2-GiB
bound. V25 now hydrates only the exact admitted command dependency closures;
the four-tool closure measured 1.5 GiB and built offline without cache growth.
This correction requires a new exact clean commit, full gates, and independent
review before identifier selection or any separately authorized freeze.
The same rehearsal then exposed its pre-existing incomplete closed-host binding:
only Git-core was retained, so the source-free server could not receive exact
SurrealDB authority. The harness now reuses the complete V25 host observation
and plan-binding boundary before controls or builds. Corrected rehearsal and
independent review remain mandatory.
Real convergence then reproduced Darwin's `ps`-to-`kern.proc.pid` exit race.
T40.13a now permits at most two fresh complete retries only for a typed disappeared child,
under the same two-second deadline; all other identity failures remain sticky,
and failed attempts commit no evidence. This sampled-lifetime correction also
requires the corrected rehearsal and independent review.
The Darwin sampler correction closes those three rehearsal blockers without
widening retry or weakening identity equality. It replaces the split `ps` and
kernel-identity observation with bounded native parent traversal and one
coherent PID/PPID/start/class/RSS record per accepted process. A root-exit
marker crossing discards the whole attempt and permits exactly one fresh
handoff observation under the same two-second deadline; an already-observed
exit requires no descendants. Corrected real-binary, package, race, full
`internal/store`, and exact-clean-commit independent-review gates pass on
`afa297966f7129bf7930c0834e8808c3992f35c5` with no critical, high, or medium
finding. Integration, dedicated-host preflight, and separate freeze and
execution authorizations remain mandatory; no fresh ceremony identifier is
selected or consumed.
Neutral-35 subsequently consumed its exact V25 identifier and stopped honestly
after structural convergence because the sampler treated a coherent
same-PID/start-token executable-class change as impossible. Its sealed receipt
is `unclassified / failed_phase_measurement_unavailable`; teardown and the
source-free package verified, and the result establishes neither pipeline
failure nor scale success. T40.13m is complete on exact clean code commit
`97772bb69fba77feb06fa79317b401d1e0815575`: V26 models the event as one
bounded executable-image epoch with six fixed source-free directions, exact
plan/observation provenance, and source/destination epoch coherence while
leaving every identity, root, descendant, cadence, deadline, and cumulative
ceiling refusal intact. Complete exact package/race, real-launcher, readiness,
store, repository, and independent-review gates pass with no critical, high,
medium, or actionable low finding. Integration and exact-main dedicated-host
preflight are next. `t40r1-neutral-36` is only the nominal candidate;
identifier selection, freeze, frozen-plan review, and execution retain their
separate approvals.

Neutral-36 subsequently consumed its V26 identifier at exact main source
`acc5a23f046229c580b972bcbb0107f2f7062882`. Its signed source-free evidence
binds plan
`sha256:e2403ee87df84383e47b5b78a1f7fc1085425da3ec1b5af5f3214fa4e03ca9e7`,
observation
`sha256:141750ff0ae7da9af7e006bfb59cc260ff973abe02509e2e269474dea7c8d22d`,
receipt
`sha256:9d9ec605ad90ccd1010a920cb86c405656851349d85ccb0ac2243b18606e6ee6`,
and package
`sha256:e5ec0c04338b17d91064c160f34a1a78b6ba174773107bfd592d2bf80f0e0677`.
Preflight through return A succeeded. Interruption selected an attempt-zero
`extraction-partitions` chunk, restored source A, and stopped after 6,059,839
ms at `restart_start` with generic unsubstantiated
`failed_phase_measurement_unavailable`. The receipt does not retain the failed
data gauge or raw cause, recovery verification and later phases did not run,
and the result is neither a pipeline failure nor a scale pass. Teardown took
187,542 ms and retained neither derived data nor scratch source. The exact ID
and plan are permanently consumed; no private rerun is authorized.

T40.13n is now the only next scale ticket. Its implementation, corrected
bounded real-binary readiness rehearsal, exact-tree gates, and independent
exact-source review are complete. It requests integration only.
Fresh V27 accounting will carry one successful first-server raw end allocated
gauge through a private same-workspace one-shot boundary into restart, or take
an allocated-only baseline before launch when no boundary exists. Allocation
sampling and wall time begin at that prelaunch boundary; a failed prelaunch
creates no expected/active meter, while a launched server is tracked before
health. One optional path-free `data_measurement_failure` may retain only
schema `t4013-data-measurement-failure-v1`, `scope=custody`, an allocated or
logical gauge, `reason=deadline`, and the unchanged 30,000-ms deadline.
Archive/restore retains merged peak gauges rather than replacing them with one
terminal reading. Historical V1–V26 evidence remains exact, including explicit
`null` rejection at bounded observation/receipt/checkpoint decode; V27 receipt
decode adds one bounded canonical JSON re-encode/comparison to refuse duplicate
keys. Interruption
falls from 20 to 16 gauge boundaries (at most 60 to 48 `/usr/bin/du` attempts)
and archive/restore from 18 to 15 (at most 54 to 45); each boundary retains a
30-second cap. Readiness has five boundaries (at most 15 attempts/150 seconds)
and one additional private server launch/health cycle relative to its earlier
sequence. Ceremony server count is unchanged; one allocation sampler now begins
before the existing executable revalidation/launch and probes capacity at 1 Hz
during that bounded prelaunch window. The implementation, bounded regressions,
real-launcher, full internal/store, module, vet, lint, documentation, glossary,
shell, whitespace, and steady-state-cost gates passed on one exact tree.
Independent review found exact source commit
`b5d6b74da8644811c5e1bfffd658b73661797ee2` functionally clean; its one low
cost-record issue is corrected in source-identical documentation. Ben must
separately authorize integration. Only after integration may a
clean exact-main dedicated-host preflight precede fresh-ID selection, separate
freeze authorization, frozen-plan review, and separate exact-ID/digest
execution authorization. No completion, identifier, freeze, release,
T40.13/Epic-40 closure, topology/bound change, or scale/SLO claim exists yet.

The first V27 readiness attempt stopped honestly after 12 minutes of semantic
restart convergence. Read-only retained-state audit proved the product bytes
and all A extraction pointers were current, but the operational current row
still named a settled B schedule, so progress remained non-current with no
actor able to change it. This was not a measurement, timeout, or resource
failure. The shared extraction runtime now routes both completed-generation
reconciliation and exact-authority reuse through one schedule-coherence check.
A mismatched active or settled predecessor gets the existing fresh immutable
transition schedule for nonzero work. Zero-applicable authority instead retires
the exact mismatched current projection, keeps immutable history lifecycle-owned
and exact roots authoritative, writes no binding, and retains the established
`unavailable` progress state rather than fabricating a partition. Focused
active/settled and new/reused zero-work regressions supplement the exact
settled-B → reused-A crash/no-op regression and corrected rehearsal. Steady
exact active reuse is unchanged. Absent reuse adds a second
schedule query and no binding read; settled reuse adds that query plus two
pointer-sized binding reads across initial and repeated target resolution. On a
nonzero mismatch, reuse totals three schedule-query/binding-read pairs—two
before enqueue and one inside—while completed reconciliation totals two—one
before and one inside. Enqueue then adds one pointer-sized binding write and
one existing schedule transaction under the existing shard lock and chunk
limits. A zero-work mismatch stops before enqueue: reuse performs two pairs and
completed or new reconciliation performs one, followed by one exact
current/schedule point-read retirement transaction, active-only status update,
and current-row deletion. A concurrent successor makes it stale without
mutation. No API shape or persistent schema changes.

Exact-tree evidence includes the complete T40.13 package (97.258s), race
package (109.786s), real-launcher proof (60.902s), 20 repeated
V27/schema/accounting runs (248.065s), final semantic (124.67s), stale-worker
(31.30s), and structural (138.58s) readiness cohorts, and full
`internal/store` (1065.618s standalone; 1109.512s within an uncached repository
run). Every `internal/` package passed. An earlier host-native process-sampler
`EPERM` made one structural attempt invalid after healthy startup; the exact
tree passed its bounded rerun and no process survives. The extra repository
aggregate is baseline-red only on inherited T30.6m component budgets, Git-2.54
T32.3 retained bytes on the Git-2.50.1 host, and T32.4's pre-repin bindings;
all four assertions fail identically at the base commit. This ticket neither
claims `go test ./...` green nor reauthors those unrelated fixtures.

Neutral-37 subsequently consumed its V27 identifier at exact main source
`3d6ecf294e655c9121ea57cdec24b23b91a1cf4e` and plan
`sha256:52b6c9d519358d84c34cbdb5b49bc44eff22005298e4a281ed3a598d82896f5b`.
It ran for 317.565 minutes, proved the selected interruption lease was
requeued, and stopped at `interruption/partial_verification`; exact teardown
then left no derived or scratch-source custody. The reconciled controlling
signed attribution is
`recovery/direct_recovery_failed/p6_investigation/substantiated`. Its V27
evidence cannot identify which publication owner or partial kind remained,
prove simultaneous capture failure, or distinguish the partial-clear deadline
from a scanner error. Neutral-35, neutral-36, and neutral-37 are three distinct
outcomes: respectively the 63.325-minute V25 cold stop, the 327.939-minute V26
`restart_start` stop, and this V27 `partial_verification` stop. The V26 meter
defect predated neutral-35; no causal sequence in which each fix introduced the
next defect is established.

T40.13o is now the only next scale ticket. Its implementation guards the two
V27 typed-nil deadline paths; moves relationship/resolver cancellation before
the publication commit point and removes redundant full validation after a
marker exists; validates and atomically retires every raw generation, restore,
and sparse extraction stage before workers with a durable parent sync; and
advances fresh ceremony evidence to V28. Startup preserves bytes and
modification time and performs no deletion. Scheduled lifecycle alone promotes
retired stages that are at least 24 hours old or older than the newest two for
their repository and kind into collecting with a durable sync; collecting
stages then drain unconditionally across bounded turns and restarts. A
post-start raw stage remains untouched and makes completeness lower-bound. V28
may pair one closed owner with
`publishing_marker|stage_directory` only on a stopped
`interruption/partial_verification`. Its existing poll performs one bounded,
fixed-order six-root scan, exposes no path/raw error/content, and excludes the
candidate namespace from ceremony attribution. Production stage recovery still
owns package candidate residue. Publication transitions are cheaper by one
full validation. Startup checks cancellation before every raw collision
preflight and rename, syncing any changed prefix before return. Extraction
validation/retirement is one startup pass under one acquisition of the shared
lifecycle-mutation lock, capped at 2,000,000 charged work operations, stats,
and candidates, eight scanner-charged peak descriptors, and 510,000,000 name
bytes; the eight excludes the existing lock descriptor. It reads
names/types/stats, not contents, and deletes nothing.
Startup inventories at most 4,096 regular plus 4,096 sparse repository
namespaces and may retain those 8,192 bounded identities. Each lifecycle turn
acquires that existing shared lock once and holds it while inventorying at most
4,096 repositories in one publication or sparse phase.
Either path accepts at most 20,000 direct entries from one selected repository
directory and retains at most one additional entry only to detect overflow.
Each lifecycle turn also admits at most 64 stage candidates, sixteen removals,
256 stats including descriptor-open stats, eight peak descriptors, and 1 MiB of names.
A clean pass becomes exact/idle; raw post-start residue is lower-bound without
permanent five-second backlog. Eligibility and drain are lifecycle-only,
adding no product request/query, repository sync-tick, corpus/shard read, hash,
cache, worker, or child. No new lock primitive is added. New non-reused generation construction adds one
serial result-directory fsync per accepted domain, zero through 64, before the
existing final stage sync/rename. Reuse/no-op adds none; a failed rebuild retry
repeats that bounded work, restore's existing per-domain sync is unchanged, and
the new syncs extend the existing one-of-64 reconciler shard-mutex hold.

The pre-review tree passed 20 deterministic V28/typed-nil repetitions (1.495s),
complete T40.13 package (103.560s), full package race (113.820s), focused
publication race, real-launcher custody proof (62.074s), readiness, every
uncached `internal/` package including standalone `internal/store` (983.068s),
and module/vet/lint/docs/glossary/shell/whitespace. One 233.93s complete
readiness attempt was invalidated only when structural met host-native sampler
`EPERM` after healthy startup; semantic and stale-worker passed, no PID/session
survived, the diagnostic root remains retained at
`/var/folders/wc/7grj940960386yt8vjsvv4dm0000gn/T/phebs-t4013-readiness-403545186`,
and the one bounded structural rerun passed in 194.515s. The inherited
T30.6m/T32.3/T32.4 repository-aggregate fixture reds were not needlessly
duplicated; the required internal/store bar is green. Recorded independent
review of exact commit `704c2360e75e8a7d7068cbf3cd49b492a84cb50d`
reported critical/high 0, medium 1, and low 1; the cancellation and cost-record
findings above are corrected. Corrected-tree cancellation (20 repetitions),
extraction normal/race, lifecycle, command, and static/docs gates pass. Its two
structural confirmations were both invalidated after healthy `http_ready` by
host-native sampler `EPERM`; both diagnostic roots are retained, PIDs 79356 and
81088 are gone, and the bounded rule permits no third retry. Fresh review of
exact corrected source `710f66f440464c4dabf1723f98134cb941c07232` found
critical/high/medium 0 and one low lock-cost wording gap; source-identical docs
commit `c4dfdabbd594b5f841b92058923343382d6cf5aa` corrected it and passed exact
re-review with every severity count zero. Only a later host-clean structural
confirmation remains. No integration, identifier, rerun,
freeze, execution, release, T40.13/Epic-40 closure, topology/bound change, or
scale/SLO claim is authorized.

`t40r1-neutral-38` then passed preflight and cold on exact V28 source
`b79406d12f517caed08f07120ca91b0ac1fbe471` and plan
`sha256:da1804e13afb7b04a45a462552b75627ebb3a6e58bbe95c03c4fbad8080d2506`,
but stopped in phase 3 `warm_noop`. Its healthy startup and complete phase meter
both sampled two Git lifetimes; authority stayed unchanged, no index or
publication mutation occurred, two controls were reused, and teardown retained
no derived or scratch-source custody. This exposes a ceremony-contract mismatch,
not a production pipeline failure: ordinary boot intentionally enqueues
connection freshness work, while V28 required zero Git children across the
whole restart.

T40.13p advances only fresh ceremony contracts to V29. Warm reuse now requires
the phase Git count to equal its paired healthy-startup count, so any sampled
post-health Git lifetime still fails. Exact snapshot equality, zero index and
publication movement, unchanged authority, and positive reuse remain mandatory;
V1–V28 remain exact. The small real-binary structural readiness path now invokes
production `warmNoop` after cold convergence. Production behavior and costs are
unchanged; ceremony execution adds fixed startup-record and bounded schema
lookups, closed identity/outcome checks, checked three-counter ceiling sums, and
one scalar equality, while readiness adds one bounded restart. Complete gates,
exact-source independent review, integration,
exact-main preflight, and separate neutral-39 freeze/review/execution decisions
remain ahead.

The corrected content passed 20 V29 repetitions, complete package/race,
real-launcher custody, all non-store `internal/` packages, standalone
`internal/store`, module, vet, lint, docs, glossary, shell, and whitespace.
Fresh independent review of exact commit
`06b6e61e2316b33b5cad326e9efa2c9b97194309` found no critical, high, medium, or
low issue after two medium trust/custody findings and one low cost-record
finding were corrected. One pre-review structural run passed production
`warmNoop` with startup/phase Git counts 3/3. The final content still lacks its
host-clean exact-commit readiness gate: one attempt stopped before launch on a
fresh-module network timeout and one unchanged retry reached healthy
`http_ready` before the intentionally sticky Darwin sampler `EPERM`. Both
diagnostic roots remain, no process survives, and no further retry was made.
The next step is one later host-clean complete readiness pass, not integration
or freeze.

Neutral-39 subsequently returned status 1 in a source-free package whose digest
is `sha256:681aef5bb4ebe77c63ed564f5dfe499609a76738c3172b7a58e9c9f87d6a43cb`.
The wrapper monitor's last useful line showed `prepare/admission` with unknown
custody age; its terminal-summary `jq` command then failed because of shell
quoting. That monitor failure did not alter the ceremony, but the returned
custody preserves no raw private error. The run therefore establishes neither
sampler `EPERM` nor a named phase failure.

T40.13q advances only fresh ceremony contracts to V30. A process-sampler
failure after successful startup inspection retains the valid log/health/stage
projection, with unavailable counters represented by the existing zero
sentinel and explicit `process_sampling_unavailable=true`. Process-only and
allocation-only measurement stops become typed;
mixed measurement failure stays generic. Warm restart now incrementally tracks
phase-local candidate and job lifecycle reports within its existing
revalidation deadline. A `done` candidate decision of `warm_noop`,
`cold_reuse`, or `marker_recovery` is necessary but not sufficient: released,
failed, or requeued work rejects; claimed, started, deferred, and yielded work
remains unresolved until its later `event=done,outcome=success`; exact authority
is re-inspected on each attempt; and one existing five-second convergence
interval must contain no new candidate/job report after all jobs resolve. The
phase meter finishes once there. Its single finished `PhaseMetrics` process
snapshot refreshes paired startup process counters without another sampler read,
while log/stage/wall facts refresh at the settled boundary. The atomic
warm→delta handoff transfers that process boundary with the exact log EOF and
performs a bounded post-reset tail scan: any candidate/job report or partial
tail refuses the boundary, complete unrelated lines advance the warm EOF, and
later exact claimed/started reports remain delta, so the Git oracle admits
health-before-sync/reuse but no post-boundary Git;
V1–V29 stay exact. Phase 7 requires coherent sorted post-ballast owner attempts,
one final exact-normal capacity observation after the latest owner, and then
unchanged protected authority; it does not claim capacity stayed normal through
that cycle or wait for hourly-idle eligibility. Independently, production
recovery brackets the sorted cycle-start owner with exact-normal capacity and
requires a wholly normal, error-free, drained sorted cycle before hourly idle.
Phase 8 compares caller generation, relationship semantic digest, and every
other product value while ignoring only indexed commit and the replaceable
relationship generation/root digest.

Phase 9 restarts the server and requires all sorted 14 owners fresh and
`state=ok`. Thirteen non-`durable-jobs` owners must be exact and drained;
`durable-jobs` truthfully remains `lower_bound` and may retain backlog because
live writers prevent an exact oracle. Capacity must be exact after the latest
owner and current stable authority unchanged. Its source-free receipt records
the bounded state/completeness/scanned/deleted/backlog rows. This narrows the
live oracle: it does not claim eligible deletion or individually prove
rollback, active lease, marker, or store-pin roots. Those protection semantics
remain mandatory `internal/lifecycle`, `internal/store`, and publication
regression gates. Restored readiness uses the same owner-specific freshness
rule and V30 comparator.

V30 ceremony servers enable synchronous exact candidate and job lifecycle sinks
for all seven runners. Any encode, size-cap, sink, or panic failure latches
cancellation and produces a nonzero terminal error after worker join. Ordinary
runtime reporting remains advisory when exact-control mode is absent.

Production lifecycle scheduling adds a pressure-recovery cursor suffix plus one
full normal cycle at the existing five-second cadence. Only while capacity stays
exact-normal and every owner result is error-free and drained is that at most 28
turns for this 14-owner inventory and at most 64 under the at-most-32-owner
controller bound. Any owner error/backlog or unavailable/non-exact capacity
removes the 28/64 turn bound and keeps the runner at five-second cadence. The
phase-7 and phase-9 waiters make no 28/64 claim and remain governed by their
fixed phase deadlines. Truthful `durable-jobs` backlog does not block either
waiter; an owner error or backlog in one of the 13 required drained rows keeps
owner progression at five-second cadence until the deadline. Healthy normal
hourly cadence and all product query/request, repository sync, retry/no-op,
publication, lock, cache, persistent schema, disk, memory, and child-process
paths are unchanged. Ordinary startup adds one closed exact-control environment
lookup and branch; when absent it allocates no report channel or sink and adds
no persistent work.
Ceremony phase 9 adds one restart, the same bounded owner/status work, and
14-row validation with 13 exact/drained predicates and one durable-job
lower-bound predicate. Warm restart adds incremental phase-local candidate/job
lifecycle parsing, exact-authority reinspection per attempt, one existing
five-second quiet interval, one finished-metrics startup refresh without a
second process sample, one bounded post-reset log-tail scan, and the atomic
process/log-EOF handoff under the unchanged revalidation deadline. Phase 7
adds one existing post-recovery authority inspection. Only exact-control mode
adds synchronous per-report log writes; ordinary steady-state reporting remains
advisory. No production request, job, child, or new deadline is added.

T40.13 Phase-8 cadence correction (2026-08-26; supersedes only the pressure
cadence wording above): the failed focused run and read-only retained-custody
count show that the larger frozen structural observation tree has 1,547
deletion units and requires 97 observation-v2 turns at sixteen deletes per
turn. One-second fair rotation still exceeds the fixed ten-minute deadline.
Ordinary backlog/error/capacity retry remains five seconds and healthy idle one
hour; only `collect`/`refuse` or the existing pressure-recovery latch caps the
serial turn delay at 250 milliseconds. The exact-tree regression budgets no
more than 350 seconds of scheduled delay after worst alignment and fresh
cycles, leaving runtime headroom but establishing neither an SLO nor a Phase-8
or full-ceremony pass. Elevated mode offers at most four bounded owner-turn
starts per second before sweep duration until a clean cycle, 20x the prior
pressure scheduling frequency; per-turn limits,
fair order, lock scope, concurrency, schema, and V30 predicates remain exact.
The focused real-binary rerun and complete review gates remain mandatory.

The separately run human Phase-7 `semantic-stale-worker` selector passed in
32.22 seconds for the subtest, 197.17 seconds for the top-level readiness test,
and 197.835 seconds for the package command. Its retained terminal record does
not bind exact HEAD and clean-checkout proof, so exact candidate attribution
remains open. The corrected Phase-8 wrapper subsequently passed from exact
clean commit `37fba2896f500104fa8283914ed19b8a003e3a24`: the subtest took
252.48 seconds, the top-level readiness test 310.35 seconds, and the package
command 311.030 seconds. That commit is integrated into `main`; a later host
check found no matching Phase-8 diagnostic path or live rehearsal/Surreal
process. These focused results supersede only the earlier Phase-7/8 run
requirements. Prior-phase handoff, full-corpus/root-volume scale, signed
custody, release, Epic closure, and scale/SLO claims remain open.

The separately opt-in human Phase-9 (`archive_restore`, `phaseOrder[8]`)
rehearsal now calls the exact production archive/restore coordinator after a
small structural A→B→A-return. Its first working-tree run passed in 88.70
seconds for the subtest and 147.917 seconds for the package command, including
exact meter/server accounting and shutdown; cleanup removed its current-run
private workspace and left no matching process. Older retained readiness roots
remain untouched. The run preceded the immutable implementation commit, so
repeat it unchanged on the clean commit before candidate attribution. This is
not human Phase 10 collection, a full-scale or signed-custody result, release,
Epic closure, or a scale/SLO claim.

Human Phase 10 subsequently passed its unchanged selector from exact clean
commit `15487bbf15b602b04d81fbae6b989777b5cac44d`: the subtest took 147.89
seconds, the top-level readiness test 205.45 seconds, and the package command
206.121 seconds. It emitted the production boundary marker, removed its
successful workspace, retained no diagnostic root, and left no matching
process. That commit is integrated into and pushed as `main`. This closes only
the Phase-10 exact-rerun requirement. The earlier Phase-9 exact-clean rerun and
all full-custody, scale, release, and Epic-closure gates remain open.

The next isolated seam is human Phase 11 (`authorized_query`,
`phaseOrder[10]`). Its separately opt-in real-binary rehearsal enters with
semantic A converged and stopped plus structural A-return converged and live,
then invokes the unchanged production V30 coordinator. It requires the real
semantic restart, stable authority for both profiles, the fixed unauthorized,
search, service-inventory, relationship, and citation oracles, exact two-meter
accounting, and shutdown. Existing unit tests retain retry and source-free
failure-projection coverage, so the ticket adds no production path or duplicate
query harness. The rehearsal uses no sparse image, ballast, archive, or fixed
lock. Bounded gates, independent review, an immutable commit, and an unchanged
exact-clean run remain required before candidate attribution; the clean entry
does not prove prior-phase handoff, full-scale custody, release, closure, or SLO.

The unchanged human Phase-11 selector subsequently passed from exact clean
commit `c2e6eed8faab01854f3af94264ec3054487c877e`. It emitted the required
authorized-query boundary marker; the subtest took 44.46 seconds, the top-level
readiness test 104.93 seconds, and the package command 105.614 seconds. Both
stable-authority waits, the fixed query/citation oracles, exact control-read and
two-meter accounting, the mandatory query-member minimum, listener transfer,
restart, cleanup, and shutdown passed. No current-run diagnostic root or
matching process remained. This closes only the focused Phase-11 exact-run
requirement. The earlier Phase-9 exact-clean rerun, prior-phase handoff, full custody, complete
ceremony, release, Epic closure, and scale/SLO claims remain open. Ben
authorized fast-forward integration after this source-identical result record;
preflight, freeze, execution, and push remain separate.

The last isolated seam is human Phase 12 (`teardown`, `phaseOrder[11]`). Its
separate opt-in real-binary rehearsal uses a receipt-valid source-free fixture
for the completed prefix, but takes the real run-root lock and
prepare→execute supervision, starts one structural Phebs/Surreal session, and
calls the unchanged V30 coordinator. A new private `custody/` child is the only
recursive data-deletion target; evidence, prepared publication, the lock, and a
sentinel are siblings, while named external protocol artifacts are retired and
successful test cleanup removes the parent. A pass requires proven session shutdown, nonzero data gauges,
terminal checkpoint retirement, durable exact absence, terminal observation publication and completed receipt validation,
terminal supervision/prepared/checkpoint retirement, sibling preservation, and
lock lifetime through simulated Execute return. No production code is added.
The deterministic package regression remains authoritative for
checkpoint-before-delete ordering.
Bounded gates, independent review, an immutable commit, and an unchanged
exact-clean human run remain required. The fixture does not prove Phases 1–11,
their handoff, full scale, signed custody/evidence, a complete ceremony,
release, closure, or SLO; only after this focused gate passes should the next
full ceremony be planned.

The first exact-clean Phase-12 attempt at commit
`cbbb873d251b56c0a2cd645ab02c99ee3a60d90a` stopped before prepared
publication, supervision, or supervised Phebs/Surreal server launch because its
synthetic manifest copies retained bounded projection-profile names rather than the frozen
ceremony identities. Review found no matching process and purged the retained
207 MiB root. The correction maps only those copied labels through the existing
frozen constants and adds a fast schema invariant; production validation and
authored bytes stay unchanged. At that point, corrected exact gates, re-review,
and the exact-clean run remained required before full-ceremony planning.

The corrected Phase-12 selector then passed unchanged from exact clean commit
`81d0a7a73214dbfa906e01eb3a8d611e8e950b2a`. It emitted the exact-commit and
custody-retirement markers; the test took 87.79 seconds and the package command
88.348 seconds. Its graceful shutdown, exact gauges, terminal checkpoint
retirement, durable absence, terminal observation and completed-receipt
validation, external protocol retirement, sibling preservation, lock
lifetime/reacquisition, frozen-host validation, and three clean-checkout
assertions passed. Successful cleanup left no matching temporary root or
process. This closes only the focused Phase-12 exact-run requirement. The
exact package gate separately passed the deterministic checkpoint-before-delete
ordering regression. At that point, the Phase-7 and Phase-9 exact-clean reruns
and all full-ceremony, release, closure, and scale/SLO claims remained open;
integration, preflight, freeze, execution, and push remain
separate actions requiring their own authorization.

The unchanged Phase-7 `semantic-stale-worker` selector then passed under
fixed-HEAD and clean-worktree guards at exact commit
`ce6212974f40fc452a124345c751a2b5bd473f9f`. It emitted the required boundary
marker; the subtest took 32.52 seconds, the top-level readiness test 91.40
seconds, and the package command 92.025 seconds. Its pending and HTTP-409 lines
were bounded nonterminal convergence observations superseded by the terminal
pass. Successful cleanup removed the current workspace, and a separate check
found no matching rehearsal process. This closes only Phase-7 exact
attribution. Phase-9 exact-clean attribution and all full-ceremony, release,
closure, and scale/SLO claims remain open; integration, preflight, freeze,
execution, and push remain separate actions requiring their own authorization.

The unchanged Phase-9 `structural-archive-restore` selector then passed under
fixed-HEAD and clean-worktree guards at exact commit
`0d4cd82132bca5a0c48d1d1df9e377a0720c4bb9`. It emitted the required boundary
marker; the subtest took 89.04 seconds, the top-level readiness test 148.55
seconds, and the package command 149.292 seconds. The final active
relationship-progress row was a bounded nonterminal convergence observation
superseded by the terminal pass. Exact two-meter/two-server accounting,
shutdown, and successful current-workspace cleanup passed; a separate check
found no matching rehearsal process. This closes Phase-9 exact attribution and
the separately identified Phase-7/9 reruns. Cross-phase handoff, complete
signed ceremony, release, closure, and scale/SLO claims remain open.
Integration, exact-main gates, fresh-ID selection, freeze and frozen-plan
review, execution, and push remain separate actions requiring their own
authorization.

The pre-review focused and bounded regressions, complete package/race,
real-launcher custody, production-path readiness, every `internal/` package
including full store, module verification/compilation, vet,
repository-pinned lint, documentation, glossary, shell, and whitespace gates
passed on 2026-08-25. Independent review of exact commit
`4b40beb28e1549a4d269a7a7e0d9ed604c775c4b` recorded 0 critical, 0 high, 3
medium, and 3 low findings. The correction tree closes the whole-cycle capacity
latch, exact stale-reap, teardown-sentinel, warm-cursor, absent-allocation, and
owner-count findings. Exact correction commit
`ec4f2500d1b68dcbe539667d5833fdf694bc5adc` passed every machine gate, but
re-review recorded 0 critical, 0 high, 0 medium, and 2 low findings: two
pre-confirmation paths did not deterministically close the settled warm cursor,
and two owning cost sections contradicted the startup lookup record. The next
correction keeps the proven FD under unconditional phase-meter finish cleanup
and fixes those sentences; focused normal/race and documentation checks pass. A
new immutable commit, complete exact-tree gate, and fresh independent review
remain pending. Merge, exact-main preflight, fresh-ID freeze, execution,
release, T40.13/Epic-40 closure, topology/bound changes, and scale/SLO claims
remain unauthorized.

Final exact source commit `50df638ad065814f4a9ea75c4f7493a622df3de0`
closes the cleanup-only metric-retention finding and passed fresh independent
review with all severity counts zero. Package/race, real-launcher, command,
module/compile, vet, pinned lint, documentation, glossary, shell, and whitespace
gates pass. The integration gate remains red on host evidence: a complete
readiness run and its one bounded unchanged confirmation both reached healthy
structural `http_ready` before sticky Darwin root-sampler `EPERM`; semantic and
stale-worker passed in the complete run. Root denial is not retried because a
blind interval could omit a descendant lifetime. The full internal command also
timed out in fresh store schema application after 1320.596s, while the exact
isolated subtest passed in 11.349s and every completed
package was green. No child survives. A later host-clean complete readiness and
full internal/store pass are required before integration can be requested; no
merge, exact-main preflight, identifier selection, freeze, or execution is
authorized.

T40.13r supersedes two parts of that host-gate record. A later serial
`internal/store` run on the exact pre-ticket candidate passed in 1003.037s, so
store is no longer an unresolved blocker. The Darwin refusal was not a root
denial: retained custody proves PID 554 was a still-parented descendant but did
not retain its executable identity. A bounded host reproduction establishes
the mechanism: the production compatibility monitor's setuid-root `/bin/ps`
child yields the same coherent task-all-info `EPERM`, and a separate Darwin
ceremony-session inventory could create the same helper during admission.
T40.13r removes both Darwin helper launches through bounded native process
records while preserving the sticky fail-closed sampler and V1-V30 evidence.
Focused changed-path gates and fresh independent review precede one host-clean
exact-commit readiness rehearsal. Integration, exact-main preflight,
identifier selection, freeze, execution, release, Epic closure, and scale/SLO
claims remain unauthorized.

Exact implementation commit `9bee810cd692d831993ff2e4784fb067f628b768`
subsequently passed the focused native/custody repetitions, changed-package
normal/race gates, module verification, vet, pinned lint, documentation,
glossary, shell, and whitespace and received independent review with all
severity counts zero. Its unsandboxed host-clean structural readiness rehearsal
passed in 373.567s with exact teardown. The serial `internal/...` run reached
the default ten-minute package alarm while `internal/store` opened a fresh
engine, but every completed package was green; the unchanged exact standalone
full `internal/store` package passed under its 30-minute allowance in 993.780s.
No SurrealDB child or port-65499 listener survives. T40.13r's review, readiness,
and full-store blockers are closed, making the source-identical branch eligible
for a separate integration request. No merge, exact-main preflight, identifier
selection, freeze, or execution is authorized by this record.

Independent review selected one medium correction to that record: structural
alone did not satisfy the inherited complete-readiness gate. The unchanged
implementation then passed the remaining `semantic` and
`semantic-stale-worker` legs together in 390.868s. The 373.567s structural
result is preserved across the intervening documentation-only commit because
no compiled, embedded, fixture, or harness input changed. All three readiness
legs are green for exact implementation commit
`9bee810cd692d831993ff2e4784fb067f628b768`; no rehearsal process or
port-65499 listener survives. A fresh exact-HEAD documentation re-review is the
only remaining T40.13r branch-close check, with all merge and ceremony
authorizations still separate.

The integrated `t40r1-neutral-40` run then stopped honestly in phase 6 and
retained custody for reviewed purge. Its closed attribution identifies an
`observation_publication` `stage_directory`, not a scale result. T40.13s is the
only next ticket: retire an exactly validated redundant same-generation
`.stage-*` through the existing `collecting-stage-*` lifecycle and accept the
V28 retained-partial schema in later frozen versions. Focused package/race,
documentation, and independent review must pass before deciding whether to run
one small phase-6 rehearsal. Do not re-execute or purge neutral-40 custody, and
do not merge, freeze a fresh identifier, execute another ceremony, advance
Epic 41, or claim scale/SLO evidence from this stop.

Exact implementation commit `0e5eba0109e632b9a1bd8f24c9f876aca5146e68`
then passed the affected normal/race, repeated focused, vet, documentation,
glossary, and whitespace gates. Its exact-clean real-binary semantic rehearsal
passed the phase-6 interruption/restart and partial-state-clear boundary in a
295.38s subtest; the top-level rehearsal test took 456.36s and the package
command completed in 456.991s. Backup/restore and restored lifecycle/query
verification also passed, successful cleanup removed the temporary workspace,
and no matching process remains. T40.13s is ready for the explicitly requested
fast-forward integration. This focused result establishes no phase 7–11,
full-ceremony, release, Epic-closure, or scale/SLO claim; review the phase-7
stale-worker boundary separately before another full ceremony.

The later exact-main freeze attempt first advanced the permanent consumed-ID
fence through neutral-40, then stopped prospectively because 138.13 GiB free
did not satisfy V30's 168.69-GiB projected minimum. A separate read-only purge
review reverified the frozen digest/signature and proved process, listener,
mount, and lock absence. With explicit operator approval, only neutral-40's
whole 45.61-GiB `custody` directory was durably removed; its signed evidence,
prepared authority, supervision state, operation lock, ceremony root, and
signing key remain. There is no sealed observation or receipt, so the reviewed
phase-6 attribution did not become signed proof. This irreversible cleanup
establishes no phase pass, host-ready result, fresh freeze, release, closure,
or scale/SLO claim. Exact-main preflight and a fresh neutral-41 freeze remain
next; execution remains separately unauthorized.

The first post-purge preflight then refused the upper side of V30 pressure
reachability: 197,643,706,368 available bytes left too much ballast to fit
after the 72-GiB pre-pressure projection inside the 96-GiB custody ceiling. On
this 494,384,795,648-byte volume the exact available-space window is
181,130,218,415–194,540,402,299 bytes. A dedicated owner-only
7,000,000,000-byte logical (7,013,421,056-byte allocated) reservation now sits
beside, not inside, ceremony run roots. Prospective preflight passed with it
present after reporting 190,598,098,944 available bytes. Keep it unchanged
through execution and source-free package review; it is host-specific, is not
custody/evidence, and must not become a copied constant. The workaround changes
no frozen limit and establishes no ceremony result. Exact-final-source
preflight and neutral-41 freeze remain next; execution remains unauthorized.

Neutral-41 then froze and executed exact source
`a28e0573f0089c22dda610ad1bf065328d47865d` under reviewed V30 plan
`sha256:8799f5e63f61b44ecea7b3e08f607922715589a0832b0b2802f75824ad9fd507`.
Its independently verified source-free package
`sha256:8b29e86c7227752964addd1c5dc06c729ed53288d0371b6926c78dc4dc555423`
proves Phases 1–6 passed. Phase 7 completed its functional stale fence and
convergence but stopped when the final exact allocated-data `du` exceeded the
30,000-ms gauge deadline. Phases 8–11 did not run; teardown cleanly retired
custody and processes. The reviewed host-pressure reservation was then durably
removed. This is a harness-accounting stop, not a pipeline failure or scale
result.

T40.13t is next. V31 keeps exact `du` as the only strict data meter, raises
each whole-custody gauge deadline to 300,000 ms for a bounded 10-minute reserve
per allocated/logical pair, propagates that bound through every strict caller,
and adds only a closed path-free v2 typed deadline diagnostic. V1–V30 remain exact;
neutral-41 is consumed and neutral-42 becomes first admissible. Focused
timeout, propagation, diagnostic, historical-version, and identifier gates plus
an exact full-profile replay through Phase 7's terminal gauge are mandatory
before another freeze. Neutral-41 retained no physical custody, and its logical
owner counts plus Phase-6 byte maxima cannot reconstruct the filesystem shape;
a synthetic proxy is not accepted. The change adds no production steady-state
work and authorizes no merge, freeze, execution, release, Epic closure, or
scale/SLO claim.

The full-profile Phase-7 runner is now implemented on the T40.13t continuation
branch. It factors the exact production prefix through `stale_worker` once,
then uses the existing resumable stopped-teardown protocol at a V31-only
replay boundary before publishing a separate source-free result. The result
requires the real terminal data gauges, says pressure never started, and grants
no ceremony, scale, freeze, or release claim. Its fixed external lock and
inherited run-root lock span preparation through cleanup; any cancellation,
unproven shutdown, measurement failure, or cleanup uncertainty retains the
fresh private root. Exact-main `d18fde43` was rejected before replay because a
live-worktree build could consume ignored or index-hidden inputs. The correction
requires the reviewed commit as an independent 40-hex input, then materializes
and hash-checks that commit's wrapper with absolute host utilities inside a
fixed `/usr/bin/env -i` plus `/bin/bash --noprofile --norc` bootstrap;
direct live-wrapper invocation is unsupported. It then binds Git and Go,
compiles and runs from a fresh owner-only shared clone detached
at the exact commit under closed Git config/attributes/excludes/fsmonitor/
replacement-object/hooks controls, requires its
parent outside the original checkout, rejects every modified,
untracked, or ignored private-source input before and after execution, removes
ambient Go overlay/workspace controls, applies closed Git controls to nested Go
VCS work, uses fresh private build/module caches, and runs clone, checkout, and
Go beneath identity-pinning sentinels whose exact stopped group must contain a
live sentinel and no other member before release through a parent-held FIFO
descriptor. Any dead, extra, or uninspectable member is retained with the fixed
lock. A nested launcher installs terminating traps before it emits ready; the
parent retries an interrupted ready read and forwards a latched signal only
after consuming ready, so a signal before or immediately after readiness
cannot cross into an unstarted workload. Each boundary adds one sentinel
shell, one nested launcher shell,
two FIFOs, one parent-held read/write release
descriptor, one parent read-only notification descriptor, three empty-marker
creates, one status write plus rename, two notification writes, one release
write, one marker unlink,
and normally one but at most 100 host process snapshots plus about one second
of bounded quiescence waits. The sentinel alone holds the notification writer
while its workload runs with that descriptor closed, so a record or EOF wakes
the blocking parent read without polling. Exact job comparison adds one short
command-substitution Bash child at drain entry and one more only when a signal
handler enters. The same fixed-lock sentinel
supervises recursive private-cache/source retirement, making four child
boundaries. It forwards INT/TERM/HUP to the
pinned child group and rejects any late
server-stop error as the deliberate boundary. Success atomically records the
exact commit, result path, and digest inside the retained fixed lock before its
zero-status terminal PASS; both are required, and reviewed lock retirement is
separate. Preparation has a four-hour deadline,
execution retains its independent 12-hour ceiling, and the test alarm is 20
hours from binary start; fresh cache hydration and compilation precede that
alarm. Lightweight gates alone do not close T40.13t. A new immutable
exact-source commit, independent code review, the expensive replay, and review
of its source-free result remain next; freeze stays forbidden.

That exact V31 full-profile replay then stopped honestly in `stale_worker`
after 23,469.777 seconds. The 2,540.013-second convergence wait was still
moving—509 probes, 155 digest changes, and a last successful projection only
about one poll old—but its 32-entry diagnostic inventory filled with 15
alternating extraction-progress HTTP 409 `status_other` rows and pending rows.
The active schedule retained 272 materialized partitions, with 70 succeeded,
202 pending, and zero failed. Source-free cleanup observation
`sha256:c69ce4124464f22934a2cd5972898ad1a7143604dbe1fcabdddcefa2689d675d`
is coherent; the explicit later stale-chunk fence was not reached, so this is
neither a stall finding nor a Phase-7 pass.

T40.13u is now the active correction. Fresh V32 bytes endpoint-fence and
classify seven closed snapshot/authority 409 details as `409_stale`: two from
observation progress, two from extraction progress, and three from caller
generation progress. They retain one aggregate count plus first/last wall
times and one latest conflict outside the transition inventory. A later
recognized conflict replaces the hold; same-stage pending progress clears it.
Any non-recognized next probe, or wait recording, materializes the hold so
deadline, server-exit, all-conflict, and terminal evidence still seals.
Control-absence, unknown 409s, 5xx, 503, transport, and every other class keep
consuming the unchanged 32-entry bound. V32 additionally names the two exact
extraction-progress 500 details as `500_store` and `500_response` without
placing either in the retry hold; V1–V31 remain exact. The change adds
constant-time, constant-memory harness accounting only.
Its observation/receipt/checkpoint compatibility fence also adds one bounded
in-memory scan of already-read evidence and at most 16 waits on each decode or
resume path, with no extra I/O or child.
Focused/package/race/vet/docs gates, independent review, and a clean immutable
candidate precede any separately authorized full-profile replay. Merge,
freeze, ceremony, release, Epic closure, and scale/SLO evidence remain open.

The exact-clean V32 candidate
`968311621f389643365587f4ae588ba83c832e68` then passed the real full-profile
prefix through Phase 7 in 21,281.087 seconds. All seven phase oracles succeeded;
five waits counted six recognized progress-retry conflicts and still converged
with only five to seven retained transitions. The v2 replay result is
`sha256:0e17da4500e8000713ca8e3abc6f97041772b3d78bdb2bf3661589f5e5b84c75`,
bound to plan `sha256:8784172854b86275d55705e920e6bf6e0499910e3d254c961a41639a0f5a3005`
and clean-teardown observation
`sha256:6eaef4eb7cea706c2e9b5874a5e09e0e3978e6cdb6363fd316263c9650a8a426`.
The exact source-free result is retained under `spike/t4013/`. This closes the
T40.13u replay/result gate and makes the reviewed branch eligible for
integration; it does not exercise Phase 8 or later, authorize a freeze or
ceremony, establish a scale/SLO claim, or close Epic 40.

The integrated `t40r1-neutral-42` ceremony then stopped honestly in Phase 9
after archive/restore. Exact source
`4496d5e12ebc026e2a12e8011505207f6582aaf1`, plan
`sha256:6818fa92a235ecad3978b48e3a6d6d4f67eba9e9647035d5eb2cd134207ae080`,
and sealed source-free package
`sha256:9bb96d6c0dc059f6f34573c0b4469f8968eaf8fe3b89009ab39312ce5f94ec74`
show that restartable generation schedules were correctly absent after restore
while imported extraction/resolver/caller job projections still described the
discarded epoch. The retained failed extraction projection was therefore
misread as a current terminal successor before a restored schedule existed.
T40.13v is the active production correction: restore clears those three
downstream pointer/timestamp/version triples with generation controls, retains
all job history and the independent index projection, and lets the next exact
generic or candidate writer rebind its returned pending row. The terminal
oracle and every evidence/schema contract remain unchanged. Focused gates,
independent review, and the small Phase-9 rehearsal precede any integration or
new freeze; the sealed stop establishes no pipeline failure, Phase-9 pass,
ceremony pass, release, Epic closure, or scale/SLO claim.

Exact implementation commit
`d6fe7d41fef76750cf6454baf0fd2161c4c82378` then passed focused normal/race,
complete recovery, module, vet, lint, documentation, and independent review
with all severity counts zero. Its exact-clean real-binary Phase-9 rehearsal
crossed restored schedule absence, current successor creation, and a benign
409 before passing the archive/restore authority boundary in 90.55 seconds;
the package completed in 229.179 seconds. T40.13v's focused correction gate is
closed. Integration, exact-main preflight, freeze, a complete ceremony,
release, Epic closure, and scale/SLO claims remain separate.

Before neutral-43 freeze, T40.13w advances the launcher's permanent consumed-ID
fence through neutral-42. The retained neutral-42 directory blocks reuse today
but cannot substitute for the durable numeric fence after later reviewed
housekeeping. The focused change rejects 42 and first admits 43, adding no
phase, plan/evidence, custody, production, or resource work. Focused review and
integration followed by repeated exact-main preflight precede freeze; execution
remains a separate decision.

The integrated `t40r1-neutral-43` ceremony then passed exact preflight through
collection, including the T40.13v archive/restore correction and the first
complete fresh collection cycle, before its first structural authorized search
returned status 500. Teardown completed without retained derived or scratch
source custody. T40.13x preserves the signed source-free stop summary, retires
identifier 43, and adds a bounded Phase-9→10→11 discriminator before selecting
a correction. The leading hypothesis is deferred cold whole-reader validation
after the Phase-10 restart, but the sanitized receipt cannot prove that cause;
stale root revisions, an active publication marker, and other search failures
remain fenced until the focused test distinguishes them. No complete ceremony,
release, Epic closure, or scale/SLO claim follows.

Focused reproduction established the independently testable defect without
retroactively attributing it to the sanitized receipt: a request could expire
while its same-generation cache-owned exact validation remained healthy, and
the API collapsed that state into status 500. T40.13x now types only that live
deadline as warming, maps it to a fixed private-cause-free 409, suppresses
service repair, and leaves lazy startup and every exact validation fence intact.
The three-attempt V32 runner defers its final attempt only when the first search
reported exact warming and the second attempt remained retryable; arbitrary 500
is never retried, and V1–V31 retain their historical classifier, cadence, and
wait-cancellation evidence.
The combined Phase-9→10→11 small-profile selector also records the first and a
later structural search outcome beside unchanged exact authority. Both were
single-attempt successes in the corrected-tree pass; the selected subtest took
184.94 seconds and the package 238.435 seconds. Complete affected-package,
focused-race, vet, pinned-lint, module, docs, glossary, shell, and whitespace
gates passed; two final independent reviews reported all severity counts zero.
Integration can now be requested but remains separately unauthorized.

T40.13x is integrated locally at exact source
`356f155ba21a156bfbb26cd1d317feb0c0b8fe89`; push remains separate. T40.13y is
the final bounded late-phase handoff gate before another expensive ceremony.
It preserves the standalone teardown selector and introduces no production
behavior: a V32 hybrid fixture retains an explicitly synthetic completed Phase
1–8/global full-profile prefix, deletes every synthetic Phase 9–12 startup,
wait, phase, collection, query, and teardown field, then runs the unchanged
bounded archive/restore, collection, authorized-query, and teardown
coordinators. The structural server remains live until teardown owns shutdown.
The fast splice regression, complete normal/race, vet, pinned-lint, module,
docs, glossary, and whitespace gates passed; independent corrected-diff review
reported no finding. Exact clean implementation commit
`1f589e3ece12d60a625fa28fbad06156419359a5` then passed the real selector in
244.12 seconds for the test and 244.816 seconds for the package. It emitted the
completed Phase 9–12 custody-retirement marker, removed its unique private
parent, and left no matching process or port-65499 listener. This establishes
only the small completed late-phase handoff and custody-retirement protocol;
full-corpus deletion cost, signed ceremony evidence, complete ceremony,
scale/SLO, freeze, release, and Epic closure remain open.

The integrated `t40r1-neutral-44` ceremony then passed preflight through stale
worker and stopped honestly at Phase 8 before `pressure-restart` or ballast
creation. Its sealed V32 receipt records
`lifecycle/production_pressure_gate_refused` with the frozen substantiated
`reduce` verdict and clean teardown; archive/restore, collection, authorized
query, and the full-size T40.13x confirmation did not run. Execution preflight
had only an at-most 230,893,179-byte nominal zero-workspace margin below the
host-pressure upper boundary. The package omits the prepared allocation,
Phase-8 capacity, and selected inner refusal arm, so later external freeing is
an operational diagnosis rather than a sealed cause or product-capacity
result. T40.13z retires identifier 44, preserves V32 and every pressure/custody
bound, and returns host preparation to the existing stable same-volume
reservation protocol before any separately authorized neutral-45 freeze.

The exact-main `t40r1-neutral-45` run then crossed the real late-phase
corridor: all eleven production phase bodies, eleven startups, and fourteen
waits completed before V32 finalization sealed
`authorized_query/oracle/exact_gate_failed`; stopped teardown retired all
derived and scratch-source custody. Retained publication evidence proves all
262,144 semantic records were observed, hence publication unsupported blobs
were zero. The frozen 131,072 instead belongs to parsed observation-gap
classifications. T40.13aa is the only next scale ticket: correct that V32
ceremony-only type conflation, preserve V1–V31, add field-terminal diagnostics
and existing-gate coverage without V33 or product behavior, and retire
identifier 45. Neutral-46 freeze and execution remain separately gated and
unauthorized.

Exact implementation commit `06df07ec4a7e3db7145874e0d1d9208883908bad`
then passed its full normal/race, static, documentation, and exact-commit
zero-finding review gates. The real Phase 9–12 selector passed in 246.48
seconds with exact custody retirement. The full semantic selector independently
confirmed `262144/0/180224/360448/9`, `freeze_ready=true`, a 2,083,618 ms cold
wall, 3,427,647,488-byte peak RSS, and 3,346,604,032 allocated bytes before
exact cleanup. This closes the T40.13aa branch blockers and permits a separate
integration request; main integration, exact-main preflight, neutral-46 freeze,
and execution remain unauthorized.

Neutral-46 was subsequently frozen at exact main and passed independent plan,
signature, and host review, but an operator-requested SIGINT interrupted its
entered Execute before a checkpoint or source-free observation existed. The
fail-closed shell retained executed custody with live-phase supervision and no
sealable result. Exact process and kernel-lock review authorized deletion of
only the custody unit; the frozen evidence and external controls remain as an
unsealed interruption record. T40.13ab retires 46 and first admits 47 without
changing V32 or product behavior. Fresh exact-main preflight, freeze, and local
operator execution remain separate steps.

Exact-main `t40r1-neutral-47` subsequently completed and sealed the frozen V32
gate. Source `fb88c1d7fed7f32c1c3dd07303268366535cfa0c`, plan
`sha256:44fe9383a2011fbe0be15460e96294cf011b4e01da4c7e4e6e7965281295c810`,
observation
`sha256:cb66267d19dad7063a11eb32b7bffb074c71fdf8dd13f6dc58c3e49069dba156`,
receipt `sha256:3f6a45fccb47119518041a6ec87cabfa3c596bf5fd3d261dcbaaf48c9d20522b`,
manifest `sha256:0a7eb408d374a7ad9001132c966fbfbc80d13fa9632279ce7a1f3d408f1cb2b0`,
and package
`sha256:7130d80bd6c4b59ae8d4cfe0fdefd456d6287a6aef35781577b53ce2acb6c2e0`
passed independent signature, checksum, bundle, and receipt review. All twelve
phases and sixteen checks passed exact oracles; all eleven startups were
healthy and all fourteen waits converged. Interruption completed with the
selected lease requeued; pressure, archive/restore, collection, semantic and
structural authorized queries, and completed custody-free teardown all passed.
T40.13 is complete. Its receipt remains mechanics evidence only: it establishes
no target SLO, service scale, accuracy, completeness, migration, or
decommissioning and authorizes no release or private rerun. The separate
2026-08-30 disposition closes Epic 40 and advances Epic 41 without changing
those claims; only the exact unheld host-pressure ballast was retired.

closes low-risk cost-first refusal ordering.
The original T40.13 neutral convergence gate follows only after the complete
stack, bounded regressions, independent review, and separate authorization. No
ticket may use a freeze, rehearsal, or giant authoring run as its regression
test.

Executed-tool binding is ceremony-only. Path commitments add sixteen fixed
SHA-256 strings to fresh V25 plan bytes without exposing paths. Each full host
snapshot remains bounded by 100,000 entries and 2 GiB; each direct executable
or private-tool check is bounded by 256 MiB or 2 GiB respectively. The shell
hashes only a command it is about to launch. Empty expected-digest settings
perform no production file hashing, child launch, corpus/shard read, or
retained allocation; ordinary query, worker, sync, and publication paths are
unchanged. No freeze, ceremony, release, topology/bound change, or scale/SLO
claim is authorized.

Production registration of the remaining evidence surfaces still requires:

1. retained validation that satisfies the documented gate rather than an
   operator bypass; and
2. a separate explicit pilot-continuation decision.

Until both exist, the implementation remains dark regardless of feature
completeness or demo quality.

**T26.1 input preparation (2026-10-18):** pinned permissive SQL corpora,
complete declaration/dump labels, sampled migration/query labels, controls and
bounded candidate contract are frozen in an immutable checkpoint. Mechanical
PostgreSQL18.6 fixture capture passed with exact teardown. No candidate parser
has executed; the two dialect comparisons and measured decision remain next.

**T26.1 measured decision (2026-10-18):** the SQL spike is complete with
partial strict declaration/history coverage and complete sampled query/binding
witnesses. All paired outputs are deterministic; reviewed boundary/scorer
corrections pass bounded controls. No production parser or pack is adopted.
The [report](../spike/t261/results/REPORT.md) preserves every gap, first outcome,
source snapshot and cost limit. Any production continuation needs a new ticket.
**T50.3a caller unit repair (2026-10-18):** the direct caller pipeline now
carries exact committed unit attribution through one bounded shared resolver
member. Old unit-less catalogs refuse current worker/read admission and rebuild
under pack1.2.0; historical artifact custody stays intact. Bounded regression
and independent source/cost review precede integration. T50.3's earlier unit
failure stays retained; new product qualification remains separate.

**T50.3 first product attempt (2026-10-18):** source-site composition matched
5/5 but supplied unit attribution failed0/5. The stop remains immutable; only
offline checker adjudication followed. T50.3a repairs the dropped projection.
New product qualification still needs prospectively bound source/binary facts;
no overall quality, operating, UI or release pass is inferred.

**T52.2 source checkpoint (2026-10-18):** independent thriftrw source labels,
embedded-IDL/field witnesses and permissive provenance are reviewed before
indexing. Public4/31 and separate authored15/62/4 checks are frozen; actual
index/input commits, first quality measurement and T52.3 remain next.
**T52.1 source preparation (2026-10-18):** the finite Apache0.14.1 source/tag/
IDL oracle is frozen and independently reviewed before indexing. Real offline
SCIP preparation, evaluator Git bindings and final preregistration review come
before scoring. Registration and each generator's quality stay separate.

**T52.1 finite Apache qualification (2026-10-18):** public33/266 and separate
authored11/60/4 frozen reference/negative/unsupported checks pass with all14
identity witnesses. Normal/race/vet/pinned lint and independent source/cost
review are clear. This is committed-input conformance only; T52.2's thriftrw
result and T52.3's admission/operating/signature remain separate.

**T52.2 finite thriftrw qualification (2026-10-18):** public4/31 and separate
authored15/62/4 source gates pass with all18 definition witnesses and exact
module-digest bindings. Normal/race/vet/pinned lint and independent review are
clear. T52.3 can implement independent Apache/RW stable selection; operating
and existing-key production signing remain distinct.

T52.3 registration update (2026-10-18): independent Apache/thriftrw signed
recipes compose once with exact selected-set version fences and bounded green
integration checks. Operating/artifact/signature promotion remains open for
each generator; production signing awaits the existing key.

## Single-node PostgreSQL before P6

**Completed.** The [Kite milestone](https://kite.meddeb.me/phebs/projects/adb831fa-6f30-49c8-a0be-c068a2b69c6f/modules/bc38442d-381a-4e6e-9214-54a447e0c17a)
closed with all 28 items done. The [storage contract](../PLAN.md#phebs-75--single-node-postgresql-contract)
keeps Git mirrors and Zoekt indexes local. The release scope covers one
Linux amd64 process and a dedicated PostgreSQL 18 database on the same host.

**2026-12-18 qualification update.** The implementation has reached
[operator qualification](BACKLOG.md#postgresql-before-fleet-deployment-phebs-7597).
The integration target is one Linux amd64 Phebs process, PostgreSQL 18
and persistent local storage. PostgreSQL remained opt-in pending the
[candidate decision](https://kite.meddeb.me/phebs/browse/PHEBS-97/).
Prefer a private socket. [Latency measurements](../PLAN.md#phebs-96-postgresql-operating-cost-comparison)
show that even unchanged work is sensitive to round trips. Remote capacity,
additional PostgreSQL majors and horizontal scaling remain outside this
decision. Existing installations continue using SurrealDB 3.2.0.

**2026-12-21 release.** [PHEBS-108](https://kite.meddeb.me/phebs/browse/PHEBS-108/)
completed the signed package checks and published
[v0.3.29](https://github.com/bmeddeb/phebs/releases/tag/v0.3.29) with the
[PHEBS-106](https://kite.meddeb.me/phebs/browse/PHEBS-106/) round-trip improvements.
Production support covers the [PHEBS-97 profile](../PLAN.md#phebs-97-single-node-readiness-decision)
of one Linux amd64 Phebs process, a dedicated co-located PostgreSQL 18
database and persistent local storage. SurrealDB remains the default.
[v0.3.30](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30) retained this
scope and verified upgrades from v0.3.29. Remote database placement, other
PostgreSQL majors and multiple writers remain outside the qualification.
P6 remains unscheduled.

## On demand

**2026-12-27 · [P6 horizontal scaling](../PLAN.md#p6-horizontal-scaling).**
Epic 32 retained a direct index per repository. Compare it with two
[independent proposals](./BACKLOG.md#p6-horizontal-scaling). Specify the
workload, resources and acceptance limits before each comparison.

- **P6A** targets contention across repositories. Measure queue delay,
  throughput and interactive search under simultaneous user and agent
  traffic. Pursue distribution when one node misses those targets or a
  deployment needs independent repository owners.
- **P6B** targets a repository that exceeds a single worker's budget.
  Measure a cold build and an incremental update in isolation. Separate
  time to the first current hit from query availability. Compare local
  improvements with the cost of moving inputs and querying several workers.

Both comparisons used the same experimental worker protocol. P6B
reduced shard storage per owner, but a one-file update rebuilt every
bucket. The direct delta was faster and rebuilt fewer bytes.

[PHEBS-126](https://kite.meddeb.me/phebs/browse/PHEBS-126/)
verified both workloads across Dave, Mia and Rose, including worker
loss during publication and streaming. [Both decisions](./BACKLOG.md#p6-three-host-results)
retain direct indexing for the bounded fixtures. The remote harness
also ran the [full monorepo comparison](./BACKLOG.md#p6-full-monorepo-results)
for [PHEBS-127](https://kite.meddeb.me/phebs/browse/PHEBS-127/).
Partitioning brought both live all-code updates down to about 28 seconds.
Dave still needed a full index and current service hits missed the
five-minute target. Retain direct indexing while separating service
authority and evidence from the direct reader. Remote database placement
and multiple writers remain separate decisions.

**2026-12-28 · [Remaining P6 tickets](./BACKLOG.md#remaining-p6-tickets).**
Start independent service publication (PHEBS-128) and general bucket
placement (PHEBS-131) in parallel. PHEBS-128 enables the service freshness
and recovery work (PHEBS-129 and PHEBS-130). Combine publication and
placement for mixed search (PHEBS-132) before comparing the full layouts again
(PHEBS-133). The standalone service fix (PHEBS-134) can proceed immediately.
Only revisit whole-repository placement (PHEBS-135) when the P6A condition
above holds.

Standalone remains the supported development and small-deployment profile.

*2026-12-10:* `deploy/` (PR #195) is a community single-replica Kubernetes
recipe for this standalone profile. It is not the P6 packaging item above, and
no official image is published.

## Deliberate non-goals

- cloning an Ask/chat product; phebs stays MCP-first;
- SCIM, multi-organization seats, billing, or entitlement infrastructure;
- anonymous access;
- silent filesystem-wide repository discovery;
- treating runtime telemetry or static evidence as a substitute for the other.

**T28.1 measured Redis spike (2026-10-18):** deterministic two-pass source
evidence and ACL safety close the finite spike with no production adoption.
Three extra unresolved frontier sites prevent qualityPASS; manifest design and
object mapping remain deferred. No Redis query surface, dependency or pack
is registered. First source/outputs and all failed assertions stay retained.

**T54.2 isolated operation Impact (2026-10-18):** independent own-claim plus
actual released CallerMap admission, one exact shared read and bounded fail-closed
UI/MCP are implemented with scoped normal/race/UI/static checks and source/cost
review passing. Direct composed quality/operating and production signing remain
separate; no field/WIRE/legacy shape or component accuracy transfers.

**T51.3a discovery repair (2026-10-18):** shared proof coverage and raw evidence
represent visible unindexed repositories as unpublished, preserving strict store
validation and final authorization/source fences. Bounded checks and independent
review pass. A fresh binary operating run and production signing remain open.

**T50.3 finite outcome (2026-10-18):** direct comparison quality, publication,
HTTP/MCP/source and 1280/390px UI integration pass in 39.450236s with exact
`bbb41b2c` bindings. Receipt and unsigned artifacts are retained; common-bar
evidence reconciliation and production signing remain. No activation or scale
claim is inferred.

**T51.3 finite outcome (2026-10-18):** field integration passes in23.872118833s
with eleven queried identities/fourteen spans, exact HTTP/MCP/source/proofs,
publication/withdrawal and clean teardown. Receipt and unsigned artifacts remain
separate from common-bar evidence reconciliation and production signing.

**T52.3 finite outcome (2026-10-18):** independent Apache/both/RW-survivor
ordinary integration passes in34.816796958s with33/37/4positive consumer spans,
exact HTTP/MCP/proofs/source and clean teardown. Six unsigned artifact drafts
remain separate from common-bar reconciliation and production signing.

**T54.3 finite operation Impact outcome (2026-10-18):** direct composition
9/36memberships+2scopedempty and33.758060458s ordinary integration pass, plus
4newneutralnativecanonicalframes author/review/freshcomparison. Exact receipts,
prior checker stops and unsigned artifacts/census are retained; production
signing remains pending. This closes directT54.1quality only for operation_callers.

T45.8c neutral-default integration is complete (2026-10-18). Development recipes
select whole indexing for the retained service cohort; explicit focused opt-in
keeps its narrower Search demo and unavailable service/relationship authority.
The one20.344438s native integration passed exact readiness, scoped/whole search,
relationship citation and graceful joined teardown. This adds no managed
provider, Linux capacity, scale or production release claim.

**T47.5 signed release (2026-10-20):** Caller Map is published in the
[experimental Linux amd64 package](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) with exact-binary production
signatures and verified ordinary selection. This supersedes the dated pending
signature/publication hold for this ticket. Default startup stays dark;
installation is explicit. Scoped evidence/expiry remain; Linux #124 readiness
and managed-SCIP installation/target proof are separate.

**T49.4 signed release (2026-10-20):** Protobuf Atlas is published in the
[experimental Linux amd64 package](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) with exact-binary production
signatures and verified ordinary selection. This supersedes the dated pending
signature/publication hold for this ticket. Default startup stays dark;
installation is explicit. Scoped evidence/expiry remain; Linux #124 readiness
and managed-SCIP installation/target proof are separate.

**T50.3 signed release (2026-10-20):** caller comparison is published in the
[experimental Linux amd64 package](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) with exact-binary production
signatures and verified ordinary selection. This supersedes the dated pending
signature/publication hold for this ticket. Default startup stays dark;
installation is explicit. Scoped evidence/expiry remain; Linux #124 readiness
and managed-SCIP installation/target proof are separate.

**T51.3 signed release (2026-10-20):** Protobuf field references is published in the
[experimental Linux amd64 package](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) with exact-binary production
signatures and verified ordinary selection. This supersedes the dated pending
signature/publication hold for this ticket. Default startup stays dark;
installation is explicit. Scoped evidence/expiry remain; Linux #124 readiness
and managed-SCIP installation/target proof are separate.

**T52.3 signed release (2026-10-20):** Apache Thrift and thriftrw field references is published in the
[experimental Linux amd64 package](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) with exact-binary production
signatures and verified ordinary selection. This supersedes the dated pending
signature/publication hold for this ticket. Default startup stays dark;
installation is explicit. Scoped evidence/expiry remain; Linux #124 readiness
and managed-SCIP installation/target proof are separate.

**T54.3 signed release (2026-10-20):** direct-operation Impact is published in the
[experimental Linux amd64 package](https://github.com/bmeddeb/phebs/releases/tag/v0.2.1-experimental.20261020) with exact-binary production
signatures and verified ordinary selection. This supersedes the dated pending
signature/publication hold for this ticket. Default startup stays dark;
installation is explicit. Scoped evidence/expiry remain; Linux #124 readiness
and managed-SCIP installation/target proof are separate.
