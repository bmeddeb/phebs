# Operations and development

[← User guide](../MANUAL.md)

This guide owns data layout, backup and restore, security, permissions, audit,
jobs, experimental extraction operations, metrics, shutdown, troubleshooting,
and contributor commands.

## Current rehearsal and ceremony machine

As directed by Ben on 2026-10-06, every new rehearsal, ceremony, and rerun of
a historical workload uses the current Ubuntu Linux amd64 machine. Its
baseline facts are 12 logical CPUs and 15,991,791,616 bytes physical RAM
(14.89 GiB), recorded in
[`host-baseline.json`](../../spike/t42h1/host-baseline.json). There is no active
arm64/Darwin requirement or 24-GiB minimum-memory requirement. The available
disk prerequisite remains 120 GiB.

Older Darwin/Homebrew/APFS commands and host envelopes later in this guide
are retained historical procedures. Do not execute them as the entry path
for a new Linux run. Rerun the workload under a fresh Linux-bound plan, tool
inventory, host observation, and receipt; do not rewrite the original host
facts, signatures, failure classifications, or results.

T42.H1/H2 in [BACKLOG.md](../BACKLOG.md) own this transition. The existing T42
execution implementation still has Darwin-specific custody, signing/session,
and pressure-volume adapters. Implement and verify
their Linux equivalents here before a run. New plan memory budgets must fit
measured physical/effective cgroup capacity, include child reservations and
host headroom, and replace the old 20-GiB RSS envelope. Swap supplies no extra
physical-memory admission. Workload correctness, isolation, accounting,
pressure/recovery, and clean teardown remain required.

T42.H2a supplies native Linux process-tree/RSS records and executable-path
observations through the shared T40 collector. To run its finite real-host and
refusal checks on this machine:

```sh
GOMAXPROCS=2 go test -p=2 -count=1 -timeout=2m ./spike/t4013 -run 'TestLinux|TestObserveProcessTreeRecordsRealAndCanceled'
```

The collector admits at most 8,192 `/proc` directory entries and 129 selected
process candidates, with 4-KiB bounded stat/rollup records. Resident bytes come
from the kernel memory rollup, checked against the same lifetime, parent and
command before and after the read. These are sequential samples; they do not
prove an atomic tree, simultaneous resource ceiling or complete history of
short children. Missing rollup support, permission denial, malformed/overflowing
records and changed lifetimes/parents refuse. A command-name transition alone
may remeasure at most three times under the same context, accepting only a fresh
bracketed row of the same lifetime and parent. Denial never retries. A live
process never receives invented
zero RSS; a matching kernel-confirmed defunct process has zero resident bytes. Executable paths are observations requiring later independent image
custody; deleted images refuse. No sampler helper child is launched.

The rollup asks the kernel to walk each selected process's mappings/page tables,
so sampling cost grows with mapped memory even though returned data is bounded.
Context cancellation is checked between reads; an active kernel syscall is
cooperative rather than forcibly interrupted. Custody, session/orphan teardown,
pressure-volume adapters, new Linux-bound plans and memory admission are still
required before complete readiness. This command launches no ceremony. The first source-free native normal/race
record is [`native-accounting-rehearsal-1.json`](../../spike/t42h2a/native-accounting-rehearsal-1.json);
its owning backlog record preserves the broader baseline gate failures.

T42.H2b supplies a separate Linux amd64 direct-input custody primitive using
kernel-sealed anonymous memory files. Its finite native checks run with:

```sh
GOMAXPROCS=2 go test -p=2 -count=1 -timeout=2m ./spike/t421 -run '^TestLinuxInputCustody'
GOMAXPROCS=2 go test -race -p=2 -count=1 -timeout=2m ./spike/t421 -run '^TestLinuxInputCustody'
```

Two retained probes re-derive the host facts those checks assume, without
exercising phebs code:

```sh
go run ./spike/t42h2b/cmd/t42h2b-seal-probe
go run ./spike/t42h2b/cmd/t42h2b-ctime-probe
```

Run the seal probe before attributing a custody refusal to the implementation:
it asserts the 24 kernel invariants the constructor depends on and exits
non-zero if the host cannot protect direct inputs at all. The ctime probe
asserts nothing and only measures; it is what shows a permission change
restored inside one coarse inode-timestamp tick is not detectable.

The kernel must support explicit executable/nonexecutable memfd creation and
write, size, execute-bit and seal-set protection, which means Linux 6.3 or
later for `MFD_EXEC`/`MFD_NOEXEC_SEAL`. `MFD_NOEXEC_SEAL` applies
`F_SEAL_EXEC` automatically at creation; `MFD_EXEC` starts unsealed and takes
`F_SEAL_EXEC` through the explicit seal set. Policy denial or unsupported
protection refuses; these checks have no native skip or mode-only fallback and
require no additional sudo setup. Two checks execute and read the host
`/usr/bin/true`, so it must be a real ELF64 amd64 image; a missing or non-ELF
one fails loudly and never skips. Each copy is at most 256 MiB, at most 64 files
and 2 GiB total; those are local bounds rather than prospective aggregate
admission. Up to 2 GiB of anonymous shmem payload must be reserved separately
from process RSS against measured physical/effective cgroup capacity, with
children and host headroom and no swap credit. One reused 32-KiB buffer streams
construction; at most 64 read-only CLOEXEC keepers remain. Construction peaks at
66 owned FDs, and one scoped loan adds one keeper-equivalent FD.
The bounds are per instance and reserve no global capacity. Source reads may
also populate up to 2 GiB of reclaimable file cache; future admission must
account for concurrent instances, cache and kernel overhead as well as payload.

Original files and namespace entries stay mutable and caller-owned; custody
owns sealed copies. Byte/size/execute-bit changes are kernel-denied under any
mode, while other permission metadata remains mutable and invalidates custody
whenever it leaves a compared field changed. Observation is bounded by the
kernel's coarse inode clock: a permission change restored inside one tick
(measured ~1 ms granularity on 6.8.0-117-generic, where `t42h2b-ctime-probe`
saw 198/200 such sequences leave `Ctim` identical) changes no compared field
and is therefore not refused.
That narrows no byte guarantee, because the seals deny writes independently of
mode, so metadata comparison is defense in depth rather than the load-bearing
control. The native suite accordingly asserts unrestored mode drift and an
explicit `utimensat` timestamp drift, both deterministic, instead of a restored
chmod whose detection depends on clock resolution.
Checks inspect kernel metadata and seals without hashing the payload.
Scoped use serializes Check/Close until the trusted callback joins all users,
so at most one atomic bundle is outstanding per owner. T42.H2o adds
`WithInputs` for 1–64 distinct inputs from that owner, in request order;
`WithInput` is its single-input form. All selections are checked before loans
open; accepted descriptors are independently reopened read-only/CLOEXEC and
closed after use or on refusal, panic or Goexit. Nested loans still deadlock;
borrow the complete set in one call. Atomicity across different owners,
tool provenance, dispatch and executor drain remain separate obligations.
Returned callback errors propagate, and protection/close/cancellation failures
or callback panic invalidate custody. The caller must not escape descriptors
or mappings. Close releases owned FDs and drops their retained stat snapshots,
with no source removal or disk copies;
it cannot certify orphan/descendant teardown.

Each explicit bundle adds O(n), n ≤ 64, native metadata/seal checks, up to 64
temporary descriptors, bounded selection/entry/loan vectors and a duplicate-name
map under the existing mutex for the complete joined callback. No payload is
rehashed, source reopened, child started, cache changed or disk written by the
loan API. The single-input wrapper follows the same path at n=1. These are
per-owner bounds; aggregate RSS, memfd/cache and concurrent-owner reservations
remain required before Linux execution admission.

T42.H2p adds a separate `ProtectLinuxExecutionGit` owner for the actual Git
core and its six matching builtin aliases, copied into H2k's read-only tree.
It checks all original alias digests before and after construction, hashes all
seven protected images, and probes the protected version, exec-path and required
builtins. `WithGit` lends the root and a fresh closed file-transport environment;
attach that root as the first `ExtraFiles` entry (child FD3) and execute
`/proc/self/fd/3/core/git`. All children and descendants must join before the
callback returns. Do not reenter Git/tree methods or escape descriptors. Home
and temporary directories remain mutable trusted workspace inputs. This owner
grants no command/repository admission, shell/library/other-helper closure,
operational executor drain certificate or ceremony authority.

The Git mutex precedes the tree mutex and spans complete joined use. Explicit
construction creates two sealed-core probe roots, three protected-tree roots and
one H2k constructor helper, repeatedly hashes the bounded source/core aliases,
materializes and syncs seven regular files, transfers/verifies H2k copies, and
hashes all seven protected aliases. Its transient payload ceilings are one
256-MiB sealed core, 1.75 GiB of mutable files/page cache and 1.75 GiB of
protected tmpfs, plus bounded census/transfer buffers and the separately owned
helper image. These are separate costs for later aggregate reservation, not a
host allowance. Success releases the sealed core and mutable files. Loans add
constant kernel/tree checks and bounded workspace checks/environment allocation;
they do no payload hashing or original-source reads. Every constructor probe executes a protected descriptor; uncertainty retains
the actual session prefix and sealed/tree custody. Only this exclusive,
unpublished constructor transfers unfinished work to an unusable cleanup owner;
it publishes no identity, and Close keeps all inputs until drain is proven.
Ordinary loan callbacks must still join every consumer before returning.
Close observes the constructor prefix drained and H2k closed
before releasing tree/scratch; it removes unchanged recorded entries and then
empty directories. Unknown or replaced entries refuse cleanup and remain owned.
No recursive/forced/lazy cleanup or production caller is added. Go build/SDK,
executor ownership, full pressure/restore and prospective plans remain pending.

The ELF header screen and joined neutral executable prove only this primitive;
they do not admit tools, loader/library/helper closure, a signer, environment,
argv or ceremony dispatch. The screen admits only ELF64 LSB EI_VERSION 1
ET_EXEC/ET_DYN EM_X86_64 headers with e_ehsize 64, e_phentsize 56, e_phnum
1..128 and e_phoff 64..size holding the whole program-header table; anything
else fails closed with no weaker fallback, and `e_phnum <= 128` plus
`e_phoff >= 64` are conservative screen bounds rather than ELF limits.
Anonymous executed images need a prospective
kernel-object binding; the existing process observer still refuses deleted
paths. Linux tool/dispatch custody (T42.H2c), signer/namespace custody
(T42.H2d) and the shared Git/Go child-probe observation recipe (T42.H2e) have
since shipped; Git/Go SDK/helper location recipes,
session teardown, pressure adapters, new plan versions and complete
resource/readiness admission remain required. These commands launch no ceremony and establish no scale result.

T42.H2q's first neutral Go compile through inherited descriptor paths refused
Go self-execution and clean VCS stamping. The retained failed receipt is
[`descriptor-feasibility-linux-20261019.json`](../../spike/t42h2q/descriptor-feasibility-linux-20261019.json).
It does not admit a protected Go build. Keep the VCS and child-identity gates.
The fixed `TestLinuxGoBuildRequiredNativeNamespaceImportDiagnostic` checks
whether actual H2p/H2k FD-held roots can be bound into a sibling namespace;
it requires the same independently rebuildable `PHEBS_T42_INPUT_TREE_REQUEST`
and unprivileged native-test setup above. Expected foreign-mount refusal is a
diagnostic result only. Its test image is not an admitted build helper. The
protected Go SDK/module/source owner, reference builds and executor/resource
admission remain pending.
The corrected import diagnostic's
[`import-refusal-linux-20261019.json`](../../spike/t42h2q/import-refusal-linux-20261019.json)
records EINVAL for all three inherited root/work FDs and success for a fresh
child-local tmpfs control. Use no sibling bind-import recipe from these facts.
A new verified helper must construct its protected inputs inside the namespace
where the Go commands will execute; its build and lifetime proof remains open.

The fixed neutral namespace-build guard requires an independently rebuildable
exact-source request for `t42-go-build-helper` at
`PHEBS_T42_GO_BUILD_REQUEST`, the corresponding H2k request, and canonical
`PHEBS_T42_GO_SDK` equal to the reference request's SDK. Its private schema is
`linux-go-build-namespace-v1`, never a ceremony plan. Run the required tagged
`TestLinuxGoBuildRequiredNativeNamespaceComposition` as the unprivileged
consumer with a 50-minute test guard: each helper reference bootstrap retains
its own 20-minute cap; compilation and cooperative kernel cleanup are separate.
This composes only fixed neutral source with an empty module cache and exact
clean VCS stamping. Private fixture originals disappear before use, while the
installed SDK remains available. No full SDK/module/reference-tool provenance
or execution/resource admission follows. Native composition and detached-child/
cancellation qualification remain open; keep failed roots and diagnostics.

The first namespace composition at `8e1f0065` failed at `neutral-compile`;
[`namespace-failure-linux-20261019.json`](../../spike/t42h2q/namespace-failure-linux-20261019.json)
retains the undisambiguated cause, actual root/session observations and sticky
Close error. Run no unchanged retry. Distinct bounded diagnostics preserve the
original predicates for a changed-source confirmation.

The separate required `TestLinuxGoBuildRequiredNativePIDNamespaceCancellation`
uses the same independently rebuilt Go-helper request and explicit SDK, with a
25-minute test guard for bootstrap plus the fixed one-minute control. It copies
only a 27-byte sentinel; no SDK fixture or compiler workload follows bootstrap.
The helper launches one intermediate and one fixed new-session leaf, observes
adoption and SIGSTOP, and passes its pidfd. The controller must observe exact
leaf identity/state, actual PID1 SIGKILL Wait, leaf exit readiness and empty
root session before release. Unknown leaf identity or observation retains the
worker, image, inputs and pidfd; a fallback leaf kill is failed evidence.
This control is implemented but has no native qualification yet. Its nominal
tmpfs ceiling remains 2 GiB; the tiny payload grants no aggregate allowance.

The neutral metadata fence now expects Go's exact VCS-derived module version
and fixed commit timestamp, alongside the full revision and clean-tree checks.
[`neutral-metadata-host-control-linux-20261019.json`](../../spike/t42h2q/neutral-metadata-host-control-linux-20261019.json)
is an ordinary trusted-host metadata diagnostic only. It corrects the obsolete
`(devel)` expectation without admitting a protected compile or assigning the
first run's missing cause. Use the corrected source for the next namespace
composition; the lifetime control accepts no Go build and is unaffected.

The first lifetime control failed; preserve
[`lifetime-control-failure-linux-20261019.json`](../../spike/t42h2q/lifetime-control-failure-linux-20261019.json).
Actual root SIGKILL Wait and empty session do not identify the generic refusing
predicate or qualify detached cancellation. The corrected native controller
names each existing common start/READY gate and leaf observation. Run only the
changed source, with the same retained-custody rules and no relaxed check.
The control also now owns a copy of its initial 48-byte nonce/header before
reusing the wire receive buffer; a focused buffer-reuse regression pins it.

Exact corrected source `f9f8f314` passed both required guards with zero skips:
160.27s for controlled cancellation and 344.20s for the protected neutral compile,
including their independent reference bootstraps. The
[`native-guards-linux-20261019.json`](../../spike/t42h2q/native-guards-linux-20261019.json)
receipt records joins, 16,732 protected entries / 264,249,286 logical bytes,
cleanup and unchanged host-propagation brackets; independent receipt/source/
custody/cost review found no remaining issue. H2q.a is the qualified prerequisite.
H2q.b still requires the full owner, hiding selected original SDK/cache/source
paths and an implemented protected reference build. Parent H2q/H2 and aggregate
resource/readiness/freeze/ceremony gates remain open.

H2q.b's preparation owner returns retained cleanup custody after private-stage
creation, including failed construction. Its `Close(ctx)` must join preparation
Git and the H2k constructor before the caller disposes any private prefix. A
deadline is not a join. Unknown entries, replaced owner/payload directories or
incomplete reservations retain the prefix; cleanup never follows an internal
symlink to a still-matching source inode. The prepared tree supplies no executable
SDK path, reference-tool identity or aggregate allowance. Protected reference
execution and original-input hiding still require their separate native proof.

The distinct fixed reference transaction now has a required native author
driver. Prepare independently rebuildable exact-source requests at
`PHEBS_T42_GO_REFERENCE_REQUEST` (reference helper),
`PHEBS_T42_REFERENCE_CANDIDATE_REQUEST` (actual `t422-author` candidate), and
`PHEBS_T42_INPUT_TREE_REQUEST` (qualified H2k helper). The receiving agent builds
these requests; no hand-authored authority is accepted. Source/SDK/cache/lineage
must match between the first two requests. Run once on the exact reviewed tree:

```bash
go test -tags phebs_t42_native ./spike/t421 -count=1 -timeout=45m \
  -run '^TestLinuxGoReferenceRequiredNativeAuthor$' -v
```

This verifies an implemented tool build with the original SDK/cache/source
masked in the helper namespace and unchanged host root identities/propagation.
It does not execute the supplied candidate. On refusal retain the exact active
owner, joined-state diagnostics and private prefix; a deadline is not cleanup.
Source-free receipts record hashes and outcomes without copying private command
diagnostics. Native acceptance, aggregate H2 admission and all downstream
readiness/freeze gates remain separate.

The first actual-author native attempt at `a48ba614` failed at helper
`exact-source` before READY. Preserve
[`reference-source-failure-linux-20261020.json`](../../spike/t42h2q/reference-source-failure-linux-20261020.json)
and its raw diagnostics; actual roots joined and sessions emptied, while a
sticky helper Close refusal retained the empty private fixture parent. Do not
rerun unchanged source. The protected-source mode correction needs focused
normal/race, static and independent review before one changed-source native
confirmation. The stage-only failure supplies no successful author-build claim.

The changed-source confirmation at `71761b33` passed in 684.85s with zero
skips. Its
[`protected-reference-linux-20261020.json`](../../spike/t42h2q/protected-reference-linux-20261020.json)
records the actual plain-author reference build, 56,370 protected entries /
971,238,165 logical bytes, original-path namespace masks, complete byte/BuildInfo
equality, constructor/reference joins and empty sessions, exact fixture cleanup
and unchanged host identities/propagation. Keep the first failed receipt exact;
do not repeat this passed workload. H2q is a qualified component. Linux author/
executor consumption, pressure/restore, aggregate admission and downstream
readiness/freeze remain separate required work; no supplied author was executed.

H2q.c corrects the root launch ordering found during the next consumer review:
acquire the pidfd while the owned child is unreaped, then start its sole Wait.
An early exit is not permission to reopen a numeric PID after reaping. Keep the
same actual Wait/session-drain and retained-loan barriers after any pin failure.
The small early-exit regression qualifies this ordering correction; preserve
passed long native receipts without rerunning their workloads. H2r.a remains
pending until the shared correction and its focused/review gates pass.

The correction at `a7d3963d` passed real normal/race/tagged early-exit and
isolated-EMFILE regressions, tagged vet/scoped lint, docs/glossary and Linux arm64
compile-only. Every gate actually joined with an empty session; no test skipped.
The arm64 binary and its disposable cache were removed without execution.
Independent source/custody/cost review reports no findings. Preserve the first
`d1f63117` ST1008 lint refusal and corrected gates bound by
[`root-pin-linux-20261020.json`](../../spike/t42h2q/root-pin-linux-20261020.json).
Final evidence review precedes integration. Do not repeat passed long native
workloads: H2r.a adopts the primitive and separately proves its proposed route.

H2r.a next checks the prospective controller-held Git route using a fixed sealed
test child. With the independently rebuildable `PHEBS_T42_INPUT_TREE_REQUEST`
prepared, run only after focused/static and independent review gates pass:

```bash
go test -tags phebs_t42_native ./spike/t421 -count=1 -timeout=25m \
  -run '^TestLinuxAuthorGitRouteRequiredNativeControllerDescriptor$' -v
```

Child socket descriptors 3/4 are close-on-exec collision controls, not DA01/PC01
admission. The literal controller `/proc/<pid>/fd/<fd>/core` route must not be
resolved to the covered H2k placeholder. Eight fixed direct Git commands and
the tiny file-transport/pack chain must join before resource release. A timeout
retains the worker, image/Git/helper loans and exact private fixture; no fallback
or cleanup-by-timeout applies. This diagnostic preserves the public FD3 runtime
contract and proves no actual author, mutable-source owner, bootstrap/loader
closure, aggregate admission or readiness. Required native qualification is
pending; preserve any first failure without an unchanged retry.

The first native qualification at `83bdc7a3` passed in 175.92s with zero skips,
actual joins/empty sessions, fixed clone/content and protected delegation gates.
All 15 recorded wrapper/worker/direct/trace PIDs were absent, private TMP was
empty and the hashed native binary was removed after join. Eight pre-gates and
independent source/custody/cost review passed. Preserve
[`controller-git-route-linux-20261020.json`](../../spike/t42h2r/controller-git-route-linux-20261020.json)
and its frozen raw evidence; final evidence review precedes integration. Five
Trace2 exits are observed rows, not a complete history. Actual Linux author/
source ownership and authenticated bootstrap remain separate work.


H2r.b qualifies the standalone actual Linux author/source owner.
Prepare fresh current-source `PHEBS_T42_GO_REFERENCE_REQUEST` and
`PHEBS_T42_REFERENCE_CANDIDATE_REQUEST` for the helper and `t422-author`, plus
qualified `PHEBS_T42_INPUT_TREE_REQUEST`. Helper/author must select the same clean
source, SDK, offline modules and ancestry. The older 71761b33 candidate has no
Linux entry and is unsuitable. After immutable-source focused/static and
independent custody/cost review, the required full-population driver is:

```bash
go test -tags phebs_t42_native ./spike/t421 -count=1 -timeout=3h \
  -run '^TestLinuxAuthorRequiredNativeThreeLifetimes$' -v
```

This command performs a genuine protected
reference build, seals a canonical full-population plan, and executes A, B and
A-return through three actual authenticated CLI lifetimes. Require exact 4/3/3
Git attempts, 2,031,604-leaf inventories, canonical observed response/EOF,
terminal Pause/natural close, actual root Wait and empty sessions. Controls remain
3/4, sealed image/plan 5/6 are CLOEXEC, and nested Git uses the literal protected
controller route with no extra files. Original SDK/modules/source stay available
and unchanged on the host. The fixed Linux author sets only its own process
creation mask to 077 before source writes; the controller mask and ownership
guard stay unchanged. Qualify with fresh actual disk/resource observations;
<=2 GiB raw blob content does not bound Git allocation, protected inputs or peak
build workspace. Three bounded joined-source metadata samples report observed
logical/allocated bytes, without a phase-peak or unique-physical-byte claim.

The first required native run at `722c772b` passed in 957.80s with zero skips:
complete A/B/A-return inventories, exact 4/3/3 Git and terminal/root/session
completion. The current-source protected author reference matched complete bytes
and full BuildInfo; the actual inherited controller mask was 002. Exact fixture
cleanup and original-root identity/availability/host-propagation brackets passed.
The [receipt](../../spike/t42h2r/standalone-author-linux-20261020.json) preserves
all failed pre-gates and joined metadata observations. These byte snapshots are
not build/preparation totals, phase peaks or unique physical allocation. Final
evidence review precedes integration; shared-controller/live-server H2r.c and all
broader H2/readiness/freeze gates stay open. Do not repeat this passed standalone
long workload merely for downstream source-identical evidence edits.

H2r.c.a adds a distinct shared-controller `LinuxExecutionAuthorCustody.AuthorNextOn`
path. It accepts the genuine local root producer on that same controller and
only the next author producer 7/8/9 in owning plan phase 2/4/6. The first accepted
operation binds the source owner to standalone or that exact shared controller/
root; mixed-mode or rebound use refuses. Parent launch uses the fixed author
site through `StartInPhase`, and its sole genuine `Handle.Wait` settles admission
after synchronous root pinning. Own-producer 4/3/3, terminal Pause/natural close,
actual join and session drain stay mandatory. Successful shared completion leaves
unrelated producers/controller live; the caller owns phase transitions and final
fencing. A copied view or response supplies no launch or input authority.

These are per-operation input loans. A live server already borrowing the same
owners must not reenter this path for B; c.c supplies the separate internal held-
loan composition and source-lease handoff. Bounded fixed/tiny real-process tests
qualify c.a's launch/accounting layer only. The actual shared-author/live-server
acceptance remains c.c; b's passed standalone long workload is retained without
repetition. Shared snapshots include the caller's full configured producer and
phase-role registry, not just this author. They do not issue aggregate resource
reservations or complete H2/readiness/freeze authority.

A timeout's immediate mechanical result is unavailable while the worker is
unfinished; it is not evidence that no child started. Retain the worker, complete
input loans, source lease and exact private prefix until actual joining; inspect
private mutable fields only after done. Close cancels/waits but deletes no source.
On success the driver verifies the close barrier before exact fixture cleanup;
failed/unknown prefixes remain retained. Never retry unchanged failed native
source or close prerequisite helpers before dependent owners release. This gate
qualifies standalone author ownership only; H2r.c shared-controller/live-server
binding and all broader H2/readiness/freeze/ceremony gates remain open.

H2r.c.b introduces `PrepareLinuxExecutionEpochConfigs` for Linux input ownership,
using the idle genuine author's already-admitted sealed plan and source lease.
Choose a separate private parent disjoint from the author parent on the same
native volume; the owner creates its fixed sibling staging/constructor paths.
The owner protects three catalogs and five configs through two H2k trees, keeps
four native writable roots and reserves five loopback listeners. Configs embed
stable private catalog-directory-FD routes with regular final components. The
config/catalog loaders retain their regular-file and exact-byte checks; a raw
sealed-file FD alias remains a final symlink and is refused. Keep the epoch owner
and its author alive through every user of these routes.

`Check` returns a copied private epoch selection without consuming its listener.
`ReleaseListener` is one-shot and ordered, immediately before the future owning
native Start; closing the reservation cannot guarantee that another process will
not bind the address first. `Close(ctx)` refuses active use and retains uncertain
constructor/staging custody until actual joins. It closes private input resources
and retires only identified preparation files, preserving writable roots/source
bytes and their cleanup record. Paths, API keys and parsed configs remain private.
The actual live-server borrower and source handoff are still c.c; c.b issues no
server, aggregate admission, readiness/freeze or ceremony authority. Its bounded
native fixture proves the input owner's kernel mechanics, not reference-issued
actual-author authority. Source gates and independent review remain required.

The c.b [qualified input-owner receipt](../../spike/t42h2r/epoch-inputs-linux-20261020.json)
binds exact source `f10b5aa5`, fourteen pre-native gates and a 190.42s required
native pass with zero skips. Run an already-built native package test from
`spike/t421`, where its retained plan fixture lives; a repository-root wrapper
failed before construction and remains recorded. The passed test checks actual
protected mounts/routes, EROFS, ordered reservations, helper joins and exact
cleanup. Its fixed private author-root/sealed-plan fixture grants no actual
reference-author or live-server authority. Final evidence review precedes
integration; full c.c and prospective source-owned memory admission remain open.

PR #155 subsequently integrated c.b at `290e1518` after independent final review
with no findings. c.c's Linux live-server composition is implemented with
qualification pending. Its linked-workspace FD6 includes source and every mutable
preparation/epoch root. Session cleanup retains the original root unreaped while
draining pinned descendants, then performs the genuine Wait; a refused session
anchor preserves safe cancellation through an already pinned root.
Its source-owned v2 rehearsal policy constrains whole-controller RSS to 4 GiB,
separately charges protected payload, and keeps 1 GiB kernel/cache allowance plus
1 GiB host headroom. These are prospective sampled constraints, not kernel memory
enforcement or formal profile admission. Initial full reservation and subsequent
independent 2-GiB slack checks use fresh native physical/cgroup observations;
sampled owned RSS receives no slack credit. The owning PLAN decision retains the
complete formula, uncertainty and joining rules. No actual c.c gate is passed.

T42.H2s.a retains the creating Linux tracer actor's genuine root Wait result
separately from its aggregate operation error. A returned native ProcessState
records actual root status; session emptiness still requires the existing
pre-reap session proof and joined callback/descriptor retirement. A canceled or
capture-refused operation keeps its error even when its native root actually
joined and drained. No second Wait, PID-only inference or timeout substitutes
for that result. Native checkpoint restart, including its pressure and backup
variants, refuses before terminal mutation until root-first survivor and
measurement/control ownership is implemented. Do not treat this transport
prerequisite as checkpoint/successor qualification or as c.c acceptance.

T42.H2s.b's bounded root-first kernel control distinguishes a survivor's
original creation parent from its current adopter, and actual root Wait from
the isolated adopter's later child reap. Its test-only subreaper, positive RSS
and held-image observations qualify that mechanism only. They enable no runtime
survivor exception, checkpoint or successor; the existing refusal remains.

T42.H2s.c's private v11 policy retains the source-created parent as history
and the actual adopter parent as a separate current observation. After an
issued original-root pidfd kill and actual terminal proof, the whole meter
charges the union of current controller ancestry and exact source-owned
survivors. Current SID membership alone grants no authority. Unknown members,
missing leaders, changed lifetime or incomplete classification refuse; measured
RSS is never rewritten or subtracted. The original root stays unreaped until
its survivors retire through actual original-pidfd HUP. Production subreaper
and parent-death settings are unchanged. Phase-eight terminal quiescence joins
the selected engine-measurement EOF before dispatch Pause/PC echo; an accepted
HOLD/RELEASE must settle rather than be discarded. The external-adopter kernel
control qualifies these mechanisms only. Native checkpoint entry remains
closed until finish/successor/recovery composition passes its separate gates.
Do not retry maria or change its limits on the strength of these controls.

T42.H2s.d retains actual root Wait separately from actor cleanup failure.
A selected terminal finish accepts only the original SIGKILL ProcessState and
its native error or exact single-child Handle.Wait join; accounting, transport,
cancellation and nested/wrapped error shapes remain failures. It also requires
issued checkpoint/trace ownership, a live bounded operation and all actual
retirement joins. Expiry remains failure after later successful cleanup. The
multi-threaded actor root/child controls establish these mechanics only; they
are not production PC/SA checkpoint or successor proof. Native checkpoint entry
remains closed pending those composition gates and the c.c dependency.

Ben's 2026-10-22 cleanup/integration instruction permits a reviewed code
checkpoint despite v10's failed full qualification. Before deleting finished
remote fixtures, preserve their complete private archives and verify integrity
after local transfer. Verify task processes/mounts are absent and retire only
exact task-owned trees/caches. Keep the actual failure and outstanding native
acceptance visible; operator cleanup cannot establish the run's internal
custody, accounting or measured teardown PASS. Checkpoint entry stays closed.

For MED-495's retention-reader correction, cold focused/whole reader creation
hashes every shard through bounded reads from its original descriptor before
mmap. Digest and identity/mode/size/mtime/ctime checks remain mandatory; old and
current exact readers can remain held together. This avoids making every mapped
page resident merely for digest validation. It neither caps subsequent query
residency nor exempts file cache from physical/cgroup admission. Cache hits do
not repeat full hashes. Keep the 4-GiB whole-process bound and all corpus,
accounting and actual terminal custody/cleanup checks for the fresh maria run.
Its quiet scheduled monitor observes at most every 30 minutes, reporting phase
transitions, completion/failure or required action; unchanged artifacts need no
notification. Monitoring never launches a duplicate or retries qualification.

MED-496's T42.H2s.e protocol preparation adds a separate EM02 recipe for the
seven existing return/stale/checkpoint engine observations and one recovery
observation. It requires paired foreground/index V3 bindings and preserves
legacy EM01/V2. Recovery's control envelope includes phases 8–11, while this
recipe permits an engine observation only in phase eight; backup carry refuses.
No native constructor selects this recipe yet. Source selection, output debit,
policy and actual successor/recovery qualification remain separate prerequisites
before native checkpoint entry can open. This work does not alter Maria's
independently prepared RSS-correction source or its qualification inputs.

T42.H2s.f adds bounded isolated shell/sleep controls for a source-owned
survivor's actual creation and exec after the original root becomes terminal.
The original root remains unreaped during event/image/RSS checks. A descendant's
tracer terminal copy is followed by its real parent's reap and original pidfd
HUP before slot retirement. These are kernel mechanism controls, not a Surreal
parent-death exception or full checkpoint/successor proof. Native checkpoint
entry and Maria's independently running qualification remain unchanged.

T42.H2s.g uses one engine binding for the launcher's existing output reservation,
endpoint and bootstrap. Current Linux constructors still omit the recipe and
select EM01's six/one/two points. Prepared EM02 reservations are 712 bytes for
checkpoint and 232 for recovery, charged within the existing combined output
ceiling; they are not extra headroom. Recipe/runtime and checkpoint/recovery
shape mismatches refuse before launch. This plumbing does not select a new
policy or enable native checkpoint entry. Actual successor, retained-source,
PC/SA, custody, accounting and full qualification remain separate gates.

T42.H2s.h makes recovery workspace selection recognize Linux's native adapter.
The prepared stale/checkpoint/recovery path must retain all seven existing
sample points; a missing required response, observer or authority is a refusal,
not zero bytes. A later boundary failure preserves the accepted traversal prefix.
This correction does not enable native checkpoint entry or select a new policy.
Actual engine, successor, PC/SA and custody/accounting acceptance remain open.

T42.H2s.i binds Linux's existing policy, engine points and runtime to one
coordinator-issued identity shared with resource admission and trace issuance.
Current constructors retain historical v11, EM01 and runtime V2. The prepared
checkpoint descriptor selects no workload and grants no resource, measurement
or successor authority. Epoch-four entry remains unavailable; actual retained-
source PC/SA, custody, accounting and full native acceptance are still required.

T42.H2s.j's Linux checkpoint qualification path is separate from
the ordinary v11 flow. Its source-selected policy must retain exact predecessor
Wait, custody, endpoint retirement, terminal PC/DA/SA and retained-source cutover
before issuing a fourth-run context or releasing its ordered listener. A clean
measurement EOF is not proof that all seven checkpoint and one recovery points
completed successfully. Protocol facts and actual sample results are separate
requirements. The new native composition test remains opt-in and requires its
own exact image/profile and resource admission; no installed or qualified
checkpoint behavior is claimed.

T42.H2t.a prepares the Linux formal executor's image, original-parent and
control/liveness custody. It does not enable formal Linux outer/inner execution
or issue a complete profile. Actual protected reference/bootstrap composition
needs exact fresh admission. H2m pressure roots remain root-owned and private;
passing a directory FD does not make them valid unprivileged workspace paths.
Do not change their ownership/modes or substitute proc-FD aliases to bypass that
separate handoff requirement. Full MED-497 acceptance stays pending.

The required executor test uses both `phebs_t42_native` and
`phebs_t42_executor_native`. It needs its own admitted image, helpers, inputs and
aggregate resources before execution. Its admitted test binary must use
`-test.timeout=0`: the work context still expires after sixty minutes, while
uncertain cleanup retains the original process and helpers until actual
retirement. A hard test timeout could discard that owner. Private failure
records identify retained verifier workspaces; they grant no cleanup authority
and must remain beside failed fixtures. Tagged compilation alone proves none of
this native execution.
The bounded checkpoint passed normal/race and static/documentation gates plus
all four supported compile-only targets. This does not admit or execute its
protected reference/bootstrap composition; fresh exact prerequisites remain
required before that run.

T42.H2t.b's pressure-borrow source work requires a separate genuine root
executor actor and root-owned protected inputs, plus independently protected
target-UID inputs and a new target-owned image/leaf. Existing installed test
drivers and previous image approvals do not admit this composition. Its source
work changes no root ownership, global security or running Maria fixture.
Any future privileged run requires the exact broker/target/UID/namespace/tool
and aggregate resource admission; actual nested Wait and unchanged nonforced
pressure-volume teardown remain separate gates. The bounded source checkpoint
passes connected normal/race, static/docs and all four supported tagged
compile-only targets. Both required actual Linux compositions remain unexecuted;
these checks do not admit an image or establish full qualification.

T42.H2t.c's next source recipe places the real author in a new target-private
namespace through an authenticated workspace descriptor and tracked root-to-
target bootstrap. Its new reachable view does not change the original H2m root
or public canonical-path checks. New helper `/tmp` layouts retain host runtime
libraries and exact original-input masks; they are not chroot isolation. The
same original PID/Wait, exact credentials and actual borrower retirement remain
mandatory. Existing installed images do not admit this new composition.

Only creation-time designated new healthy-ephemeral outputs may use its new
bounded physical retirement policy. Full inventory and all real borrower joins
precede removal. Failed work remains retained; a failure during otherwise
eligible disposal retains the truthful remaining partial root. Do not adopt an
existing fixture, invoke recursive host cleanup or infer teardown from a
retirement record. The selected limits charge up to 1,025 MiB of explicit
row/name backing plus below 1 MiB of fixed journal tables; no separate
temporary backing is allocated and they prove no aggregate RSS fit. Git 100755
blobs admit 0755 only in the protected reference-source checkout under
`preparation/<reference-workspace>/source/`; no other preparation path and no
payload or author role admits group/other access bits. Source implementation is
staged on the ticket branch; independent review precedes this checkpoint, and
fresh native admission and all native acceptance remain pending.

The v11 Maria attempt stopped during physical B on a service-state SDK reply
timeout. The 2026-10-23 correction makes selected preimage lookups use the
existing unique index; it preserves the 30-second RPC deadline, 512-record
payload cap and all mutation fences. A bounded lookup replay is not full
qualification. Retain the failed fixture and actual terminal accounting/cleanup
errors; report new exact-source readiness before starting a fresh admitted run.

The v12 attempt reached logical handoff before joined-output parsing exposed
an earlier cold-phase resolver-byte excess. Each successful retry read remains
charged; the frozen ceiling and five-minute materialization deadline stay exact.
Default resolver builds now lease the existing bounded Git batch reader and
join it before publication; explicit readers retain their behavior. Private
first-observed refusal stages and saved joined-prefix summaries distinguish
handoff failures without new probes or changed error/acceptance semantics.
Preserve failed fixtures and report missing full qualification explicitly;
this correction starts no rerun and grants no new driver/profile installation.

The v13 run later failed its return Health/ReturnA assertion with an unjoined
`trace/event-turn` refusal. Its underlying cause remains unknown. Private trace
diagnostics now distinguish previously generic branch refusals and clear stale
current-task context before detached retirement; the native test distinguishes
return Health from ReturnA. These diagnostics add no probe or acceptance credit.
Actor and tracee TIDs normally differ, and owner-wide TID counts include retained
detached witnesses. Preserve an unknown flow's owners and failed fixture; process
absence or an empty sampled wrapper session does not prove complete internal
custody, accounting, RSS fit or cleanup. No retry or security change follows
from these diagnostic-only corrections.

The first exact `2754d208` full-native attempt completed its three actual
reference comparisons, then correctly refused policy v1 before any author or
server operation: 10,504,626,176 required bytes exceeded 8,633,675,776 observed
available bytes. Its
[failure receipt](../../spike/t42h2r/live-borrow-admission-failure-linux-20261020.json)
and private fixture remain retained. The zero-counter hierarchy root is valid;
this record identifies no workload peak or cause of host memory consumption.
The v2 RSS stop is stricter; it grants no sufficiency claim or unchanged retry.
After actual joins, operation/admission refusal remains a flow failure while
successful keeper retirement permits explicit cleanup of the other owners.
Actual custody/close errors stay errors; a driver may proceed to the next owner
only after verifying the current one actually closed. Unknown joining still
retains the full loan scope. Corrected-source review and full native acceptance
remain required.

Operational cancellation and control settlement have distinct private lifetimes.
Cancellation stops work and forbids new Starts immediately; the accounting
transports remain alive for genuine terminal exchanges, Wait/EOF and receiver
joins. Their owner ends the settlement lifetime only after those controls close.
Canceled or failed controls still refuse; cancellation never establishes a join.

The next private Linux policy v3 keeps sampling through server cleanup. A
source-armed expected stop may classify the exact still-unreaped original child
as `owned-defunct`, using fresh pidfd/WNOWAIT, birth, parent, name, SID and
namespace checks. Its census row, count and sampled RSS remain intact; this is
a custody/state observation at classification, with no post-death executable
claim. Unknown or unexpected deaths still refuse. Final genuine Wait shares
the existing census gate; slow Wait/pump/accounting settlement can still exceed
the unchanged two-second probe deadline and refuse. No timeout or memory bound
is relaxed. Historical receipt validators are unchanged, and full native
composition remains required before c.c can qualify.

The subsequent exact `909abcea` full-native attempt passed all three protected
reference comparisons and initial v3 resource admission, then failed during
author A before an accepted response; no server launched. Its
[retained failure receipt](../../spike/t42h2r/live-borrow-author-failure-linux-20261020.json)
keeps the failed fixture and binds its source/raw control files. The first
resource, census or classification failure is unknown. Corrected cleanup must
carry genuinely joined sampler/control errors as flow errors while preserving
actual keeper/postcheck failures. The next diagnostics retain the first bounded
private predicate before cancellation plus the actual author Wait status; they
cannot attribute the earlier run. A separate finite author/nested-Git sampling
race must be reproduced and closed through source-owned lifecycle custody
before another full composed attempt. Memory, deadline and refusal bounds stay
unchanged; pre-native passes establish no composed qualification.

The next exact `c92ea2de` attempt refused initial memory admission before
operational author/server launch, after all three protected comparisons joined.
Its [memory-refusal record](../../spike/t42h2r/live-borrow-memory-refusal-linux-20261020.json)
retains the failed fixture and actual observation separately from derived
requirement arithmetic. Preparation now collects/scavenges unused Go heap once
with genuine loans still held, before fresh native admission; it promises no
memory reduction and grants no credit against the unchanged full formula.
Cancellation is checked around this synchronous, non-interruptible checkpoint.
Private logs retain saved component footprints and build inventory, including
refusals, without rescanning. The old author cause and extra payload attribution
remain unknown; finite-child custody still precedes another full native run.

A [standalone finite-Go-tree mechanism](../../spike/t42h2r/finite-go-tree-mechanism-linux-20261020.json)
now proves genuine root/application DA waits and two original-parent reaps
while that parent is alive in its fixed fixture. It includes a real inherited-
image no-exec lifetime matching the pinned SDK's pidfd-support helper shape and
conservatively overlapping RSS;
no universal helper count, SDK-private Wait result or executable-history claim
follows. Both earlier failures remain retained. The source is saved as
`.go.txt`, outside default Go test discovery. Production Start/trace/Wait and
complete census/reap integration, actual helper chains, missing-barrier refusal,
cancellation and unknown-prefix custody still precede a new full composed run.
Do not use ptrace EXITKILL or an absent PID as a genuine Wait/session-join oracle.

Prospective private policy v4 makes the admitted held-flow owner create and
retain each author/server tracer; operators supply no numeric PID or tracing
assertion. Actual held executable checks precede root entry, inherited-process
continuation and each exec continuation. An owned dead descendant requires
current whole-process terminal evidence and the original identity/pidfd chain;
a zombie leader with live threads does not qualify. Observed row RSS is kept.
The sampler gate covers Start/capture and terminal-copy/reap transitions; a
slow transition can still exceed the unchanged two-second probe limit and
refuse qualification. DA waits, session drain, callbacks and notifier closure
must actually finish before namespace/input retirement. Missing evidence keeps
custody; cancellation does not turn it into a clean result. No additional host
entitlement or manual ptrace setup is requested. Final retirement also checks
bounded host status before/after observer join for unknown actor-traced leaders,
including zombies; it grants no signal/reap authority from those observations.
A missing trace birth cannot silently become a clean cancellation result. This
implementation passed bounded own-image kernel and race controls with clean
source/cost review, lint/vet, docs/glossary and supported 64-bit compilation;
full current-source composed native acceptance remains open. Private native
failure logging preserves locked first-cause snapshots while an unknown worker
still holds its loans; it reads no unjoined mutable actor state. Neither a
failure snapshot nor test completion substitutes for genuine native joins.

The full `67434d94` attempt passed protected tool comparisons and initial memory
admission, then refused author A on a controller pidfd live-before check. Its
original poll count, mask and errno are unknown; do not call it an EINTR proof.
The author actually joined after cancellation, but no server started. Preserve
that failed fixture. Prospective private diagnostics keep numeric poll results;
only EINTR may be retried on the same descriptor with the same context/deadline.
Dead/invalid descriptors and every identity/image fence remain strict. These
mechanics still need real pidfd controls, exact gates and full native acceptance;
no operator entitlement, relaxed memory bound or unchanged retry is selected.
A separate pending-child close error now disarms its descriptor capability
before close; unknown custody retains its actor and loans instead of retrying a
potentially reused integer. This safety correction does not identify the earlier
controller poll failure.

A separate bounded Git-parent trace then stalled with a Z leader and a sibling
still traced/stopped in that same group. Its root Wait is unproved. Prospective
private v5 may reconcile only current nonleaders under the original unreaped
TGID/pidfd and exact tracer/parent/SID/namespace/held-image checks. It adopts no
process leader or missing creation history. The existing sample gate must span
dying-group cleanup to actual whole-group terminal evidence; no Z-row zero-RSS
substitution or extended probe window is allowed. Real root Wait status and all
transport/session joins remain mandatory. Source qualification is pending.
The first v5 control failed a transient-map coverage assertion after actual
group terminal evidence; its genuine root Wait was not reached. Preserve that
failed prefix. A corrected coverage observation must record the actual stop
kind and complete genuine Wait/HUP/DA cleanup once terminal custody is proved;
an outer timeout or missing PID cannot substitute for those results.
The explicit Linux native signal-stop control uses the already installed
Python/ctypes solely as a fixed two-thread kernel fixture, with its actual
interpreter image held. It must refuse a different thread shape and prove
actual SIGKILL Wait/HUP/session/DA closure. This is no production interpreter
selection or tool admission; the separate Go exit control still requires
natural Wait0. No extra operator privilege or compiler installation is needed.
A later full affected race prefix expired its unchanged Go-parent context.
Preserve the failed raw/source evidence; its missing timing does not establish
the cause. Prospective actor acquisition now queues under the same two-second
turn context used for native work, preserving held dying/pending gates and
release-before-observer-join. A timeout refuses qualification and retains
custody; it cannot become a kernel-death assertion or a longer probe window.
No operator deadline/cadence change is selected. Fresh exact gates remain open.
The next retained stress prefix identifies EINTR in a trace pidfd poll; it does
not identify the earlier controller refusal. Normal trace work retries only
EINTR on the same descriptor and existing context. Existing retained cleanup
loops instead discard the interrupted attempt and reach their existing tick
before a fresh real poll; they never infer readiness/HUP or release loans from
EINTR. Other errors remain strict, with no added timer or validation grace.

The v5 [bounded qualification record](../../spike/t42h2r/event-trace-v5-bounded-linux-20261020.json)
now binds the real natural-Wait0 and delivery-stop/SIGKILL9 controls, 121 normal
and 121 race nodes, two native controls per mode, unchanged repeated Go/Git
closure and static/platform checks. Two explanatory nil-context test comments
are the only functional-gate carry; all failures remain retained. These results
permit a fresh immutable-source full composition attempt under the unchanged
host/resource fences. They supply no full native, parent H2, readiness/freeze
or scale pass. Require the fresh runtime policy digest to match the v5 source
binding; never reuse an old supplied image or treat wrapper PID absence as join.

Exact `e934dd6e` subsequently failed during cold indexing after protected
comparisons, fresh memory admission and author A's genuine Wait0 passed. The
joined whole meter recorded an accepted sampled RSS sum above 4 GiB. Exact
bytes and process attribution were omitted from the retained log; this is no
OOM or classifier-failure claim. The [failure record](../../spike/t42h2r/live-borrow-cold-rss-failure-linux-20261020.json)
preserves source/raw bytes and the failed fixture. A separate wrapper hash-prefix
comparison was false although the expected prefixed policy digest is in stdout.
Preserve both failures. Future native failure reporting prints saved joined
whole/server process snapshots without another probe. Establish a source-owned
memory correction before fresh acceptance; do not rerun unchanged, raise the RSS
threshold or reduce the workload to turn this safety stop into a pass.
The focused saved-state and unjoined-state controls pass normally and with
race, with tagged vet/lint and documentation checks. They qualify the failure
reporting only; full composition and a memory correction remain open.

The prospective private v6 flow uses one fixed serial Zoekt HEAD indexing
recipe, carried by the authenticated resource-issued tool binding. It keeps
the same source workload, file/shard/trigram limits, 4-GiB RSS guard and phase
deadlines. No operator environment or config knob enables it; ordinary and
Darwin execution keep their existing behavior. Return-A gains no Workspace or
FD6 authority. Source/review gates and the unchanged full native gate must pass
before this becomes a qualified memory correction; elapsed indexing may rise
and a later safety stop remains possible. Historical formal V1-V5 bytes stay exact.

The subsequent v6 bounded record
[`serial-index-v6-bounded-linux-20261020.json`](../../spike/t42h2r/serial-index-v6-bounded-linux-20261020.json)
passes the fourteen serial source/refusal/package/race/static/compile/docs gates
with clean independent source/cost review. This qualifies the candidate recipe
for fresh immutable preparation and the unchanged complete native gate. It
does not establish memory fit, full composition, readiness, freeze or ceremony
authority. Later qualification prose receives fresh documentation checks.

Exact `f365c9b8` then failed the full native gate after 3,001.3825s.
Three protected comparisons and fresh v6 initial admission passed; the first
refusal was `event/identity` at a registered Git leader's EXIT event, with
fresh SID1065407 differing from required SID1059268. Its exact command and
original parent were not retained. The flow stayed unjoined, so neither a
joined RSS conclusion nor complete cleanup is available. The
[session-identity failure record](../../spike/t42h2r/live-borrow-session-identity-failure-linux-20261020.json)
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
[bounded foreground record](../../spike/t42h2r/foreground-git-v7-bounded-linux-20261020.json)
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

The next exact `a45536f7` full attempt passed initial memory admission and
author A, then stopped at a retained grpc-caller staging refusal: the third
attempted fact exceeded typed partition8's reservation of two. Read-only
production extraction replay reproduces that refusal and stages all 56
applicable partitions under the already-versioned corrected typed-scope
allocation. The current typed partition emits 10,999 facts; the historical
oracle expects 165 in a member partition and none there. Configuration, policy
and semantic oracle therefore need one prospective contract correction before
the next full attempt. Keep the failed fixture and historical contracts exact;
this diagnostic is no real-store publication, memory-fit, cleanup or native
acceptance pass. No process/RSS/deadline or aggregate extraction bound changes.

The prospective V6 source correction selects the existing
`experimental.typed_scope_reservations` policy through the genuine Linux
live-borrow owner, with matching config, plan/generation and per-partition
semantic bindings. Historical plans and the formal V5 executor remain exact;
V6 has no formal host admission yet. Its expected caller facts remain explicit
unresolved gaps, with source citations checked independently in the bounded
replay. Repeated immutable-content offers are charged, including typed-source
and Thrift rereads; attempt, memory, deadline, extraction and transaction caps
remain unchanged. Bounded normal/race and static qualification now pass with
clean source/cost review; the
[record](../../spike/t42h2r/live-borrow-typed-extraction-v6-bounded-linux-20261021.json)
retains the earlier test-only race timeout. Full native acceptance remains
pending; no production option is enabled by constructing this plan.

The next full run at `9bc9e426` passed protected comparisons and initial memory
admission, then failed first-server `health-a` on a proc-stat read disappearance.
Its [record](../../spike/t42h2r/live-borrow-detached-read-failure-linux-20261021.json)
retains actual outer Wait1 and unknown inner custody. Preserve the fixture;
neither initial admission nor absent sampled session members closes ownership.
Only already witnessed nonleader EXIT metadata may retire on open/read ENOENT
or ESRCH, with a successful close and no overflow. Other errors and current
binding mismatches still refuse. Live-process identity, image, parent/namespace,
group-terminal and genuine Wait checks stay exact. No retry or new admission
is authorized by this classifier correction alone; qualify its bounded real
EXIT-detach control and reviewed source before fresh full native acceptance.


Exact `304b2b8d` subsequently failed cold final workspace measurement after
3,448.923s with HTTP409 `workspace sample refused`. Its first resource refusal
is `operation-return/cold-to-warm`; do not attribute the later unavailable
samplers to RAM or infer clean custody from eventual joins. Exact source, raw,
HTTP body and server log are preserved in the
[failure record](../../spike/t42h2r/live-borrow-engine-measurement-failure-linux-20261021.json).
Initial RAM admission and all three
protected comparisons passed, but complete native acceptance remains open.

Prospective private policy v8 supplies the missing Linux engine guard and a
separate authenticated EM01 FD7 lease for selected traced servers. Preserve the
real FD6 workspace, SDK-idle/sole-Wait locks, every actual owned thread stop,
whole-tree sampling during the walk, and actual resume before release ACK.
The source-derived existing point maxima are six/one/two for producers
two/three/four; later checkpoint/pressure/restore points are not admitted.
Original phase clocks, two-second probes, five-second cleanup-only bound and
numeric reservations remain exact. A callback, transport, identity or resume
failure cannot commit a byte maximum. Bounded controls and review must pass
before a fresh complete full run; do not retry the failed source unchanged.

The positive Linux engine coordination controls require `phebs_t42_native`
and `/usr/bin/cc`; they compile a fixed own pthread fixture before starting any
trace owner, and log source/image hashes plus actual compiler Wait. Workers
are created at explicit readiness boundaries and joined before exit. These
controls prove measurement mechanics, including post-resume thread admission,
not universal shutdown. A fatal group exit can replace another thread's
pending creation-event message between native inspection calls. Lost creation
history still refuses; never guess its child identity or infer clean custody.
The independent fixed own-child kernel reproduction does not repair the older
generic failure or qualify the full run.

The RAM-review correction retains at most eight idle V2 observation inventory
roots across the server, in order of last release. Active and provisional
leases remain pinned independently of that idle bound. Recent roots stay warm;
an evicted root is fully validated on its next cold open. Collection evicts
the selected unleased root and excludes new leases through its retirement
rename. This bounds historical cache retention, not active application RSS.

Prospective private resource policy v9 preserves v7/v8 and every numeric
admission limit. After the existing preparation cleanup, it saves the already
read controller census RSS with start/wall timing, then reads five fixed Go
runtime metrics once: heap objects, unused space within live heap spans, free
but unreleased heap spans, released heap spans, and heap stacks. The native
failure log includes explicit availability and separate timing for this heap
snapshot. These are sequential diagnostic observations, not an atomic host
memory decomposition or admission credit. There is no extra census or GC,
periodic sampler, child or workload preparation. A failed admission still
returns the exact zero calculation; old failures and fixtures stay unchanged.
Full native acceptance remains pending; no retry is implied by this correction.


The maria run later passed protected comparisons, held-input admission and
author completion, then failed physical-B when sampled whole-process RSS
exceeded the unchanged 4-GiB constraint. Preserve its failed fixture and
terminal accounting errors; initial admission is not a full memory-fit pass.
Prospective private v10 selects `GOGC=50` only in the authenticated Linux index
child environment, alongside the existing serial HEAD recipe and foreground
Git maintenance. It reduces allocation slack through more frequent garbage
collection; it is not a hard memory limit or permission to relax the aggregate
RSS stop. The index workload, checks and deadlines stay exact; extra GC CPU
can still cause a deadline failure. Ordinary configuration and Darwin retain
their existing environment. Bounded comparisons and review do not replace a
fresh complete qualification result.

The first source-free normal/race and twenty-repetition record is
[`sealed-input-rehearsal-1.json`](../../spike/t42h2b/sealed-input-rehearsal-1.json).
It binds `c07bc930` and is preserved unchanged, so it no longer describes the
review-corrected tree. The independent review reproduction, including the
off-host linux/amd64 twenty-repetition run, the kernel sealing probe and the
coarse-clock flake diagnosis, is
[`review-reproduction-1.json`](../../spike/t42h2b/review-reproduction-1.json).
That host is not the selected T42.H1 machine, `cmd/go` cannot run inside it and
no `-race` build was possible there, so a fresh native normal and race rerun on
the selected host is still required.
Its owning backlog preserves the broader T421 gate qualifications.

T42.H2c binds selected direct tool images to those sealed bytes. Implemented Go
roles undergo the same independent exact tracked-source/module/SDK build and
complete byte comparison; the public path verifier keeps its existing recipe.
SurrealDB alone supports a Linux external sealed-image probe. With the prepared
host PATH loaded (including its SurrealDB binary), run the finite native gates:

```sh
GOMAXPROCS=2 go test -p=2 -count=1 -timeout=10m ./spike/t421 -run '^TestLinuxToolCustody|^TestVerifyExecutionReferenceToolComparesExactBinaryBytes$'
GOMAXPROCS=2 go test -race -p=2 -count=1 -timeout=10m ./spike/t421 -run '^TestLinuxToolCustody|^TestVerifyExecutionReferenceToolComparesExactBinaryBytes$'
GOMAXPROCS=2 go test -race -p=2 -count=1 -timeout=2m ./spike/t4013 -run '^TestLinuxProcessImage|^TestLinuxDeletedExecutableRefused$'
```

The native SurrealDB test fails if its prepared host tool is missing; it does not
skip. The production API receives an explicit selected image, never discovers a
PATH executable. The version probe executes its sealed FD with a closed
argument/environment recipe, 4-KiB stdout/stderr caps, a ten-second command
context, joined root and existing bounded preparation-session drain. Version
syntax is observation, not vendor attestation or helper/loader/library closure.
Uncertain probe drain/removal returns non-nil unusable cleanup custody. Retain
that handle, keeper and private scratch; retry Close for observation/removal.
Close does not signal a reused PID or dispose scratch before join/drain. The
preparation drain originally used the inherited bounded Linux `/bin/ps` helper,
including one additional final census before scratch removal; T42.H2f has since
replaced that helper with a bounded native `/proc` census, so the drain still
performs the same additional final census but launches no child.

The new process matcher compares a live task's executable inode with a held
image under two bounded stat brackets and a pidfd exit fence. It supports
anonymous/deleted kernel objects; the existing pathname observer still refuses
deleted images. This is one sample, not continuous exec history, process
ownership or authorization. No process census, helper or image hash is added to
that matcher. Protected-image scoped callbacks must join all users, avoid
escaping FDs/mappings and avoid reentering custody methods; a refused use leaves
the tool permanently unusable.

Each tool copy can hold 256 MiB of anonymous payload beyond process RSS, and its
reads may add 256 MiB of reclaimable source cache. Budgets must also include
concurrent instances, children, reference compiler/cache and kernel overhead.
These limits reserve no global capacity; reference build/cache and trusted
external child work have no new hard RSS/disk quota. The existing cooperative
reference-build deadline and native command/output/cleanup bounds remain. New
Linux external provenance deliberately fails historical freeze validation;
retained plans and evidence keep their original versions. Signer/namespace
custody (T42.H2d), the shared Git/Go child-probe observation recipe
(T42.H2e) and native Linux session/hard-death supervision (T42.H2f) have since
shipped; Git/Go SDK/helper location recipes,
complete pressure/restore adapters and prospective measured
resource/plan/readiness admission remain required. These checks execute no ceremony and establish no scale claim.

The source-free exact-commit record is
[`tool-custody-rehearsal-1.json`](../../spike/t42h2c/tool-custody-rehearsal-1.json).
It distinguishes the actual SurrealDB observation from the neutral Go fixture
and preserves broader baseline gate qualifications in the owning backlog.

T42.H2d adds Linux signer, namespace and returned-evidence custody behind build
tags widened from Darwin alone to Darwin or Linux. Four returned-evidence files
are pure tag widenings with no logic change; only exclusive key promotion is
platform-specific, using `renameat2` with `RENAME_NOREPLACE` on Linux and
`renameatx_np` with `RENAME_EXCL` on Darwin. Run the finite native gates:

```sh
GOMAXPROCS=2 go test -p=2 -count=1 -timeout=10m ./spike/t421 -run '^TestExecutionSigner|^TestExecutionReturned|^TestExecutionSystemTool|^TestExecutionProfileSigner|^TestLinuxSystemTool|^TestLinuxExternalTool|^TestRenameExecutionSignerExclusive'
GOMAXPROCS=2 go test -race -p=2 -count=1 -timeout=20m ./spike/t421 -run '^TestExecutionSigner|^TestExecutionReturned|^TestExecutionSystemTool|^TestExecutionProfileSigner|^TestExecutionAuthorizationOutput'
GOMAXPROCS=2 go test -race -p=2 -count=20 -timeout=5m ./spike/t421 -run '^TestLinuxSystemTool|^TestLinuxExternalTool|^TestRenameExecutionSignerExclusive'
```

On the selected host these measured 102.326s, 666.082s and 4.596s with no skip
and no data race. The key-generation gate runs the real host
`/usr/bin/ssh-keygen`; it fails rather than skips when that fixed-system image is
missing, and it needs a writable private namespace root so the exclusive
promotion can move once and refuse any replacement. Ceremony claim, one-shot
attempt, promoted-file drift, post-claim temporary collision and
known-destination refusals all apply before any mutation, so an interrupted run
leaves no partially promoted key.

Fixed-system admission keeps two deliberately distinct seams. The external-tool
observer admits by resolved-path equality, so `/bin/sh` is admitted through its
resolution to `/usr/bin/dash` and runs no version child; the system-tool holder
keeps the stricter literal-path rule and therefore refuses that same packaged
symlink. Do not "fix" one seam to match the other: the holder's literal-path rule
is the load-bearing control for held custody, and the observer's resolution is
what makes a distribution symlink usable at all. A fixed-system image must be a
root-owned regular non-set-ID non-writable executable with a stable volume tuple;
no read-only-mount claim follows from holding it. As shipped, Git, Go and
SurrealDB child-probe roles all refused on Linux before any path resolution,
scratch directory or execution, so an unadmitted recipe cost one string
comparison and left no scratch entry behind. T42.H2e has since admitted the Git
and Go recipes on that same public observer; only SurrealDB still refuses there,
before resolution, scratch or execution, keeping its sealed custody the single
Linux route.

This slice supplies no signer-driven ceremony entry point, no command permission
and no scale result. Git/Go SDK/helper location recipes, native
session/descendant hard-death supervision, isolated pressure/allocation/restore
adapters, new Linux-bound plan versions and aggregate
physical/effective-cgroup resource/readiness admission remain required.

The source-free exact-commit record is
[`signer-custody-rehearsal-1.json`](../../spike/t42h2d/signer-custody-rehearsal-1.json).
It names the observed fixed-system tools with their literal and resolved paths,
distinguishes the retained full-package baseline failure from this slice, and
preserves the changed-file lint qualification in the owning backlog.

T42.H2e admits the shared Git and Go child-probe recipe on the Linux public
external-tool observer, so both frozen hosts now run one identical closed recipe
instead of Linux refusing every version probe. Linux admission is a fail-closed
allowlist of the roles that carry an explicit decision — the two child-probe
recipes and the three fixed-system images that run no version child — so a future
probed role refuses rather than being silently observed with no platform
decision. SurrealDB keeps its single Linux route and still refuses on that public
path. With the prepared host PATH loaded
(so `git` and `go` resolve, and the sealed SurrealDB probe can find its image),
run the finite native gates:

```sh
GOMAXPROCS=2 go test -p=2 -count=1 -timeout=20m ./spike/t421 -run 'ExternalTool|ExternalProbe|LinuxToolCustody'
GOMAXPROCS=2 go test -race -p=2 -count=1 -timeout=20m ./spike/t421 -run '^TestLinuxExternalTool|^TestObserveExecutionExternalToolRefusesUnadmittedRolePathAndContext|^TestRunExternalToolProbe|^TestLinuxToolCustody'
GOMAXPROCS=2 go test -race -p=2 -count=20 -timeout=30m ./spike/t421 -run '^TestLinuxExternalTool|^TestRunExternalToolProbe'
```

On the selected host these measured 43.733s, 48.100s and 98.216s with no data
race and no failure. The first selector is deliberately unanchored, so besides
the Linux evidence — 19 passing top-level tests and 86 passing subtests — it also
selects six pre-existing Darwin-gated tests that skip on Linux:
`TestObserveExecutionExternalToolBindsRealGitAndGo`,
`TestObserveExecutionExternalToolBindsFixedNativeImagesWithoutVersionProbe`,
`TestObserveExecutionExternalToolRefusesVersionOfWrongRole`,
`TestObserveExecutionExternalToolRefusesDelegatingAppleGitShim`,
`TestObserveExecutionExternalToolOptionalRealSurreal` and
`TestExternalProbePreparationParentRetainsScratch`. Those skips are expected on
this host and are not a Linux coverage gap; both anchored race selectors report
zero skips. Do not narrow the first selector to manufacture a zero-skip number.
The twenty-repetition boundary emits 680 pass lines: 34 top-level and subtest
passes per repetition across 9 top-level tests and 25 subtests. Test selection
discovers images through the prepared host PATH, but
the production API always receives an explicit selected absolute path and
performs no discovery; a missing required image fails the test rather than
skipping it. Git's oracle is structural, not nominal: `git --exec-path` must
resolve to a directory whose `git` core image hashes equal to the selected
image, so a delegating shim cannot bless an unrelated helper. On this host that
equality holds because `/usr/bin/git` and `/usr/lib/git-core/git` are separate
regular files with identical bytes. The exec-path itself holds 172 entries — 142
symlinks to that core image, 3 symlinks to `git-remote-http`, 25 other separate
regular helper executables, the `/usr/lib/git-core/git` core regular file that
hashes equal to the selected image, and one `mergetools` directory — and every
helper stays unadmitted, so the equality oracle admits a core image and not a
helper manifest. Go's oracle requires exactly
`go version <runtime.Version()> <GOOS>/<GOARCH>`, so the prepared
`go1.26.5 linux/amd64` toolchain matches and any other build refuses.

Three operator caveats. The new Linux refusal tests assert exact messages, so on
`linux/arm64` the frozen-host platform gate fires first and they fail; arm64
Linux is not a claimed gate for this slice. Each admitted probe child runs
through the shared reference-command session drain, which at this slice
enumerated the whole host with `/bin/ps -Ao pid=,stat=` (128 KiB output cap, 2s
probe timeout) plus one `getsid` per host PID, polled every 10ms until the
session is empty or the 5s deadline expires. Observing Git therefore spawned at
least two full-host census children and Go at least one, so on a host with a very
large process table these probes were noticeably more expensive than the two
version children alone. That cost was inherited from the existing Darwin recipe
and failed closed; T42.H2f has since discharged it, and the drain now launches no
child at all. The full
`spike/t421` package is still not green. Its completed 120-minute run finished in
6571.347s and enumerated 639 top-level passes, 2 failures and 11 skips, matching
the 652 top-level test functions that compile on Linux. The first failure,
`TestProductionDispatchSitesMatchActualBoundaries`, produces byte-identical
output at base and head modulo timings, so it is the retained H2a
production-dispatch inventory failure rather than an H2e regression. The second,
`TestZoektOfferNativePinnedGraph`, is a deterministic Linux refusal that
predates the whole H2 stack: `walkGoBuildTree` requires `inputCustodyOwned`, and
that seam is deliberately refusal-false on Linux because the Darwin
immutable-flag custody model has no unprivileged counterpart. The four files in
that call chain are unchanged between base and head, and Linux already refused
the same way before H2d moved the stub into its own seam file. An observed
identity remains neither a launch recipe nor dispatch authority, and
`validateExecutionHost` still refuses any Linux freeze.

The source-free exact-commit record is
[`tool-observation-rehearsal-1.json`](../../spike/t42h2e/tool-observation-rehearsal-1.json).
It names the real Git and Go images it observed with their versions,
distinguishes the retained full-package baseline failure from this slice, and
records that this slice's changed-file pinned lint is green rather than
qualified. That green claim is proven twice: the pinned scoped run reports
`0 issues.`, and an unbounded unscoped `golangci-lint run ./spike/t421/...`
reports 72 findings, every one `unused`, across eleven files that include
neither file this slice changes. The `50` an operator would measure with
golangci-lint's defaults is that tool's `max-issues-per-linter` cap rather than
a total, so the inherited T421 lint baseline stays qualified while only this
slice's changed-file result is claimed green.

T42.H2f replaces that census outright. `privateServerSessionPIDs` on Linux now
reads one bounded `/proc` directory listing — at most 8192 entries plus one
overflow sentinel, opening no per-process file — and then confirms each
candidate with `getsid(2)`, a native defunct check and a second confirming
`getsid(2)`. It launches nothing, so supervision can no longer add a member to
the session it is draining, and it can no longer meet the setuid-root `/bin/ps`
`EPERM` class that the retained T40.13r review attributed to the 50ms
compatibility monitor. One rewrite discharges both call sites, because the
inherited preparation drain and the custody-command drain reach the census
through the same function.

The confirmation semantics are shared rather than duplicated. The fence now
lives in `process_session_membership_unix.go` behind `//go:build darwin ||
linux`, and each platform supplies only its two native observations through
`nativeSessionMemberHooks()`. Its third hook is
`defunctOf func(int) (bool, bool, error)` rather than a status constant, because
Linux has three dead-but-unreaped states (`Z`, `X`, `x`) that one comparison
against the Darwin zombie constant cannot express. The check order is identity,
session, defunct, session, identity. The defunct check runs only after a session
match because Linux `getsid(2)` succeeds on an unreaped task, so a zombie still
reports the session it belonged to and would otherwise be named as a live
member.

`process_group_darwin.go`, `process_group_darwin_test.go` and
`process_snapshot_darwin.go` are byte-exact, so the sealed V1–V32 evidence, plans
and receipts keep their meaning. The unsupported-platform file moved from
`//go:build !darwin` to `//go:build !darwin && !linux`, which orphans nothing
because Linux now has a real implementation. The fence test moved with the code,
so all 17 of its subtests execute on this host rather than only on macOS.

The native gates are finite and green at the delta-corrected tree: the eight H2f
selectors pass 8/8 with all 19 subtests in 0.365s normal and 3.937s under race,
and a 20-repetition boundary passes 160/160 with 380 subtests in 5.597s normal
and 54.408s under
race. An unscoped repository-pinned `golangci-lint run ./spike/t4013/...` reports
`0 issues.` byte-identically across every binding commit because a clean run
writes the same ten bytes, and
`GOOS=linux GOARCH=arm64 go vet ./spike/t4013/...` is clean alongside the
`darwin/arm64` cross-vet.

Independent review of the exact implementation returned APPROVE-WITH-NITS with 0
critical, 0 high, 1 medium and 3 low findings, and the correction changed
compiled `spike/t4013` bytes, so every gate above was discarded and re-measured
rather than carried over. A later comment-only correction fixed an arithmetic
error in the text that first correction added — it called
`maxProcessSessionMembers` sixteen times `maxProcessDescendants`, where 128 × 8
is the actual 1024 bound — and because the sealed record binds exact file bytes,
the gates above were discarded and re-measured a second time so that every number
here binds to one commit. A delta re-review of the two correction commits then
returned APPROVE-WITH-NITS with 0 critical, 0 high, 0 medium and 5 low findings
— two in code, three in the sealed record's own text — and the two code lows are
corrected at `b4174050962be1b27800c5e5633a0426826c7cf0`: the seam comment now
states truthfully that `sessionOf` and `defunctOf` are two of the three hooks the
shared fence takes while `procRoot` is the census seam `linuxHostProcessPIDs`
already takes and the fence takes no `procRoot`, and
`TestLinuxSessionMemberBoundRefuses` now pins the arithmetic so the bound cannot
drift from its documented value. That correction changed compiled `spike/t4013`
bytes again, so every gate above was discarded and re-measured a third time, this
pass against a completely clean working tree; every number in this guide binds to
`b4174050`. The medium finding matters to an operator reading older
notes: this slice's documents and sealed evidence had inherited H2e's
`linux/arm64` disqualification verbatim, which is false here. The low findings
were a census error join that let a failed `Close` stay
`errors.Is(err, io.EOF)`-matchable, a bare `1024` literal duplicating the Darwin
file, and a vacuous bound assertion that left the member refusal with no
coverage. The bound is now named `maxProcessSessionMembers` in the Linux file
only, and `TestLinuxSessionMemberBoundRefuses` drives both of its sides through a
new `privateServerSessionPIDsAt` seam — taking `sessionOf` and `defunctOf`, two
of the three hooks the shared fence takes, plus the `procRoot` census seam that
exists only in the Linux files and that `linuxHostProcessPIDs` already takes,
while the fence's third hook is `observe` and it takes no `procRoot` — so the
bound is proven without weakening the fence. The delta correction additionally
pins `maxProcessSessionMembers == 8*maxProcessDescendants` at the top of that
test, proven to fire under a 2048 overlay mutation before either census subtest
runs.

Four operator caveats. The whole `spike/t4013` package is qualified, not green:
`TestClosedHostToolchainIgnoresAmbientSurrealOverride` fails identically at this
slice's base and head with `lstat /usr/bin/sandbox-exec: no such file or
directory`, because the `closedEnvironment` fixed-system-tool manifest still
names a macOS-only image. The delta-corrected whole-package census enumerates the
same 460 passes, 1 failure and 16 skips totalling 477 top-level results in
177.056s normal and 212.539s under race. Separately,
`TestLinuxNativeSamplerAccountsExecClassEpoch` is a retained zero-margin
host-timing flake, not an H2f regression: its failing path is byte-identical to
H2a's, it asserts before its own drain runs, and matched 200-repetition samples
on one otherwise idle host reproduce the inherited flake on both sides — base
`4ab0b9b0` failed 6 of 200 and the delta-corrected head `b4174050` failed 11 of
200, all seventeen with the identical `smaps_rollup` disappearance signature and
no data race on either side. No rate equality is claimed: the same pair measured
7-versus-7 at `8fd49b57` and 6-versus-11 at `b4174050` while the entire failing
path stayed byte-identical, which is what sampling noise around one small
inherited rate looks like. The legacy
`sampleLegacy`, `processTree` and
`processName` helpers still shell out to `ps` and `pgrep`, and `newRSSSampler`
still carries a `/bin/ps` snapshot fallback; all four stay off the production
Linux path, which uses the native probe, and this slice neither removed nor
widened them. Finally, the new Linux tests are architecture-agnostic and
`GOOS=linux GOARCH=arm64 go vet ./spike/t4013/...` is clean, but arm64 Linux was
not executed on this amd64 host, so it stays unclaimed rather than disqualified;
the H2e-era frozen-host platform gate is unreachable from this path.

This slice supplies no launcher authority and no session teardown. Git
exec-path helper manifest and Go GOROOT/SDK location recipes, a Linux input
custody model that does not depend on `CAP_LINUX_IMMUTABLE`, isolated
pressure/allocation/restore adapters, new Linux-bound plan versions and
aggregate physical and effective-cgroup resource admission all remain H2
prerequisites before complete readiness, freeze or execution.

The source-free exact-commit record is
[`session-supervision-rehearsal-1.json`](../../spike/t42h2f/session-supervision-rehearsal-1.json).

T42.H2g extends the admitted Linux external-tool observation past the core image
to the two locations the tools actually delegate to.
`ObserveExecutionGitExecPathManifest` runs `--exec-path` on one explicitly
selected Git core image and censuses the helper directory that names, while
`ObserveExecutionGoSDKLocation` runs `env GOROOT GOTOOLDIR` and then `version` on
one explicitly selected Go image and censuses the three directories that pair
names. Neither is admitted on Darwin, neither adds a field to
`ExecutionToolIdentity` and neither issues a `CheckoutAdmissionBinding`, so an
observed delegation location stays an observation rather than a launch recipe or
dispatch authority. Both run under the closed probe environment T42.H2e
established, which sets neither `GIT_EXEC_PATH` nor `GOROOT`, so a hostile
ambient value cannot reach either census.

Both recipes share one bounded census layer instead of each restating it. A
directory is read in 128-entry batches and refuses rather than truncating when it
exceeds its bound, and its identity is snapshotted before the first read and
re-checked on both the open handle and the path after the last, so a concurrent
replacement or resize cannot supply the observed rows. Each row is classified by
Lstat type, symlink target, size, permission bits and at most 64 header bytes
read through the existing non-following host-image open, which separates a native
ELF helper from an interpreted script and from sourced shell text without
executing, loading or reading any helper body; a socket, FIFO, device or other
typed entry refuses, and any setuid or setgid bit refuses outright. Directory
order is a kernel convention rather than a sorted sequence, so rows are sorted
explicitly before encoding and every canonical field is length-prefixed, which
makes the digest injective and reproducible without carrying a single entry name
out of the observation.

The Git oracle is structural twice over. The exec-path must hold exactly one
regular native `git` that hashes byte-equal to the selected image, and at least
one symlink must delegate to it, so neither a directory of unrelated helpers nor
a lone copied core satisfies the recipe; and every symlink must name a bare
sibling that is itself an admitted regular helper in the same census, so a link
that escapes the directory, points at a directory, chains to another link or names
itself refuses. On this host that equality holds because `/usr/bin/git` and
`/usr/lib/git-core/git` are separate regular files with identical bytes, and the
172-entry exec-path resolves to 196 censused rows — the 172 root entries plus the
24 sourced regular text files in `mergetools`. The Go oracle binds the reported
pair rather than either field alone: `GOTOOLDIR` must be exactly
`GOROOT/pkg/tool/<goos>_<goarch>`, `GOROOT/bin/go` must resolve back to the
admitted image and hash equal to it, and both the on-disk `VERSION` marker's
first line and a second `go version` probe must equal the verifier toolchain
release. The root census must then hold the five directory markers `api`, `bin`,
`lib`, `pkg` and `src` plus the two non-empty regular markers `VERSION` and
`go.env`, `bin` must hold exactly `go` and `gofmt`, and the tool directory must be
a non-empty flat set of native executables. The `bin` census and its exact-pair
admission run before that `bin/go` digest, which is the same precedence the Git
recipe keeps between its census and its core-image digest, so an oversized or
otherwise unadmitted `bin` entry is refused on its metadata alone and no body of
it is read. No SDK-wide walk or tree digest is
performed, so the measured 15,026-file, 1,667-directory, 232,413,581-byte SDK
never becomes a host scan: the recipe reads 26 census rows and at most 4,096 bytes
of one marker, and every intermediate accumulates in a local that reaches the
caller only through a single success return, so a refusal yields the zero location
rather than a partial description of an unadmitted SDK.

With the prepared host PATH loaded (so `git` and `go` resolve), run the finite
native gates:

```sh
SEL='^(TestLinuxExternalDelegation|TestLinuxExternalGitExecPath|TestLinuxExternalGoSDK)'
GOMAXPROCS=2 go test -p=2 -count=1 -timeout=10m ./spike/t421 -run "$SEL" -v
GOMAXPROCS=2 go test -race -p=2 -count=1 -timeout=20m ./spike/t421 -run "$SEL"
GOMAXPROCS=2 go test -race -p=2 -count=20 -timeout=120m ./spike/t421 -run "$SEL"
GOMAXPROCS=2 go test -p=2 -count=1 -timeout=30m ./spike/t421 \
  -run 'ExternalTool|ExternalProbe|LinuxToolCustody|ExternalDelegation|ExternalGitExecPath|ExternalGoSDK'
```

That first selector is a prefix form and is provably equivalent to the fourteen
exact test names this slice adds: the `spike/t421` package's test sources
declare 879 test functions (880 `Test`-prefixed functions when the
darwin-tagged `TestMain` is counted) and the prefix matches exactly fourteen of
them, so an operator can retype the short command without narrowing coverage.

The native gates are finite and green at the thrice-corrected tree: the
fourteen selectors pass 14/14 with all 110 subtests in 4.058s normal and
29.761s under race, a twenty-repetition boundary passes 280/280 with 2200
subtests in 24.684s normal and 32.715s under race, and the affected-wide
selector that also covers the retained T42.H2e observers passes 33/39 with 196
subtests in 43.515s normal and 48.861s under race. No race run reported a data
race. `go vet ./spike/t421/` is clean on both `linux/amd64` and `linux/arm64`;
`GOOS=darwin GOARCH=arm64 go build ./spike/...` and its matching vet are clean,
so the new Linux-only symbols leak nothing into the Darwin build; `go build
./...` is clean on `linux/amd64`; `go mod verify` reports all modules verified;
`gofmt -l spike/t421/` names nothing; and `git diff --check 98457ae4..8793fe4d`
reports no whitespace error.

Every number in this guide binds to `8793fe4db180e3ff63eef733a5b814f11e81c57d`,
and reaching that commit cost three discarded measurement passes. The exact
implementation `e75680a8929201a1ff73541ceaa383e4bd8ee8fd` drew an independent
review with 0 critical, 0 high, 0 medium and 7 low findings; the bar this
ladder has carried since T42.H2d is a re-review with every severity count at
zero, so all seven were corrected rather than accepted as nits, and because
those corrections changed four of the seven source files the sealed record
hashes, every measurement taken at `e75680a8` was discarded and the gate set
re-taken at `6895dbb0584fee3a146fd1822ff7d86507b1305e`. A delta re-review of
that correction found one more low: the comment above
`admitExternalGoSDKVersionMarker` claimed the `VERSION` marker was the recipe's
only bounded content read inside the SDK, which the shared census layer's
64-header-byte screen and `censusExternalGoSDKLocation`'s single full read of
`GOROOT/bin/go` both contradicted. That was a false comment rather than a false
behaviour, and its correction is comment-only — five added and two removed
lines in one file — but that file is one of the seven the record hashes, so the
in-flight whole-package census was terminated at 31m33s of an expected 110
minutes rather than allowed to finish against bytes the record would no longer
name, and the whole set was re-taken a third time at
`52910021621ca3f12e7aefeb9bc3f4a07bcaf019`. A second delta re-review of that
comment correction returned APPROVE with 0 critical, 0 high, 0 medium and 0 low
findings, which is the all-zero bar this ladder has carried since T42.H2d.

That all-zero verdict did not end the sequence, and it is worth recording that
the correction it failed to anticipate came from a gate rather than from a
reviewer. The third pass ran to completion, and the pinned scoped changed-file
lint run then refused it: `golangci-lint` 2.12.2 reported three new `errcheck`
findings, all in this slice's own new test files — an unchecked `os.RemoveAll`
inside a `t.Cleanup`, an unchecked `net.Listener` `Close`, and an unchecked
host-image `Close`. The repository's `.golangci.yml` selects `default:
standard` with no `std-error-handling` exclusion preset and excludes only
`spike/t111/`, and the base carries zero `errcheck` findings across
`spike/t421`, so all three were new and the slice did not meet the
`golangci-lint clean` merge bar. Both reviewers had been instructed not to run
the gates, so a clean review verdict was never evidence of a clean gate. The
fix adopts the package's own forms — `t.Cleanup(func() { _ = os.RemoveAll(x)
})` as in `signer_claim_unix_test.go`, and `defer func() { _ = x.Close() }()`,
the form used at 309 other `Close` sites here; the six plain `defer
server.Close()` calls that remain are unflagged because `httptest.Server.Close`
returns nothing — and replaces three lines this slice itself added, so the
whole-range diffstat stays at seven files, 2787 insertions and 3 deletions. Two
of the seven hashed files changed, so the completed third pass was discarded in
full and the set re-taken a fourth time at `8793fe4d`.

Four operator caveats. Both observers are Linux-amd64 only, behind `//go:build
linux` and a `runtime.GOARCH != "amd64"` refusal, so on `linux/arm64` they
refuse with their platform message rather than observing anything. The new
tests are architecture-agnostic and `GOOS=linux GOARCH=arm64 go vet
./spike/t421/` is clean, but arm64 Linux was not executed on this amd64 host,
so it stays unclaimed rather than disqualified. Second, neither census can be
reached through a hostile ambient `GIT_EXEC_PATH` or `GOROOT`, because the
closed probe environment sets neither; every refusal case in the two mutation
tables is therefore produced by calling the unexported census functions
directly on synthetic fixture directories. That is deliberate, and it means the
tables prove the census layer rather than the probe plumbing — the plumbing is
covered by `TestLinuxExternalDelegationProbeRefusesBeforeLaunching` and by the
retained H2e observer tests. Third, a whole-package race run of `./spike/t421`
was deliberately not taken: it would add two to three hours to a package that
already needs 6247.895s normal, so race evidence is carried by the targeted,
twenty-repetition and affected-wide race selectors above instead, matching how
T42.H2e was qualified. Fourth, this slice's changed-file lint is green rather
than qualified, and that green claim needs two independent halves rather than
one: the pinned scoped run reports `0 issues.`, and an unbounded unscoped
`golangci-lint run ./spike/t421/... --max-issues-per-linter=0
--max-same-issues=0` reports 72 findings, every one `unused`, across 11
untouched files — `git diff --name-only 98457ae4..8793fe4d` returns exactly 7
paths and none of them is one of the 11, so the inherited count cannot have
moved. Stopping at that half was wrong once already: it bounds only the
inherited component, and at `52910021` this slice's own new test files added
three `errcheck` findings that the unscoped run also saw, so the total measured
75 rather than 72 and the scoped gate failed. The scoped zero is the half that
rules the slice's own files out, and the two runs are reported together because
neither is sufficient alone. The `50` an operator would measure with
golangci-lint's defaults is that tool's `max-issues-per-linter` cap rather than
a total.

The full `spike/t421` package is still not green. Its completed 120-minute
census at this exact commit ran 6247.895s rather than timing out and enumerated
653 top-level passes, 2 failures and 11 skips, matching the 666 top-level test
functions that compile and report on Linux — the 652 that compiled at the
T42.H2e head plus the 14 this slice adds, all 14 of them in `//go:build linux`
files. It recorded 3335 indented passes and no indented failure or skip. Both
top-level failures pre-date this slice and neither sits in a file this slice
changes. `TestProductionDispatchSitesMatchActualBoundaries` is the retained
T42.H2a production-dispatch inventory failure and is byte-identical modulo
timings at base `98457ae4` and at head. `TestZoektOfferNativePinnedGraph` is a
deterministic Linux refusal at `zoekt_offer_build_test.go:90`:
`walkGoBuildTree` requires `inputCustodyOwned`, which on Linux requires
`FS_IMMUTABLE_FL` and therefore `CAP_LINUX_IMMUTABLE`, and the four files in
that call chain are unchanged between base and head. That error collapsing is
worth naming separately: `walkGoBuildTree` folds any visit error into
`ErrExecutionGoBuildCustody`, so on Linux a deliberate custody-stub refusal is
indistinguishable in test output from a real bound violation. It is recorded
here rather than fixed, because that function is outside this slice's changed
set. An observed identity remains neither a launch recipe nor dispatch
authority, and `validateExecutionHost` still refuses any Linux freeze. No
`t421.test`, `go test` or SurrealDB process and no port-65499 listener survived
the sequence.

This slice supplies no launcher authority, no session teardown and no dispatch
admission. A Linux input custody model that does not depend on
`CAP_LINUX_IMMUTABLE`, isolated pressure/allocation/restore adapters, new
Linux-bound plan versions, aggregate physical and effective-cgroup resource
admission, ceremony entry-point integration and complete readiness all remain H2
prerequisites before freeze or execution.

The source-free exact-commit record is
[`delegation-location-rehearsal-1.json`](../../spike/t42h2g/delegation-location-rehearsal-1.json).

T42.H2h source preparation (2026-10-18, flagged Mac handoff) separates Linux
metadata-only ownership for the bounded mutable verified-copy path. Its two
copy checks use actual owner/type/link metadata; protected path constructors,
immutable flags, volume custody, Git/Go tool admission and Linux freeze remain
refused. The earlier H2g refusal above describes its exact historical source.
A successful mutable copy grants no protected bytes or namespace. Future Linux
protection uses a distinct owned read-only namespace loan, requiring a measured
helper, writer closure, exact root/manifest/alias checks and joined use/teardown;
no host capability or daemon entitlement is provisioned. Actual Linux native
checks and full protected-tree construction remain pending.

T42.H2i prepares Linux metadata byte observations through the shared borrowed
observer and a bounded delta-allocation seam. Darwin generation/flag/union
checks and historical geometry stay exact. Darwin normal/race, scoped vet,
native and Linux-targeted pinned lint and both Linux compile-only targets pass;
[T42.H2i evidence](../../spike/t42h2i/README.md) preserves the first arm64 compile
failure and its value-preserving correction. Borrowed FSID and aggregate block
counts grant no protection/isolation or per-range hole proof. No Linux binary,
allocation, pressure, restore or ceremony ran; actual Linux gates await the
October20 office return.

T42.H2l prepares the native Linux memory observer without caller-selected paths
or ancestry assertions. The real cgroup-v2 root must be authenticated before
walking all enforcing ancestors; an equal namespace or apparent `/` mount root
does not suffice. The root's absent memory counters are explicit rather than
invented `max`/zero measurements. Bounded paired samples require unchanged
membership, native identity and limits, using the lower available bytes and
higher current use without claiming an atomic snapshot or future reservation.
Modeled Mac checks and Linux cross-compilation do not supply native acceptance.
This observer grants no execution authority, changes no cgroup, and leaves
historical plans, active launchers and production signing unchanged.
The observer refuses an inherited proc mount whose kernel current-task links do
not match the local PID/TID. It reads at most 64 ancestors in two serial passes,
holds at most 74 additional descriptors, and uses a cooperative five-second
context cap. Unsupported `openat2`/mount identity support, hidden ancestors,
overlays, disabled/threaded memory domains, drift and denial refuse with zero
output. Required native qualification is a separate explicit
`T42H2L_NATIVE=1` run with zero skips; ordinary opt-in skips are not evidence.

T42.H2n repairs the historical launch-inventory test against today's adapters.
It still checks exactly sixteen frozen runtime sites and their constant IDs,
and separately names each managed-tooling launch boundary instead of excluding
those packages. Darwin/Linux source and type analysis executes no Linux binary.
The epoch config projection also rejects valid managed-installation selections;
ordinary generated configs already omit them, and runtime exact-mode guards
remain in place. This closes a parser completeness gap without establishing an
installed writer bypass, widening a plan or changing historical evidence.

T42.H2k prepares the distinct read-only Linux tree recipe selected by H2h.
A measured sealed helper creates fresh bounded copies inside its private
unprivileged namespace, closes writers, protects the mount, verifies the
protected manifest and transfers its read-only root descriptor. Publication
requires the actual helper to join; the held descriptor keeps the protected
mount alive after helper exit. A serialized loan grants descriptor access only;
its trusted consumer must join commands and release any copies before returning.
Failed construction or uncertain drain retains unusable custody. No `sudo`,
capability policy, service, borrowed host mount or ordinary host path is issued.
Mac controls and Linux cross-compilation leave actual kernel/LSM/native proof
pending, along with Go/Git consumers, prospective plans and execution admission.
The target tests require `-tags phebs_t42_native` and an exact clean-source
`PHEBS_T42_INPUT_TREE_REQUEST`; missing prerequisites fail under that tag.
Default CI exercises portable/default controls without launching namespace
qualification. Tagged Linux compile-only results still establish no native PASS.

T42.H2m prepares an independently owned Linux pressure filesystem through the
existing root-only trusted host-staging boundary. Unlike input-tree tmpfs,
mounting a block filesystem requires privilege in the initial user namespace;
creating an unprivileged namespace does not supply it. The operator must already
provide the privilege and an exact prospective formatter binding. The owner
keeps a root-owned image and exact loop/mount/workspace identities, and grants
only serialized descriptor loans. Cleanup requires non-forced unmount, verified
loop detach and the original underlay before image removal; uncertainty retains
custody. A returned callback does not certify joined descendants. No `sudo`
policy, capability grant, service or host installation is created. Actual Linux
acceptance, measured filesystem geometry and full pressure/restore/plan binding
remain pending; historical APFS geometry is unchanged.

The Linux pressure formatter explicitly enables extents with `-O extent`.
Its closed `MKE2FS_CONFIG=/dev/null` environment supplies no distro ext4
feature defaults; the native tiny allocation/teardown test must pass on the
exact corrected source. Preserve earlier failed images and receipts rather
than reformatting them. A fresh successful mechanism check does not establish
full pressure/restore or parent H2 admission.

The corrected source's [Linux native receipt](../../spike/t42h2m/linux-native-20261019.json)
records a passing 64-MiB allocation/truncation and exact nonforced teardown
check on the designated host. It closes that mechanism proof only; use the
owning H2 backlog for remaining executor, pressure/restore and admission work.

Selected MED-496 checkpoint qualification failures retain joined child output in
the exact failed fixture's `joined-server-4.log`. Read that log's closed-label
first-publication diagnostic before attributing later cancellation or cleanup
errors. `store_result_count` alone does not identify a failed store predicate.
When `store_predicates_available=true`, the run-eligibility, candidate-current,
exact-count, run-ownership and marked-row booleans describe the original SQL
transaction; they grant no publication or qualification credit. An ineligible
run cascades into the other guard booleans; a false marked-row bit is generally
downstream. `store_conflict` is not evidence of engine serialization contention.
An unavailable measurement or `RSSLimitExceeded:false` does not establish memory
pressure or successful RSS settlement. Preserve failed fixtures and receipts; these private
diagnostics do not authorize credential access, cleanup or a changed host policy.

For selected checkpoint recovery, the same first-refusal line can also include
`reader_present`, `reader_side` (before/after), `reader_stage`, closed cause and
`reader_flags`. Envelope/fence cardinality is zero/one/many or unknown. Read
SQL chunk/ID presence and record-type flags only when `SQLAvailable=true`; an
unavailable flag is not false evidence. `DecodedID=missing` means the typed reply
had no record ID, not proof that persisted data was absent. NONE, omitted and
empty nested chunks or omitted/null IDs can share that decoded signature.
`DecodedID=valid` describes the existing ID table/scalar-type check only; tuple
and recovered-state acceptance still follow. A complete SDK decode failure
leaves SQL flags unavailable and preserves the original error.

The ordinary query and successful public read are unchanged. A selected
observer adds only scalar RETURN fields to the existing read transaction and
emits no success log. Before/after labels do not add reads or reopen controls.
A refusal with two store reads and zero control reads precedes immutable
controls; a supplied pointer change
between complete snapshots can instead refuse after seven controls and three store attempts.
Do not replace original attempt 0 proof with retry publication or interpret a
closed `store_lease` label as literal expiry. Under one repository token,
never-run priority 0 precedes stale priority 2; preserve this queue ordering when
reproducing callback timing. Retained failed databases remain unopened during
these fresh-fixture diagnostics. Installation and native execution require
separate exact-candidate review and their existing approvals.

On this host, development tools are in `/home/ben/.local/bin`; native amd64
tools are staged separately under
`/home/ben/.local/share/phebs-host/native-amd64`. Load the development PATH and
inspect the preparation inventory with:

```sh
. /home/ben/.local/share/phebs-host/env.sh
/home/ben/.local/bin/phebs-host-check
```

The checker is a local setup inventory, not ceremony admission. Docker group
access and private scratch roots, the sealed amd64 sysroot, the complete
offline bundle/cache, the worker image, and fresh host/tool admission must be
verified before their owning runs. A hardware-baseline update alone creates
no execution or scale PASS.

## Operations

The private V3 executor counts successful native observation-parse events only
from joined child output, separately from source-read attempts. Missing or
malformed event bindings, exceeded phase maxima, failed output and incomplete
terminal closure retain observed counts but cannot produce complete metrics.
This partial collector is not a full-work receipt or live limit monitor.

Index-state publication and clearing retry an explicitly rejected, stale
database census up to 64 attempts while the caller context remains live.
Each retry rereads the census; missing rows, other errors and uncertain
transport outcomes retain the existing recovery path without that retry.

In privately admitted V3 accounting mode, a canceled or transport-uncertain
read can fail the shared store producer, including when a search client
disconnects. It prevents successful launch closure rather than remaining an
isolated HTTP failure. Ordinary serving without that selected owner is unchanged.

Job and generation handlers stop new heartbeats on completion and join an
in-flight heartbeat before canceling their local context. That call retains its
original deadline: `HeartbeatEvery` for ordinary jobs, `StoreCallTimeout` for
generation work. Completion can therefore wait for its remaining allowance;
external shutdown still cancels immediately. Real lease errors and selected
SDK cancellation/deadline refusals remain failures, not successful cleanup.

Generation stale-lease reaping preserves the native heartbeat's nanosecond
precision at its exact database fence. A heartbeat renewed after selection,
even within the same second, prevents release. Selected duplicate-HIT refusals,
stale cutoffs and callback deadlines remain unchanged.

Selected SDK and stale-lease controls retain one component-local first-failure
diagnostic with closed reason/context classes and bounded source locations.
Stale transition refusals additionally name failed guard predicates. These
stale-control diagnostics exclude the checkpoint/recovery controls that reuse
its implementation, preserving their terminal-output boundary. These
private records are not globally ordered causes or public evidence: a stale
stop can be downstream of an SDK failure. Generic failures omit SQL, raw error
text and arguments; the existing descriptor-refusal SQL prefix can contain
sensitive inline literals and must remain private. Failure propagation precedes
logging. A blocked logger can still delay the returning failure goroutine, and
a failed log destination does not guarantee retention. Keep it draining and
preserve both parent and server logs when diagnosing a selected run.


### Data layout

```
$DATA/                     # server.data_dir, default ~/.phebs
├── db/                    # SurrealDB — users, API keys, sessions, repo/jobs
├── .surreal-child-pass    # mode-0600 root password bound to this db/; back up with db/
├── .surreal-runtime.json  # private, process-owned live-backup rendezvous
├── .surreal-runtime.lock  # owner lock a running server holds; empty, never deleted
├── .surreal-runtime-*   # transient staging file while a reload republishes the digest; a crash can leave one behind, harmless and safe to delete while no server runs
├── repos/<host>/<path>.git  # bare mirrors
├── candidates/            # derived candidate manifests and NDJSON members
├── observation-plans/     # restartable derived Go partition planning state
├── observations/          # immutable current/historical Go observations
├── resolver-catalogs/     # derived immutable resolver catalog publications
├── caller-leaves/         # derived caller pair artifacts and complete manifests
└── index/                 # whole/focused zoekt shards; focused manifests and sidecars
```

Mirrors, candidate publications, shards, repo rows, and jobs are rebuildable
from config and upstream Git. **Authentication state is not derived:**
`$DATA/db` now contains users,
OIDC links, API-key hashes, and sessions (see *Backup & restore*), and the
database's root credential lives in `$DATA/.surreal-child-pass`, a mode-0600
file bound to that `db/` directory's lifetime. A `db/` copy without its
matching password file cannot be opened. Deleting the whole data directory
is an intentional auth reset as well as a reindex;
the next start requires first-user enrollment.

Local engine identity inspection reads the first `surreal version` stdout
token. Stderr warnings cannot replace that version; empty or invalid stdout
and unsuccessful commands still refuse startup. Exact controlled probes retain
the shared 4,096-byte stdout-plus-stderr limit, including discarded stderr.

### Startup schema repair

The supervised local engine explicitly defines its fixed `phebs` namespace
and database before final selection and schema repair. Reopening submits the
same two `IF NOT EXISTS` definitions; existing data is retained. This adds
three serial SDK calls per local startup, not a schema-cache shortcut.
A failure stops initialization and closes the owned connection/child; an
earlier successful metadata definition is not rolled back. Generic remote
connections keep their existing selection and permission requirements.

Every store open reapplies the existing schema definitions and migrations;
there is no schema-cache shortcut. Five always-reapplied definition groups each
commit in one native transaction at their existing places between migrations.
Missing indexes and overwritten field definitions are still repaired, and
index repair can scan existing data.

Missing-marker v3 catalog, catalog-lifecycle and runtime-selector migrations
also use five bounded definition batches in total, preserving their separate
empty-table probes and completion markers. Existing valid markers skip those
migration batches as before. Startup catalog cleanup reads ownership before
attempting deletion; a possible orphan still passes the original atomic
ownership check before removal.

Missing-marker service-state migrations also batch their definitions. Legacy
rows missing a visible revision are repaired in pages of at most 512 actual
record IDs, with the same page rechecked inside each write transaction. A
concurrent page change refuses the write. A later failure leaves earlier pages
committed and the compatibility latch raised, but no completion marker; a later
startup re-censuses the remaining missing rows before completing the schema.
There is no total migration row limit, and the page limit does not bound native
scan work or memory. Existing valid markers retain their existing skip behavior.

A later statement failure rolls back earlier definitions in that same group,
including a newly installed guard beside a failing index, and prevents later
migrations from running. Definitions already committed by earlier groups remain
committed. Startup reports the error without retrying the failed group or
falling back to individual statements. A transport failure does not establish
whether the transaction committed; investigate the error before restarting.
The source-definition guard is not a database-row or memory limit.

### Reloading configuration

With PostgreSQL or supervised SurrealDB, a `serve` process started with
`-config` can reload `connections` and `revisions` on `SIGHUP`. Changes to
any other section require a restart. Instances started from defaults and
exact-mode semantic launches ignore reloads. The `backup` and `restore`
commands do not handle reloads.

Write one complete YAML mapping to a private file beside the active
file, rename it into place, then run `kill -HUP <pid>`. Use an explicit
`connections: []` to clear a populated inline list. This preserves
YAML bindings and browser-managed connections. Omitting a populated list,
leaving a bare `connections:` key or appending another YAML document
rejects the edit. Rejection leaves the running snapshot and backup
digest unchanged. The log omits loader details that may contain secrets.

After a successful reload, Phebs requests a sync for each added or
modified Git, GitHub, GitLab or Gitea connection. This includes changes
to discovery filters and credentials. It uses the running process
environment when expanding secrets. Restart to supply a new environment
variable. Reordering connections changes which claimant a fetch uses.
Reordering alone, comments and revision-only edits do not request
connection discovery.

A pending sync covers repeated requests for the same name. If a sync
is already running, one pending successor can pick up the latest
configuration. An accepted reload means the configuration is active.
Check repository status for discovery or indexing failures before
assuming the new content is searchable.

Set `watch: true` on a local Git connection and reload to start polling,
even if the server started with no watched checkouts. The first poll
compares the checkout with its mirror and requests sync if the mirror
is missing or behind. Disabling the last watch stops polling. Work
already in progress can finish. On the first poll after you add a ref,
the watcher checks it against the mirror. If the source moved after the
reload fetch, the watcher requests a sync even when HEAD stayed at the
same commit. A matching mirror or a selector removal alone needs no
extra sync.

In the community Kubernetes kit, the `copy-config` init container
copies the ConfigMap into a private file at pod startup.
After changing that ConfigMap, run
`kubectl -n phebs rollout restart deploy/phebs`. Signalling the old pod
would reread its startup copy.

Reloads run one at a time. Signals during a reload queue one follow-up
attempt. Look for these outcomes in the log.

- `config reload accepted gen=N <changes> drain=complete|incomplete wait=…` —
  the new generation is live. The changes name connections, repositories and
  selectors, never secret values; a comment-only or whitespace-only edit is
  accepted as `no changes`.
- `config reload rejected: …` — the candidate failed the same permission
  check, strict parse and validation as startup, or changed a restart-bound
  section, which the line names. Nothing was published and the running
  configuration is unchanged; fix the file and signal again.
- `config reload ignored: configuration is not file-backed`.
- `config revision reconciliation submitted=N fetch=N index=N skipped=N
  pending_retry=N` — the accepted revision edit reached the queue. `fetch`
  counts mirrors fetched for a new or retargeted ref, whether a code host or
  a single-repository Git connection supplies them, and `index` counts
  repositories reindexed in place for a removal or a same-ref rename.
  `skipped` counts repositories this server cannot reach yet: no repository
  row (discovery owns the first sync), or no configured connection that still
  targets the repository (a repointed Git connection's stale claim is ignored,
  and retirement owns the removal). `pending_retry` counts repositories
  waiting for the next attempt after a failed submission; the line reappears
  until it reaches zero. Scheduling failures never reject the reload.

`drain` reports whether readers of the previous generation finished
within 30 seconds. A timeout leaves the new generation active and logs
`incomplete`. To roll back, restore the previous file and signal again.
A waiting reload takes priority before the next repository deletion.
An accepted rollback stops the old pass. A deletion already in progress
can finish. Restoring configuration cannot undo completed deletions.

Administrators can read `GET /api/reload-status` with a session or API
key. Each server start resets `active_generation` to 1 and omits
`last_attempt` until a reload finishes. While `in_progress` is true, the
new generation may already be active and the previous outcome still visible.
Check `last_attempt.completed_at` and `outcome` after signaling. An accepted
attempt records its generation and drain result. If
`backup_durability_uncertain` is true, check the backup descriptor warning
below. Rejected and ignored attempts report a short reason.

`pending_sync_retries` counts connection names still waiting for a sync
submission or cancellation to reach the job queue. A rejected reload
leaves those retries in place. Even when the count reaches zero, discovery,
indexing and orphan removal may still be running. Check repository status
and the server logs for progress.

#### Checking reconciliation and recovering a reload

Read the status before and after signaling. Wait for a newer
`last_attempt.completed_at` and for `in_progress` to clear. Signals can
coalesce. Compare `reconciliation.generation` with `active_generation`
before interpreting the counters. During reader drain, the worker handoff
can still describe the preceding generation.

| Field under `reconciliation` | What to check |
| --- | --- |
| `pending_discovery` | Number of configured connections still missing a complete listing for their current definition. This includes the failed count. |
| `failed_discovery` | A listing failed since the latest change to that connection. Check the sync job, credentials, filters and origin access. The count stays until success, replacement or removal. |
| `discovery_running` | A sync is working. A periodic refresh can run while the previous listing is still valid. |
| `retirement` | `pending` or `running` covers reader drain, waiting for discovery and pruning old claims. `retrying` means the pass failed. `idle` means pruning has settled. |
| `cleanup` | `disabled` preserves unclaimed repositories. Otherwise cleanup can be `waiting_discovery`, `pending`, `running`, `retrying` or `idle`. |
| `cleanup_remaining` | Candidates still to check in the current pass. Each needs a fresh ownership check. This can reach zero while retries remain. |
| `cleanup_retries` and `retry_at` | The count tracks repositories with failed deletions until rechecked. The optional UTC time is the next scheduled retirement or cleanup retry. A pass failure can set a time with zero failed repositories. |

If the attempt is rejected, correct file permissions, YAML or validation
errors and signal again. For `restart_required`, restore the previous
file before retrying or schedule a restart with the intended changes.
An ignored request requires starting the ordinary server with `-config`.
If the reload succeeded but discovery stalled, inspect sync jobs and fix
the source. An unchanged file alone requests no new listing. Wait for
the configured remote resync or restart with the corrected file to
rediscover every configured source.

To roll back an accepted edit, atomically restore the saved owner-only
file, signal again and verify the new generation and claims. Confirm the
expected repositories in `/api/repo-status` and run an authenticated
search. If cleanup already deleted data, restore a verified backup
or rediscover and index from the origin, then verify grants separately.
See [Backup & restore](#backup--restore) before replacing live data.

Look for `config connection sync submitted=N pending_retry=M canceled=C`.
Submissions include requests coalesced into an existing pending job.
The canceled count covers pending sync jobs for removed connections.
Phebs spends up to three seconds per batch, then retries outstanding
names after five seconds or on the next accepted reload. If you re-add a
name before a retry, Phebs requests a sync using its current configuration.
A restart syncs all configured connections.

Signed push webhooks still request a fetch for one known repository.
Membership events and periodic resync use the current remote connections.
A fetch uses the first configured claimant that targets the repository
and checks the stored clone target before applying its credentials. A
single-repository Git connection whose URL was repointed to another
checkout is skipped even while its stored claim still names this
repository, so the next claimant receives the work. If no configured
connection claims the repository, the fetch fails without retrying. A
temporary store failure during the ownership lookup can still retry.

The online backup digest covers the exact file bytes, including comments.
A running backup delays activation. A waiting backup rechecks the
server identity and digest after acquiring its lock. If the server
or file changed, retry with the active configuration.

PostgreSQL records the digest on the session holding the installation
lock. If the server cannot confirm the update, it stops serving. Check
database connectivity and restart with a known good configuration.

With supervised SurrealDB, a descriptor write failure before rename
leaves the previous configuration active.
A directory sync warning after rename means the new configuration is
live and the renamed descriptor may be lost on a crash. Check storage
health and retry the reload after resolving the sync failure.

When a Git connection name is reused with a different URL, a fetch
against an old stored target is refused. Check that discovery succeeds
before relying on the new claims. Removing a connection cancels pending
syncs for that name with the reason `connection removed`. A worker that
already acquired the old configuration can finish. A claimed sync that
finds the name absent fails without retrying.

After older readers finish, Phebs cancels late submissions and drops
retired names from repository membership. A drain timeout delays this
work. Other owners keep their claims and grants. A shared repository
continues to use the first configured claimant that still targets it
for fetches.

- With the default `sync.cleanup_orphans: false`, unclaimed repositories
  remain searchable with their existing permissions. Check
  `/api/repo-status` for `orphaned: true`.
- With `sync.cleanup_orphans: true`, removing the last connection can
  delete every unclaimed repository, including mirrors, indexes and
  grants. Confirm the intended owners before applying `connections: []`.
  Phebs waits for complete discovery of all configured connections at
  startup and fresh successful listings for added or modified connections.
  On both stores, a successful empty listing clears the connection's
  claims and can delete repositories with no other owner. Check token
  access and exclusion filters before reloading.
  A failed or partial sync holds deletion until that connection succeeds
  or is removed. Fix the failing source and request a fresh sync if
  automatic retries are exhausted.

For a failed repository, look for `config connection retirement incomplete`
with `repo`, `reason` and `retry_in`. A busy mirror (`mirror_busy`) or
a shared legacy shard (`shared_legacy_shard`) leaves the repository
visible and its jobs intact. Other orphans can still be deleted.
Retries start after five seconds and double up to five minutes per
repository. A fresh sync cannot shorten a failed repository's wait.
Each completed deletion logs `config connection retirement deleted`.

On restart Phebs checks pending syncs and ownership against the active YAML
and browser bindings and repeats discovery before deleting unclaimed rows.
With no configured connections, startup can finish cleanup immediately.

#### Managing connections on the Repos page

Ask the operator to [approve sources and enable the editor](CONFIGURATION.md#managed-connections)
before restarting the server. Sign in as an administrator and open
**Repos → Manage connections**. The page lists browser-managed connections.
Inline connections and YAML bindings remain under operator control.

1. Choose **Add connection**, **Edit** or **Remove**. For removal, skip to
   step 2. For a new connection, enter a unique name. Select an approved
   source and check its target and scope. You can enable watching for local Git or add exclusions for
   a code host, one repository glob per line. Switching sources resets the
   draft's watch and filter settings.
2. Choose **Preview changes**. For additions and edits, Phebs queries
   GitHub, GitLab or Gitea and applies the selected filters.
   Generic Git shows the configured repository identity. Its sync job
   checks access. Removal uses the last successful membership, so you can
   retire an unavailable source. Preview writes no configuration and starts
   no sync, mirror or index job.
3. Check watcher changes, repositories kept by other connections and
   repositories losing their last connection. With `sync.cleanup_orphans`
   off, unclaimed repositories remain searchable with existing permissions.
   With it on, cleanup can delete their mirrors, indexes and grants once
   discovery confirms ownership. A successful empty listing can release
   every repository previously claimed by this connection.
4. Choose **Save connection** within five minutes. For removal, type the
   exact name and choose **Remove connection**. Saves take effect without
   a signal. Host membership can still change before the actual sync.

The server checks the preview against the exact draft and running
configuration. On edit or removal it also rechecks which repositories
the connection claims and whether another active connection shares each
one. A change to those facts, a reload, a restart or an expired preview
requires a fresh preview. Copy any edits you want to keep before choosing
**Reload draft**. Only one preview can run at a time. If discovery times
out or exceeds the limit of 10,000 discovered or 10,000 previously claimed
repositories, check host access and narrow the source scope where needed.

For API clients, `GET /api/connections` returns the approved sources,
browser bindings, `version` and `edit_token`. Send those two values with
`action` (`add`, `edit` or `remove`) and the `connection` binding to
`POST /api/connections/preview`. Send the same
draft plus the returned `preview_token` to `POST /api/connections/save`.
For removal, send the current binding and set `confirm_remove` to its name
on save. All three endpoints require administrator access and operator
opt-in. Both POSTs require `X-CSRF-Token` for session authentication.
Use JSON bodies up to 64 KiB. On HTTP 409, read the current configuration
and preview again.

Choose **Refresh status** under **Discovery across all connections** to
check queue retries, discovery, retirement and cleanup. A deferred
submission retries automatically. Check **Repos** for indexing progress
and [reload status](#checking-reconciliation-and-recovering-a-reload) for
failed listings and cleanup retries. If a save response was lost, reload
the list and verify the active binding before retrying. A durability
warning means the change is live but syncing the directory failed.
Check storage and back up the current state before restarting.

#### Returning connections to YAML

Phebs saves browser bindings in the private `$DATA/managed-connections.json`
file, up to 4 MiB per installation. Leave it under server control. Direct
saves preserve the operator YAML and signal reloads preserve browser
bindings.

1. On **Manage connections**, reload the list, expand **Export current
   connections as YAML** and choose **Copy YAML**. This exports the saved
   bindings with source aliases, filters and watch settings. Keep the
   operator's source definitions and credentials separately.
2. Under `managed_connections`, merge the exported `bindings` list with
   any existing YAML bindings. Preserve their order and keep the combined
   list within 256 entries. Set `enabled: false` in the same change. For
   example, keep the existing `sources` alongside these keys.

   ```yaml
   enabled: false
   bindings:
     - name: api
       source: work
       exclude_forks: true
     - name: local-catalog
       source: catalog
       watch: true
   ```

3. Restart and verify the connections on **Repos**. Disabling the editor
   without exporting first drops browser bindings from the active set and
   can trigger orphan cleanup. The file stays dormant while disabled.
   Before re-enabling, reconcile the saved entries and remove conflicting
   names from YAML. Re-enabling loads the previous browser bindings again.

#### Drafting revisions on the Repos page

As an administrator, open **Repos** and choose **Edit revisions** beside
the repository name. **Configured** shows the active mappings when you
opened the draft. **Indexed** refreshes with repository status and shows
the last published refs and commits. The two can differ during a rebuild
or after an indexing failure.

1. Choose **Add revision**, enter a search selector such as `stable`,
   choose **Branch** or **Tag** and enter a name such as `release/1` or
   `v1.0`. Omit the Git prefix. You can edit or remove existing rows.
   The default `HEAD` remains implicit alongside up to seven extra refs.
2. Choose **Preview YAML** to validate the draft. Preview checks syntax
   and the running configuration version. It does not contact Git, write
   the configuration or start a job. If the configuration changed, save
   your proposed edits separately before choosing **Reload draft**.
   Reloading or leaving the editor discards your draft.
3. If **Save revisions** is available, choose it to apply all rows for
   this repository. Removing all rows keeps only `HEAD`. A save checks the
   draft again and takes effect without a signal. A concurrent change or
   server restart invalidates the draft. Keep a copy of your changes, reload
   the draft and reconcile the differences before trying again.
4. For a YAML-owned repository, choose **Copy YAML** or select the preview
   text. In the complete server file, add or replace just this repository’s
   entry beneath `revisions:`, matching the surrounding indentation. Preserve
   other repositories. If you removed the last selector, delete the repository
   key. Omit the whole `revisions` section if no entries remain. Follow
   [Reloading configuration](#reloading-configuration) to apply the file.

Check [revision scheduling](#checking-revision-changes) and compare
**Configured** with **Indexed**. A queued job can still fail to fetch a
ref. The previous index remains searchable until a replacement is published.
If the browser loses the response, reload the draft to check what took
effect before retrying. A disk durability warning means the edit is live
but the directory sync failed. Verify storage and back up the current
state before restarting.

#### Enabling direct saves

By default, the server file owns all revision mappings. To delegate one
repository to administrators, use the exact name shown on **Repos** in
the server YAML. An ordinary server started with `-config` supports this
on both storage backends.

```yaml
managed_revisions:
  - github.com/acme/api
```

Save a copy of the existing mappings first. Remove that name from
`revisions` in the same change and restart. The server rejects overlapping
ownership. Delegation never imports inline mappings. A newly delegated
repository starts with only `HEAD` until you enter and save the extra
selectors. Plan for this interval if users depend on existing selectors.

Phebs keeps the mappings in a private `$DATA/managed-revisions.json` file
with a 4 MiB limit across the installation. Leave this file under server
control. Direct saves leave the operator YAML intact. A signal reload
preserves managed entries. Changes to the delegation list require a restart.

To return to YAML, preview and copy the current mappings, remove the name
from `managed_revisions`, add the exported entry beneath `revisions` if
there are extra selectors, then restart. The previous managed entry stays
dormant and will take effect if you delegate the same name again. To
prevent that, export first and save an empty draft before switching back.

#### Checking revision changes

The optional `last_revision_change` records the outcome of the most recent
accepted edit to revision mappings in this process. Its `generation` and
`changed_repositories` survive unrelated reloads and rejected edits.
A repository counts once even when several selectors change. A later
revision edit replaces the report. Every submission pass — the reload that
accepted the edit, a later reload with no revision diff, or the retry
timer — updates that edit's outcome; a pass that processed only another
edit's or a connection's work leaves it alone. It records a diff, so it
cannot tell you which repositories have finished indexing.

`pending_revision_retries` counts repositories whose edit has not reached
the job queue yet, for example because the store was briefly unavailable.
It stays global across every pending edit, including older ones.

The edit schedules work for the affected repositories only.

- A new or retargeted ref fetches that one mirror and chains an index.
  Both the scheduler and the worker check the configured owners in order.
  A Git connection must match the repository name and the stored clone URL.
  If one owner points elsewhere, the next eligible owner can supply the
  fetch. For local Git, the worker also follows the checked-out branch
  and refreshes the reported default branch. Host discovery stays idle.
- A removal or a rename over the same ref reindexes the repository in place.
  The indexer reuses a matching generation or rebuilds, and the rebuilt shard
  no longer publishes the retired selector because every build resolves the
  current allowlist from the active configuration.
- If an addition is still waiting to enter the queue, renaming its selector
  keeps the fetch pending. Canceling all such additions lets a removal run
  from the existing mirror, even while the source is offline. Restoring a
  removed ref requests a fresh fetch because it may have moved in between.
  Jobs already in the queue can still run.
- `scheduling: scheduled` means every affected repository reached the queue,
  `deferred` means at least one is waiting for a retry, `partial` means some
  reached the queue while others are skipped (no active repository row or
  no eligible connection for a required fetch), and `unreachable` means the
  scheduler skipped every affected repository. Check discovery and the
  configured clone URLs if you expected a repository to be reachable.

A selector that cannot be resolved fails that repository's index job and
leaves the last good index searchable, so an accepted reload with a typo
does not remove content from search. Fix the file and signal again.

Verify the result through search, scoped to the edited repository: run the
query with the new `rev:` selector and `repo:` atom and expect results, then
run it with a retired selector and expect no files from that repository.
Scope every check: another visible repository may still publish the same
selector name, so an unscoped query can keep returning its results, and an
unknown selector is reported as a query error only when no visible repository
publishes it. Confirm that unqualified search still returns HEAD content. An
index build that was running when the edit landed is deferred and retried.

**Recovering a failed transfer.** A selector whose ref cannot be resolved in
the mirror fails that repository's index job and leaves the last good index
searchable. **Reindex** on the Repos page rebuilds the shard from the refs the
mirror already holds; it cannot fetch a ref the mirror never received. After
fixing the cause — a misspelled ref, an unreachable source, bad credentials —
fetch the ref through the connection rather than reindexing:

- Wait for `pending_revision_retries` to reach zero; the pending intent is
  process-local and is not restored after a restart.
- A remote connection fetches on its periodic resync or a push webhook, and a
  restart syncs every configured connection. A local Git connection with
  `watch: true` syncs on the next HEAD or ref move. Otherwise signal an
  accepted edit that maps the repository to a ref the active configuration
  did not reference (for example retarget the selector and restore it), so
  revision reconciliation queues a fresh fetch.
- Use **Reindex** only after the mirror holds the ref, when the scheduled
  index work was skipped or failed and [repository
  status](#checking-reconciliation-and-recovering-a-reload) shows no pending
  job.

### Backup & restore

For PostgreSQL, follow [the paired recovery procedure](#postgresql-recovery).
The v8 and v9 procedures below apply to supervised SurrealDB.

SurrealDB v9 and PostgreSQL v10 backups contain six required artifacts
plus either or both of `managed-revisions.json` and `managed-connections.json`
when present, in that order. This gives six to eight payloads plus
`manifest.json`. Both managed files are precious state, even when dormant.
Backup serializes with direct saves. Restore verifies the exact inventory,
format, sizes and SHA-256 digests and installs the files privately. Existing
backups with neither file or only revision mappings remain valid under the
usual binary and configuration checks.

Keep the exact operator YAML and credentials separately. Restored
connection bindings refer to the source aliases defined in that YAML.

Manifest v9 omits managed typed-index requests, attempts, plan bindings, current
pointers, active-attempt state and jobs, plus restartable generation schedules.
It preserves bounded typed profile/request intent. Generated bundles, private
input copies, workspaces and scratch are never backup payloads. Restore marks
that intent unavailable until trusted current source/profile/tool revalidation
creates a fresh request; an imported request cannot resume or route generated
navigation. Managed generation remains unregistered in this build. The exact
v8 manifest recipe remains recognized under the existing binary/configuration
compatibility requirements.

Precious state includes `$DATA/db`, `$DATA/.surreal-child-pass`, the optional
managed files and the exact config file — the users, OIDC
links, API-key hashes, sessions, permission edges, audit/analytics history,
evidence, extraction outcomes, and proof pins that cannot be rebuilt (repo
rows and job state ride along but are derivable). The password file holds the
random root credential recorded when that database was initialized; SurrealDB
never rotates the stored root password, so a `db/` copy is openable only with
its matching password file. A database initialized before this binding (the
old root/root era) keeps that password instead and also persists the choice in
its password file on first contact. Mirrors and
whole-repository shards are derived.
Focused shards are also derived semantically, but online backup preserves
a validated marker-free physical publication byte-exactly without claiming
that filesystem discovery proved the live store pointer; builder
timestamps/identity make rebuild output an unsuitable restore-equality test,
and restore re-fences authority.
Candidate manifests and their partition members are derived planning state:
they are excluded and rebuilt from the restored indexed commit and mirror.
Resolver catalogs are also derived, but valid immutable publications are
preserved byte-exactly so a matching current generation can be validated and
reused without repeating its declaration/candidate input work.
Direct caller-leaf pair artifacts remain derived and are not independently
visible. Backup preserves only an exact, marker-free complete-generation
manifest and the precise immutable leaf artifacts it references; incomplete,
ambiguous, invalid, marker-covered, or unreferenced caller state is omitted for
reconstruction from candidate and resolver authority.
Go source observations are likewise derived. Backup preserves every fully
validated current immutable v1 observation generation plus each joint v2
current/rollback source-and-observation generation byte-exactly, but excludes
restartable `observation-plans/`, incomplete stages, and unrooted generations.
Restore strict-opens every staged v1/v2 root before installing it and grants no
authority to an invalid or omitted generation.

When an ordinary v3 service-state update reports a preimage lifecycle backlog,
its worker performs one repository-local stale-snapshot cleanup turn before
returning the chunk through the scheduler's existing deferral. Each turn
deletes at most 16 records under exclusive mutation custody, preserving the
currently selected snapshot. Further attempts continue a larger backlog.
This gives a pending catalog update a cleanup path while the background
lifecycle runner is idle or collecting unrelated catalog members. A backup
or another exclusive mutation can delay that turn. Ownership corruption
surfaces as a cleanup error and requires diagnosis. The job's existing lease
and authority checks run again when the chunk is reclaimed.

Ordinary extraction can reuse an unchanged partition across commits when its
complete visible path/blob inventory, typed-source scope and extractor policy
and implementation revision match. The prior sealed result authenticates a
neutral fact/read stream. The worker revalidates reads and re-stages facts
through the current evidence sink, generating fresh run and commit references.
All partitions must complete before publication. A timing report's `reused`
flag records skipped parser execution. Source acquisition, source reads,
evidence staging, resolver and relationship work still contribute to readiness.

Each optional stream is bounded by the smaller of 4 MiB and its partition's
encoded-byte reservation. Missing, oversized, corrupt or unsealed cache data
causes cold execution. Cache-write failure or a stream exceeding its allowance
leaves an ordinary uncached result. Existing v1 results remain readable. The
first changed generation after upgrading can create streams for later reuse.
Semantic exact launches and source-outcome diagnostic runs use their existing
execution paths.

Streams live beside committed extraction-generation controls. Reuse links an
existing payload when possible, while changed partitions add bounded payloads.
Committed generations follow the existing unbounded historical-retention
posture, so these auxiliary bytes add to live disk use. They introduce no
retention pins. Removing auxiliary streams preserves evidence and causes cold
execution on a later update. Backups exclude the reconstructible extraction
control tree. Restore recovers exact stored authority and later updates rebuild
optional streams.

The selected historical-publication posture is unbounded in the live
installation, but backup is not a live retention pin and does not promise the
same history for every owner. The database export retains all evidence runs,
shared atoms, associations, assertions, exact-scope attempts, latest domain
outcomes, durable evidence pins, immutable proof bundles, and the seven
remaining job tables. Restore retains those rows; it
selectively clears candidate-control outcomes with candidate authority. The
export also contains caller rows, but restore intentionally clears caller
pointers, admissions, and outcomes. Filesystem-only archive
discovery may include a validated, unambiguous, marker-free complete caller
publication without proving that the store currently points to it;
historical coverage is not promised, incomplete-generation residue is omitted,
and restore grants no authority to those bytes. Taking a backup therefore
neither pins live state nor turns omitted caller residue into recoverable
history.

Offline restore clears restartable generation schedules and derived candidate,
resolver and caller authority in bounded native-record pages. Each deletion
page submits at most 512 actual records; caller-pointer invalidation pairs at
most 256 pointers and 256 matching repository revision updates atomically.
Repository job projections are reset in 512-record pages. Writer-generation
checks and final absence checks remain mandatory; malformed imported payloads
are not reinterpreted as application structs merely to clear their identities.
These limits bound the explicit page payloads, not database scanning, response
bytes or the complete restore transaction count. A failed restore can retain
committed page prefixes in its partial target. Keep that target offline and
follow the existing quarantine/removal procedure before another restore;
partial progress is never successful restored authority.

Selected v3 service-state rollback also uses bounded pages: at most 512 future
current-state deletions, then 256 current/preimage replacement pairs per
transaction, followed by the selected summary and its optional preimage.
Before rollback, restore validates imported plans even when their derived
schedules were excluded from the backup. A schedule present in an older backup
must still match exactly; live backup validation always requires the schedule.
Every page repeats exact selector and state witnesses; the final summary
requires future rows and selected row preimages to be drained. Already-settled
state performs no rollback write. Interrupted rollback remains an offline
failed target, not partially restored service authority.

For the recognized SurrealDB 3.2.0 export subset on Unix, restore preflights the
complete database artifact, then replays unchanged native definitions and
literal records through the same supervised engine in explicit transactions
of one definition or at most 512 records. Fresh namespace/database setup adds
two real definition transactions. Replay leaves the backup artifacts
unchanged. Native unquoted digit-leading alphanumeric record IDs retain their
exact original bytes. Unsupported ordinary syntax, other engine versions and other platforms
retain the existing native import path; cancellation, I/O or identity failure
never selects fallback, and no fallback occurs after replay starts.

An authenticated selected-accounting restore refuses unsupported replay before
creating the target. Each bootstrap or replay transaction is acknowledged by
the existing parent-owned store ledger before HTTP submission and settles only
after strict native results and joined body closure. A failed or uncertain
submission retains its attempted prefix and cannot be retried on that owner.
Ordinary restore retains its existing fallback and requires no accounting parent.

The private phase-twelve measurement profile additionally requires a fresh
observation-restore sibling stage; it will not resume or delete an older
`<data>.observation-restore` stage. Preserve that failed custody for disposition.
Ordinary restore keeps its existing resumable observation workflow. Selected
archive checkpoints measure the authenticated workspace before transient
populations disappear, using the original phase deadline and actual owned
engine quiescence. Missing reports, failed measurements or cleanup failures
refuse completion; these private sampled maxima are not an instantaneous or
unique-physical-space guarantee and do not establish a ceremony pass.

The full private epoch-three marker checkpoint likewise measures before its
retained relationship claim continues. Other work drains; the selected
heartbeat parks during measurement, then refreshes the same lease before
work reopens. The parent requires both the sample and reopening report under
the original phase deadline. A failed or canceled continuation retains the
claim for diagnosis instead of releasing or retrying it. Ordinary serving and
shorter rehearsal modes do not enable this checkpoint.

The private `t422-runtime-facts` command takes no arguments and reports only
the binary's configured scheduler, retry and accounting values. It refuses
an inherited operational lifetime and starts no workers or store. Its output
does not attest to running registrations, selected target size or freeze
admission; the launcher must separately protect and join the actual binary.

Selected source-census reports distinguish a successfully completed build
from an unsuccessful invocation's closed byte-report prefix. A successful
regular-owner count does not by itself prove publication or whole-phase work;
failed or missing coverage must not be treated as zero work.

The prospective private author protocol also reports changed physical files
from its verified Git inventory. Its child-complete observation is not proof
that the parent successfully joined the author or completed the phase; those
checks remain mandatory. Historical author requests keep their original wire.

Logical-content observations likewise require accepted prior/current native
catalog evidence. Prepared catalog comparisons alone are not execution proof;
the private observation covers only the frozen display-name transition recipe.
An incomplete observation must not be read as zero changed services.

Protected replay adds two streaming database parse/hash passes beyond Verify
and a private one-unit scratch file. A large record or intervening trivia can
make that scratch file large, up to the existing artifact limit; 512 records
is not a byte or disk-space bound. HTTP/native errors, incomplete results,
source drift or cancellation retain the failed target for inspection. Even
HTTP 200 is not sufficient: every expected statement and COMMIT must succeed.
The source archive must remain unchanged throughout restore; descriptor checks
and hashes detect observed drift, not immutable custody against another writer.

For an online backup, keep the local phebs server running and use the same
phebs executable/configuration generation as that server:

```sh
phebs backup -config /etc/phebs/phebs.yaml -output /restricted/phebs-backup-20260722
```

The output path must not exist. The command discovers only the supervised
loopback SurrealDB child through `$DATA/.surreal-runtime.json`, verifies the
exact child executable and the raw-config digest that started the live server,
acquires a crash-released cross-process snapshot lock that lets in-flight
focused-index publication/reconciliation commits finish and pauses new ones,
and runs that executable's live `export`. Candidate, resolver-catalog, and
caller-generation transitions are not covered by that focused-index lock;
their derived archives independently admit only exact marker-free immutable
publications, and restore/startup re-fences them against imported store
authority. Service-catalog generations differ: their canonical JSON, exact
source-census binding, and current revision are precious SurrealDB authority,
so database export/import retains them byte-for-byte and restore does not
clear them with derived candidate/resolver/caller pointers. Independent service
desired/active rows, incarnations, tombstones, row revisions, and their bounded
repository summary are precious state too and restore exactly. Startup
strict-opens and reconciles that authority against the restored repository
state. A catalog pointer newer than its service summary is a fail-closed
interrupted transition; the exact retry repairs it without a Git census or
historical-generation scan. A different config that only points at the same
`$DATA` is refused. The command publishes a private directory
containing `database.surql`, `focused-index.tar`, `resolver-catalog.tar`,
`caller-publication.tar`, `observation-publication.tar`,
`relationship-publication.tar`, any managed files listed above and
`manifest.json`. The
focused archive contains only complete, revalidated focused manifests,
sidecars, and shard members; it never includes whole-repository shards. A
stale marker is omitted but cannot hide an otherwise complete valid
publication. Invalid, incomplete, or orphan focused artifacts are rebuildable
damage, not a reason to discard the already completed precious-state database
export: backup omits them. Creation copies the already validated focused files
from stable descriptors, rehashes each copy against its frozen digest, and
proves the exact canonical tar inventory in one bounded streaming pass; it
does not extract the archive into a second temporary tree. Restore's
pre-import verification and final installation still perform the complete
structural extraction and semantic publication validation. The
`phebs-backup-manifest-v9` manifest
binds every artifact's size and SHA-256 digest, the exact raw config digest,
phebs version/binary digest, SurrealDB version/binary digest, database
identity, store-writer/evidence/migration versions, and the derived-state
exclusions, including `$DATA/candidates` and invalid or incomplete caller
publication state. Its required
`phebs-focused-archive-report-v1` receipt records archived publications,
omitted publications/artifacts, and stale markers; verification independently
recovers and compares the archived publication count. It contains no host
binary path or database password. Preserve the exact config separately; the
backup contains its digest, not its bytes.

`observation-publication.tar` contains the strict current v1 generation and
the joint v2 current plus rollback-floor generations for each repository.
Joint v2 generations retain both the source super-root tree and its bound
observation inventory tree. Discovery and creation completely validate every
canonical member and distinct observation; the completed tar is then restored
into a private verification tree through the same validator before backup
succeeds. Corrupt, in-flight, or unrooted derived publications are counted and
omitted rather than blocking the precious database export. The archive admits
at most 10,000,000 regular entries and 1 TiB of declared bytes. Restore accepts
only safe regular paths, caps those same dimensions, retains a deterministic
private stage across interruption, reuses only byte-identical completed
entries, validates every restored publication, and installs the private tree
by one rename. It rejects every staged path absent from the selected tar except
for a canonical empty `objects/` directory required
by an authenticated v1 manifest or v2 inventory segment with zero observations;
restore reconstructs that directory before strict publication validation and
still rejects every other path absent from the selected tar. The
top-level restore performs this extraction first through a sibling
`<data>.observation-restore` stage; until the final observation rename the data
directory remains empty, so a subsequent invocation reaches and resumes an
interrupted extraction before database import. The
`phebs-observation-archive-report-v2` manifest section
records total and separate v1/v2 publications, files, logical bytes, omitted
publications/artifacts, and stale markers. Verification independently compares
the archived publication, file, and byte totals. The completed tar is an
external snapshot and never remains a live-generation pin.

`resolver-catalog.tar` contains every and only strict, marker-free immutable
catalog publication. Catalog manifests and canonical NDJSON members retain
their exact bytes. Invalid, incomplete, symlinked, descriptor-swapped,
unreferenced, or marker-covered catalog state is omitted as rebuildable
derived damage. The required
`phebs-resolver-catalog-archive-report-v1` receipt keeps exact publication,
omission, artifact, stale-marker, and truncated-detail counts; at most 64
generic omission details are retained. Backup logs one source-free bounded
summary when any count is nonzero. If the live resolver-catalog root does not
exist, backup writes an empty catalog archive without creating that root.
Catalog restore pins one unchanged regular archive descriptor and completes a
structural preflight before creating its target. It accepts only canonical
regular USTAR/PAX entries; PAX may contain only exact `path` and decimal
`size`, while GNU, sparse, and unknown metadata are rejected. The archive is
bounded to 32,768 entries, 512-byte basenames, 64 MiB per member (1 MiB per
manifest), and 1 TiB for both physical size and aggregate declared logical
bytes; archive creation enforces those same entry, logical-byte, and final
physical-byte ceilings. Sparse metadata therefore cannot amplify a small input
into a large write, and backup cannot emit an archive its own restore rejects.

`caller-publication.tar` contains every and only strict, marker-free,
unambiguous complete caller publication. Each canonical tar name has exactly
two components: the cryptographic repository directory and one complete
manifest or referenced caller-leaf basename. The required
`phebs-caller-publication-archive-report-v1` receipt records exact publication,
omitted-publication, omitted-artifact, stale-marker, and truncated-detail
counts, retaining at most 64 generic details. More than one immutable complete
manifest in a repository is ambiguous exported authority, so backup omits all
of that repository's manifests and leaves instead of choosing one. Offline
verification and restore preflight stream one complete publication at a time,
cold-validating every canonical manifest and referenced leaf with bounded
memory, context cancellation, and no extracted verification tree. Restore pins
one unchanged regular archive descriptor, completes that semantic preflight
before creating its private target, then extracts and cold-validates the staged
set before one rename installs it. Only canonical
regular USTAR/PAX entries are accepted; PAX may contain only exact `path` and
decimal `size`, while symlinks, hard links, devices, sparse/GNU metadata,
unknown metadata, trailing bytes, duplicate paths, and unreferenced entries are
rejected. Creation and restore both enforce 65,536 total entries, 512-byte tar
paths, 64 MiB per leaf, 32 MiB per complete manifest, and 4 TiB for both
physical size and aggregate declared logical bytes. The archive envelope is
deliberately larger than the live 1 TiB leaf-canonical admission ceiling so
valid manifests, tar headers, and padding cannot make a live installation
impossible to back up.
Creation intentionally reads each exported leaf twice: strict discovery hashes
it once for admission, then the descriptor-rooted tar copy streams and hashes
it again while writing. Restore additionally streams and hashes the archive
preflight, cold-validates the private extracted tree before installation, and
revalidates the installed descriptor-rooted tree after the rename; these
repeated reads are integrity fences, not heap copies or scratch-tree copies.

The restored caller bytes deliberately carry no visibility authority. Before
candidate or resolver restore clearing can observe the imported caller edge,
restore raw-clears every imported complete pointer, caller outcome, and
admission and advances that repository's caller-publication revision exactly
once. Valid pointerless bytes for an indexed, non-deleting repository remain
available for startup reconciliation, which force-queues reconstruction;
absent, unindexed, and deleting repositories have their exact validated
pointerless caller residue reclaimed. Exported store state is never promoted
as a current complete caller generation.

Candidate publications remain derived and are deliberately absent from the
archive, including candidate-v4 members and the stable candidate manifest.
Restore clears imported candidate pointers and candidate-control outcomes;
ordinary startup backfill then reconstructs the current v4 generation from
the restored repository, HEAD, unit, and current policies. Never copy a v3 or
v4 `$DATA/candidates` directory beside a restore: those bytes have no authority
without the installation-local reconstructed pointer.

When any omission or stale-marker count is nonzero, backup emits one bounded
focused-derived-state summary:

```text
backup focused derived state: archived=N omitted_publications=N omitted_artifacts=N stale_markers=N
```

Any nonzero omission count means the precious database export is still valid,
but that class of derived focused state was not copied and normal startup will
reconcile its committed claim.

The export is unencrypted credential-bearing state. Move or encrypt the whole
directory only under the approved retention and key-custody procedure. Do not
edit any file: restore rejects extra, missing, renamed, symlinked, special,
oversized, digest-mismatched, malformed, partial, stale, or undeclared focused
entries.

Restore uses the manifest-bound phebs, SurrealDB, and config identities and an
absent or completely empty configured `$DATA`:

```sh
phebs restore -config /etc/phebs/phebs.yaml -backup /restricted/phebs-backup-20260722
phebs serve   -config /etc/phebs/phebs.yaml
```

The import target is a fresh database with its own new root credential, so
the online path never needs the source's `.surreal-child-pass`; the manifest
records the database identity but no password.

Recovery config validation deliberately leaves `${SECRET}` references
unexpanded, so verification/import can happen in an isolated environment
without live source or OIDC credentials. Restore verifies the complete backup
and every compatible binary/store identity before it creates `$DATA`. Phebs
performs a structural tar pass on the same open file descriptor. Only canonical
regular USTAR/PAX entries are accepted; PAX may carry only an exact `path` and
exact decimal `size`. Every GNU, sparse, or unknown record is rejected before
the index directory, stage, or output is created. The archive is limited to
100,000 entries, 512-byte paths, 16 GiB per focused entry, and 97 GiB for both
the physical archive and aggregate declared logical bytes. The 97-GiB bound is
the 96-GiB retained current-plus-prior search ceiling plus 1 GiB for canonical
tar framing and bounded controls; a small sparse input cannot expand into a
large filesystem write. A selected current search generation adds only its
immutable receipt: restore hard-links the already verified flat publication
into the exact native generation directory before validating the selector. A
selected non-current generation adds its complete revalidated immutable bytes.
Mutable lifecycle controls and unrelated rollback generations remain omitted.
A newly created archive is self-verified before backup returns. Restore then
imports through an isolated SurrealDB child, restores focused shard/sidecar
bytes before their manifests, and opens the store once to apply and validate
the supported schema/migrations.
That validation open clears every imported candidate-publication pointer
because `$DATA/candidates` is deliberately absent from the backup. Durable
domain outcomes are present in the imported database, but they are ineligible
while the candidate pointer and bytes are absent. Normal candidate rebuilding
must first re-establish the exact pointer; only an outcome whose complete
generation still matches may then short-circuit. A changed rebuild leaves the
old latest row ineligible, so no outcome can authorize missing derived bytes.
Restore validates and installs exact catalog filesystem bytes but always
clears every imported resolver-catalog pointer. Startup never promotes that
exported authority: a pointerless retained publication is classified as an
orphan and a forced `resolver_catalog_job` replacement is durably enqueued.
Restore also clears all imported caller-leaf outcomes and aggregate admissions
without decoding their repository or artifact fields, because caller-leaf
bytes are deliberately absent. Startup backfill or the next resolver
publication recreates only current work; imported rows cannot authorize a
missing artifact.
When at least one shipped gRPC or Thrift caller adapter is enabled, the
resolver worker drains that queue through the bounded materialization path
described below. With neither adapter enabled, no resolver worker or startup
backfill is registered.
Each process startup cold-validates every store-authorized catalog and every
marked crash-recovery candidate whose resolver-pack set matches current
policy. It streams each such catalog's member bytes at most once: at most
512 MiB per repository, with two lifecycle-owned descriptors and no repository
corpus or Git/blob walk. A known resolver-pack mismatch is rejected from the
pointer or manifest before any member is opened. Pointerless, unmarked restored
or orphaned bytes receive bounded manifest validation only; they are never
admitted and are force-requeued. A marked pointerless publication that cannot
be recovered is removed only after that queue write is durable, so it cannot
permanently fence the successor. After a successful cold open, reconciliation
sweeps undeclared files only from that repository's current v1 member
namespace while preserving foreign namespaces. The manifest remains the sole
visibility authority, which permits safe cleanup after a crash between store
commit and retired-file cleanup. Startup performs up to three serial bounded
inventories of the dedicated catalog directory (stage cleanup, discovery, and
one batched repository cleanup), retains the store pointer list, and performs
one bounded authority check per pointer; it holds no mirror lock and starts no
child process. Each top-level inventory is capped at 32,768 entries; abandoned
stages are removed only when they retain the flat lifecycle-produced shape of
at most 257 entries, never by an unbounded recursive walk. Each successful
ordinary publication transition performs one additional serial bounded
`O(D)` inventory of the catalog directory to retire old current-v1 members; it
does no member rehash, repository walk, Git/blob read, or child work. A
process-cached no-op checks only the marker and at most 257 captured
manifest/member path identities; it opens or hashes no member content.

#### Resolver catalog materialization

Native partitioned declarations are published by their current domain root,
while the underlying run deliberately remains `staged` and sealed. Resolver
materialization reads those assertions only through an exact-root-fenced,
bounded page; a superseded root is unavailable, and a change during pagination
is a conflict that requires a fresh attempt. This does not expose arbitrary
staged runs or grant repository-wide attribution to partition-scoped leaves.
Legacy declarations retain their separate published-run visibility rules.
Exact Caller Map declaration claims use the same native fence for assertion
and stored-source-locator reads. A change during those reads fails closed;
this grants neither arbitrary staged visibility nor historical-native access,
and does not reopen source blobs.

Resolver packs `1.1.1` repair already materialized incomplete `1.1.0` catalogs
through the existing versioned rebuild path. Existing generation artifacts
are immutable; do not force different output under the old identity or delete
publication controls manually. After upgrading, verify that the replacement
resolver and caller generations are current; successful process startup alone
is not evidence that rebuilding has completed.

The enabled extraction registry determines one ordered resolver generation.
The current resolver set contains `go-module` plus the enabled
`grpc-generated-attribution` and `thrift-generated-attribution` packs, all at
version `1.1.1`. A build is eligible only when its repository, indexed HEAD,
committed analysis unit, candidate-manifest-v4 digest/policy/control revision,
and current protobuf/Thrift declaration publications and generation digests
agree, using legacy published-run or native exact-root visibility as selected.
Candidate generation/control transitions and every successful protobuf/Thrift
declaration publication atomically ensure one forced pending
`resolver_catalog_job`, including when a prior catalog did not yet consume that
domain. A non-published declaration outcome retires authority only when the
current catalog actually declares that domain; retryable, unavailable, and
terminal outcomes do not rebuild an unrelated or empty catalog. An
exact unchanged candidate retry repairs a missing non-forced successor without
downgrading an existing force; startup also
backfills one deduplicated pending job for every indexed, non-deleting
repository when an adapter is enabled.

Upgrading from resolver packs 1.0.0 or 1.1.0 to 1.1.1 is a deliberate derived-state
cutover. Startup rejects each old pack set before opening member content,
force-queues its replacement, and clears the retired pointer; every indexed,
non-deleting repository with an enabled caller adapter then rematerializes its
catalog (including mapped generated-Go reads), and the accepted replacement
triggers complete caller-leaf execution for the new resolver identity. This
global version change also rebuilds eligible catalogs that used legacy
declaration runs. Queries requiring those derived generations remain
unavailable until their replacements are current. If replacement enqueue
fails, startup retains the old pointer; retrying after the failure is resolved
uses the same queue-before-clear ordering. Once 1.1.1 is current, later
unchanged restarts reuse it without another version-triggered rebuild.

Materialization replays immutable candidate rows and pages the exact published
declaration assertions. It opens candidate-declared regular `go.mod`,
`layout-snapshot.json`, and `generated-from-snapshot.json` blobs, plus each
mapped generated `base`-lane Go source needed by resolver pack 1.1.1. The
layout snapshot is an optional validation fence; unmapped ordinary candidate
source and declaration blobs are not opened. The worker never invokes a build, `go list`,
dependency query, generator, corpus program, mutable checkout, or network
request. Missing or malformed committed content and conflicting mapping or
generator authority are retained as explicit `unavailable`, `ambiguous`, or
`unsupported` records. The catalog intentionally supports only a single-line
`module path` directive with a standard-double-quoted or unquoted token that
passes the pinned Go import-path validator. A legal factored `module (...)`
block and malformed quote, punctuation, comment, or control tokens are recorded
as `unsupported`, never as resolved literal identities such as `"("` or
`'example.invalid/root'`. This strict-token parser surface is committed in
member policy and does not change the shipped extraction compatibility path. A
special, forged, or stale input envelope fails closed.
The worker never chooses a target by tie-breaker.

One repository work lock serializes prior-marker reconciliation, current
authority checks, materialization, and publication. The worker reconciles a
prior-process marker before creating a stage and never overwrites an existing
publisher's marker. Operational filesystem failures while inspecting or
reading a marker, manifest, or member are retryable: the worker and startup
reconciler preserve the pointer, marker, and catalog bytes rather than
misclassifying a transient open/read failure as corruption. A
same-generation/different-manifest conflict is terminal nondeterminism. It
also preserves both the current pointer and the competing marker so the two
immutable receipts remain available for operator diagnosis; startup fails
closed until that conflict is resolved. Do not delete either side while phebs
is running: stop the process, retain the logs and `$DATA/resolver-catalogs`
bytes, and use a witnessed recovery rather than choosing a manifest by hand.

Before an ordinary transition creates its marker, the worker durably ensures
an independent non-forced resolver job owned by the exact active lease. A
store-commit, marker-clear, cleanup, or process failure therefore has a durable
recovery turn. A failed successor response is treated as possibly committed;
the provenance-aware transition safely falls back to the active claim when no
tagged row exists. Retryable live failures merge their attempt, error, and backoff
into that successor; a final live failure or terminal publication conflict may
exhaust it only while the lease provenance remains exclusive. Any ordinary
candidate, declaration, or backfill enqueue clears that ownership and survives
as fresher work. A final stale reap also preserves the independent successor
because process death cannot reveal whether the marker boundary was crossed.
After a successful publication, the successor takes the bounded exact-current
path and performs no candidate/input blob read or content hash. An already
pending forced successor is never downgraded.

A deterministically missing, malformed, or tampered marked publication—or a
malformed catalog store pointer—follows a different path. The worker first
durably queues an independent forced
successor, then clears that repository's pointer and derived catalog bytes and
finishes the current claim without rebuilding in place. The successor owns the
rebuild, so even a final-attempt claim cannot be reaped after clearing authority
with no pending work. Startup uses the same queue-before-clear ordering when it
finds deterministic invalid authority. The post-lock work context is capped
at five minutes; each `go.mod` is capped at 4 MiB, each fixed layout/generated
snapshot at 10 MiB, and source work in aggregate at 100,000 blob reads and
512 MiB of blob bytes. All four thresholds are committed in member policy.
Snapshot structure is capped at 128 layout roots, 25,000 generated
mappings, and 128 generator invocations. Generated selectors retain at most
1,024 candidates and 128 KiB of candidate identity each, with 25,000 expansion
attempts and 16 MiB of candidate identity across one materialization; cap+1
refuses before building a cross-product. Declaration retention is capped at
25,000 records and 16 MiB of canonical paths. Those four aggregate ceilings
are shared across every enabled protocol adapter in the build and never reset
at a catalog-member boundary. T30.6f's member, catalog,
descriptor, staging-disk, and publication bounds still apply. The materializer
decodes snapshot collections as a bounded stream and rejects unknown,
case-variant, or duplicate keys; this does not change the shipped extraction
parser. A snapshot beyond a structural root, mapping, or invocation bound
publishes an explicit `unsupported` record. Aggregate input-work,
declaration-retention, and lifecycle-output limit refusals are terminal for
that job generation and never publish a partial replacement; an input
transition may already have retired a stale prior generation.

Pack 1.1.0 also parses each mapped generated base-lane Go source once during
materialization and retains its exact package/import, client, constructor,
method, wire-operation, declaration, object, and content identities. It does
not execute generated code or reopen those sources in caller work. This
projection is capped at 25,000 generated source files, 4 MiB per source,
100,000 symbol descriptors, and one 32 MiB catalog-wide identity budget shared
by unique source path/object pairs and descriptors under the same
100,000-read/512 MiB aggregate source budget. A protobuf mapping with no
generator-relative path is an input wildcard; retained descriptors always
carry the concrete parsed `.proto` selector, and overlap with an equivalent
explicit mapping is deduplicated. A declared source above 4 MiB is not read:
its validated path/object envelope is retained as explicit
`unsupported: generated_source_too_large`, and valid protocol siblings still
materialize. Other invalid or unparseable generated content stays explicit
`unsupported`/`unavailable` authority; it never becomes a guessed symbol.

For a matching non-forced job, store authority plus the process-cached
manifest/member fingerprints provides the warm no-op: no candidate manifest
is opened, no candidate or input blob is read, and no catalog or input content
is hashed. A matching cold publication is streamed and hashed once to seed
that cache. Startup reconciliation separately validates every store-authorized
publication, so the first queued reuse after a process restart may perform a
second bounded catalog validation before subsequent jobs become metadata-only.
Stale work performs one strict candidate open, two bounded replays
of one caller projection, and declaration paging once per catalog generation;
caller partitions consume the resulting compiled projection and never rerun
discovery independently.

#### Direct caller-leaf execution

When at least one shipped caller adapter is enabled, every accepted resolver
catalog publication atomically ensures a repository-keyed `caller_leaf_job`;
startup also backfills indexed, non-deleting repositories with a current
catalog. Each turn selects canonical missing pairs one at a time from the
Cartesian product of every configured caller domain and every candidate-v4
caller leaf. Since the 2026-08-02 scheduling repair, a turn completes as soon
as one replayed pair's outcome is durable: the already-ensured pending
successor claims the remaining pairs, and because a successfully completed
turn's successor starts at attempt zero, bounded per-pair progress is never
reported as job failure and only a single pair that cannot finish inside one
five-minute worker deadline can exhaust the three-attempt budget. Terminal
refusals recorded without reading source still drain in one turn, and
admission plus complete publication run in their own fresh turn after the
last pair. The pair remains expected when that leaf contains no record for
the domain and publishes a canonical empty artifact.

A claimed resolver or caller job whose upstream has not converged — candidate
publication absent/publishing/stale, declarations unsettled, the resolver
catalog not yet current, observation absent, or a required partition domain
absent/stale for the new generation — returns a typed dependency deferral. The
runner atomically returns that exact lease to pending with its attempt count
unchanged and a `not_before` fence at the base poll interval. It continues
claiming ready siblings until the exact committed fence returned by the store
expires; once a sibling returns after that deadline, it exits to the
jitter/reap loop. Lifecycle diagnostics retain that exact fence, or omit it
when a separate immediately claimable freshness event wins. The same fenced
transaction moves the deferred row to the pending queue tail, so a fence that
expires during store response latency still cannot outrank siblings that were
already ready.
Extraction settlement enqueues the resolver and
caller jobs together, so on a delta the caller job can legitimately be claimed
before the resolver republishes. A publication arriving during the deferral
wins as an immediately claimable freshness event; otherwise the same job
re-checks on an eligible later poll and terminates when upstream converges.
The deferral mechanism adds no work to a ready turn. A blocked repository pays
one claim and one bounded readiness check per eligible poll, without a tight
drain loop, attempt consumption, or one completed history row per check.
Exact-current caller turns separately pay the relationship-reconcile tail cost
documented below. Before this repair a deferral reported success without
preserving work, and downstream authority could stay stale until restart or an
unrelated later event.

Since T47.2h, a required partition domain that is terminal for its exact
generation is no longer indistinguishable from one still converging. A
terminally refused domain is persisted as the store's exact current authority
— the same latest-only domain row, identity-bound to its candidate, source,
observation, policy, and extractor identities, with no filesystem current
pointer — so the caller turn that needs it settles terminally with
operator-visible attribution (`caller generation upstream refused: …`,
naming the refusing domain and its disposition) instead of deferring
indefinitely. When a superseded caller publication still names the refused
generation, the settle clears only that exact generation before retiring its
files; a still-current publication keeps serving and the turn defers so a
corrected extraction can converge it, and a concurrent replacement generation
is never retired by a stale refusal. Missing or still-converging partition
authority keeps the ordinary deferral above.

T47.2 source-processing acceptance needs explicit outcomes for each of the
7,685 regular Go sources. Done jobs, successful domain roots and source reads
do not supply that ledger. Run e converged without it; its retained receipt
records all 7,685 outcomes as missing. Partition-published extraction runs
remain `staged` with `partition_sealed=true` and `partition_active=false`;
that legacy status alone does not mean publication is incomplete.

For a separately authorized fresh candidate run, set
`PHEBS_T472_SOURCE_OUTCOME_ROOT` to an absolute, fresh, private directory
outside product data. The optional grpc-caller capture writes source paths,
blob digests and processing decisions, without source contents or predictions.
The directory belongs to the operator and must be retained with the run
identity, including its implementation and capture setting. Capture failures
fail closed through the existing terminal extractor boundary; complete files are mode 0600 and at most 8 MiB per partition.
Incomplete dot-files from interruption cannot prove processing. Enabling
capture on an already settled run does not create receipts or replay work.
Record controls and reconcile them with the frozen source universe:

```sh
python3 spike/t472/source_outcomes.py --output /private/run/convergence.json \
  record --run-root /private/run --source-commit <exact-implementation-commit>
python3 spike/t472/source_outcomes.py --output /private/run/source-outcomes.json \
  reconcile --convergence /private/run/convergence.json \
  --capture-root /private/run/source-receipts
```

The record command reads only store controls and current root files; output
creation is exclusive and cannot replace an earlier receipt. The reconciler
requires each installed successful caller partition's exact receipt, rejects
missing or duplicate census rows and stale bindings, and preserves the
source-only inventory of eleven Go symlinks outside the regular-source
population. A completed zero-match scan is analyzed; no-method, size and
encoding skips are excluded, parser errors failed, and incomplete typed or
source processing partial. These processing states do not imply caller
correctness or quality acceptance. Bind the actual capture and reconciliation
bytes under the existing blind-label protocol before sealing; no score or
seal is produced by these commands.

T47.2m's run-g round bundle in `spike/t472/bundle/` binds the verified source
outcomes, and `spike/t472/source_frame_judgments_20261011.json` records Ben's
two source/frame confirmations against unchanged file hashes. The separate
`spike/t472/artifact_bindings_20261011g.json` identifies the private source-only
labeling preparation: instructions, unfilled row templates and the 74-interface
reference census. These files are not a seeded sample or completed human
labels. Keep actual labels/source notes outside the candidate worktree and
predictions in separate custody. A successful domain root is not the required
caller proof export, and a completed source scan is not a call-site
considered/withheld decision ledger. Their missing bindings must remain
explicit before the genuine draw, commitments or protocol seal can proceed.

T47.2n's `spike/t472/candidate_bindings_20261011g.json` binds the separate
private candidate export and matching-replay ledger. An offline proof export
from exact current partition roots does not promote staged extraction runs or
write proof-store pins. Its legacy work counters are explicitly unavailable.
Keep its assertions, candidate frame membership and decision states out of
blind source sheets. The ledger's `withheld` state requires observed
consideration in a replay matching every retained chunk and result;
`not_considered` is a separate state. Preserve the explicit runtime repository
alias map when constructing independent declaration citations: semantic
lineage tokens are not silently renamed. These bindings still grant no draw,
truth label, external commitment, score or protocol seal.

T47.2o supersedes those candidate identities with
`spike/t472/caller_map_bindings_20261011g.json`. The candidate population is
what the exact Caller Map serves: the caller-leaf complete publication, read
through `/api/contract_callers` and reconciled to the publication's own
records. Extraction base-lane caller claims (`no_attribution_snapshot`) are not
Caller Map predictions and must not feed quality frames. A Caller Map citation
token is request-bound and expires; never treat it as record identity. Keep
the export, frames and ledger in private candidate custody, out of blind source
sheets.

The five-minute caller execution deadline starts only after the repository
mirror lock is acquired. Pointer/control preflight has its own at-most-five-
minute context; waiting behind fetch, indexing, candidate planning, or
aggregate extraction uses the runner's lease-heartbeated parent context and
does not consume a caller attempt. Cancellation or lease loss interrupts that
wait before the candidate caller plan is opened or caller state is mutated.
This changes no timeout, attempt, admission, or retry limit: a pair that cannot
finish within the unchanged post-acquisition deadline remains an ordinary
retry and can still exhaust honestly.

Startup stage cleanup performs one bounded sorted read of the caller root
(at most 65,536 entries) and one bounded sorted read of each package-shaped
repository directory (at most 65,536 entries each), for `O(R + ΣE_r)` names;
it opens or hashes no artifact content and runs even after caller adapters are
disabled so prior-process stages remain reclaimable. No new caller-wide
repository backfill runs at startup. The existing candidate startup backfill
re-drives live repositories, candidate publication transactionally fans out
resolver work, and each exact resolver publication enqueues the caller job
when the caller adapter is enabled. If partition authority is not
yet current, that caller turn performs the bounded repository, candidate,
resolver, observation, and configured-domain control reads before deferring;
it does not read Git source or artifact members.

Every exact-current caller turn invokes relationship reconciliation after the
caller publication is confirmed, including new publication, recovery, cached
republish, and warm-current paths. The v2 no-op reads the current observation,
the bounded configured-domain authorities, the service summary, resolver
current authority (at most 16 declaration rows), and the local relationship
root. A stale relationship target may additionally load the bounded service
snapshot, validate policy/target/schedule controls, and write one binding or
enqueue one schedule. It performs no source, Git, or relationship-member read
on the no-op path. Callback failure remains an ordinary retryable caller-job
error, so a published caller generation cannot silently lose this tail step.

A blocked resolver turn acquires the repository mirror lock before checking
repository lifecycle, candidate publication, and the bounded declaration
authorities; it therefore may repeat that bounded lock wait and control work
once per eligible deferral poll. Caller readiness normally defers during its
preflight before taking the lock. Only a candidate/resolver/partition change
while the caller waits for the mirror lock causes the second authority fence
to defer after lock acquisition.

One cold turn allocates the `D × L` expected pair/outcome envelopes and scans
the caller artifact-name directory once, capped at 65,536 entries. Candidate
member validation remains per pair: with `D` caller domains it reads bounded
caller-member content `D` times, while each admitted base Go record launches at
most one serial immutable-blob read capped by that record's exact declared
size. A newly installed artifact is then descriptor/content-opened and hashed
once before its success row commits. There is no repository tree/corpus walk
or all-leaf content materialization.

The worker takes the repository work lock, opens only the canonical candidate
manifest and leaf envelopes, and descriptor-stably streams the selected leaf.
It excludes `go_test` rows before a blob open. Each base-lane Go row is read by
its validated immutable OID and declared size and scanned against the catalog's
precompiled syntax index; non-Go, oversized, invalid-UTF-8, unresolved, and
neutral inputs retain explicit abstentions. An exact generated path/object
owned by the resolver projection receives a no-read
`resolver_generated_input` abstention, so caller execution never reopens
generated source merely because it also appears in a candidate leaf. The
capability cannot enumerate a
tree, open another candidate leaf, read generated source, consult SCIP, run a
build, or use the network. Its receipt must report zero out-of-leaf reads.

Current V3 caller execution keeps descriptor-present source work and its
receipt accounting unchanged, but compacts a completed pair when it emitted no
caller facts. During the scan it retains only constant-size counters for the
bounded abstention reasons. After exact candidate accounting succeeds, it
truncates the temporary per-candidate abstention stream and writes one
`zero_caller_facts` coverage record that preserves candidate partitions,
source-read count, source bytes, and excluded-`go_test` count. The V3 receipt
also names that reason; artifact verification requires its source bytes to
equal the embedded coverage value, while `no_resolver_descriptors` requires
zero reads and bytes at both the filesystem and durable-store boundaries. Any
unrecognized future fact-free abstention reason disables compaction and keeps
the already valid materialized artifact instead of failing the pair. Any result or
fact-bearing unresolved occurrence disables compaction for that pair. A crash
before install exposes no artifact, and a V2 current publication is replaced
through the ordinary queue-before-clear generation transition; retained V1/V2
artifacts and receipts remain readable under their historical identities.

Pair output is capped at 12,500 results, 4,096 abstentions, 1 MiB per record,
64 MiB canonical content, 65 MiB stage, one serial 4 MiB source blob, 64 MiB
of source bytes per pair, five structurally owned descriptors/pipes, and five
minutes. The source-byte budget is generation identity and is reserved before
each exact declared-size blob read; it is independent of the output cap.
Aggregate admission is
capped at 16 caller domains, 16,384 artifacts, 100,000 results, 100,000
abstentions, 512 MiB canonical content, and 520 MiB staged content; the worker
has a 128 MiB design-memory budget. Exact cap output admits. The first crossing
success may retain at most one additional pair beneath its pair limits; the
worker then records terminal outcomes for every remaining expected pair
without resolver, candidate-member, source-blob, or artifact work. That
bounded cap-plus-one envelope records a terminal generation admission and
cannot replace any older complete generation. Local directory capacity is
mutable installation state, not immutable generation output: when the
65,536-entry bound has only its rename-before-stage-removal crash slot free, a
new pair receives a retryable capacity refusal before content work and records
no terminal outcome or admission. An exact same-pair orphan may use that last
slot only to validate/reuse or reject the existing sibling. Progress for a new
pair requires supported repository cleanup or a future package-owned retention
action to free an entry. T30.6m explicitly leaves historical and incomplete
caller residue unbounded; directory capacity is a refusal ceiling, not an
automatic retention policy.
An expected Cartesian pair set above 16,384 is not representable as an exact
admission: it refuses at typed job preflight before pair content work and
creates no partial outcome/admission row. “Cap-plus-one terminal admission”
refers to aggregate output crossed by one otherwise valid pair, not to this
unrepresentable pair-set preflight.

Artifacts install before their lease/repository/candidate/resolver-fenced
multi-generation outcome. An independent successor exists before that install,
so a crash with bytes but no row resumes from a byte-identical orphan. Another
content artifact for the same immutable pair is terminal nondeterminism.
Terminal outcomes preserve successful sibling pairs but prevent aggregate
admission. On the first worker reuse after restart, current successes are
descriptor/content-validated;
deterministic state/file mismatch queues forced repair before clearing only
identity-proven package bytes, while operational I/O preserves authority.
Logical-record framing damage—including a same-size missing newline or a line
over the 1 MiB record limit—is deterministic artifact corruption and follows
that queue-before-clear repair path. A later install, outcome, admission,
remove, or clear failure is still returned to the runner. The handler-created
successor carries provenance for the exact active lease. A failed ensure
response is treated as commit-ambiguous because the row may already exist;
the same final transition is safe when it does not. Ordinary retries
merge their attempt, error, and `not_before` backoff into that row, and a final
live failure may exhaust it only while that provenance remains exclusive. Any
ordinary candidate/resolver/backfill enqueue clears the provenance, so a
coalesced freshness event survives and receives its own turn. A final-attempt
stale reap likewise preserves the fresh independent successor because the
process may have died after installing bytes; the stale-claim interval paces
that crash path. Persistent live filesystem/store faults therefore back off
and exhaust instead of spinning as successful zero-delay turns, without
discarding fresher work.
The validation and compiled-resolver caches intentionally retain only one
generation process-wide. While that generation remains most recently
validated, a settled warm turn uses pointer/outcome/admission metadata only:
no mirror lock, content open/hash, corpus or tree walk, source blob, or child.
Work for another generation evicts it; the next exact job reacquires the mirror
lock, reopens the candidate plan, and hashes that generation's successful
artifacts once before restoring the metadata-only path. Pair artifacts and
admissions are not independently API/search/evidence-visible. Only the exact
complete manifest and matching store pointer establish caller-generation
authority; T30.6j owns authorized product reads over that authority.

Complete publication continues only from an exact `admitted` generation. It
recomputes one ordered receipt for every successful pair, writes and syncs a
bounded stage, links `complete-v1.publishing`, renames the immutable
generation-and-manifest-derived `complete-v1-*.manifest.json` last, commits the
pointer under the active caller-job lease, and then clears only the matching
marker. The pointer carries a repository-local monotonic publication revision.
An exact pointer retry preserves both revision and timestamp; every real
publish or invalidation advances it, including publish A, clear to unavailable,
and republish the byte-identical A. Candidate/control, resolver, relevant
declaration, indexed HEAD/unit, deleting, caller-state repair, restore, and
repository deletion transitions retire authority atomically. A failed or
terminal proposed generation cannot erase an otherwise-current prior pointer
by itself. If deletion cleanup is rolled back or a repository is otherwise
reactivated, the `deleting: true → false` transition atomically coalesces one
forced caller job; an ordinary refresh of an already-active repository does
not enqueue caller work.

Startup runs complete-publication reconciliation after resolver reconciliation
and before caller workers. A valid manifest-before-store marker is force-queued
and retained for a claimed worker; an exact store-before-marker-clear state is
cold-validated and has its marker cleared without bypassing the job fence.
An invalid or incomplete marker for an eligible repository is force-queued
before cleanup. An absent, unindexed, or deleting repository cannot accept
that work: startup descriptor-removes its canonical marker plus package-owned
manifest/stage residue, and reclaims leaf bytes only when an exact complete
manifest supplies their identities. Unrelated or receipt-less leaf files are
left to the bounded directory lifecycle rather than inferred from corrupt
bytes. Exact ineligible cleanup removes leaves, then the manifest receipt, and
the marker last, making every intervening crash shape resumable. A
deterministically incomplete deletion tombstone likewise removes only
the canonical tombstone; a valid tombstone still completes deletion or is
cleared when store state proves a same-name recreation.
Operational I/O stops startup or retries the job without deleting authority.
Current publications hash each referenced leaf at most once during startup;
the subsequent orphan inventory reuses those admissions while still reading
the canonical manifest and checking directory identity. The store query
projects summaries rather than pair arrays. It transfers the writer-owned pair
payload commitment and actual array length without hashing the array, then
refuses more than 65,536 current publication rows or 65,536 cumulative
manifest-plus-leaf references before exact current checks hash valid persisted
pair metadata once per pointer. Indexed, non-deleting repositories used for
marker repair are keyset-paged in fixed pages of at most 512 and have no additional
total-count ceiling. Before content opens, startup also refuses more than
1 TiB of declared canonical caller bytes across current publications. The
caller root admits a new repository directory only below 65,536 total root entries, and each repository
directory admits at most
65,536 entries. A hostile invalid inventory can therefore require up to the
product of those name bounds across startup's bounded passes; valid admitted
references remain subject to the much smaller installation-wide 65,536-
reference ceiling. Startup performs no Git or child work.

The shared in-process complete-publication registry caches at most eight
parsed publications and 16,384 aggregate pair references; inactive entries
are evicted and store-authoritative states cold-open again on demand. Eviction
retains no full store state or per-repository transition slot. It retains at
most 65,536 compact cleanup-authority tokens, matching the durable publication
installation ceiling: one fixed 85-byte cryptographic repository-directory key
and one fixed 155-byte exact manifest basename per token. That is at most
15 MiB of raw identity payload plus bounded Go map/string overhead. A new
authority above the cap refuses retryably; an existing repository's exact
replacement does not consume another slot. Retirement reconstructs a transient
serialization slot, descriptor-opens that exact manifest, verifies its
canonical digest and decoded repository, removes referenced leaves before the
manifest, and clears the token only after successful cleanup. If every
admission that could be evicted is lease-pinned, another admission returns a
retryable capacity refusal without removing its durable bytes. Acquisition
first rechecks a pair-free store summary with a scalar authority, revision,
actual-length, and stored-commitment fence, then uses captured directory,
marker, manifest, and leaf file identities; all leaf identities are checked
beneath one repository descriptor. Its final store fence hashes the persisted
pair metadata once server-side; marker/conflict recovery may repeat that exact
fence before changing marker or registry state. A warm caller job performs `O(P)` file stats
but no leaf-content read or hash, allocates no `P`-element Go pair copy, and
takes no mirror lock. The first cold acquisition reads one
at-most-32-MiB manifest and each exact referenced leaf once under the
16,384-pair and 512-MiB canonical aggregate ceilings. Readers lease an
immutable descriptor snapshot. On replacement, old process/store visibility
retires immediately, but its manifest remains as the durable cleanup receipt
and its unshared leaves remain until the last lease releases;
same-state descriptor replacement refreshes future leases without deleting
identically named bytes. Final release may synchronously unlink that retired
publication's at-most-16,384 pair references and sync its repository
directory. A repository deletion with an active lease first writes a canonical
deletion tombstone; final release removes the bounded package directory, while
startup completes a valid crash-interrupted deletion or clears only that
tombstone when store eligibility proves a same-name recreation. An incomplete
tombstone never authorizes directory removal. Publication transitions
scan at most 65,536 directory names and
reclaim residue in resumable batches of at most 32 manifests, 65,536 pair
references, and 1 GiB of manifest content; later startup or publication
transitions resume residue left by that batch. Closing the process registry
blocks new acquisition only and never removes store-authoritative files.

Every real caller publication transaction recomputes the installation fence by
aggregate-scanning at most 65,536 current caller pointer rows before it accepts
the proposed row. This is `O(N)` store work per real publish. An exact retry
skips that installation-wide scan after comparing its own `O(P)` persisted and
proposed pair arrays; the warm no-publication job path does not execute the
writer.

The private pair-payload commitment is store integrity metadata, not product
identity. A same-length raw pair mutation therefore fails the final current
fence even when every projected aggregate remains plausible. Startup queues a
forced successor before clearing that malformed pointer. During a live claimed
job, the exact admitted writer may replace only a commitment-invalid current
payload and advances caller-publication revision; a different payload whose
commitment validates remains a nondeterministic same-generation conflict.

#### Authorized exact Caller Map reads

When a shipped gRPC or Thrift caller adapter is enabled, `serve` constructs the
T30.6j publication reader over the same adapter registry and complete-
publication lease registry used by the caller worker. The public Caller Map is
registered only when that reader is available. Reader index and request-binding caches
start empty: startup does not build a reverse index, scan caller records, read
Git source, take a mirror lock, or start a child for the read surface. The
T30.6i startup reconciliation and publication admission described above remain
the separate derived-state lifecycle. The T30.6j store upgrade advances the
caller-publication migration marker from v1 to v2 and derives a store-owned
`publication_incarnation` for each existing pointer in place. Process-local
bindings have already been lost at startup, so this upgrade does not require a
global caller rebuild; later publications derive the incarnation from the
exact owned writer claim plus a fresh store nonce, including when the same job
survives a delete/recreate transition.

Every list, continuation, and citation request first authenticates and checks
permission for the one endpoint repository. It also requires that repository
to exist and not be deleting before it reads a caller pointer, opens a caller
directory, or consults a repository-specific read cache. Unknown, hidden, and
deleting repositories therefore share the same `404` response and cannot
affect rows, totals, gap detail, cursors, or caller-publication/index work
shape. The final store/filesystem authority sweep runs before authorization is
rechecked as the last result fence after response construction. A permission or authority transition
during the request fails closed instead of serializing rows from the former
snapshot. After authorization, at most eight exact list, continuation, or
citation requests perform store, publication, and index work concurrently;
excess work receives an immediate retryable service-unavailable response. The
gate ends before HTTP/MCP transport serialization, so it bounds active service
work, not the lifetime of a slow client's encoded response.

For an authorized repository, the generation state has these meanings:

| State | Product behavior |
|---|---|
| `current` | One exact complete generation is leased and may supply rows. |
| `missing` | No current complete generation is authoritative; rows and totals are unavailable. |
| `failed` | Current derived state is deterministically invalid, or the expected generation has a terminal admission; rows and totals are unavailable. |
| `stale` | The pointer, resolver, filesystem publication, or cursor binding no longer agrees with current authority; rows and totals are unavailable. |

Only `current` carries a request-scoped immutable lease. A first-page
`missing`, `failed`, or `stale` response contains
no partial rows and sets `matching_rows_state: unavailable`; it omits the
numeric total rather than serializing zero callers. Operational store or
filesystem failures remain request errors rather than being collapsed into a
gap. Pointerless gaps repeat the scalar authority/admission selection at the
result fence. T30.7 also repeats the exact-generation leaf-outcome aggregate:
the gap may disclose durable settled/succeeded/refused partition counts, with
an admitted total when known, but still emits no caller rows or numeric caller
total. An admitted generation whose leaves have not settled yet honestly
reports `partial` progress at zero of its admitted total; that shape is valid
in the signed gap authority rather than a conflict. Current generations derive complete partition progress and an explicit
base/`go_test` record census from the already validated publication payload.
The response carries the active focused/whole search scope separately from
the repository-overlay caller generation; its signed authority commits only a
fixed digest of that bounded scope, and final authorization recomputes it.
A deterministic cold-filesystem refusal is retained under its
exact generation/revision in an eight-entry reader cache, so its result fence
and later no-op requests recheck scalar authority without hashing the complete
publication again. A transition detected while continuing a cursor or reading a citation is
a conflict and requires a new first-page read.

The first page reads the exact complete pointer, including its at-most-16,384
pair receipts, binds the matching resolver publication, acquires the shared
lease, and applies a final exact store/filesystem fence. On a reverse-index
cache miss, it then streams every canonical caller record in the complete
generation, bounded by 100,000 results plus 100,000 abstentions and 512 MiB of
canonical leaf content. It retains at most 200,000 projected records and
128 MiB of explicitly counted record identity in that index; the count is an
accounting bound, not a Go-heap measurement. The process retains at most eight
such indexes, so the maximum counted identity across the separate index cache
is 1 GiB plus Go object/map overhead. Cold index construction is serialized
through one process-wide slot, so at most one additional 128 MiB counted index
is under construction (a 1.125 GiB transient counted ceiling plus overhead).
Deterministic semantic-projection and index-identity-limit refusals are retained
as tiny negative entries under the same exact key and eight-slot bound; a
stable retry does not rescan 128–512 MiB. Transition and operational failures
are never negative-cached. Cache replacement drops the oldest index with no active request or request
binding; if all eight are busy, the newly built request receives retryable
service-unavailable rather than evicting live state. Cold reader admission is
single-flight per exact key and admits at most 64 distinct active keys; a 65th
key receives the same immediate retryable response.
The 128 MiB ceiling is an independent consumer-admission bound, not a value
derived from the caller writer's 200,000-record and 512 MiB publication
ceilings. A writer-valid maximum-count generation can therefore exceed the
reader budget; it receives deterministic `422` with no rows or numeric total,
and retrying the same exact generation reuses the negative entry. The fixed
reference and derived-record-ID charge is 357 bytes per record before semantic
payload. Exact-cap admits and cap-plus-one refuses. Raising this bound would
multiply every retained index; requiring every writer-valid generation to be
readable instead needs a future frozen aggregate projection-identity writer
policy and rebuild.
Exact semantic projection revalidates canonical operations, declaration
lineages, source coordinates within the 4 MiB direct-source envelope, direct-
result heuristic confidence, nonempty code roles, unit states/reasons, and
result-versus-abstention kind/predicate pairing. One record may carry at most 25,000
canonically ordered unit candidates; each candidate has at most 64 ordered
values per attribution category and each value is at most 4 KiB. Counted index
identity includes deterministic charges for candidate structs and retained
string headers as well as payload bytes. Endpoint lookup keys retain only
string headers into that already charged operation payload, rather than a
second copy of each operation.

The shared publication registry may independently cold-admit at most two
repositories concurrently before that scan. Each admission streams one
at-most-32-MiB manifest and its at-most-512-MiB complete canonical generation;
these are I/O/work ceilings, not claims that all bytes are resident in Go heap.
A first authorized read after restart can therefore perform one bounded cold
publication validation and one bounded index-construction pass, while another
repository may be undergoing its own cold validation.

Filtering retains integer positions, not another copy of records. At most
eight live request bindings share at most 200,000 positions and survive for up
to five minutes after their first page. Every non-empty first page retains one
so both continuations and citations can use compact references. Each live
binding pins its reverse index. Before crossing either capacity, admission
preflights and retires enough of the oldest idle bindings; their cursors and
citations then return conflict and must be relisted. Pressure made solely of
active or retired-in-flight bindings receives a retryable service-unavailable
response. An expired/retired binding that is still in use remains fully counted
and keeps its index pinned until the active request releases it. Expiry of a decoded live-process binding makes continuation conflict;
a ninth cold index similarly prefers an inactive unbound victim, then an
inactive index whose complete pin set is idle; it pressure-retires that set
before eviction. Active and retired-in-flight pins are never reclaimed.
a process restart rotates the HMAC secret, so an old token is invalid input and
the client starts again from a new first page. Each HMAC cursor binds its normalized query
and page size, authorization projection, generation digest, manifest digest,
pair-set digest, monotonic publication revision, store-owned publication
incarnation, and next offset. The claim-plus-fresh-nonce incarnation cannot
repeat across same-name repository delete/recreate even if revision and second-precision
publication time repeat, so a real transition—including `A → B → A`—cannot
resume the old cursor. Exact index and deterministic-failure cache keys carry
the same incarnation.

A warm continuation reopens the pair-free scalar binding, reacquires a lease,
and reads and validates only its at-most-100 referenced canonical records;
each record is capped at 1 MiB and no read scans or hashes the remainder of its
leaf. Reopen and final current fences still perform complete-publication
identity checks, so one warm page may make roughly three `O(P)` stat sweeps
over the at-most-16,384 leaf references without rereading or hashing their
content. It never rematerializes the reverse index: if that index was evicted, the
page fails defensively with conflict, while a live unexpired binding normally
prevents that eviction. Leases deliberately do not survive between requests,
so pressure that evicts the same publication from the separate shared registry
may cause its existing bounded cold manifest/leaf validation before a later
page can reopen. Thus warm admitted paging has no intrinsic repeated full hash,
while restart or cache pressure can reintroduce one bounded cold-admission pass.
Every request releases its lease after the final authorization and authority
checks; a retired generation's bytes remain only until the final active request
releases them. A maximum 100-row page may retain close to 100 MiB of canonical
record/response data before encoding; this finite page bound is separate from
the eight-request service-work gate and may outlive that gate during transport
serialization.

Each row carries `repository-overlay` provenance: repository, indexed commit,
canonical path, Git object ID, SHA-256 blob digest, byte and line range, exact
generation and publication identity, and an opaque signed citation. A citation
token contains only its repository authorization key, random process-local
binding ID, bounded index position, and exact record ID; maximum-shaped path,
policy, extractor, and visibility fields remain in the capped binding rather
than being duplicated into the token. The signed repository is authorized
before the binding cache is touched. Tokens share the process-local HMAC secret and 16 KiB envelope
with cursors and survive with their up-to-five-minute binding; after expiry,
idle pressure retirement, or process restart, list the row again rather than
retaining the old token.
HTTP
`GET /api/contract_callers/citation?citation=...` and MCP
`read_operation_caller_citation` share one citation reader. It reauthorizes,
reopens and fences the same complete generation/revision, rereads only the
named canonical caller record, and rechecks its pair, operation, lineage,
source coordinates, object ID, and digest. It then runs bounded immutable Git
resolution (three small `rev-parse`/`cat-file` metadata children) and one
`cat-file blob` child, reads the complete cited blob under the existing 4 MiB
direct-source limit to verify SHA-256, and returns only the cited byte range.
At most two citation Git/blob phases run concurrently, bounding active child
and blob-read work; excess citations receive immediate retryable service-
unavailable. The phase gate also ends before response serialization.
It does not enumerate a tree or directory and the opaque citation grants no
unrelated path, whole-file, focused-search, or local-evidence access.

The exact reader exposes direct-syntax results and retained abstentions for one
complete repository-overlay generation. It does not prove runtime use,
completeness, extraction accuracy, migration completion, decommission safety,
or a retention bound. Caller comparison uses the same exact engine under
the additional two-sided fences below.

#### Authorized exact caller comparison

T30.6k registers caller comparison only beside the exact Caller Map service;
it reuses that service's publication reader, leases, reverse indexes, HMAC
secret, binding registry, service gates, and exact-range citation reader. It
does not start a second reader or cache and does not reconstruct a comparison
from legacy evidence rows, coverage, or attribution digests.

Every first page and continuation authenticates and authorizes both the old
and replacement repositories before either repository's caller pointer,
publication directory, or cache key is accessed. Unknown, hidden, and deleting
repositories all return the same `404`. For a current pair, the service
acquires both request-scoped complete-publication leases. After the page is
built, the store checks both bounded summaries in one transaction, the reader
checks both final publication descriptors together, and both authorizations run as the last
result fence. A permission or publication transition on either endpoint
therefore fails the entire read rather than exposing rows from the other
endpoint.

Both endpoint generation panels use `current`, `missing`, `failed`, and
`stale`. Only two current generations may be compared. If either side is
unavailable, each side repeats its applicable bounded scalar authority and
admission selection before the response becomes one whole-page typed gap with
no rows,
classifications, cursor, or numeric total. An operational store or filesystem
failure remains a request error. In particular, the service never converts an
unavailable old side into `new_only_evidence`, an unavailable replacement into
`old_only_evidence`, or either gap into a zero-caller claim.

For a current pair, the first page uses both exact reverse indexes and inspects
at most 50,000 protocol/operation-bucket positions across them, charged before
declaration-lineage and optional filters. It retains one compact two-
index binding of integer positions and bounded comparison metadata beneath the
same process-wide limit of eight live bindings, 200,000 aggregate retained
positions, and an up-to-five-minute lifetime. It neither copies complete
caller records into a second cache nor adds an unbounded comparison registry.
Idle pressure retirement, expiry, or restart requires a new first page; active
and retired-in-flight bindings remain fully counted. One request may hold at
most two parsed complete publications and 32,768 pair references total. A cold
first page can stream each missing reverse index once under the existing
one-index-build and 128-MiB counted-identity limits; it performs no corpus
tree walk, mirror lock, or source Git read.

The HMAC cursor binds the complete normalized comparison query and page size,
both authorization projections, both generation/manifest/pair-set digests,
both caller-publication revisions and non-repeating incarnations, the retained
comparison binding, and next offset. Either side can transition independently;
permission loss, binding expiry, pressure retirement, restart, or any
generation/revision/incarnation change conflicts and requires a restart from
the first page. The `A → B → A` fence applies independently to both sides.

A page defaults to 50 and admits at most 100 classified rows. Each side of one
row exposes its exact occurrence count and at most four source citations with
an explicit truncation bit, while the entire page hydrates at most 100 exact
canonical records. A resolved unit's potentially large attribution appears
once on the comparison row and is not duplicated in its citation samples. A
warm continuation never rematerializes either reverse
index: it reacquires both leases, rereads only those selected records, and
performs both publications' bounded identity/final-authority sweeps. It adds no
caller-content hash, store mutation, mirror lock, source Git read, or child
process. Restart or shared-registry eviction can still cause the separately
bounded cold publication validation. Shared binding/index bookkeeping locks
are not held while publications stream, records hydrate, final store and
authorization fences run, citations read Git, or transports encode responses.

Comparison citations are ordinary compact `caller-map-citation-v1` tokens.
Open them only through `GET /api/contract_callers/citation` or MCP
`read_operation_caller_citation`; those routes reauthorize the cited side,
reopen the exact generation, verify the immutable commit, object ID, complete
blob digest, record, and range, and return only the cited bytes. Comparison
does not grant tree, directory, unrelated-path, whole-file, focused-search, or
local-evidence access.

Startup creates no comparison binding, reverse scan, caller-content hash, Git
read, mirror lock, or child work. The shared eight-active-read and two-citation-
phase gates remain in force, and their slots end before transport encoding.
Static comparison rows and the literal old-only/both/new-only/unresolved
classifications establish no runtime use, completeness, extraction accuracy,
migration completion, decommission safety, production validation, or
bounded historical-retention claim.

If import begins and then fails, the partial target is retained and every
later restore refuses it; quarantine or remove it under the witnessed
recovery procedure rather than retrying over it.

The subsequent normal `serve` start revalidates restored focused publications
against committed unit/revision state. It keeps exact valid focused bytes,
clears and force-requeues any claim whose focused publication was invalid or
omitted, rebuilds excluded whole-repository shards, rebuilds the cleared
candidate publications before extraction, reconciles resolver-catalog crash
markers, queues any required catalog replacement, and starts its worker when a
shipped caller adapter is enabled. It also reconciles complete caller
publication markers and valid pointerless restored bytes for indexed,
non-deleting repositories, reclaims only complete-manifest-authorized residue
for ineligible repositories, repairs receipt-less markers without guessing
leaf identities, force-queues any required complete-generation replacement,
and starts the caller worker; boot
sync re-clones missing mirrors.
Restored API keys and sessions remain
live — rotate them if the backup's custody was ever in doubt.

The stop-first cold path remains available:

1. Stop phebs and wait for exit, so SurrealKV is quiescent — a plain
   filesystem copy of a live `db/` is not consistent. Confirm the database
   child process has exited before copying.
2. Copy the config file, `$DATA/db`, and `$DATA/.surreal-child-pass` to
   restricted storage as one matching set; this is credential-bearing state.
   The password file is the root credential for exactly that `db/` copy —
   never mix a `db/` copy with another directory's password file.
3. Preserve restrictive permissions on the copied state: the password file
   must be mode 0600.
4. Restart.

For a cold restore, place the copied `db/` and its matching
`.surreal-child-pass` into a fresh `$DATA`, restore the password file as mode
0600, point phebs at the same config, and start; the same automatic backfill
applies.

The password file is not optional. A restore without it, or with another
database's file, fails authentication before phebs opens its store. No root
credential is created or rotated, no persisted credential is replaced, and
no phebs schema or application write runs before successful sign-in. Starting
the engine can still update its storage housekeeping files; this is not a
byte-for-byte read-only inspection. If the
original directory is gone and its password file was not preserved, that
database cannot be opened again — do not delete the file and do not generate
a replacement password expecting it to work. Recover from the online backup
instead, or re-enroll into a fresh data directory. An empty `db/` directory
is the one exception: with no initialized database inside, the next start
treats it as a fresh database and persists a new root credential for it.
A nonempty directory without a password file is ambiguous, even if its only
entry is unrelated to SurrealDB. Ordinary startup probes with authentication
enabled, no root-initialization credentials, and no automatic namespace or
database defaults. This legacy probe ignores inherited `SURREAL_*` settings
(including import files and authentication overrides). It persists the
historical root password only after an actual successful sign-in to a legacy
root/root database. A rootless or unknown-password database refuses startup
without minting an inaccessible root or guessing a replacement password.
Selected-owner execution refuses this legacy migration before the database
child starts; perform any verified legacy migration in ordinary mode first.

The online logical path is different and stays separate: `phebs restore`
imports the exported SurrealQL into a fresh target database that receives its
own new root credential, so it does not need — and the online backup does not
contain — the source's `.surreal-child-pass`.

### Security boundary

Session-expiry cleanup runs at startup and on the existing hourly cadence.
When its read-only probe finds no expired session, it performs no deletion.
Otherwise the existing expiry predicate is checked by the deletion itself;
session validity continues to reject expired credentials independently of
cleanup timing.

- Use HTTPS outside loopback and keep `auth.cookie_secure: true`. When a
reverse proxy terminates TLS, restrict direct access to phebs and configure
every trusted proxy-hop CIDR in `auth.trusted_proxies` so clients receive
separate login buckets. Phebs ignores forwarded-IP headers unless the direct
peer is trusted.
- Health, version, OpenAPI/docs, and auth status/enrollment/login/OIDC routes are
public. `/metrics`, search, repository content, code navigation, history,
and MCP require a session or API key. Reindexing additionally requires an
administrator principal.
- Browser sessions are ambient credentials, so unsafe requests require CSRF.
Bearer clients must not put tokens in URLs, logs, or browser-local storage,
and bearer credentials cannot access the API-key management endpoints.
- With `auth.oidc.accept_bearer_tokens: true`, a provider-issued access token
authenticates at `/api/mcp` only: JOSE `typ` `at+jwt` (or `application/at+jwt`,
case-insensitive), signature, issuer, expiry and one of the explicitly
configured `bearer_audiences` — which may not list the `client_id` — must
all verify, and the `iss`+`sub` must already belong to an enabled account
created by a browser OIDC login. ID tokens from the same issuer, tokens
without a `typ`, tokens for other audiences, and unknown subjects are 401; the path never provisions
accounts and never falls back to a session or an API key. The same token
authenticates nothing on any other route.
- Named bearer keys are read-only. Their `capabilities` metadata remains an
empty compatibility array, and issuance rejects nonempty selections. Use one
key per client where independent revocation is needed, and revoke immediately
on suspected leakage. Browser-session mutations retain their existing CSRF,
authorization, and ownership checks.
- `/api/webhook` does not accept user auth; it verifies the configured HMAC
over the exact request bytes and is absent when no secret is configured.
- OIDC authorizes every verified identity admitted by the configured provider.
Apply membership/domain policy at that provider; phebs does not add a second
allowlist.



### Permission-aware search

Adding a `permissions:` block turns on per-user visibility (T10.3). While a
connection syncs, each **private** repo's collaborator list is mirrored from
the code host (GitHub collaborators with `affiliation=all`; GitLab
`members/all` at Reporter or above; Gitea collaborators plus the owner —
org-team grants are not expanded) into local `repo_permission` edges keyed
`<host>:<login>`. Public repos are visible to every authenticated user and
never cost an ACL call. A failed listing keeps the previous grants rather
than locking users out; the next successful sync corrects them.

```yaml
permissions:
  users:
    bmeddeb@asu.edu: ["github.com:bmeddeb", "gitea.example.com:ben"]
  always_visible: ["local/*"]
```

`users` maps a phebs account (by email) to its code-host identities — the
explicit, operator-controlled link. `always_visible` globs cover repos with
no ACL source (`type: git`, local watches), which are otherwise visible only
to administrators. Administrators always see everything.

Enforcement compiles the user's allowed set **into the search query itself**
(the pre-pass RepoSet — never post-filtered), and the same predicate gates
file/tree/source reads, history, code navigation, repo listings, and every
MCP tool. A repo the caller cannot see behaves exactly like one that does
not exist. Enable the block, then re-sync (or wait for the resync cadence)
so edges exist before relying on them. MCP sessions run stateless so each
request is evaluated as its own authenticated caller.

Once a sync commits a revocation, the next permission check uses the new
grants, including for existing sessions and API keys. If the local grant
lookup fails, only public repositories and `always_visible` matches remain
visible to non-administrators. Check the server log for `resolve permitted
repos` if private results unexpectedly disappear.

### Audit log

Every mutating action is appended to an audit trail in the local database
(T10.1): local and OIDC logins (including failed local attempts), first-run
setup, logout, API-key creation and revocation, and each mutating API
operation (recorded by operation ID, e.g. `post-api-reindex` with the repo as
target). Events carry the actor (user, or API key for bearer calls), the
resolved client IP (trusted-proxy aware on the auth surface), and the
response status. Recording is synchronous but non-fatal: a failed write is
logged and never fails the request. Read the trail at `#/audit` or
`GET /api/audit` (administrators only). `audit.retention` (default 90 days)
prunes old events at boot and twice a day; `"0"` disables pruning. Webhook
deliveries are not audited — they are machine traffic with no principal, and
their effects are visible as jobs.

The UI requests 50 events at a time, newest first. Events with identical
timestamps appear in descending ID order. Retention removes events at or
before the cutoff. **Load more** advances by the raw received
page length even when new arrivals shift a previously seen event into a later
page. Overlaps are deduplicated; offset pagination can still skip rows deleted
by retention during browsing. Reopen the page for a fresh first page.
**Retry audit page** repeats the failed offset. Confirmed earlier rows remain
visible if the next page fails. The wide **Audit events** region is a named
keyboard stop; arrow keys scroll its columns. Malformed/oversized pages and
repeated IDs within a page refuse with an alert rather than partial new rows.

### Analytics — zero telemetry

Every completed search (UI, API, SSE, and MCP alike — they share one search
path) records a local `usage_event`: who searched, how long it took, and the
first 20 distinct repositories in result delivery order. Streaming searches
use arrival order. Phebs omits query text and sends no usage telemetry.
Only administrators can read the `#/analytics` dashboard and
`GET /api/analytics`. Both aggregate events on demand by UTC day.
Retention removes events at or before the cutoff.
`analytics.retention` (default 365 days, `"0"` forever) bounds growth.
If the dashboard request fails, it shows an alert rather than zero or empty
usage. One synthetic leading `Error:` prefix is removed, displayed detail is
capped at 512 UTF-16 code units, and unbroken metadata wraps within the
viewport. This display bound is not sensitive-data redaction and adds no
automatic retry. **Retry analytics** repeats only the 30-day aggregate read.
The latest-day tile names its returned date in UTC, so an old snapshot cannot
claim a count for the viewer's current local day. Missing daily slices show
**Unavailable** and **No daily counts returned.**; measured zero buckets retain
their zero tick. Malformed, negative, unsafe-integer or oversized summaries
refuse with an alert before rendering totals. Both admin pages abort abandoned
reads and discard their late results/errors on access loss or navigation; this
is a presentation fence, with administrator authorization still enforced by
the server. They do not poll or automatically refresh an open snapshot. Audit
errors use the same 512-code-unit display bound; it is not redaction.

### Job system

Sync, fetch, index, candidate-manifest, extraction, and resolver-catalog work
runs through queues in SurrealDB,
drained by one poller per kind that wakes every `poll_interval` (±50 %
jitter). Job states:
`pending → claimed → running → done | failed | canceled`.

An empty or future-only queue is checked by a read-only selection and causes
no claim write or lease-token allocation. A due candidate is then conditionally
claimed by its exact record ID; another worker winning that race causes fresh
selection. Eligibility is sampled at selection, as before. This preserves the
poll cadence and lease fences; a successful claim adds one SDK roundtrip
compared with the earlier combined selection/write request.

Each target has at most one pending slot. An event arriving while work is
running creates or upgrades one pending successor, so pushes and forced
reindexes are not lost. Claims carry random lease tokens; every heartbeat,
retry, completion, shutdown release, and stale reaper transition is fenced by
that lease and the observed heartbeat. Connection membership snapshots are
replaced transactionally, so a failed refresh preserves the last complete set.

- **Retries:** failed executions requeue with per-class backoff, up to 3
attempts, then land in `failed` with the error recorded (visible in
`/api/repo-status` and the UI).
- **Backoff by failure class:** generic `30s × 2ⁿ`; auth failures `10m × 2ⁿ`
(a bad token won't heal in seconds); OOM-killed index children `5m × 2ⁿ`;
corrupt shards retry after `1s` (rebuild usually fixes them); extraction
failures `2m × 2ⁿ` (usually deterministic parse issues). Capped at 1 h.
- **Crash recovery:** running jobs heartbeat; a reaper requeues jobs whose
worker died (stale heartbeat), or fails them once attempts are exhausted.
Kill phebs mid-index and the job recovers on next boot.

#### Verbose index diagnostics

Indexing is intentionally quiet by default. To expose parent phase transitions
and the OOM-isolated builder's stdout/stderr, enable the startup-bound switch
and restart phebs:

```yaml
indexing:
  verbose: true
```

Each forwarded child line is prefixed with the repository. Parent messages
cover repository-census start/summary, child start, successful completion with
duration and total shard bytes, state commit, and already-current skips. Child lines longer than 64 KiB are
split into bounded continued records and invalid UTF-8 is replaced before
logging. Independent of this switch, a failed child carries only its newest
1 MiB of output into failure classification and the job error; successful
child output is discarded. Verbose mode does not change the indexed corpus,
timeouts, retries, process isolation, or shard publication. Disable it again
after diagnosis when indexing a noisy large repository.

#### Pipeline diagnostics

Candidate planning, extraction, resolver work, and caller-leaf turns use
separate bounded diagnostics from the zoekt child. Enable only the components
needed for a diagnosis and restart phebs:

```yaml
diagnostics:
  jobs: true
  candidates: true
  extraction: true
  extractor_details: true
```

`jobs` emits source-free JSON transitions for every durable queue with job
identity, kind, target, attempt, eligibility-relative queue wait, handler
duration, generic outcome, and the exact next retry gate when applicable.
`candidates` logs the successful index handoff and one operation receipt per
candidate job. The receipt distinguishes warm no-op, cold reuse, marker
recovery, repair, rebuild, and not-ready decisions; separates mirror wait,
tree walk, spooling/external sort, filesystem publication, control
fingerprint, database transition, and marker cleanup; and reports only
aggregate plane records/members/canonical bytes, declared source bytes,
typed-input posture, and logical peak spool bytes. A warm no-op deliberately
sets `manifest_summary_present=false` rather than reopening control or member
bytes merely for logging.

`extraction` emits pointer and strict-open preflight (including the observed
settled-domain prefix and an explicit flag saying whether that count is
complete), the ordered durable
scheduler posture, exact deferral triggers, durable outcome transitions, and
the existing capped operation receipt. Domain receipts include corpus and
candidate files, open attempts/files/bytes, facts, unresolved rows, staged
rows, phase timings, and the frozen limits that governed the turn. Enabling
`extractor_details` adds at most 32 fixed nonnegative counters per domain;
current gRPC/Thrift/Kafka packs report generated-input/pass/call/import/topic
and abstention aggregates suitable for diagnosing a published-empty result.

Every receipt is advisory and JSON-bounded. Reporting failure cannot change a
job, retry, evidence publication, or candidate publication. Source paths,
source samples, blob content, handler error text, credentials, and child
stdout/stderr are excluded. Candidate spool peak accounting is maintained
inline as files grow and retire; it performs no directory scan. Disable the
switches after diagnosis to remove their formatting and counter overhead.
Extraction phase, scheduler, completion, and outcome lines use the synchronous
process logger while the repository mirror lock is held, so a slow log
destination can extend that diagnostic turn. Keep the destination draining
and enable these switches only for a bounded investigation.

The authorized extraction-progress HTTP/MCP response includes the selected
execution schedule's `generation` when a schedule is available. It comes from
the existing fenced schedule read. A retry can increase `materialized` beyond
the partition count, so subtracting those values cannot measure parser reuse.
Use the current generation's unique settled executor reports and their
`reused` flags. A final checkpoint reuse can follow an earlier execution in the
same epoch. Attempt and handle totals retain that earlier work. Missing reports
leave reuse unavailable.

The prospective PHEBS-60 combined-run result uses schema
`phebs60-combined-scale-v2`. Its convergence window starts before server launch
and includes startup through final readiness. `startup_health_seconds` records
the health boundary. The timing section records first-observed search,
evidence-settled and catalog-ready milestones separately. A one-match search
for root `go.mod` must return the expected immutable commit before search is
ready. Evidence settlement
can include the explicitly admitted missing-SCIP field-reference refusals,
which remain separately counted. Readiness uses the existing five-second
product loop and includes request latency. Selected source/observation and
extraction-generation controls are checked before accepting evidence timing.

Job and scheduler handler intervals are clipped to the epoch window and
unioned. `observed_busy_seconds` measures time covered by those handlers,
including their internal I/O and lock waits. `observed_wait_seconds` covers
logged deferral/retry gaps during which no observed handler runs. The remaining
`unattributed_seconds` stays explicit. Stage rows retain overlapping intervals,
so their durations and the extraction source/executor/result/assembly handle
totals must be read independently. Ordinary log timestamps have one-second
resolution. These figures describe diagnostic wall intervals.

Analysis streams at most 128 MiB, accepts at most 100,000 recognized reports
and caps each log line at 64 KiB. Truncated or malformed reports, missing
partition coverage and generation/authority mismatches refuse attribution.
The harness checks bounded publication controls after joining the server.
Historical v1 results keep their original bytes and interpretation. A v2 run
requires a runtime exposing the selected progress generation. The bounded
fixtures establish reporting behavior and parser-work reduction. An absolute
freshness target remains undecided following Ben's answer.

#### Closed pipeline refusals

Derived-pipeline failures that reach the source-partition, observation,
candidate, or extraction boundaries now expose the source-free
`phebs-pipeline-refusal-v1` shape. The rendered and durable form contains only
`schema`, `stage`, `generation_kind`, `classification`, `dimension`,
`observed`, and `limit`. Repository names, paths, object IDs, digests, child
output, and raw errors are not part of this projection.

The closed stage/generation pairs are:

| Stage | Generation kind |
| --- | --- |
| `source_partition_planning` | `source_partition` |
| `observation_publication` | `observation` |
| `candidate_strict_open` | `candidate` |
| `domain_inventory` | `extraction_domain` |
| `extractor_execution` | `extraction_domain` |
| `evidence_staging` | `extraction_domain` |
| `final_publication` | `extraction_domain` |

A `limit` refusal names the owning dimension and records the exact nonnegative
`observed` and `limit` scalars with `observed > limit`. An `invalid` or
`unknown` refusal uses `dimension: unknown` with both scalars zero; phebs does
not infer a measurement it did not obtain. An `unsupported_input` refusal is a
released extractor recipe declining input outside its admitted producer or
generator (PHEBS-38). It occurs only at `extractor_execution` with both scalars
zero, and its dimension names the admission check: `scip_producer` (the index
is not scip-go 0.2.7 UTF-8 output) or `generator_provenance` (a generated
file's header is not an admitted generator). It never names the file or what
was found; rerun with `PHEBS_PARTITION_FAILURE_DIAGNOSTICS=1` on a new head for
the full chain. Crossed stage/generation or
stage/dimension authority is invalid and is resealed as a closed `unknown`
failure rather than rendered with private context.

The original in-process error remains available to `errors.Is`/`errors.As`,
but durable queue text is selected structurally from the closed refusal even
when another error wraps it. Extraction outcome receipts carry the same
optional projection. When it is absent, the retained v1 outcome bytes remain
unchanged. This classification changes neither retry policy nor a previously
settled generation.

Limit scalars reuse counters already required by the owning boundary. On a
successful request, sync tick, startup/restart, retry/no-op, or publication
transition, this mechanism adds no read, hash, store operation, child process,
or formatting work; only a failure allocates and encodes the small projection.
The observation-progress response keeps its existing JSON `schema` field; the
Go-only field rename merely prevents Huma from producing a duplicate-`Schema`
warning during OpenAPI generation.

#### Analysis-unit state and rebuilds

At startup, phebs always emits one source-free analysis-unit posture receipt
per configured entry, or one whole-repository receipt when none is configured.
It contains the unit name and stable digest, primary/supporting path **counts**,
the exact search and typed-index postures, enabled extractor domains, and a
configuration recommendation. Selected path strings are intentionally not
logged. The configuration guide owns the
[strict schema and limits](./CONFIGURATION.md#analysis-units).

The committed projection is available on authenticated
`GET /api/repo-status` as `analysis_unit`. It contains:

- `schema`, `name`, and the canonical `digest`;
- sorted `primary_paths` and `supporting_paths`, with entry counts; and
- `search_index_posture` and `typed_index_posture`.

The general `GET /api/repos` shape remains unchanged and never exposes the
internal committed field. Repository visibility continues to authorize both
the status row and its path metadata; an analysis unit grants no additional
repository access.

Startup compares desired configuration with the unit state atomically stored
beside the indexed HEAD and complete revision list. A name/path change or
removal queues one index job even when commits are unchanged. An already
indexed repository uses a forced replacement so the child cannot take its
incremental short-circuit. The prior complete state remains authoritative
until the replacement child succeeds and the new revision/unit state commits
in one database update. A failed or canceled job therefore leaves the previous
state available while the child builds. Publication then creates a stable
marker that removes the repository from search, replaces the old shards from a
synced private stage, renames the complete manifest last, commits the matching
database state, and removes the marker. A child failure occurs before this
swap and leaves the prior publication available. An interrupted publication
or failed state commit fails closed and is cleared/requeued rather than
serving mismatched bytes.

Private `.phebs-build-*` and `.phebs-restore-*` workspaces, plus temporary
publication markers, carry a process token. Runtime reconciliation preserves
work owned by the current process and removes only residue owned by a prior
process after a crash. The startup `artifact reconciliation` summary includes
the reclaimed count as `lifecycle=N`; these paths are derived and are never
backup content.

Legacy rows reopen with no unit state and are not rewritten or rebuilt when
`analysis_units` is absent. Configured repositories use the focused child and
report `search_index_posture: focused`; unconfigured repositories retain the
whole-repository child. A repository-root `index.scip` remains
`repository-root-unbound`.

Every focused shard carries the exact ordered revision set, unit digest,
builder policy, and generation digest. Member sidecars bind ordinal/count plus
content and decoded-metadata digests; one stable manifest declares the exact
set. Search and reconciliation reject a publication marker, missing/extra
member, mixed/stale digest, sidecar disagreement, branch/commit mismatch, or
undeclared repository-owned shard. Search validation is repository-local and
cached only while committed state and every already-bound
manifest/member/sidecar identity agree. Warm queries inspect only those known
repository-local files; undeclared added files cannot enter the static reader
and remain cold-admission/reconciliation errors. Each query opens only that
exact validated member set in a static no-watcher composite, so a
shared-directory watcher delay cannot serve a retired same-commit scope and a
transient shard belonging to another repository cannot remove this one from
the query. One 10-second wall budget covers query compilation, starter-owned
cold validation/materialization, execution, and result-time identity checks.
At most two cache-owned fills run at once. The query that starts a fill and
same-generation concurrent queries share that fill within their own budgets.
Saturated cold work queues behind the two slots. Deadline expiry fails the
query rather than returning a knowingly partial RepoSet. A timed-out fill may
continue for up to 10 minutes. A later query reuses its completed exact
binding, and shutdown cancels and joins those loaders. Stable negative
validation entries retry with exponential backoff from 250 ms to 30 s; an
artifact-fingerprint change retries immediately. JSON fan-out uses at most
eight workers and incrementally retains only its global top K. Progressive SSE
batches retain arrival-order delivery under one shared display ceiling. A
whole repository that commits focused posture while a query is running is
rejected at the result gate with an explicit generation-change error; the
query cannot succeed with fewer files or retired whole content. Deleted,
unindexed, or whole-posture cache entries close after their active query
leases release.
`phebs_focused_index_opened_blobs` and
`phebs_focused_index_opened_blob_bytes` measure successful Git reads at the
trusted scope-checking boundary; any attempted out-of-unit read fails the
child and is never published. Focused builder policy v2 passes selected
zoekt-admissible text through 64 MiB with the same explicit size ceiling and
preflights the pinned content classifier. A larger blob, binary content,
nonempty content shorter than one trigram, or text above 20,000 distinct
trigrams refuses the complete replacement rather than disappearing silently
from content search. The child does not preload the corpus: the pinned builder
retains one 64 MiB current-shard batch, with at most one admitted-document
overshoot, and flushes synchronously. It refuses a result or manifest before
it would exceed the 1 MiB control-file reader envelope.

#### Whole-repository publication handoff

Unconfigured repositories retain whole-repository indexing, but their
searchability now uses the same explicit filesystem/store handoff as focused
indexes. Before publication, phebs renames every builder shard into a
`phebs-whole-<repository-sha256>_v<format>.<ordinal>.zoekt` namespace and writes
one canonical manifest containing the exact ordered revision set and each
member's ordinal/count, byte length, content digest, and decoded-metadata
digest. Shards are synced first; the manifest is renamed last while the stable
repository publication marker remains present. The matching indexed row
commits before the marker is removed. The manifest digest is a byte-publication
receipt, not semantic identity: a builder timestamp can change it across
equivalent rebuilds.

New whole-repository publications also carry two side-by-side v2-derived
receipts. `phebs-source-<repository-sha256>.manifest.json` binds the exact
ordered indexed revision set and immutable JSONL census members. Equal
path/mode/type/object/size identities across revisions have one physical-owner
record with multiple revision ordinals; validation rejects two owners for one
path in one revision. Symlinks and gitlinks are recorded as explicit
boundaries, and the zoekt child is invoked with submodule recursion disabled.
`phebs-search-<repository-sha256>.manifest.json` binds that source digest to
the direct topology and the complete existing whole-shard root and member
identities. All code can still read an older v1 whole publication only when
this v2 search root is absent. A service search requires the complete v2 root;
if a v2 root is present but invalid, phebs reports the scope unavailable and
never falls back to or relabels legacy results.

The source census is bounded to eight indexed revisions, 10,000,000 physical
owners, 80,000,000 revision placements, 4,096 records and 64 MiB per member,
16,384 members, 4 GiB of encoded members, 4,096-byte paths, and 8 MiB control
files. It starts at most eight `git ls-tree` children and retains one current
record per child plus the at-most-eight owners for the current path; it does
not load the repository inventory or blob bytes into memory. Publication
strictly rereads each staged census member once before binding its root. The whole zoekt
command explicitly fixes a 2-MiB file limit, 100-MiB shard-corpus split, 20,000
trigrams per document, and nonrecursive gitlinks. A configured or discovered
`zoekt-git-index` is refused unless its Go build metadata names the expected
main package and exact zoekt module version/checksum linked by this source
line.

Source members and root move first under the ordinary publication marker,
then shard members and the whole root, and the search root moves last. The
repository indexed row still commits before marker removal. Repository cleanup
owns the hashed source/search names and removes them with shards after a failed
state commit or deletion. Complete v2 generations are derived but included
byte-for-byte in the existing search-index backup archive. Invalid or
incomplete generations are omitted with explicit backup counts; their precious
catalog and service state still restore, and the service remains unavailable
until a later whole index rebuilds the derived generation. An already-current
index retry validates only the bounded control roots and returns before Git,
source-member or shard hashing, rewriting, or activation work.

T34.2 adds the side-by-side service-query compiler contract but does not
register it with the live reader. A prepared scope accepts one authorized
repository-local service in `current` or explicit `stale` state, verifies its
current catalog/state fences and exact active catalog against the T34.1 direct
search root, then places repository, exact branch, and all distinct authorized
path prefixes inside the zoekt query before ranking. Unowned paths never enter
a service scope. Unavailable, conflict, removed, mismatched-source, and
multi-repository scopes refuse. The compiler caps expressions at 16 KiB and
inherits 128 distinct paths/64 KiB of path bytes, producing at most 128 path
atoms and 132,608 conservative quote-expanded predicate bytes. Reusing one
opaque prepared scope for another expression or indexed selector does not
reopen a catalog, source member, or shard. The internal service reader now
strict-opens that prepared scope against an exact immutable whole-reader lease
and repeats its repository, state, catalog, source/search control, and lease
fences after the query. Concurrent index, catalog, restore, rollback, or
deletion transitions discard the response. Startup and completed whole-index
reconciliation fully validate a generation before atomically activating
accepted services; proposal, conflict, and removed services remain independent.
Activation records the exact search-generation digest, so even a same-source
shard replacement must pass validation and advance the service-state fence.
Reader replacement retires the prior generation only after its last active
lease releases. T34.4 owns public HTTP/MCP/UI registration and the shared All
code/service product surface.

Searcher startup records manifest/member identities before the synchronous
shared-directory open, captures the loaded repository inventory once, and
rechecks store/filesystem identity afterward. It does not hash the whole fleet
at startup. The first query for an unchanged startup generation lazily performs
one complete content/metadata validation. A repository published or changed
after process start never trusts the asynchronous watcher: queries bind a
static reader to exactly the manifest members for the rest of that process.
That cold exact bind deliberately reads every member twice: once for strict
publication validation, then again from the descriptor-stable mmap before it
can serve. This closes mixed-member, replacement-race, and watcher-delay false
negatives without a sleep; budget the bounded two-pass cold cost for a newly
published large repository.

During a normal whole-repository update, All code searches can keep
using the previous verified HEAD while the server loads its replacement.
This works when HEAD moves forward or back and when a configuration
reload or browser save changes the branch or tag list. Loading starts
after publication even if nobody searches. Users can keep searching
the updated repository and other repositories they can access.

The Repos page can show the new indexed commit before ordinary search
switches to it. Check each result's `ref` and the scope receipt for the
commit actually searched. Until the switch, a term introduced by the
update can be absent and a removed term can still match. A query already
using the previous reader can finish on that commit. Permissions still
apply. A removed selector stops working when the indexed revision set
changes. A new selector needs its own current reader.

This handoff requires a valid immutable generation. Opening it cold
can add indexing time. Initial indexing, focused indexes, forced
repairs and server restarts retain their own readiness checks. After
a restart the server validates the committed generation. It never
recovers a temporary reader from an earlier process. If validation
fails, the server stops using the temporary reader and follows the
usual failure and repair path.

If the request deadline expires while the required cache-owned validation or
exact-reader fill is still active, `/api/search` returns status 409 with the
fixed detail `search generation is warming; retry`. The validation continues
under its independent ten-minute ceiling. The same retry response applies
when a visible repository is publishing without a usable handoff
or its bound generation changes during a query. The MCP `search_code` tool returns
the same detail as a tool error with no structured results. Discard partial
stream results on this error and retry the entire query within the original
time budget. Investigate a persistent
mismatch between indexed revisions and the published root. Cancellation,
completed validation failures, corruption and ordinary query or backend
deadlines do not trigger this retry response.
Task completion and the cache-owned deadline are resolved before the request
deadline, so a deadline race cannot relabel a terminal validator result as
warming or a successful same-generation fill as an unexplained 500.
Service search propagates the warming state without scheduling index repair.
At most two whole-repository fills run concurrently, and stable validation
failures retry with fingerprint-keyed exponential backoff from 250 ms to 30 s.
Member identity change retries immediately.

Warm query compilation checks the complete known file identity without
rehashing shard contents. JSON performs one final batched store/loaded-inventory
barrier before returning. SSE validates only repositories represented by
surviving file matches against their committed row, publication marker, and
manifest identity before emitting that event, then performs one complete final
barrier for no-match and out-of-band member changes. A stale, marker-covered,
mixed, missing, or invalid generation is an explicit search error, never a
successful empty result. The failed binding is retired so a repaired
publication can bind exactly on the next attempt.

The safety tradeoff is bounded overlap: a repository republished during this
process can have its exact static mapping open alongside the shared directory
reader's mapping. There is at most one cache-owned current exact generation per
repository, so steady state is roughly twice the current whole-shard mappings
and file descriptors. A rapid sequence of publications can transiently add
retired exact generations still held by active queries; those leases are
limited by the 10-second query budget and close on release. Shutdown cancels
and joins fills. Warm queries perform file-identity checks, not full-shard
SHA-256.

Missing pre-receipt publications are a one-time derived-state upgrade:
reconciliation clears their committed index claim and queues a forced
replacement. A prior-process marker is removed only when full receipt
validation proves that the store already committed those bytes. Reconciliation
also checks each declared member's decoded repository/revision metadata and
metadata digest locally; unreadable or mismatched metadata clears and
force-requeues only that repository. Search-time same-size content corruption
or another strict-binding failure requests a deduplicated forced index
replacement. The managed repository-hash basename—not decoded metadata—is the
sole ownership authority for current shards; metadata ownership applies only
to legacy noncanonical names. Cleanup can therefore remove an unreadable or
mixed-metadata target shard without selecting another repository's managed
path.
If a query reports `whole-repository generation changed` or cannot bind the
committed publication, inspect the forced `index_job`, let it complete, and
retry. Do not clear the repository row or rename shards manually. Whole shards
and receipts remain derived and excluded from backup.

#### Candidate planning and extraction admission

Every successful index now schedules `candidate_manifest_job` before
`extraction_job`. Under the repository work lock, the planner re-reads the
authoritative indexed HEAD and committed analysis-unit state, then consumes
one NUL-delimited `git ls-tree` stream. It records complete regular-file,
gitlink, and symlink counts/digests and versioned per-domain repository/unit
counts/digests, but writes rows only for candidates selected by the current
enumeration policies. A noncandidate path therefore changes corpus coverage
and manifest identity without consuming a retained row or becoming readable
to an extractor. Before that census, the planner rejects an external Git
object alternate and proves that the requested object is a commit. Every tree
leaf must have an explicitly supported Git mode; gitlinks remain census-only
repository boundaries even when their paths resemble an extractor candidate.
Each regular-file, gitlink, and symlink census dimension is capped at
10,000,000 entries on both build and open, so the planner cannot publish a
pointer that production extraction is structurally unable to admit.
The configured unit, focused-index descendant walk, planner, and extraction
reader also share the same 4,096-byte canonical repository-path validator, so
a focused publication cannot hand the planner an in-unit path it cannot
represent.

Repository rows are packed into canonical NDJSON members. For a focused
publication, candidate manifest v4 commits one explicitly
addressed projection for every local domain. Each projection contains exactly
that domain's in-unit repository records in canonical repository order; an
empty projection is represented by an explicit empty member list. Projection
members are named by the canonical policy ordinal and are limited in aggregate
to 16,384 artifacts and 4 GiB of canonical content. Caller rows are assigned by
`SHA-256("phebs-caller-path-v1\0" || UTF8(repository-relative-path))`.
Every ordinary repository, local-projection, and caller record also carries a
strictly path-derived `source_lane`: exact lowercase `_test.go` suffix is
`go_test`, even below generated, mock, fixture, or `testdata` paths; all other
ordinary candidates are `base`. Strict admission recomputes the lane and
rejects a missing or forged value before the record enters cross-plane
validation. Lane is a pure function of canonical path, so equal paths
necessarily agree and the external-merge projection does not carry a
redundant lane field.
Planning starts at two hash-prefix bits and recursively splits an over-limit
bucket by the next bit. Every member or nonempty leaf is limited to 4,096
records and 64 MiB of declared blob bytes; a larger singleton or a bucket that
cannot split at 256 bits fails the job. Blob OID and declared size contribute
to manifest identity but never move an unchanged path. The stable manifest
names every generation-digest-prefixed member, binds its exact content digest,
and commits the repository, HEAD, unit, policy, generation, corpus, domain,
and partition identities. Admission recomputes cross-plane identities with a
bounded external merge rather than retaining the path set in memory. Its
package-owned validation scratch is context-cancellable, removed before exact
publication membership is checked, and cleaned after a crash at startup.

The 4,096-record value remains the repository, caller, typed-input, and default
local maximum. A focused-local policy may commit a smaller bound as part of its
policy and generation identity; strict replay then enforces the same packing.
The provisional scale correction uses 2,048 only for `proto-contract` and
`thrift-contract`. Historical identities omit the optional field and retain
their exact 4,096-record packing.

The retained
[T30.4 prospective measurement](../../spike/t304/README.md) streamed 200,008
regular files into five repository rows and six caller rows. It produced three
two-bit caller leaves (`00:1`, `10:3`, `11:2`). The T30.6e policy refresh
retains the manifest-v4 focused-local projections; each run staged 12 files
totaling 24,967 bytes. Twice the final caller content bounds planner spool and
split scratch at 4,386 bytes; external-validation scratch is bounded at 3,514
bytes. Adding the larger phase bound to the final stage gives 29,353 bytes of
conservative peak candidate disk. The refresh runs took 3.61 s and 3.55 s,
peaked at 61,554,688 and 61,456,384 bytes RSS, and
reproduced byte-identical
output. The
frozen local planner gates are at most 10 s wall time, 256 MiB peak RSS, and 16
MiB peak candidate disk including publication plus the higher planner or
validation scratch phase; exceeding one refuses the prospective measurement
rather than relaxing the production partition contract. The 16 MiB value is
the neutral fixture's prospective disk gate, not the production schema's
independent 16,384-artifact/4 GiB focused-projection ceiling.

Publication stages and syncs the new bytes in `$DATA/candidates`, creates the
stable repository `.publishing` marker, replaces prior members, and renames
`phebs-candidate-<sha256(repository)>.manifest.json` last. One guarded
database transaction advances the matching pointer and ensures one pending
extraction successor; only then is the marker removed. A retry reuses the
identical generation and repairs missing fan-out. A second result for the same
HEAD, unit, and policy is an integrity error, not an alternate publication.
Filesystem bytes are reusable only when the exact valid database pointer names
their opened state or when the stable marker proves an interrupted
filesystem-before-database transition. Unmarked bytes with no valid pointer
are re-censused and replaced even if their manifest is internally consistent;
an orphan or forged generation cannot bootstrap its own authority.
On a candidate-v4 upgrade, startup compares each indexed, non-deleting
repository's pointer with the current complete policy digest before candidate
runners begin. A v3 pointer is cleared and its deduplicated pending candidate
job is upgraded to `force`; failure to clear or enqueue aborts startup. An
unindexed repository has no candidate work to reconcile, and a deleting
repository remains owned by its deletion flow; either repository self-heals
through that next transition rather than this startup pass. The replacement
re-censuses the same authoritative HEAD/unit and normal publication cleanup
removes the retired v3 members. Do not preserve a v3 pointer by renaming its
artifacts or disabling the backfill.
This reconciliation adds one indexed candidate-pointer point read per live
indexed repository after the existing repository list; it reads or hashes no
candidate artifact.

At steady state, the exact persisted pointer, an absent marker, and its present
regular manifest control file can prove that no publication bytes need to be
consumed. The candidate job uses that identity-only path to repair the guarded
extraction fan-out without rehashing or externally sorting every member. The
extraction job resolves the pointer's manifest, policy, and control identity
before taking the repository mirror lock and returns when every enabled domain
has a settled exact-generation outcome. A forced or stale domain takes the
lock, reloads current state, then strictly opens the manifest and members once
before any run begins. Marker recovery keeps the marker installed throughout
strict validation and removes it only after the matching database transition;
a second crash therefore remains fail-closed. A missing or malformed pointer
and post-restore reconstruction always take the strict validation/rebuild
path. This shortcut grants no artifact access: actual candidate replay still
revalidates the bound regular descriptor, record limits, exact digest, and
marker absence.

When extraction must strictly open a focused candidate publication, it scans
the repository members exactly once while reconstructing the expected local
projection envelopes, then independently validates each declared projection.
If `B_repository` is the canonical repository-member content, `C_caller` is
the unchanged caller-leaf content, and `P_d` is one local domain's projection,
strict-open I/O is `B_repository + C_caller + ΣP`; subsequent stale
local-domain replay reads only `P_d`. Adding local domains therefore does not
multiply repository-wide reads. Repository and caller planes retain their
existing views, and target-bound caller overlay remains owned by T30.6.

After a cold retry, the candidate worker also keeps a process-local control
fingerprint over the persisted manifest digest and each manifest/member inode,
mode, size, and modification time. Warm retries compare only those identities.
Observed drift forces one strict publication open and rebuilds on failure, so
ordinary unmarked runtime damage re-enters the repair loop without restoring
per-tick member hashing. This fingerprint is not cryptographic validation:
preexisting content damage that preserves every observed metadata field is
still refused when strict extraction consumption checks the member digest.
The persisted pointer also carries a nonzero control revision. An exact
ordinary retry preserves it. A typed descriptor/integrity refusal records a
terminal control outcome and force-enqueues candidate repair in the same
transaction; a successful strict repair advances the control revision even
when rebuilt bytes produce the same semantic manifest digest, clears only the
matching old control outcome, and ensures exactly one extraction successor.
The repair lookup matches repository, commit, unit, manifest, policy, and
revision, so an outcome from a retired scope cannot trigger repair of the
current pointer.

Before creating an extraction attempt, the worker refuses a publication
marker, stale database pointer, HEAD/unit/policy disagreement, malformed or
noncanonical JSON/NDJSON, partial/extra/duplicate member, digest mismatch,
overlapping or unordered caller leaf, or special filesystem entry. Local
contract, field, topic, consumer, attribution, and implementation
domains consume only records whose manifest membership is inside the committed
unit. Caller-plane domains remain visibly `repository-overlay` input. Their
independently complete T30.6 caller generations may cite outside-unit callers,
but those rows do not become focused Search or local implementation evidence.

The candidate manifest carries a designated typed-input envelope separately
from ordinary source rows. For a focused repository, `typed_index.kind: scip`
binds the exact configured supporting path, blob identity, size, consuming
domains, commit, unit, and candidate generation. Readers cite that real path:
they never invent `index.scip`, fall back to a root artifact, or admit a SCIP
document outside the unit. A focused unit with no designation reports a typed
input gap. Whole-repository repositories retain the legacy root lookup.

For a committed non-empty unit, local evidence consumes only candidate records
whose source lane is `base`; `go_test` records are rejected before an ordinary
blob open. Focused SCIP field readers still stream and globally safety-account
the complete typed artifact once, but discard exact `_test.go` documents and
all of their definitions, anchors/ranges, occurrences, and joins before
ordinary source reads or fact emission. Empty-unit whole-repository extraction
ignores the lane and retains shipped behavior. Search is independent: every
test file admitted by the focused unit remains searchable.

##### Extraction operation receipts

Every repository extraction job emits one JSON log entry prefixed
`extraction operation:` with schema `phebs-extraction-operation-v1`. Treat it
as a bounded operational diagnostic, not durable evidence. The job envelope
names the canonical repository, indexed HEAD, committed unit digest,
candidate-manifest and candidate-policy digests, and queue attempt. It records
queue wait from the attempt's eligibility time (the later of creation or
`not_before`), repository-lock wait, pointer-only preflight, and strict
candidate-publication open once per job instead of copying those shared costs
into each domain.

Nested domain entries contain only durations for inventory, opened source,
extractor, staging, publication, abort, and cleanup; aggregate counts and
bytes already observed by those operations; the existing corpus/read/blob/
typed-input/fact limits; and one generic reason:
`already_current`, `not_ready`, `stale`, `no_candidates`,
`typed_input_absent`, `limit_refusal`, `published_empty`,
`published_nonempty`, `aggregate_budget`, `domain_budget`, `canceled`, or
`failed`. Scheduler fields additionally freeze the aggregate, mirror,
per-domain, abort, and outcome-persistence time bounds; maximum serial domains
and retained scheduling identity; aggregate/domain staged-row limits; and the
exact association-plus-assertion rows staged by that domain. They never contain a source
path, source content, path sample, or raw extractor diagnostic. Use the
ordinary domain log immediately preceding the receipt when a raw local
diagnostic is required for troubleshooting.

For focused local evidence, the counts also disclose ordinary source files
excluded by lane and their aggregate declared bytes. SCIP field domains add
excluded typed-document, definition, and occurrence counts. The same scalar
fields enter the bounded durable domain receipt and authoritative coverage;
they are accounting, not a second evidence lane.

Phase durations are not additive. `extractor_ms` is the inclusive wall time of
the extractor call, so it contains `opened_source_ms` and any `staging_ms`
incurred by reads and emitted fact chunks during that call. Use each duration
to locate where time was spent; do not sum sibling fields to reconstruct
`total_ms`.

The complete report is capped at 64 KiB inclusive. An over-cap report becomes
one deterministic identity-only envelope with `truncated: true` and
`domain_count`; it carries no nested domains. Encoding failure, log/sink
failure, or sink panic cannot change extraction, publication, abort, or retry
disposition. Timings are never a freshness, cursor, proof, publication, or
evidence identity. Receipt collection observes existing transitions and
in-memory counters only: it performs no extra corpus pass, candidate/member
hash, publication open, or blob read.

Prometheus exposes `phebs_extraction_operations_total` and
`phebs_extraction_operation_duration_seconds` without labels.
The duration histogram's exponential finite buckets span 100 ms through about
27.3 minutes, covering the 15-minute extraction budget.
`phebs_extraction_operation_domains_total` has only the frozen generic
`reason` label. Repository, extractor, commit, unit, manifest, and policy are
deliberately absent from metric labels; use the bounded log receipt for those
identities.

##### Durable extraction outcomes and retry

The operation log above is not retry authority. The database stores one
latest-only outcome per repository/domain for the exact current generation.
The frozen dispositions are `published`, `unavailable_prerequisite`,
`terminal_generation_refusal`, and `retryable_failure`. Their
`phebs-extraction-domain-outcome-v1` receipt is separate from the job log,
source-free, capped at 8 KiB, and limited to work known before the store
transition: domain phases, bounded counts/bytes/limits, disposition, and
generic reason.

The exact generation binds repository, indexed HEAD, committed unit digest,
candidate manifest/policy/control revision, extractor generation, inventory
policy, typed-input identity and presence, and dependent scope inputs.
`published` commits in the same transaction that publishes and supersedes
evidence. Other outcomes never retire an older publication, but that older
publication remains readable only while the existing exact freshness fences
still match. A current settled generation short-circuits after restart.
Ordinary or forced work does not rerun the same unavailable or terminal
generation; force may deliberately rerun a published generation. Retryable or
missing outcomes run again.

For a focused unit, an applicable but absent designated SCIP input records
`unavailable_prerequisite` before an extraction run is staged. The same
generation remains settled until the typed-input identity or another
generation input changes. Whole-repository missing-SCIP extraction retains its
legacy empty-publication behavior.

If extraction keeps retrying, inspect the ordinary classified error rather
than parsing either receipt: temporary store, lease, cancellation, and
untyped extractor failures are retryable. Stable typed limit and candidate
descriptor/integrity refusals are terminal for their exact generation.
Transient candidate-manifest filesystem failures are job-level retryable
errors: they do not overwrite each domain's settled ledger. A recorded
terminal refusal fails the queue job immediately rather than consuming the
ordinary retry allowance or being reported as a successful job.
Changing commit, unit, candidate publication, extractor/inventory policy,
typed input, dependency identity, or control revision makes the old row
ineligible automatically; do not delete outcome rows by hand. Candidate
control damage should converge through the forced strict repair described
above. Repository deletion and committed scope cleanup remove its bounded
latest rows.

At steady state, extraction adds one indexed latest-row lookup per configured
domain. A settled no-op performs no corpus walk, candidate/member hash,
publication open, blob read, or evidence write. Outcome storage is bounded to
one row per repository/domain and one receipt of at most 8 KiB.

##### Aggregate domain scheduling

The extraction budget begins only after the repository mirror is locked.
Every job has one absolute 15-minute post-lock deadline and releases the mirror
by one absolute 14-minute-50-second deadline. Domains remain serial and each
receives at most five minutes, clipped to the time left in those enclosing
bounds. A retry or later domain never receives a replacement aggregate
deadline. The scheduler reserves five seconds for detached abort, five seconds
for a durable outcome before mirror expiry, and ten seconds after mirror
release for durable deferral outcomes. Work needs at least one second of
remaining domain-work time to start.

One job admits at most 16 configured domains, retains at most 64 KiB of
scheduling identity, stages at most 100,000 association-plus-assertion rows in
aggregate, and permits at most 25,000 such rows in one domain. These are fixed
production ceilings, not configuration knobs. The effective domain row cap is
also clipped to the aggregate allowance left when it starts. At the aggregate
maximum, the same fact chunks carry at most 50,000 content-keyed atom upsert
inputs. Do not raise the existing
corpus, path, blob, read, fact, or scheduler limits to mask a deterministic
refusal.

After strict admission, the worker resolves every configured domain's exact
outcome. A current settled generation is skipped. Never-attempted generations
run first in registry order; current retryable generations then run by oldest
persisted attempt and registry order. Consequently, a slow retryable domain
cannot start twice while a configured peer remains untried. A successor job
runs only remaining retryables after its peers settle. Work that cannot start
records `retryable_failure` with reason `aggregate_budget` after the mirror is
released; if it previously started, the outcome preserves that run identity
and therefore its ordering age. A started domain that exhausts its own time or
staged-row allowance records `domain_budget`. Prior published evidence and
terminal or unavailable peer outcomes are not erased.

When a bounded job durably settles a domain or creates a new attempt identity
and defers a never-attempted peer, the queue releases that job for immediate
continuation without consuming its failure-attempt allowance. This continues
only until every configured current generation has an attempt identity. A
zero-progress execution, a retry before run creation, subsequent retryable
failures, and deterministic scheduler-admission refusals such as an oversized
retained identity use the ordinary retry cap.

Candidate inventory remains the pre-run admission gate: malformed manifest
membership creates no staged run. After admission, the run attempt marker
precedes extractor execution. A failed run is aborted with a detached bounded
context; its rows remain invisible, and an interrupted abort leaves them to
the existing stale-run sweeper.

##### Completed T30.6 operating sequence

The accepted large-monorepo review now has its bounded operational, outcome,
scheduler, source-lane, resolver, caller-leaf, publication, exact-consumer,
and retention/status seams through T30.6r. An admitted `*_test.go` file remains
searchable and participates in candidate planning when an enabled domain
policy enumerates it, while direct
caller execution excludes its `go_test` lane. The public Caller Map reads
only the exact complete repository-overlay authority; caller comparison uses
that exact authority in one jointly fenced two-endpoint read.
Operators should not raise the global file, path-byte, read-byte, fact, or
single-run deadline limits to work around that refusal. Configure the smallest
truthful analysis unit and, when required, its exact typed input; preserve the
failure diagnostic and wait for the target-bound caller generation.

T30.6a supplies the bounded job report described above, T30.6b makes exact
terminal and retryable outcomes durable, and T30.6c schedules them beneath
independent per-domain and aggregate job/lock bounds. T30.6d advances
candidate identity with `source_lane: base|go_test`; T30.6e now consumes
`base` only for focused local evidence while safety-accounting the complete
typed SCIP artifact before removing exact test documents' definitions,
anchors, occurrences, and joins. Coverage and bounded receipts expose the
excluded counts and declared bytes. Empty-unit repositories retain shipped
whole-repository extraction behavior, and focused search remains unchanged.
T30.6f supplies the catalog lifecycle, T30.6g supplies the ordered bounded
gRPC/Thrift materialization, T30.6h supplies the independently durable direct
caller-leaf artifacts, and T30.6i supplies the atomic complete publication and
recovery lifecycle described above. T30.6j supplies the authorized exact Caller
Map reader, revision-bound cursor, and exact-range citation path described
above. T30.6k supplies the exact two-sided comparison described above.
T30.6l's Workbench composition is retired under T46.1. T30.6m explicitly
selects unbounded historical-publication
retention without changing cleanup. T30.6n bounds job-history reads and
repairs startup migration without deleting history. T30.6o now supplies the
authorization-first retention-status shell, fixed registry, budgets, and
unconditional capacity warning. T40.7 added `evidence_chunk` and T40.10 added
`extraction_domain_root` beneath the evidence-publication owner. T46.1 removes
the Investigation product tables, run-job history, and artifact-pin namespace;
the current core collector reports 21 components, and T30.6r's seven derived
filesystem/store components bring the declared surface to 28.

##### Scope-aware result diagnostics

T30.7 makes the existing authority visible next to product results. Search,
Contracts, Topics, Caller Map, and Impact identify the active
unit by name and disclose its exact primary and supporting paths. A focused
repository has two deliberately different planes:

- `focused` Search and `focused-local` declaration, topic, field, and
  implementation evidence read only the selected unit;
- `repository-overlay` Caller Map rows read the independently complete caller
  generation and may therefore cite a caller outside the focused shard.

Search may reuse the current `/api/repo-status` analysis unit only when the
result set names one revision equal to that status row's
`indexed_commit_hash`. Explicit historical or mixed revisions, a missing
result/indexed revision, and index/status transition skew produce a typed
scope gap; the UI never relabels those results with the current unit digest or
paths.

Do not interpret an outside-unit caller as a Search leak or a widening of
local evidence. The panel labels the plane before its rows. Exact paths are
configuration identities, not source content; the UI mounts at most 24
repository summaries and only one expanded path set at a time. MCP
`list_repos` returns the same committed `analysis_unit` projection as
`/api/repo-status`, while the MCP proof and Caller Map tools reuse the same
coverage/page schemas as HTTP.

Coverage certificates now use `coverage-certificate-v3`. Each domain row may
include the latest durable disposition and either a validated full bounded
receipt or `receipt_state: schema_only`. The latter is the writer's deliberate
8-KiB fallback and means counts/timings are unavailable; it is not a zero-work
receipt. A full receipt exposes generic reason, scalar phase times, counts,
bytes, and limits only. Focused-local candidate scope also shows exact
base-source and excluded `go_test` counts plus typed-input posture. In a v3
certificate both lane fields are required, including explicit zeroes, exactly
for `focused-local` evidence over a `local` candidate plane; any other
posture/plane must omit both. Retained v1/v2 proof bundles keep their original
version-aware canonical shape. Whole-repository and repository-overlay
coverage omit those two lane counts because their retained coverage does not
separate admitted test records. A stale publication,
unavailable prerequisite, retryable failure, or terminal refusal remains
visibly distinct from an exact fresh publication.

The disposition, not the receipt reason, is authoritative for publication.
When extraction and staging finish but publication fails transiently, a
`retryable_failure` may retain `published_nonempty`, `published_empty`,
`no_candidates`, or `typed_input_absent` as the bounded description of work
already completed. A terminal refusal reached through a mid-run budget stop
joined with an abort failure keeps its `aggregate_budget` or `domain_budget`
reason. A receipt recorded from T30.6c until the excluded-source/SCIP
counters existed keeps its exact recorded bytes and is disclosed as
`legacy_exclusion_shape` instead of being re-encoded or rejected (the
one-commit T30.6b receipt shape, which also predates nine limits fields,
remains out of scope), and a
candidate-manifest census is valid up to the candidate corpus ceiling even
above the walked per-run corpus limit frozen in the receipt's own limits
block; candidate plus excluded records remain bounded by that walked limit.
Retained v1 proof bundles predate the candidate-scope object, while retained
v2 bundles keep their original canonical candidate-scope JSON, which omitted
the six v3 candidate/exclusion counters. When a new v3 certificate emits
`candidate_scope`, that object includes all six counters, including exact
zeroes. Direct-corpus coverage may omit the candidate-scope object entirely.

A current complete caller generation reports its validated record counts and
`N/N` succeeded partitions without another database query. Before publication,
the product may report a server-side scalar count over durable leaf outcomes.
When aggregate admission has fixed the denominator it reports `N/N`; before
that it reports `N/?`. It never serializes partial caller rows or turns an
unknown total into zero. The initial pointerless read and final result fence
each execute one indexed aggregate over at most 16,384 outcome rows and return
one scalar row; a progress or admission transition produces `409`. Exact unit
paths are not copied into signed authorities: tokens carry a fixed scope
digest and the final authorization read recomputes it.

`GET /api/caller-generation-progress?repository=...` exposes the same exact
generation control without selecting a contract endpoint. Use it for
operational convergence checks when a repository legitimately has no matching
operation declaration; the declaration-bound Caller Map continues to return
404 for that endpoint. The progress response is capped at 32 KiB and carries
only generation identity/state, aggregate scalars, bounded partition
progress/refusals, and digest/count analysis-scope authority; it never repeats
the focused unit's selected paths. It authorizes before publication I/O,
shares Caller Map's eight-read semaphore, and rechecks current or unavailable
publication state plus repository visibility, revision, and scope before
returning. Compared with the replaced missing-declaration probe, a poll keeps
the same bounded publication open and avoids declaration assertion/resolution
lookup, while deliberately adding the final `CallerReader.Current` check and
repository visibility, revision, and scope reauthorization that the early 404
never reached. It performs no write, queue operation, corpus or
Git read, child process, cache fill, or startup/sync work.

The relationship worker admits one current Kafka topic-posting member with at
most 65,536 postings and charges at most 160 MiB while retaining Kafka
postings. The historical 50,000-posting policy remains a valid exact read
policy; the root's embedded policy and authority digest must agree, so the
larger current policy does not rewrite or relabel older generations. The
current component envelopes total 992 MiB within the unchanged one-GiB
relationship worker class: 128 MiB resolver, 192 MiB RPC, 160 MiB Kafka, and
512 MiB final relationship projection. A resident-limit overrun in the
resolver, RPC, or Kafka component build is durably classified under its owning
stage (`relationship_resolver_namespaces`, `relationship_rpc_postings`, or
`relationship_kafka_projection`) with `relationship` / `resident_bytes`
scalars; another deterministic component bound remains a closed unknown
refusal at the same stage. All are terminal schedule results and do not
consume the remaining five-attempt allowance. New partitioned relationship
schedule bindings include
one digest over the resolver, RPC, Kafka, and final relationship policies plus
their three resident fences. A repeated reconcile for the same authority and
same build policy retains a closed terminal schedule only under a v3 binding,
whose target embeds the build-policy digest; older bindings keep the ordinary
recovery path so a raised bound can still rebuild them. Changing any bound or
frozen builder policy changes the v3 target and creates the ordinary recovery
schedule. Historical v2 bindings remain valid, an active pre-upgrade v2
schedule is allowed to finish rather than being superseded mid-flight, and a
v3 binding recorded under a prior build policy stays readable — recovery flows
through the target mismatch instead of invalidating in-flight work.
The terminal no-op performs two current-schedule reads, one binding-file read,
and one final source-free failure-row read only when a publication-triggered reconcile
revisits that exact failed target; it adds no periodic scan or member read.
A noncurrent relationship-plan transition and each v3 binding validation hash
one bounded in-memory object containing four frozen policies and three resident
scalars. A current-root no-op returns before that hash. The operation performs
no source, member, shard, or store scan and retains no cache.

When the ceremony sees no current relationship root, it consults only the
current `service-relationship` schedule through a read-only connection to the
already supervised local store. No schedule or an active schedule remains
pending. A settled failed schedule becomes an immediate typed terminal result.
A settled successful schedule triggers one immediate confirming root open: a
now-readable root is the harmless publish/settle read race and stays pending
for the next full inspection, while a still-missing root is terminal rather
than polling to the ceremony deadline. The recorded refusal's own
observed/limit scalars substantiate a bound classification even when the
compiled-in fence has since changed. The projection excludes repository identity, stage,
timestamps, worker/lease state, and raw error text; a closed final refusal is
the only failure detail. Each missing-root poll opens and closes one local
connection, reads one current schedule, and confirms the runtime. Every settled
schedule adds one current-schedule recheck; a failed settled schedule also
reads one bounded final failure. A present relationship root performs none of
this schedule work.

The complete publication repeats every candidate leaf once per enabled caller
domain. Product record counts therefore census each immutable leaf ordinal
once, verify that the repeated leaf envelope and candidate/excluded-`go_test`
counts agree across domains, and reject an inconsistent publication instead
of multiplying its counts. Comparison uses the same census. This remains one
in-memory pass over at most 16,384 already-loaded pair rows and retains at most
one bounded census entry per leaf; it adds no database query.

Queue attempts, claimants, leases, mirror-lock timing, and per-job scheduling
remain operational log/metrics diagnostics. They are intentionally absent
from these result panels. Use the extraction-operation log and ordinary
classified worker error when a product state needs queue-level diagnosis.
In steady state the certificate adds one indexed latest-outcome lookup per
visible repository/domain each time it is built; consumers that already
perform a final certificate rebuild repeat that lookup. If publication or a
split failure transition lands between the run, outcome, and attempt reads,
the builder retries an identity mismatch at most twice more and otherwise
returns one real pre/post-transition state rather than a mixed receipt. Search
reuses its existing status request. No T30.7 result path adds a corpus/shard scan, Git/blob read,
content hash, mirror/owner lock, child process, startup scan, sync-tick work,
write, or retained cache.

This sequence does not authorize a physical Go-test search overlay, optional
test evidence, test-to-source association, build-system discovery, SCIP
generation, pack-specific recognizer expansion, or per-file parser degradation.
Neither the private evaluation report nor any identifier, path, measurement,
or code copied from it is committed or used as merge-bar evidence. Production
T30.6a receipts contain the canonical repository identity already required by
store state but retain no source path, source content, path sample, or raw
extractor diagnostic. Later T30.6 merge-bar fixtures and new measurements
remain neutral and generated.

#### Focused evidence publication and recovery

Every extraction attempt, run, and current-publication pointer is keyed by the
exact `(repository, indexed HEAD commit, unit digest, domain)` tuple. The unit
digest is empty only for whole-repository posture. Publication rechecks both
the repository's indexed commit and committed unit digest in the same guarded
transaction that makes the run visible. A same-HEAD unit edit, stale candidate
job, failed replacement, or rollback therefore cannot publish into or read
another scope. Re-running the identical tuple replaces only that tuple; other
commit/unit publications remain available for exact rollback and retained
proof references.

Exact older commit/unit/domain publications remain `published`, so the current
evidence sweep does not collect them. T30.6m deliberately retains that
historical posture without a count, age, or byte eviction policy. Database use
can therefore grow with historical focused publications and exact-scope
attempts. Do not delete those rows by hand: pinned proof may reference them,
shared atoms may serve another run, and physical database allocation is not
the sum of logical evidence rows.

#### Historical-publication retention

The selected historical-publication policy is **unbounded**. It is an explicit
compatibility and proof-preservation choice, not a claim that growth is
harmless, and T30.6m changes no cleanup behavior. No neutral measurement
establishes a safe destructive rollback depth, and keeping a fixed number of
generations would not establish a physical byte bound across variable-size
evidence, durable pins, shared atoms, caller leases, and the separate
database/filesystem owners.

That decision also preserves the modeled candidate and caller publication
residue without adding cleanup, but it must not be read as approving every
other append-only or unreclaimed table. Durable terminal job history remains
an incidental operational/history owner; immutable proof bundles have a
separate configured lifecycle that defaults disabled. The former Investigation
domain was included in T30.6m's inventory and retired under T46.1. Historical
inventory decisions do not weaken the publication policy.

Use these terms when diagnosing storage:

- a historical evidence scope is a published exact
  `(repository, commit, unit digest, domain)` scope that is not the complete
  live current scope;
- current means equality with all live repository, unit, policy, candidate,
  pointer, and publication fences, not newest time or `status=published`;
- a durable pin is any store-accepted `evidence_pin` retention owner—including
  proof and checkpoint state—and is restored with the database;
  proof pins are indefinite by default but have the separate configured
  lifecycle described below, while other pins follow their own owner lifecycle;
- an active lease is a process-local caller-publication file-lifetime guard,
  not a durable history pin;
- a backup is an external immutable snapshot and never a pin on the live
  installation.

The owner behavior is intentionally asymmetric:

| Owner | Live retention | Backup/restore behavior |
| --- | --- | --- |
| evidence publications | historical published and pinned-superseded runs remain; quarantined runs require administrator resolution; sweep-eligible and in-progress backlog remains until bounded maintenance drains it; the v1 status reports bounded aggregate physical-row totals for runs, associations, assertions, and distinct shared atoms without computing a lifecycle partition | restore retains the graph and every pin |
| extraction attempts | exact-scope attempts accumulate | restore retains attempts |
| extraction outcomes | latest-only per repository/domain; each logical diagnostic receipt is capped at 8 KiB | restore imports outcomes, then selectively clears candidate-control outcomes with candidate authority |
| evidence pins | pin rows and the superseded evidence they protect accumulate according to their owner lifecycle; proof pins are indefinite when `proof_bundles.retention` is omitted or `"0"` | restore retains every pin kind; only its owning lifecycle may release it |
| proof bundles | content-derived `proof_bundle` rows have no count or aggregate-byte ceiling; each canonical content value is capped at 64 MiB and each repository/run-id list at 10,000 entries; omission or `"0"` retention keeps the row and exact proof pins indefinitely, while a positive lifetime makes them sweep-eligible by age from latest materialization | database export and restore retain bundle rows and pins; configured maintenance resumes after startup |
| durable job history (7 tables) | `connection_sync_job`, `indexing_job`, `repo_fetch_job`, `extraction_job`, `candidate_manifest_job`, `resolver_catalog_job`, and `caller_leaf_job` retain terminal rows without a deletion path; pending-key coalescing bounds pending work only | database export and restore retain job history; repository removal does not delete terminal rows |
| candidate artifacts | authority is current-only, but failed partial generation files can accumulate without a root entry/byte cap until a later successful cleanup or repository removal | excluded and rebuilt |
| focused indexes | current and active-reader transition only | filesystem discovery may archive validated marker-free physical publications; restore re-fences authority, and whole indexes otherwise rebuild |
| resolver catalogs | current and bounded replacement transition plus package-owned stages/residue; top-level installation-root inventory refuses after its enforced 32,768-entry operational scan threshold, but that is not a storage ceiling; the 1,034 MiB clean-replacement figure is only a design model that excludes prior-process stages and undeclared residue | filesystem discovery may archive validated marker-free physical publications, then authority is cleared and re-fenced |
| caller rows | current generation-publication pointers plus generation admissions and pair outcomes are retained in the live database; admissions and outcomes accumulate across generations | exported pointers, admissions, and outcomes are deliberately cleared on restore before reconstruction |
| caller artifacts | current complete bytes and successful incomplete-generation residue accumulate; active leases delay current transition cleanup | validated unambiguous marker-free complete bytes may be archived, but historical coverage is not promised; incomplete residue is omitted and restore clears authority |

The retained job-growth receipt isolates the default resync rate without
inventing a failure horizon. With one healthy, continuously draining remote
connection and the default one-hour interval, 100 repositories produce
876,000 `indexing_job` rows per 365-day common year, plus 8,760
`connection_sync_job` rows. Pending coalescing may reduce that rate when work
does not drain; downstream candidate, extraction, resolver, and caller job rates
are intentionally not summed. No measurement
establishes a days-to-weeks degradation threshold.

The latest failed-replacement diagnostic is owner-specific. Evidence retains
the live exact-scope attempt and latest-only domain outcome without displacing
the prior publication. Caller terminal admissions/outcomes remain derived live
state; restore clears them and rebuilds current work rather than claiming they
are archived history. Restore imports and migrates precious evidence and pins
before normal server maintenance starts, then re-fences the derived candidate,
resolver, and caller planes. T30.6m adds no restore-time sweep.

T46.1 removes the former Investigation domain tables, its separate run-job
history table, and its artifact-pin namespace on upgrade. Retained historical
receipts still describe their earlier inventory; current status never reports
those retired components.

T30.6n bounds both job-history consumers without deleting or compacting a job
row. Internal history reads are record-ID-keyset pages: one call returns and
materializes at most 257 physical-ID-ordered rows and at most 100 rows matching
its optional status. Continuations use an exclusive record-range seek, not an
ID predicate that filters again from the first table key.
Because status filtering happens after the fixed physical scan, a sparse
filter can return an empty page with a continuation cursor. Keep following that
cursor; an empty page does not mean that no later matching diagnostic exists.
Each returned row contains only the declared diagnostic fields. Target, error,
and claimant are capped at 1,024, 2,048, and 256 Unicode characters and carry
independent truncation flags; the lease token is authority, not a diagnostic,
and is omitted. The durable row is not rewritten. This shape avoids adding
seven historical compound indexes during upgrade. Pagination is weakly
consistent with concurrent random-ID inserts: it never rescans behind its
physical cursor, so use it as a bounded diagnostic traversal rather than a
frozen snapshot.

`/api/repo-status` no longer reads `indexing_job` history. It scans current
repository and membership rows and dereferences at most one prospective job
record link per current repository. Supported indexing-job writer transactions
install that link atomically when they create a row; a job created through
those writers after this upgrade is exact,
and later claim, heartbeat, retry, and terminal transitions remain visible
through the same link. A repository whose latest job predates the projection,
was deleted and recreated under the same name, or otherwise has no current
link reports `last_index_job_state: "unavailable"`; neither the API nor the UI
calls that state “never indexed,” counts it as idle, or enables its per-row
reindex action. Its next supported indexing-job writer transaction establishes
exact state for the current repository incarnation. No retrospective terminal-
history backfill runs, and no table event replays projection work while retained
job rows are restored.

The first supported upgraded store open reads only `pending`, `claimed`, and
`running` rows through each of the seven status indexes, with a 131,072-active-
row installation safety/refusal bound per table. That number is not a claimed
queue-cardinality ceiling or retention bound. It preserves oldest-pending
coalescing and active lease recovery, verifies the already-shipped pending-key
indexes, then records one versioned completion marker. An interrupted repair
safely resumes because every transition is status-fenced; later opens read
only that marker. A nonempty table missing its required pending-key index, or
an unsupported store above the safety bound, refuses instead of silently
scanning or indexing lifetime terminal history. Database export and restore
retain terminal rows and exact diagnostics; the ordinary raw database backup
also retains the job projection and completion fence without one projection
event per restored indexing-job row. Stale-job reaping reads
only `claimed` and `running` rows through the status index, performs no server-
side sort, and returns or mutates at most 256 stale rows per poll; later polls
drain further batches. Its index scan is `O(current active jobs)`, not
`O(terminal history)`, while Go allocation and mutation count stay fixed. This
establishes no job-retention bound and adds no TTL, deletion, or retention
configuration.

`GET /api/retention-status` remains administrator-only and authorization-first:
denial completes before component store, filesystem, or cache inventory work.
Every response, including denial and internal error, carries
`X-Phebs-Warning-Code: unbounded_historical_publication_retention`; successful
bodies repeat the warning and identify `phebs-retention-status-v1`.

The current registry has eleven owner groups and 28 components: 21 core
SurrealDB tables or pin namespaces and seven derived store/filesystem
components. T46.1 retired the Investigation owner, its 24 product tables, the
separate `investigation_run_job` history component, and the Investigation
artifact-pin namespace. At most 4,096 component identities are reported, with
one private scan sentinel per component for a 4,124-scan aggregate. Registry
indices 0–7 receive 147 report slots and 148 scan slots; indices 8–27 receive
146 and 147. Core owns 3,074/3,095 report/scan slots; derived owns
1,022/1,029. These allocations are not transferable between owners. The
endpoint independently enforces a 64-KiB encoded response ceiling.

Each component reports `exact`, `lower_bound`, or `unavailable` independently.
A sentinel yields a truncated lower bound; unavailable is never zero. Counts
are weakly consistent diagnostics, not a cross-table snapshot. Byte kinds
`logical_encoded`, `canonical_content`, `canonical_receipt`, `apparent_file`,
and `physical_database` describe different accounting planes and must never
be summed. Per-component physical-database bytes remain unavailable. Only the
`proof_bundles` owner has non-null `retention_control`: a positive configured
lifetime deletes an expired bundle and exactly its proof-bundle evidence pins,
while default zero retains both. Every other owner reports null.

The core collector reports 21 bounded aggregate row counts. It uses four
cached writer/migration-marker point checks, one pin-index catalog check, and
at most 22 bounded record-ID range queries; the `other` pin namespace uses two
disjoint ranges around the proof prefix. The derived collector uses at most
nine further client calls, for a 36-call ceiling per authorized request. Each
one-statement result must have exactly one
SurrealDB envelope. A failed check or component query leaves the affected
scope unavailable, while successful siblings remain visible. At most one
`not_ready` or `query_error` event is emitted per failed core component. The
collector adds no inventory index, row bootstrap, backfill, sync-tick,
publication-transition, writer, or lifecycle work. An exact proof-bundle byte
metric may inspect at most 148 canonical values capped at 64 MiB each inside
SurrealDB (9.25 GiB conservative worst case), while only scalar byte lengths
cross the WebSocket/API boundary. No request takes an owner lock, writes
retained state, starts a child, scans the source corpus, or hashes content.

These are per-request ceilings. The surface adds no retention-specific cache
or concurrency gate, so concurrent authorized requests independently multiply
query, identity, and response-memory work; it supplies no additional
process-level bound.

T30.6r populates the final seven derived components: candidate store authority
and managed files, focused repository state and publication files, resolver
store authority and package-owned files, and managed caller artifacts. The
four authority selections accept at most 584 reported/588 scanned rows behind
one four-name catalog query, three existing readiness point checks, four
direct bounded row reads, and one batched caller current-authority fence—at
most nine store client calls in addition to core collection. The
fence remains one client round trip but performs at most 584 bounded
server-internal point reads—four for each of at most 146 caller authorities—
plus its marker check. The caller authority is bounded support for artifact
reconciliation, not a second component. Focused state bounds the raw
repository-ID prefix before applying the schemaless analysis-unit predicate;
if that prefix reaches its limit, qualifying rows are lower-bound and no
qualifying row is unavailable rather than exact zero.

Filesystem inventory is incremental and metadata-only. Candidate and focused
components admit stable package publication files; resolver additionally
admits regular files in package-owned stage directories; caller admits valid
repository directories and stable complete-manifest or leaf filenames. Bounded
parsing of store-authorized manifests separately proves canonical receipt
coverage. Stable unmatched package residue contributes count and apparent bytes,
but unrecognized top-level controls, foreign entries, symlinks, special files,
and path-escaping entries do not become managed identities. Regular files in a
recognized package-owned resolver stage are the deliberate temporary-stage
exception. Resolver canonical-content and caller
canonical-receipt bytes require a matching bounded store-authorized manifest.
No candidate member, focused shard, resolver member, or caller leaf payload is
opened or hashed.

One authorized request reads directories in 256-name batches and observes at
most 32,768 candidate entries, 32,768 focused entries, 32,768 resolver entries,
and 65,536 caller entries—163,840 aggregate. It charges at most 4,096 stats,
reads at most 64 MiB of manifest metadata, queues at most 256 caller repository
directories, and uses at most five simultaneous
structural descriptors: at most three collector-retained handles plus up to two
Go/platform directory-iterator duplicates or rooted traversal internals.
The stat ceiling includes explicit descriptor-rooted `Lstat` checks,
conservative open-time `fstat` charges, and one conservative slot per name-batch
(`Readdirnames`) call for the Windows error-classification `File.Stat` fallback.
The 146-report/147-scan slots allocate the response envelope rather than promise
universal exactness. The 4,096-stat ceiling covers the regression-gated lean
maximum allocation; recognized residue, nested stages, or the independent
64-MiB metadata limit may still localize a lower-bound or unavailable metric.
Every returned raw name consumes the observation budget. Names are otherwise
names-only; only recognized names receive explicit descriptor-rooted `Lstat`
checks.
Foreign entries consume those physical budgets. Each file component still owns
only its 146-report/147-scan summary allocation. A private sentinel is a
truncated lower bound; a positive prefix stopped by the observation, stat, or
metadata budget is a non-truncated lower bound; zero observed before an
incomplete stop is unavailable. A missing managed subroot under a verified data
directory is exact zero. If the data root
is unreadable, symlinked, special, or otherwise invalid, all filesystem and
data-volume metrics remain unavailable while independent store summaries stay
visible. Check the service log for the localized cause; do not repair status by
hand-deleting artifacts. T30.6r emits at most nine localized diagnostics per
request; together with the core collector, the complete event ceiling is 30.

The 64-MiB metadata allowance is aggregate I/O, not a Go-heap meter. Parsing is
serial: one caller manifest may retain up to 32 MiB of raw bytes while
allocating its separately bounded decoded pair structure; resolver raw
metadata is capped at 1 MiB. Concurrent administrator requests multiply that
one-at-a-time raw-plus-decoded heap work.

The derived collector populates filesystem total/available capacity for the
verified data directory. The current 28-component allocation and 64-KiB
response ceiling are stated above; the additional core query for
`extraction_domain_root` inventories record identities only and adds no
lifecycle mutation.
Resolver/caller canonical byte metrics require the supported rooted nonblocking
regular-file opener. On a build without it, those canonical metrics remain
typed unavailable while physical component inventory continues.
Canonical manifest lookup follows host filesystem path semantics. On a
case-insensitive filesystem, a byte-case alias can validate canonical bytes
while exact-spelling physical inventory ignores that alias; the metric kinds
remain independent.
On a build whose operating system lacks the supported descriptor-bound
filesystem-capacity primitive, those two metrics remain explicitly unavailable
while component inventory continues.
It does not publish used bytes: operators may derive them only with appropriate
filesystem semantics, and must not combine them with logical, canonical,
apparent, or physical-database byte kinds. Every per-component
`physical_database` metric remains unavailable.

The unconditional static warning
`unbounded_historical_publication_retention` is logged before opening the
store, so a slow or failed store open/startup migration cannot hide it. Every
response from `/api/retention-status`, including authorization denial and
internal error, carries it in `X-Phebs-Warning-Code`; every successful body
also repeats it as `warning_code`, including for an empty installation.
Core and derived query, readiness, catalog, or filesystem failures
are localized as `unavailable`/`lower_bound` summaries rather than converted
to exact zero or used to hide successful sibling components. Audit, analytics,
authentication, and other installation state retain their separately
documented lifecycles; this
endpoint is not a claim to
inventory every database table. After ordinary authentication, a denied
request performs only the administrator check. An authorized production
request runs the two bounded collector planes, then validates and encodes one
fixed `O(28)` structure with a sub-64-KiB body. T46.1 adds one startup retirement-marker read. The first upgrade runs one
transaction with 28 mutation statements: 25 retired-table removals, one
Investigation artifact-pin range deletion, one two-cursor deletion, and one
marker upsert. Its deletion cost scales with legacy rows; repeated starts
skip that transaction. A separate API-key retirement reads one marker each startup. Its first
upgrade performs one at-most-one-row capability preflight; the empty path
writes only its marker, while a nonempty development store clears matching
key rows in one transaction. Retention inventory itself adds no startup scan, child,
backfill, sort, or index installation. Sync ticks,
retries, no-ops, and publication transitions add no work. The endpoint takes
no lock, starts no child, and adds no retained-owner deletion, configuration,
lifecycle mutation, corpus read, payload/member/shard/leaf content hash, or
mirror work. Canonical manifest-metadata validation may recompute its bounded
metadata digest.

Expanding or relocating `server.data_dir` is the only unconditional live-
capacity escape. Take a verified backup before supported repository removal;
removal reclaims derived files and makes non-quarantined unpinned evidence
sweepable, but pins and retention-quarantined evidence remain. Pin rows remain
until their owning lifecycle releases them. A positive
`proof_bundles.retention` is a supported, scoped way to expire proof-bundle
rows and their exact pins; it is not a historical-publication or cross-owner
capacity bound. Retention-quarantined evidence has no supported deletion
procedure in this release and requires a separately reviewed administrator
resolution. Never delete database rows, publication artifacts, manifests, or
pin records by hand. A future bounded posture requires a new ADR and owner-
separated implementation; there is no historical-publication retention
configuration key in this release.

Store upgrade preserves readable legacy whole-repository runs with an empty
unit digest and their original source commit. It does not copy the currently
configured unit onto historical evidence. Current focused consumers request
the complete tuple and never fall back to those rows. An older writer refuses
a store already claimed by this generation, while a newer unknown writer is
left untouched and unreadable rather than guessed compatible.

This release advances extractor and enumeration identities in the shared
policy digest. On first processing after upgrade, every indexed repository
therefore re-extracts every enabled domain once; settled pointer-only no-op
cost resumes after those replacement outcomes publish or settle.

Coverage records name the scope posture, unit digest, candidate-manifest
digest, candidate plane, exact selected candidate count/bytes/digest, and the
source paths actually read. Focused local coverage also reports excluded
ordinary source file/required counts and declared bytes; SCIP field coverage
adds excluded document/definition/occurrence counts. Coverage certificates additionally disclose the
unit name and canonical primary/supporting roots, typed-index posture and path,
and treat freshness as equality of both commit and unit digest. A failed or
staged replacement remains visible only as the latest attempt for that exact
tuple; it never displaces the prior complete publication. Treat an
`unpublished`, stale, typed-index-gap, or extraction-refusal state as a
coverage gap, never as evidence that no matching code exists.

The candidate-manifest receipt is part of current evidence visibility, not
only an extraction-time audit field. A typed designation change or a newly
accepted candidate manifest retires current-schema publications carrying a
different receipt even when commit and unit digest are unchanged. Reads
independently validate stored coverage bounds, source-path admission, gitlink
census, and that exact receipt; malformed or tampered coverage therefore fails
closed instead of satisfying the steady-state no-op or a consumer query.
Candidate-pointer create/replace/clear and evidence publication advance a
monotonic internal repository revision. Indexed commit and full canonical
analysis-state changes—including typed designation and search-index
posture—advance it too and retire current evidence when the exact tuple is
otherwise unchanged. Result-time consumers combine that revision with exact
publication receipts as their last authoritative read, so a clear-and-restore
or `A → B → A` rollback is detected even when the final visible tuple equals
the starting tuple.

Startup removes abandoned package-owned stages, audits orphan candidate bytes,
and reconciles every indexed repository into a candidate job; that job reuses
or replaces stale live publications before resuming the extraction handoff.
Orphan publication bytes follow the existing `sync.cleanup_orphans` deletion
gate. Repository deletion cancels candidate, extraction, and resolver-catalog
jobs and removes their database pointers and derived bytes. A malformed
derived database pointer is cleared
under the repository lock and rebuilt; database transport/query failures still
fail closed. A preexisting stable marker permits strict reuse of a complete
generation after a real publication crash; without that marker, clearing the
pointer forces a fresh Git census. If a crash marker or corrupt candidate
publication continues to refuse after automatic reconciliation, stop phebs,
retain logs, move `$DATA/candidates` aside for diagnosis, and restart: the
directory is derived and is rebuilt before extraction. The supported restore
path clears the imported database pointer automatically and discards only
candidate-control-failure outcomes before reconstruction. Ordinary durable
outcomes remain restored state but cannot become eligible until the exact
candidate generation exists again. Do not manually copy a pointer or
individual member into a new installation.

Committed focused state is deliberately fail-closed. A malformed or tampered
`indexed_analysis_unit` can therefore make repository listing, startup
reconciliation, search compilation, and repository status refuse together.
Recover by restoring a validated precious-state backup. If no usable backup
exists, keep phebs stopped and escalate to a witnessed database-row repair
that atomically clears only that repository's complete index claim
(`indexed_commit_hash`, `indexed_revisions`, `indexed_analysis_unit`, and
`indexed_at`). There is no supported online repair command; do not hand-edit
one digest or leave a partial claim. Restarting after the atomic repair queues
a forced focused replacement from configured scope.

### Experimental contract-intelligence extraction

This reader is **disabled by default**. T11.1 is closed by a human-accepted
capacity stop, while GATE2-V2 remains `NOT_ESTABLISHED`; T12.3 still lacks the
trusted protobuf module/root identity needed for canonical descriptor lineage.
To exercise the reviewed storage and extraction mechanics on a development
corpus only, opt in explicitly:

```yaml
experimental:
  provisional_proto_extraction: true
```

When enabled, every successful index schedules a bounded read of the
repository's committed `.proto` contracts at the latest indexed full commit.
Services, messages, RPCs, and numbered fields become `DECLARES_*` assertions
backed by content-keyed evidence atoms bound to the repository, commit, path,
digest, byte span, and line span. Type links are intentionally file-local and
recorded only when exactly one same-file declaration proves them; unresolved
names keep separate reason codes and are never labeled external. Extraction
runs publish atomically: a read, parse, provenance, limit, cancellation, or
publication failure leaves the prior published facts intact.

A separate `experimental.provisional_thrift_extraction` opt-in enables the
Thrift declaration reader over committed `.thrift` IDL. Operation identity is
`scope.Service/method`, where scope is the last segment of an explicit
`namespace go`, then `namespace *`, then the file basename. Request and
response shapes are modeled wire-honestly as the implicit argument and result
structs Thrift serializes: field `0` is the success slot, `throws` clauses are
result fields, and `oneway` functions declare no result struct. Type links are
file-local exactly as for protobuf, and fields with implicit identifiers fail
closed rather than fabricating identity. Buf-based wire-compatibility checking
remains protobuf-only; no Thrift compatibility engine exists.

The same Thrift opt-in also enables the Go consumer reader. It recognizes the
repository's own committed Apache Thrift generated Go, binds wire method names
to their generated client methods, and emits registration (tier `derived`) and
call (tier `heuristic`) assertions only for unambiguous names; ambiguous call
names and constructors abstain as unresolved candidates. A repository that
imports its generated stubs from another module yields no consumer evidence —
an honest abstention, not an error — and consumer joins against declarations
stay name-bound exactly as for gRPC.

A separate `experimental.provisional_kafka_extraction` opt-in enables the
Kafka topic-evidence packs (`kafka-producer` and `kafka-consumer`) over
non-test Go files that import sarama (Shopify or IBM) or segmentio/kafka-go.
A topic binds only when it is a string literal or a same-file `const`
satisfying Kafka's own naming bounds; the object is `topic:<literal>` and
carries no cluster, environment, runtime, or completeness claim. Consumer
group ids are recorded as detail, never identity. Configuration selectors,
function results, variables, and cross-file names emit `UNRESOLVED_KAFKA_*`
assertions naming the frozen shape class. **Expect abstention to dominate**:
production Kafka topics are overwhelmingly configuration-driven, and the pack
presents that volume as the honest norm rather than a defect. There is no
topic declarations plane: topics appear only through their producers and
consumers, with no catalog or Atlas surface.

The proto opt-in also enables the Go/gRPC consumer reader. It indexes the
repository's own generated `*_grpc.pb.go` stubs, then emits registration
(tier `derived`) and client-call (tier `heuristic`) assertions only when a
name matches exactly one indexed service; ambiguous names, helper collisions,
and duplicate service FQNs emit exact-span unresolved diagnostics instead of
guesses, so successful abstention remains publishable. Every assertion carries
a `code_role` and cites its atom's exact byte and line span. Resolution is
syntactic — there is no type checking — so these facts carry reduced fidelity
by design and must not drive compatibility, migration, or negative-proof
conclusions.

Under the same protocol flags, the `grpc-caller` and `thrift-caller` domains
add declaration-proven typed caller evidence from a committed repository-root
`index.scip`. phebs never creates or downloads that index — regenerate and
commit it whenever source changes. A tier-`derived` `CALLS_OPERATION` row is
emitted only when the complete generated-client provenance chain agrees;
missing or conflicting mappings emit operation-keyed `UNRESOLVED_CALLER` rows,
and malformed SCIP produces bounded extraction gaps in the affected protocol
domain only. When a usable typed occurrence is absent, a bounded package-aware
fallback may emit `resolution=syntax`, tier-`heuristic` rows; dynamic flows
and ambiguous clients still abstain. Module identity comes from every
committed `go.mod`, root or nested, so a polyglot monorepo whose Go modules
live in subdirectories resolves callers against the nearest enclosing module;
files outside any module are still read for coverage but yield no facts. Each row snapshots the unit-attribution
state used at extraction time. These rows remain provisional and dark and
establish neither caller completeness nor measured accuracy.

The opt-in also reads that same committed root `index.scip` to emit
`REFERENCES_PROTO_FIELD` assertions. A symbol is eligible only when its exact
definition provably maps to a generated protobuf Go field and its committed
`.proto` declaration; local symbols, malformed ranges, and ambiguous joins
abstain, and a missing index is an explicit unavailable result. The generated
Go `// source: ...` marker is generator-relative: `scip-proto-field` 1.1.0
resolves it against the repository root and directories marked by committed
regular `buf.yaml` files. Exactly one matching `.proto` path is required;
duplicate module-relative matches abstain. phebs does not execute Buf or parse
generation configuration, and the resolved repository path remains the only
source declaration read and cited. Field identity is canonical across consumer
dependency versions —
`(contract_lineage_id, message_full_name, field_number)` — so a field rename
that keeps its number and message remains one identity. These are direct
field references, not claims that a response field was semantically read.

The independent `experimental.provisional_thrift_field_extraction` opt-in
registers the `scip-thrift-field` reader. thriftrw output whose embedded IDL
module digest, generated struct-field order, and wire-ID literals agree binds
tier-`exact` rows; Apache Thrift compiler output, which embeds no IDL bytes,
remains tier `derived`. Both families use objects `scope.Message#field-number`
(including field `0`) under the same package-based lineage family as protobuf.
Duplicate identities abstain, malformed generator candidates abort the staged
run, and a missing root index publishes explicit `scip-index-absent` coverage.
The pack admits bounded index, document, occurrence, and candidate sizes only,
reads only committed repository blobs, and carries no accuracy, completeness,
runtime-use, or absence claim. `find_proto_field_references` remains
protobuf-only and byte-stable; the protocol-neutral `find_field_references`
route, impact report, and MCP tool fan out across every registered
field-reference domain whose number rules admit the requested identity.

Screenshot receipt setup stages both neutral bundles and operator catalogs at
the fixed fixture root. Use the checked `--env` output and receipt configuration
in [the receipt guide](../../ui/receipts/README.md); checkout-relative operator
paths change catalog generation authority and cannot share those baselines.

### Pack-release status, expiry, suspension and rollback (T48.4)

Build signable binaries with `make release-binary` from a clean checkout or
worktree; [Getting started](./GETTING_STARTED.md#build-and-run) explains the
worktree-compatible build and exact VCS metadata checks. The existing signer
continues to reject missing or dirty build identity. The v0.3.30 package
binds all 16 signed records to its executable and 222 artifacts. Bounded
integration tests use disposable keys.

**Caller Map and Atlas acceptance (2026-10-17, Ben-directed):** bounded
integration tests suffice for these products and their release bindings under
the amendment at the start of Epic 47 in [BACKLOG.md](../BACKLOG.md). Blind-label
rounds, seal/freeze or attended signing ceremonies, long rehearsals and repeated
operating-envelope runs are not prerequisites. Retain the signed-record loader,
exact recipe/artifact/source bindings, authorization, expiry and revocation
checks. Record integration-test qualification without asserting independent
accuracy or capacity measurements; adapt release artifacts honestly if needed,
never bypass verification. Existing records and historical results stay intact.
This is an acceptance-policy change, not activation of an unreleased recipe.

The provisional switches above are development opt-ins. A pack that has been
through release validation is governed instead by its signed `PackRelease`
record, selected by
[`release_selection`](./CONFIGURATION.md#signed-pack-release-selection-t482-t484).
This section is the operating contract for that gate: what each status permits,
how a release expires, how to suspend or roll one back, and what forces
revalidation. It releases no product by itself, and every owning pack still
needs its own passing quality and operating record before it may be admitted.

**Status comes from the verified record, never from the pack.** A manifest or
card cannot assert its own lifecycle. The derived status travels in the signed
release, so changing it requires a new signature over a new record.

| Status | Permitted load modes | Ordinary claim-bearing work |
| --- | --- | --- |
| `design` | none | never |
| `experimental-dark` | internal test only | never |
| `shadow` | authorized evaluation only | never |
| `released` | ordinary claim, decision support, historical reproduction | yes, while unexpired and applicable |
| `suspended` | historical reproduction, diagnostic | never |
| `retired` | historical reproduction | never |

Only an unexpired, applicable `released` pack may serve ordinary claim-bearing
or decision-support workflows. A suspended or retired pack cannot perform new
ordinary claim-bearing work; historical reproduction remains subject to current
authorization, retained artifacts, and the record's bound
historical-reproduction rule.

At startup phebs admits a pack only when the record that governs it is
`released`. A governing record in any other status **withdraws** the pack: the
pack is not admitted, and no older record in the same directory replaces it.
Withdrawal is not a server failure, so one suspended pack never refuses an
otherwise healthy startup.

**Current package.** [v0.3.30](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30)
renews all 16 records. Each expires on **March 20, 2027 at 23:59:59 UTC**
unless withdrawn earlier. The signed package passed upgrade, backup,
restore and rollback from v0.3.29 on SurrealDB 3.2.0 and PostgreSQL 18.

**Upgrading from v0.3.29.** Its records still expire at 23:59:59 UTC on
January 10, 12, 15 and 16, 2027. Upgrade before January 10 to retain WIRE
Buf and Protobuf Change Impact. Before startup, use the table in the new
`INSTALL.md` to add the replacement IDs for any intentional revocations
to `release_selection.revoked`. Keep the old IDs for rollback. Check the
expected capabilities after restart. Copying templates or rebuilding from
source cannot renew a signed record.

**Validation expiry is automatic suspension.** A release carries its own
approval time and expiry triggers. A governing released record whose validation
has expired withdraws its pack with cause `expired`, exactly like a signed
suspension: the pack is not admitted and startup continues. A governing record
whose approval time still lies in the future withdraws the same way with cause
`future_approval`. Only the governing record is judged against the clock, so a
superseded record whose validation later expires changes nothing. Validation
expiry, a failed drift check, a provenance break, or an unresolved release
inconsistency each require automatic suspension with no ordinary claim-bearing
load. There is no expiry override, no grace window, and no configuration key
that re-admits an expired record; the correction is a new signed release
produced by revalidation.

A failed verification is stronger than a withdrawal. Verification here means
authenticity and structure — canonical form, schema and canonicalization
version, signature and key, digests and identifiers, and a released record's
own facts — not the clock. While any record present fails verification, the
selection refuses startup before any record can
govern. A revalidated successor published at a higher `release_version` does
not lift that refusal while the failed record remains, and an operator
`revoked` entry cannot either, because revocation is judged only against a
record that verified. The correction is therefore two steps: the new signed
release produced by revalidation, and removing the failed record from the
directory — deleting its file or replacing it with a verifying record — since
a record that fails verification cannot be superseded, suspended, or revoked
away.

**Suspending a release.** Two supported controls, and they compose:

1. Sign and publish a new record for the same `pack_id` with a higher
   `release_version` and `derived_status: suspended`. Because the highest
   version governs, that record withdraws the pack on the next startup. This is
   the authoritative control: it is signed, it carries the cause, and it travels
   with the release directory.
2. Add the governing record's `release_id` to `release_selection.revoked` in
   configuration. This withdraws the pack without a new signature, which is the
   right control when the signer is unavailable or the record itself is
   suspected. Revocation is judged against the governing record only, so
   revoking an already-superseded record withdraws nothing and does not refuse
   the selection.

Two records naming one pack at the same `release_version` refuse startup
before revocation is judged, so revoking either cannot clear the tie: remove or
replace one of the two files.

Revoking or suspending the governing record withdraws the whole pack. It never
falls back to an earlier released record in the same directory, because a
fallback would silently re-admit the very behavior the withdrawal was meant to
stop. Removing a record from the directory is not a supported way to withdraw
a pack: every record present must verify, and a deletion leaves no signed
cause behind. A record that fails verification is not withdrawn at all — it
refuses startup until its file is removed or replaced, as described above.

**Rolling back.** A rollback is a newly signed record, not a consequence of
withdrawing a later one. Sign the intended earlier content at a
`release_version` higher than the bad record's, publish it, and restart. The
withdrawn record may stay in the directory: once it is superseded its
validation expiring has no effect, but it must keep verifying, and a retained
record that fails verification refuses startup until its file is removed or
replaced. A retained, still-verifying record is superseded by
version, and additionally listing its `release_id` in `revoked` records the
intent explicitly. Retained evidence from the bad release is never rewritten:
already published results keep their own release binding, and a compatibility
or suspension decision about them is recorded forward.

**Revalidation.** Every byte change creates a new manifest digest and therefore
a new `PackRelease`, which does not by itself imply a new measured claim. The
minimum impact rules are:

| Change | Required action |
| --- | --- |
| Editorial card wording with no semantic effect | New card digest and release binding; recorded no-semantic-change review |
| Query column, ordering, or stricter platform safety ceiling | New manifest version and release binding; product/security review as applicable |
| Looser limit or new workflow/load mode | Card review plus applicable operating and authorization validation before release |
| Predicate, construct, qualifier, evidence, identity, decision, comparability, projection, or negative-wording semantics | New `pack_claim_version`; suspend the prior release when applicability changes; revalidate affected claims |
| Extractor, adapter, schema, rule implementation, compiler, or toolchain behavior | New artifact identities and release binding; apply the card's change-impact matrix and revalidate affected measured properties |
| Authorization, redaction, aggregate, proof, export, or token behavior | Security review and authorization regression validation; suspend if non-disclosure could be affected |
| Validation expiry, failed drift check, provenance break, or unresolved release inconsistency | Automatic suspension; no ordinary claim-bearing load |

A pack's own change-impact matrix may require stricter action. It may not
weaken these minimums. Same revision is not sufficient by itself for
comparability: a comparison must also evaluate claim and logical identity,
schema, rule, extractor, adapter, universe, enumeration, snapshot policy, build
configuration, external-input semantics, and current principal visibility.

**Observing a withdrawal.** One bounded startup log line names each configured
pack that was not admitted, as `pack_id=cause`, where the cause is `revoked`,
`expired`, `future_approval` or the governing record's own lifecycle status.
The line reports at most sixteen entries and then an omitted count. It
discloses only a pack identifier taken from an authenticated record and a
bounded cause word — never a record's contents,
signature, approval set, referenced artifacts, or any repository source, so a
denied pack stays as undisclosed as an absent one.

**Cost and blast radius.** The selection is read once, at the admitted startup
boundary, and never on a request, sync, or per-query path. An absent or empty
`path` performs no read and adds no pack work. An empty `revoked` list
allocates nothing. One released component never activates another: a pack is
admitted only through its own governing record bound to its own fixed in-tree
recipe, and a released pack replaces the experimental-dark extractor for its
own domain rather than widening any other domain's registration.

**Startup and discovery matrix.** Table-driven tests pin the observable
startup shapes over the real admission boundary:

1. **Absent selection** — no read, no pack admitted, and only the
   provisional-dark set registers (nothing when every switch is off).
2. **One released pack** — admitted only through its own bound recipe, it
   governs only its own domain. A released declaration pack with every switch
   off leaves the downstream resolver and caller-execute registries disabled;
   a released caller pack needs its declaration domain admitted beside it, or
   startup refuses.
3. **Released dependency pair** — a released declaration and a released
   caller are admitted together, and enable both registries, only when both
   records name the same running binding (see the next paragraph).
4. **Withdrawn dependency** — a suspended, revoked or expired declaration
   withdraws, is named in the startup log, and never satisfies a released
   caller; with every switch off that caller then refuses startup for lack of
   its declaration domain.
5. **Mixed released and provisional** — a released pack replaces the
   experimental-dark extractor for its own domain, while every other domain
   keeps its switch-gated admission.

**One running binding per selection.** Every governing released record is
checked against the same running implementation identity (source commit,
binary, pack-implementation and toolchain digests) and the same
referenced-artifacts root. Two released records that name different
pack-implementation digests or roots cannot both bind: startup refuses with
`digest_mismatch` instead of admitting the record that matches. T48.4c derives
one identity for the running binary and its complete in-tree recipe registry,
and one root for the configured artifacts directory. Independently signed
records can share a selection only when each names all those same bindings.

**Refusal is whole-startup; withdrawal is per-pack.** A suspended, revoked or
expired pack withdraws cleanly and never refuses an otherwise healthy startup,
but a released record that verifies and cannot be bound — no load bindings, a
binding it does not match, or no fixed in-tree recipe — refuses the whole
startup rather than being skipped: one unbound release blocks the server, not
one pack. The bounded startup error names what to repair: the pack for a
missing recipe, and the release record file for a missing or unmatched load
binding. The correction is that binding or recipe, never a looser gate.

**Discovery follows the admitted caller registry.** The Caller Map API routes,
the `contract-caller-map` capability on `/api/version` and the MCP tools are
offered when the admitted caller registry is enabled and its publication
reader exists. A provisional proto or Thrift switch admits its own caller
domain; an admitted released caller recipe also enables discovery with every
switch off. A released declaration alone leaves Caller Map dark. Withdrawal
removes the released recipe at the next startup but never removes an
independently admitted dark extractor. Caller comparison keeps its separate
proto-or-Thrift provisional gate; a released Caller Map alone also leaves
proof bundles, Impact, Thrift-field, Kafka and compatibility dark.

**Mixed-provenance caution.** With the proto (or Thrift) switch on, a
provisional declaration extractor registers the declaration domain even while
the signed declaration record for it is suspended, revoked or expired. A
released caller pack can therefore stay admitted structurally against an
experimental-dark declaration the signed record never named. The startup
matrix pins this joined behavior as today's exact contract — the released path
never consults the provisional switches for its own admission, and the gate
does not refuse the join — and the disposition of that mixed provenance is
owned by the caller-quality follow-up T47.3, not decided here.

**Withdrawal changes derived state at the next startup.** Withdrawal changes
the admitted extractor set, and each startup reconciles derived publications
against the registries that set produces before any worker or reader starts.
A resolver-catalog publication whose resolver packs no longer match the
admitted registry is retired: its pointer is cleared, a replacement is queued
and its files are removed. Caller publications are reconciled against the
admitted caller registry while it is enabled; while it is disabled only
pending deletion tombstones are completed and none is read. Published evidence records extractor domain and
version, not a release identifier, so nothing in the store marks it as
released-pack evidence or lets a later startup recall it by release.

**Load-binding census.** Build facts and artifact bytes are read only when an
authenticated governing release survives withdrawal and clock checks. A
selection containing only suspended, retired, revoked or expired records
continues without an artifact directory or executable build facts. An eligible
release shares one derived binding with every other eligible release.

Artifacts live in one flat, non-symlink directory. Names use the bounded release
identifier grammar restricted to one segment, excluding spaces, newlines and
path separators. Enumeration accepts at most 1,024 entries plus one overflow
sentinel. Opened regular files are read through enforced 1 MiB per-file and
64 MiB aggregate limits, each with one overflow byte for refusal; symlink or
FIFO substitution cannot be followed or block an open. Descriptor metadata and
the directory entry are rechecked after hashing. The census streams content,
retains bounded names and digests, and holds at most three descriptors; later
reference resolution reads nothing.

The binary digest names the executed image. Linux opens `/proc/self/exe`;
Darwin checks the opened file against its executable mapping's vnode identity.
A symlink launch is supported and a replacement at the launch pathname cannot
supply another image's digest. If the Darwin image's vnode path cannot be
opened, release binding refuses. The executable hash is bounded at 2 GiB plus
one overflow byte. These are startup/restart costs only, with no request, sync,
retry/no-op, publication, lock, persistent-cache, disk-write or child work.

**Current posture.** This gate ships dark. No pack recipe is bound in this
binary, so a verified released record still refuses startup for its missing
recipe. The load bindings themselves are no longer the missing half: at the
same admitted boundary startup derives the running implementation identity
(exact source commit, executable, toolchain, and in-tree pack-recipe-registry
digests) and censuses `artifacts_path` for the referenced-artifacts root and
resolver, so a governing `released` record must name exactly those values or
it refuses startup with an unresolved-reference or digest-mismatch cause.
Suspension, revocation, expiry, and withdrawal are implemented and observable
today; admission activates once the owning epic supplies a pack's fixed recipe
and its first passing quality and operating record.

### Source-free service-directory walkthrough

`make dev` and `make dev-api` select the exact retained
`docs/fixtures/t33.5-service-directory/t335-service-catalog.json` for the
T30.7 repository. Startup refuses a renamed, nonregular, mismatched-authority,
or colliding selection. It then uses the normal bounded file reader, exact
source census, immutable catalog publication, and service-state reconciler;
it does not install UI/API response data. Ordinary `phebs serve` does not read
or select this catalog.

After the neutral repository reaches its indexed commit:

1. Open **Repos**, choose **Services**, and confirm authority
   `operator · t335-demo · v1` with five identities, seven accepted source
   files, and two unowned source files.
2. Inspect `orders-api` and `orders-events` for exact shared/supporting roles.
   The directory reads catalog metadata only, not the bytes at those paths.
3. Filter to conflict and proposal states. Enable removed identities to inspect
   `legacy-orders`; its successor is authority lineage, not a runtime edge.
4. Reload the exact detail route and exercise browser back/forward. A sparse
   filtered page with **Next** means the 500-row scan bound was reached, not
   that the remaining directory has no matches.

If startup or the page refuses:

- preserve the current catalog/state rows; do not delete them to force a
  replacement;
- inspect the bounded startup error or page problem, then correct the selected
  fixture/config or wait for the repository's exact index reconciliation;
- after a catalog/state transition, return through Repos or remove an old
  cursor from the hash route rather than treating cursor refusal as empty; and
- use **Retry** only for the current route. The page performs no polling and
  aborts superseded requests.

The retained counts and digests live in the
[T33.5 receipt](../fixtures/t33.5-service-directory/receipt.json). This is a
source-free authority/lifecycle demonstration, not evidence of runtime use,
relationships, completeness, extraction accuracy, supported scale, migration
completion, decommission safety, or release readiness.

### Source-free All code/service-search walkthrough

`make dev` and `make dev-api` bind the retained T32.3 bundle and the exact
`docs/fixtures/t34.4-service-search/t344-service-catalog.json` as a separate
ordinary whole-repository cohort. Startup pins both file names and catalog
bytes and rejects a focused-unit or catalog collision. This T323 binding adds
no experimental evidence flag; the separate T307 binding enables provisional
protobuf/Kafka extraction in both development modes. Ordinary `phebs serve` does not select
this cohort unless both `PHEBS_T344_SERVICE_SEARCH_REPO` and
`PHEBS_T344_SERVICE_SEARCH_CATALOG` name the exact clean absolute files.

After indexing and service-generation reconciliation settle, open the
repository's service directory and use **Search this service** for Orders API.
The selector, HTTP parameters, SSE scope event, and MCP `search_code` fields
all use the same All code/service contract. Shared paths are included for each
accepted service; explicit unowned paths remain visible only through All code.
A current-to-stale transition stays labeled and bound to the last complete
active authority. Unavailable scope refuses without widening.

The [T34.4 fixture receipt](../fixtures/t34.4-service-search/receipt.json)
pins the bundle, commit, catalog, and closed cardinalities. Scope receipts bind
emitted citations rather than corpus completeness. The walkthrough adds no
evidence pack, relationship/runtime-use claim, extraction accuracy, supported
scale, migration/decommission conclusion, or release authority.

### Single-node PostgreSQL server

[v0.3.29](https://github.com/bmeddeb/phebs/releases/tag/v0.3.29) is the
first stable release supporting PostgreSQL 18. Use one Linux amd64 Phebs
process, one dedicated database on the same host and persistent local
storage. Remote databases and multiple writers are outside this scope.
[PHEBS-108](https://kite.meddeb.me/phebs/browse/PHEBS-108/) records the
[signed package checks](#check-a-local-build-on-both-backends) and the
upgrade and recovery results on both backends.

Omitting `storage` keeps supervised SurrealDB. An explicit
`storage.backend: surrealdb` also selects it.

The PostgreSQL database and local data directory form a pair. Keep the
directory for indexes, manifests, workspaces and the installation marker
across restarts.
Start with an empty directory. Changing the backend is a restart operation
and does not convert data. Do not remove a marker to bypass a mismatch.

1. Provision two ordinary login roles, `phebs_migrator` and `phebs_runtime`.
   Give both CONNECT on the dedicated database. The migrator owns schema
   `phebs`. Grant the runtime role USAGE on that schema. Neither role should
   have CREATE on the database or public schema, elevated server privileges,
   or access to server files. See the grants in
   [the integration setup](../../scripts/test-postgres.sh).
2. Copy the storage block from [the example](../config.example.yaml) into
   separate mode 0600 migration and server configurations. Set
   `storage.backend: postgresql`. For TCP use one host, a trusted PEM
   `root_ca_file` with an absolute path and a `password_env` naming the
   appropriate role's environment variable. Use SCRAM authentication and a
   server certificate valid for that host. Keep the migration secret out of
   the server environment. For local peer authentication set `host` to an
   absolute private socket directory (0700), configure the role mapping and
   omit both TLS fields. Supply a port, database and `max_conns` from 1 to
   64. Reserve one more connection for the runtime owner.
3. Stop the server. Run `phebs migrate-postgres -config migrate.yaml` to
   initialize or upgrade to schema 19. Then run
   `phebs serve -config server.yaml` with the runtime configuration.
   Startup checks the schema and installation before taking traffic.
   It never migrates or switches to another database after a failure.

Use `GET /readyz` to check storage readiness. It returns an empty 200
on success and 503 when storage is unavailable. With supervised SurrealDB,
`GET /api/health` checks process liveness and returns `{"status":"ok"}`
even while the database child restarts.

PostgreSQL gates both endpoints along with other requests. It checks
the owner and reads the installation epoch through the worker pool with
a one-second budget on each request. During a transient failure new
requests, including MCP, receive 503. Retry after the database recovers.
A lost owner session or replaced epoch stops the process with an error.
Have the supervisor restart it with backoff after connectivity returns.
Restart with the same pair to recover interrupted publications and leases.
SIGTERM stops admission and
drains workers before releasing ownership.

Read authenticated `GET /metrics` for `phebs_storage_info` and
`phebs_job_queue_delay_seconds` (age at claim, including retries).
Compare `phebs_postgres_pool_acquired` to `phebs_postgres_pool_limit`.
Rising `phebs_postgres_pool_wait_seconds_total` and
`phebs_postgres_pool_canceled_total` indicate contention or timeouts.
`phebs_postgres_failed_transactions_total` counts unsuccessful runtime
write transactions excluding ordinary empty polls. Scrapes use the same
admission gate, so monitor 503 responses independently during outages.

#### Provision a dedicated PostgreSQL database

For a new installation on PostgreSQL 18, run this once as a database
administrator in `psql` with error stopping enabled. Use existing roles
if this cluster already has them and verify their grants first. Keep the
database administrator separate from the two Phebs roles.

```sql
\set ON_ERROR_STOP on
CREATE ROLE phebs_migrator LOGIN;
CREATE ROLE phebs_runtime LOGIN;
CREATE DATABASE phebs ENCODING 'UTF8' TEMPLATE template0;
\connect phebs
REVOKE ALL ON DATABASE phebs FROM PUBLIC;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT CONNECT ON DATABASE phebs TO phebs_migrator, phebs_runtime;
CREATE SCHEMA phebs AUTHORIZATION phebs_migrator;
GRANT USAGE ON SCHEMA phebs TO phebs_runtime;
```

For TCP use `\password phebs_migrator` and `\password phebs_runtime`
with SCRAM password encryption and restrict `hostssl` entries to the
database, roles and client addresses. For peer authentication constrain
each mapping to the intended local account. Use the [storage examples](CONFIGURATION.md#select-the-storage-backend).
On a host, set a loopback listen address and a writable persistent data
directory. The [container example](../../deploy/README.md#single-node-postgresql)
uses a private config copy and a separate database secret.

#### Upgrade one installation

1. Record the running version, configuration bytes, package and current
   searchable commit. Take and verify a live backup using that same version.
   Retain the previous package, CA, configuration and backup off the data
   volume. Arrange downtime. Stop the only server and confirm it exited.
2. Verify the new package and extract it into a new directory preserving
   modes, for example with `tar -xzpf` on the verified archive. Keep
   `runtime/` beside `packs/`. Update any explicit helper paths as a set.
3. Leave storage omitted for an existing SurrealDB installation. Use the
   same config and persistent volume. For PostgreSQL keep the database
   and directory paired. Run the new offline migrator with its own secret.
   Check that `SELECT version FROM phebs.schema_version` matches the
   version printed by the successful `migrate-postgres` command.
   On failure leave the server stopped and resolve the error before retrying.
4. Start the new server with the runtime secret only. Check `/readyz`,
   authenticated version, search at the recorded commit and a new sync.
   Check the advertised capabilities against the package. Keep writes
   isolated until the checks pass.
5. For rollback after a data change, stop the new server. Recover using
   the retained binary and its matching backup and configuration into an
   empty target as described below. Preserve the failed pair. Avoid
   downgrading a migrated schema in place. Writes since the backup need
   separate reconciliation. The offline database transfer has a distinct
   rollback boundary at the first PostgreSQL runtime admission.

#### Check a local build on both backends

From a clean source checkout on Linux amd64, use an unprivileged account
with the pinned build tools, Git, SurrealDB, OpenSSL and PostgreSQL 18
server and client tools on PATH. Use a fresh local version for the build.

```bash
version=v0.0.0-phebs97
make VERSION="$version" release verify-release smoke-release
bash scripts/test-postgres.sh --smoke-bundle "dist/phebs-$version-linux-amd64"
```

The first smoke omits storage settings and exercises supervised SurrealDB.
The second creates a private disposable cluster with peer authentication.
It runs the bundle's offline migrator and server with only Git on PATH
and the bundled helpers selected explicitly. Both check the manifest,
login, version, indexing, search, commit-pinned browsing and the expected
Contract Atlas state. The PostgreSQL smoke also checks the repository
count after shutdown. Compare the revision printed by both runs with
the intended build. The script removes its temporary cluster on exit.

For an existing signed package, retain the release signature verification
and `make smoke-release-package RELEASE_PACKAGE="$package"`. Also run
`bash scripts/test-postgres.sh --smoke-package "$package"` with the
directory containing `runtime/` and `packs/`. This requires the signed
packs to be admitted. An ordinary bundle smoke expects Contract Atlas
to stay off and cannot qualify a signed package.

#### PostgreSQL placement and clocks

Keep SurrealDB as the default. For PostgreSQL, prefer a private Unix
socket or use loopback TLS with certificate verification on the same
host. Budget the pool plus the dedicated owner session.
Owner checks and sequential statements add
round trips even for an idle claim or an unchanged sync. A larger pool
cannot shorten that serial path. Admission can check the pool epoch while
the dedicated session answers its ping. A write can open its transaction
during the initial ping. It waits for success before locking the epoch
and checks ownership again before commit. Up to 64 callers already waiting for
an ownership check can share a fresh ping. A caller arriving during a
ping waits for a later one. The server checks ownership at admission and
again after reading sessions, users, API keys, grants or repository lists.
If the owner session disconnects during a read, the server discards the
result. Budget six sequential owner pings for a session renewal with a
user and grant lookup. A permission change takes effect on the next
request with the same credentials.

Keep application and database clocks synchronized. Ordinary job deadlines
and lease ages use the application clock. Generation retries use absolute
application timestamps. Both candidate selection and the locked claim
check use that clock. Generation deferral, release, heartbeats and expiry
use database time. A deferred retry switches to a database-relative gate.
Do not use a measured clock offset as an operating tolerance. Clock jumps
on a single machine can still change wait times and token expiry.

To compare placements on a disposable Linux host, follow the
[PHEBS-96 fixture instructions](../../PLAN.md#phebs-96-postgresql-operating-cost-comparison).
Use the [PHEBS-106 measurements](../../PLAN.md#phebs-106-serial-postgresql-calls)
to compare authenticated HTTP and MCP searches and generation retries.
The TLS delay profiles run entirely on loopback. Remote placement remains
unqualified. Evaluating it requires independent hosts, variable latency,
stalls, connection loss and restart during authenticated search and
indexing under representative load.

#### PostgreSQL recovery

The [server qualification limits](#single-node-postgresql-server) also
apply to backup and restore.

Keep the source running for backup. Use its runtime role, Phebs binary
and exact active configuration file, including comments. After a reload,
use the last accepted file. Allow one extra database connection. Choose
a new directory outside the installation on a private filesystem.

```sh
phebs backup -config server.yaml -output /backups/phebs-01
```

Backup streams the database and validates the service selections in one
repeatable-read transaction. It commits before copying the focused index,
resolver catalogs, caller leaves, observations and relationships. The
publication lock covers both phases. Index builds can continue but
publication may wait. The command checks ownership again after copying.
Table exports run until completion or cancellation without a fixed
statement timeout. The v10 manifest binds the source installation,
epoch, schema, configuration digest, binary and all file digests, including
the optional [managed revision and connection files](#backup--restore). Backup
checks the archive readers before publishing the directory. Each artifact
is limited to 1 TiB and a single database row to 128 MiB. No cluster roles,
schema SQL, server configuration or connection credentials are exported.
Treat the entire backup as sensitive. It contains session data, password
and key hashes, source material and proofs. Keep a trusted copy of the
manifest digest separately. File hashes alone cannot prove origin.

For recovery, provision a fresh PostgreSQL 18 database with the grants
above and an empty or absent data directory. Keep the target offline.
Use the backup binary and original configuration file, including comments
and whitespace. Copy the source configuration to `target-migrate.yaml`.
Change only `storage`, `server.data_dir` and optionally `server.addr`.
Point storage at the new database using the migrator's password variable.
Allow space next to the new data directory for a private copy of all six
to eight payloads plus their extracted files. Keep the source intact.

```sh
phebs migrate-postgres -config target-migrate.yaml
phebs restore -config server.yaml -backup /backups/phebs-01 \
  -target-config target-migrate.yaml
```

Restore verifies the inventory, stages and checks the exact inputs, and
refuses previously used databases. It commits each data page with a
checkpoint. The target rejects startup and migration until the selected
service, search and relationship data agree, the proof pins validate and
the local directory is installed under the new database identity.

If interrupted, keep the target offline. Fix the cause and repeat the
same restore command with `-resume`. The manifest, database identity and
absolute target path must match. After an interruption during final
installation, retry compares the installed tree with a fresh extraction.
If they differ, preserve both for investigation and use a fresh pair.
Never remove `phebs.restore_pending` or edit the installation marker or
`.phebs-postgres-restore` receipt. If the final commit succeeded but
the connection dropped, `-resume` reports `already restored` and exits
without importing again. This requires a committed epoch, no pending
checkpoint and a receipt matching the manifest, installation and path.
Treat any other used-target error as a reason to stop and verify the pair.

A killed process can leave private `.phebs-input-*` and `.phebs-restore-*`
directories beside the target. Each retry creates fresh ones. After
confirming no restore is running, remove only the abandoned staging
directories from that attempt. Keep the installed target and original
backup intact. These directories contain sensitive data.

After success use a separate target server configuration with runtime
credentials. Start `phebs serve -config target-server.yaml`, check
`/readyz` and verify access to a known proof with an existing account.
Keep the source and target isolated to prevent concurrent sync and key
use. Selected search generations can answer immediately. Rebuilding missing
shards and mirrors needs reachable origins and a successful reindex.
Candidate, resolver and caller pointers and schedules rebuild.
Old leases are invalid. Revalidate typed profiles before requesting
generated navigation. Check authenticated search and navigation over
HTTP and MCP after indexing completes. Run `make ci-postgres` for the
disposable integration tests. Exact accounting remains unavailable with PostgreSQL.

#### Offline transfer from SurrealDB

Use `preflight-postgres-transfer` to check a proposed SurrealDB to
PostgreSQL transfer. By default the command only inspects the source,
backup and destination. It copies no rows and does not switch backends.

1. Quiesce clients and workers. With this binary, create a v9 backup of
   the running SurrealDB source. Allow outstanding jobs to settle first.
   Stop the source cleanly and suspend automatic restarts during the check.
   Keep the exact configuration file, backup and original database intact.
2. Prepare a separate PostgreSQL 18 database with the roles above. Copy
   the source configuration and change only `storage`, `server.data_dir`
   and optionally `server.addr`. Use the migrator connection settings.
   Create a separate empty target directory with mode 0700. Keep the
   source, backup and target directories outside one another.
3. Initialize the target schema and run the check with both configurations
   protected from group and other access.

```sh
phebs migrate-postgres -config target-migrate.yaml
phebs preflight-postgres-transfer -config source.yaml \
  -backup /backups/source-01 -target-config target-migrate.yaml
```

Success prints a JSON report with the source manifest version, manifest
and database digests, artifact count, target installation UUID and schema
version. No connection details or credentials are included. The command
refuses a running source, a remaining runtime descriptor, a used or
quarantined target and a mismatched backup. Investigate a descriptor
through normal source startup and clean shutdown. Do not delete it to
bypass the check.

The result describes the instant of inspection. Both locks are released
on exit. A successful check cannot prove that no writes followed the
backup. Keep the original installation authoritative.

Keep writes stopped throughout backup, rehearsal and transfer. Use a
dedicated target. Protect its parent directory and allow space beside
the target for a cold copy of SurrealKV, another database export, five
file archives, their extracted contents and any managed files. Preflight,
rehearsal and transfer check free bytes on the parent volume against the cold files
and all backup inventory sizes. This lower bound excludes extraction,
filesystem overhead and concurrent growth. Check those separately.
Check the PostgreSQL host separately too. Budget for the complete
PostgreSQL import, indexes and WAL in **one transaction**. Page limits
bound application batches. They do not bound disk usage or downtime.
Treat scratch space, reports, WAL and database logs as sensitive.

```sh
umask 077
phebs preflight-postgres-transfer -config source.yaml \
  -backup /backups/source-01 -target-config target-migrate.yaml \
  -rehearse > rehearsal.json
```

Rehearsal and transfer check that the stopped installation's managed
revision and connection files still match the backup inventory, including
any dormant entries. They start a private SurrealDB copy and require its
fresh database export to match the backup byte for byte. On any mismatch,
repeat backup and clean shutdown after quiescing writes. This check
cannot detect changes to excluded tables or independently establish
filesystem freshness. The copied archives are rehashed before extraction.
Both modes repair the private copy and validate selected services against
the staged artifacts and the imported rows.

Under both ownership locks the importer rechecks the target, copies up
to 128 records per page (one proof or catalog object at a time), reads
each page back by key and compares the mapped binary fields. Each owner
reports rows, pages and SHA-256 over length-prefixed fields in source
record order. Empty owners are included. Rehearsal rolls back all rows,
checks target emptiness and leaves the source available.

- Check identity, OIDC, key, session, history, repository, connection,
  grant and job counts. Active work and pending jobs other than sync,
  fetch and index are canceled. No lease carries over.
- Check evidence runs, atoms, occurrences, assertions, accounting,
  attempts, outcomes, proofs and pins. Unsealed work is aborted. Sealed
  historical runs retain their root digest and pins. SurrealDB has no
  PostgreSQL seal replay witness, so rebuilding requires fresh extraction.
- Check V2 and V3 catalog history, members, authority versions, candidates,
  state revisions, tombstones, relationship references and selectors.
  Only the recovered service snapshot is imported. Typed profiles keep
  their epochs and require revalidation before a new request.
- Review `rewrites` before committing. It counts jobs canceled by transfer,
  staged runs and attempts changed to aborted, and sealed runs imported
  without a replay witness. These are subsets of the corresponding owner
  totals. Previously aborted work does not count as newly aborted.
- Review `excluded_rows` on the stopped clone. Counts include typed jobs
  and requests, generation and publication tables, and retired outcomes.
  V3 state and summary counts are net removals across current rows and
  preimages, so restoring a preimage alone does not count as losing it.
  These row counts do not measure files or workspace bytes.
- Inspect `verified_relationships`, `excluded`, `rebuild` and `pending`.
  Repository memberships are copied and compared as rows. A membership
  can refer to a repository that has not been discovered yet.
  Generation workspaces, schedules, typed jobs and requests, retired
  candidate outcomes and derived publication pointers are excluded.
  Candidate manifests, resolver catalogs, caller maps and extraction
  roots rebuild. The caller revision advances to invalidate old receipts.

##### Commit the transfer

Keep both servers and automatic restarts disabled. Retain the exact
configuration files, backup, original directories and rehearsal report.
Use the verified manifest and target installation from that report.

```sh
manifest=$(jq -er .manifest_sha256 rehearsal.json)
installation=$(jq -er .target.installation rehearsal.json)
phebs transfer-postgres -config source.yaml -backup /backups/source-01 \
  -target-config target-migrate.yaml -manifest "$manifest" \
  -installation "$installation" > transfer.json
jq -e '.operation == "transferred"' transfer.json
diff -u <(jq -S .owners rehearsal.json) <(jq -S .owners transfer.json)
```

Use Bash for the comparison. Stop on any error or unexpected difference.
The migrator commits a quarantine before loading rows. After validation
it writes and syncs the source fence `.phebs-transferred`, installs the
verified files by exclusive rename, then commits the imported data,
epoch 1 and quarantine removal together. The source database stays
intact. Keep older binaries and direct database writers stopped.
They cannot enforce the fence. Once the files are installed, the importer
allows up to 15 seconds to finish the database transaction even if the
caller cancels. Treat any uncertain commit as an interruption.

Compare `owners`, `rewrites` and `excluded_rows` with the rehearsal.
Before first admission run `VACUUM (ANALYZE)` outside a transaction on
the dedicated PostgreSQL target as the database administrator. Verify
that planner statistics cover the newly loaded tables.

##### Roll back before first PostgreSQL startup

**The last safe rollback point is before the first runtime admission.**
Even a startup that fails later can advance the installation epoch.
If the command was interrupted or its commit result is uncertain, keep
both servers stopped. Check `identity` and `epoch` in `phebs.installation`
and whether `phebs.restore_pending` exists using the migrator. To return
to the source for a matching pending transfer or a committed epoch 1
with its original receipt, run the following command.

```sh
phebs transfer-postgres -config source.yaml -backup /backups/source-01 \
  -target-config target-migrate.yaml -manifest "$manifest" \
  -installation "$installation" -rollback
```

Rollback quarantines the target before releasing the matching source
fence. Repeat it after an interrupted rollback. Leave the rejected pair
isolated. A failure before quarantine leaves an unused epoch 0 target
and an unfenced source. If the source is fenced and the target cannot
be verified, keep both offline and investigate. Never remove the fence
or quarantine manually. After a verified rollback restart only the
original SurrealDB service. To retry use a fresh database and directory
and repeat preflight. Transfer has no page resume. After confirming
that the command and its private child have exited, remove only abandoned
`.phebs-transfer-*` siblings from this attempt.

##### Verify cutover and recover after new writes

Keep the old source fenced. Start only `phebs serve -config target-server.yaml`
with PostgreSQL runtime credentials. Check readiness and anonymous access
denial. Use an existing session and named key to compare a known proof,
search hits and navigation over HTTP and MCP. Wait for indexing and
candidate rebuilds to settle. Compare services, Atlas and Caller Map,
then sync a new commit and verify its HEAD and search results. Take a new
PostgreSQL backup. The disposable `make ci-postgres` fixture exercises
these checks and both rollback windows.

Once PostgreSQL has admitted a runtime, treat it as authoritative even
if no client request was observed. Rollback is refused. Stop traffic,
preserve the PostgreSQL database and matching artifacts, and repair
that pair or restore a verified PostgreSQL backup into a fresh pair
using the procedure above. Reconcile later writes from retained records
before reopening. There is no reverse synchronization to SurrealDB.

### Candidate and resolver recovery

A publication marker keeps candidate or resolver files unavailable until
recovery verifies them and commits the matching database pointer. Leave
the marker in place during restart. If a candidate commit succeeded before
shutdown, recovery can reuse its revision. A damaged resolver manifest
requires a forced replacement for that repository.

The [PostgreSQL recovery tests](../../PLAN.md#phebs-87-candidate-manifests-and-resolver-catalogs)
run on a disposable cluster through `make ci-postgres`.

### Evidence replay after an interruption

The [evidence replay fixture](../../PLAN.md#phebs-88-evidence-staging-and-partition-replay)
in `make ci-postgres` reopens staged and sealed runs. A matching chunk
receipt allows an exact retry. A mismatched receipt or changed candidate
requires a fresh extraction. Leave the prior publication and its pins in
place until replacement succeeds. Missing or corrupt optional replay files
cause extraction to rebuild affected partitions. A terminal refusal retains
its diagnostic reason and supplies no Atlas declarations. On both the
default SurrealDB backend and the PostgreSQL fixture, Atlas excludes
terminal refusals and retryable roots. An unavailable prerequisite
remains a valid result with zero declarations.

### Caller Map recovery in the PostgreSQL fixture

Schema 13 changes the collation of evidence identifiers to `"C"`. For
a populated schema 12 database, allow time and disk space for affected
indexes to rebuild during the offline upgrade. Rehearse on a copy and
measure elapsed time and peak disk use before setting the maintenance
window. For a SurrealDB transfer, initialize the empty PostgreSQL target
at the current schema before loading evidence.

Keep the manifest and every referenced leaf together during a restore.
Startup reconciliation retires an incomplete publication and schedules
repair. A missing leaf must never appear as a successful empty Caller Map.
A resolver change also retires the dependent publication. In both cases
the repository revision advances when the visible pointer disappears.

The [Caller Map recovery tests](../../PLAN.md#phebs-89-caller-map-publication)
run through `make ci-postgres` on disposable databases. The server still
uses SurrealDB by default.

### PostgreSQL service catalog recovery

Schema 14 introduced the service catalog. Keep the selected catalog,
state summary, relationship reference and relationship files together.
The candidate can be newer than the serving selection.
Resume an interrupted plan from its durable cursor. Replaying a
committed prefix is safe.

After the last retry fails, later chunks are canceled. Begin the same
plan to resume at the first uncommitted chunk. Publishing a replacement
catalog discards the failed reconciliation's private rows. A live repair
must finish or fail before replacement. Normal writes prune v2 history,
and completed v3 plans prune old versions automatically. Keep the selected
snapshot pinned until the new selection succeeds.

If the selected summary fails validation, startup stops. Restore a
consistent backup before starting workers. The offline v3 restore helper
discards service state newer than the selected revision and clears
unfinished plans. Rebuild unselected state from the candidate. The
[service recovery tests](../../PLAN.md#phebs-90-service-catalogs-and-activation)
exercise this sequence with `make ci-postgres`.

### PostgreSQL typed indexing intent

Run `make ci-postgres` to exercise the offline upgrade to schema 19
on a disposable database. The [typed indexing tests](../../PLAN.md#phebs-91-typed-indexing-intent)
reopen the saved profile and reject installs against a superseded source
or profile epoch. A restored profile still needs operator revalidation.
Deleting a repository removes its profile. Recreating the repository
requires a fresh install.

The typed-index coordinator reports `unsupported_stage` when the backend
cannot admit the stage. Check the backend and migration level before
retrying. `authority_changed` means the scheduled work no longer matches
current authority. Check the latest request for the repository. An
installed profile with no desired request cannot start indexing.

An identical planning request reuses the pending job. After cancellation,
submit a new request key. A replacement worker must claim a fresh lease
before recording preflight. Earlier requests and attempts still count
toward the limits of 64 requests per repository and 64 attempts per
request, even after repository recreation.

The Linux fixture seals a plan and publishes a local index. It compares
definition, references, hover and unavailable results across PostgreSQL
and SurrealKV after restart. A changed source or profile prevents late
publication. Missing or mismatched workspace files block navigation.
The executor tests substitute the native runner. They exercise real
database transactions, workspace custody, startup checks and settlement.
Keep the workspace with its database. A held growth reservation survives
cancellation and requires verified cleanup before release.

PostgreSQL uses the same typed workspace retention policy.

### PostgreSQL proof bundles

The PostgreSQL integration fixture stores proof bundles and their evidence
pins together. The API checks every referenced repository on each read.
A revoked grant hides a retained proof even for a client that knows its ID.
Disabling expiry leaves the access check in place.

An expiry sweep removes at most one eligible bundle and only its own pins.
A `proof pin count mismatch` reports inconsistent storage. The oldest
bundle blocks later expiry. Investigate the inventory before resuming
cleanup and keep the protected evidence intact.
Proof creation, expiry and relationship cleanup lock evidence runs in the
same order before changing their pins. A cancelled operation rolls back.
The separate evidence sweep decides when an unpinned run can be reclaimed.
Run `make ci-postgres` to check restart, permission revocation, transaction
rollback, shared pins and a refresh racing expiry.

### PostgreSQL service recovery checks

Run `make ci-postgres` to exercise a restart after indexing advances
beyond the selected V2 catalog. Recovery rebuilds the V3 candidate
from the selected publication and leaves the selection unchanged.
The fixture also interrupts a V3 activation and checks its identity
after reclaiming the work and retiring the schedule pointer. These
checks run in disposable databases on both profiles.

### PostgreSQL retention and restart

Run the offline migration before opening a schema 19 store. Allow time
for the migration to read existing catalog objects and rebuild pin and
service references. An interrupted upgrade rolls back with its version.
Schema 18 did not record historical catalog timestamps. Cleanup keeps
those generations until enough dated replacements exist to meet the
rollback policy.

The [retention tests](../../PLAN.md#phebs-92-proof-bundles-and-retention)
run in the disposable PostgreSQL fixture. Job counts resume from saved
progress. Schedule cleanup keeps two inactive schedules per repository
and stage, as well as current work and running leases. Age alone cannot
expire a schedule. Catalog cleanup checks relationship pins, selected
service views and shared members. Typed cleanup checks workspace ownership
and reader locks before removing files or control rows.

A partially collected V3 catalog stays hidden. Republishing the complete
generation can restore it in one transaction, even after restart. The
publisher validates the source, rewrites missing members and restores
all edges before the candidate becomes visible. Cleanup still releases
one edge per visit. Do not clear the collection flag manually.

A short sweep can mean that a pin, lease or rollback policy still protects
the remaining records. Review the reported cursor, scanned and deleted
counts, and logical and physical byte totals separately. Leave the cursor
and pin tables intact across restarts. A zero proof lifetime keeps proof
bundles and their pins indefinitely. Evidence maintenance remains independent.

### Generation scheduler boundary

Both backends run the generation scheduler. Use `make ci-postgres` to
exercise the PostgreSQL path on a disposable database. The
[scheduler comparison](../../PLAN.md#phebs-86-generation-scheduling-and-recovery)
covers restart between pages, lease recovery and lost commit responses.

A poll can find no work while schedules are pending. Check retry deadlines
and the number of running chunks sharing each repository's tokens. With
a stable queue and no competing claims or locks, PostgreSQL can skip a
blocked prefix in one poll. SurrealDB checks up to 512 schedules per poll
in each class. Starting at the front, allow one extra poll for each full
page of blocked schedules ahead of ready work. Keep polling after an empty
result. If a token becomes available behind the current scan position,
SurrealDB returns to the front after a claim or a short page, including an
empty page. Restarting the store also starts the scan at the front.

These poll counts assume the queue has stopped changing. Concurrent
workers may scan the same page. Inserting or retiring a schedule during
a scan can move work behind the cursor until the next pass. The 512-row
page limits what the client receives. SurrealDB can still scan and sort
the entire active class on each poll. For a slow idle queue, check the
size of the active backlog separately from archived schedules.

SurrealDB returns to the front after each successful claim so newly
eligible work there gets another turn. If the first 512 schedules remain
delayed, every claim behind them pays for that page again. In the
delayed fixture, each miss cost 513 calls and about 0.9 seconds under
the race detector. Starting at the front, draining N ready chunks
behind that page adds N × 513 calls, even when each claim takes only
two polls.

If service reconciliation fails after writing part of a catalog, retry
that catalog to resume from the saved position. A different catalog can
replace a failed repair after its worker leases have settled. An active
repair without a terminal failure still blocks replacement. The selected
service snapshot stays available while the new catalog is prepared.

SurrealDB rolls back unpublished changes in the same transaction that
installs the replacement. A failed rollback leaves the previous candidate
in place. If an older installation lacks a saved copy of an overwritten
row, finish reconciliation of the same catalog before replacing it.

With exact store accounting, the 512 mutation targets per transaction
include all rollback pages and the candidate update. If replacement
exceeds this limit, restart with fresh accounting, resume the same
catalog to completion, then retry the replacement. Leave service rows,
selected snapshots and schedule pointers intact.

Deleting a repository retires its service-state reconciliation, activation,
relationship-v3 and typed-index schedules. Pending chunks from those
schedules can no longer be claimed. A worker that already holds a lease
keeps its repository token until cancellation or stale lease recovery.
Recreating the same repository can therefore briefly leave less capacity
for new work.

T35.1 installs a reusable durable generation scheduler but registers no
production workload. Operators therefore do not configure a new worker or see
new product/API state yet. T36 and T37 may use the scheduler only by naming an
immutable repository/stage/generation plan and a closed CPU, IO, or memory
class; they may not enqueue one job per service.

One planner tick materializes at most 64 offset/length chunks. One worker holds
one chunk, one heartbeat, and its declared memory/descriptor budget. Repository
tokens cap cross-stage work even with multiple processes. A new generation
coalesces the current pointer without deleting history; an old worker is
allowed to finish computation but cannot commit through the final fence.
Retries create fresh attempt rows, cancellation consumes no attempt, and stale
leases return with lower deterministic priority than never-run and retryable
work. Attempt exhaustion affects only that chunk.

T40.R1 hardens this boundary after the neutral-21 wedge. Planner expansion,
stale-lease reaping, and worker claim/execution run as independent loops per
resource class, so one blocked store call cannot starve lease recovery.
Reap, claim, heartbeat, settlement, and exhaustion-callback store calls are
bounded by a per-call five-second context; the atomic expansion transaction
runs under the scheduler lifetime instead, so a slow fanout page is never
aborted and restarted from the same offset. An explicit SurrealDB conflict
abort replays the same fenced transaction at most 64 times and emits one
source-free operation/attempt diagnostic per replay. An ambiguous completion
or final-attempt retry response is reconciled against the durable chunk row
on a fresh bounded context: a chunk completed under the caller's own
claimant reports success, a chunk settled by another claimant stays fenced,
and a durably committed final-attempt failure reports exhaustion only for its
exact preserved claimant, so its terminal record is neither lost nor adopted
by a reaped worker. A transient heartbeat error is tolerated only until the
last durably confirmed heartbeat reaches the stale cutoff; only a definitive
lease fence cancels a running handler earlier.

The hard admission ceilings are 4,096 ordinals per chunk, 64 chunks per fan-out
page, 80,000,000 items and 1,000,000 logical chunks per schedule, eight active
stages and eight tokens per repository, and eight attempts. Process pools admit
at most 64 handlers, 8 GiB declared memory, and 4,096 declared descriptors;
each handler may declare at most 1 GiB and 256 descriptors. These are refusal
bounds, not capacity guidance.

#### Frozen lifecycle policy

Relationship cleanup separates its finite directory inventory from the number
of removals allowed in a turn. A large valid flat directory can therefore drain
over several turns; directories count as removals too. Current, rollback and
pinned publications remain protected. A deletion is followed by another actual
sweep before the owner reports fully drained, and errors retain any completed
deletion count. Catalog cleanup resumes an unfinished member drain without an
intervening empty cursor-reset turn. Ordinary deletion caps remain unchanged;
larger selected V3 rehearsal batches are not an operator configuration option.

Prospective V3's selected pressure-normalization check permits truthful
`durable-jobs` backlog in its fresh lower-bound row, as its later recovery and
restored checks already do. Every other owner must still be exact and drained;
job errors, missing evidence, and failed capacity or normalized-byte checks
still refuse completion. This avoids requiring independent resumable censuses
to finish on the same cycle. Ordinary lifecycle completion rules, deadlines,
deletion limits and the retained V1/V2 contracts do not change.

T35.2 froze the policy and T35.3 now installs its bounded controller and
`lifecycle.enabled` switch. Do not manually delete scheduler rows, catalogs,
publications, pins, or partial stages to resolve pressure.

Protection is evaluated before eligibility. Current repository, catalog,
service, source/search, and scheduler pointers are live roots. A stale
service's exact active generations remain rooted. Proof ownership is
transitive, active reader and worker leases protect their exact
generation, and current plus one prior complete generation forms the rollback
floor. A backup does not pin live data. No age, count, byte, or watermark rule
may override these protections.

| Owner | Default age | Default count | Independent byte/quantity metric |
| --- | ---: | ---: | --- |
| catalog generations | 30 days | 3 per repository | 64 MiB canonical JSON per repository |
| dark catalog-v3 generations | disabled | candidate + 2 prior per repository | separate exact logical, root, and content-addressed member bytes |
| source generations | 14 days | 2 per repository | 8 GiB encoded members per repository |
| search generations | 14 days | 2 per repository | 50 GiB filesystem allocated bytes per repository |
| observation namespaces | 14 days | 2 per repository | 20 GiB encoded members per repository |
| joint v2 observation generations | 14 days | current + 1 rollback per repository | separate 20 GiB encoded-member and 20 GiB segment-charged observation-byte ceilings per generation |
| resolver namespaces | 14 days | 2 per repository | 10 GiB encoded members per repository |
| relationship namespaces | 14 days | 2 per repository | 20 GiB encoded members per repository |
| dark relationship-v3 namespaces | 14 days | current + 1 rollback per repository | 20 GiB encoded repository/service members per generation |
| abandoned partial stages | 24 hours | 2 per repository/stage | charged to the owning artifact class |
| settled generation schedules/chunks | 7 days | 2 per repository/stage | row count only; no byte substitution |
| terminal rows in each existing durable job table | 30 days | 100,000 per table | row count only; no database-byte claim |
| current service tombstones | indefinite | disabled | precious incarnation/ABA fence |
| proof bundles | indefinite | disabled | released only by the explicit owner lifecycle |
| retired readers | final lease release | current replacement only | no age/count/byte policy |

For an unrooted identity above the rollback floor, any enabled matching age,
count, or byte limit makes it eligible, oldest first. Canonical JSON bytes,
encoded member bytes, filesystem logical bytes, filesystem allocated bytes,
and database row counts are separate metric kinds. They must not be added or
used as substitutes. If one byte metric is unavailable, only that byte rule is
disabled and the status remains visibly unavailable.

The future default is `lifecycle.enabled: true`. Explicit false disables
automated age/count/byte and pressure collection, but not safety admission,
roots, pins, leases, tombstones, or the existing independent
`proof_bundles.retention` lifecycle. The filesystem containing
`server.data_dir` uses allocated-byte watermarks: 80% begins accelerated
bounded collection, 90% refuses new derived artifacts and partial stages, and
admission resumes only below 75%. With lifecycle disabled, the 90% condition
refuses rather than deletes. Unknown capacity is reported unavailable and
refuses only new pressure-dependent T35 workloads.

A removed service must first commit its durable tombstone; only then may its
prior generation leave the live-root set. Proof pins and
active leases always win, even if disk remains above 90%. T35.3 rechecks all
roots immediately before collection and coordinates with backup.

The installed controller has fifteen owners, including five closed owners, and advances one owner per
turn through durable CAS cursors. A successful turn uses at most sixteen store
queries including four cursor operations, 64 candidate rows, sixteen deleted
rows, 256 filesystem stats, eight descriptors, and 1 MiB of bounded metadata.
The dark catalog-v3 owner additionally batch-opens at most one 32-MiB complete
generation before its atomic tombstone, then validates and advances one
at-most-2-MiB member on each restartable collecting turn; those content bytes
are not relabeled as lifecycle metadata.
Failure is local: the failed owner's cursor stays put while durable rotation
gives the next owner a turn. Ordinary backlog, errors, and capacity retry use
the five-second cadence; a completed unpressured cycle returns to one hour.
While capacity is `collect`/`refuse`, or after pressure until the existing
recovery latch proves a wholly exact-normal, error-free, drained cycle, the
serial owner-turn delay is capped at 250 milliseconds. Destructive store turns
share the index mutation lock, so online backup observes either before or after
a sweep.

The 250-millisecond value is a delay after the prior sweep finishes. It offers
at most four owner-turn starts per second before sweep duration, not four
completed turns. Each start performs the existing capacity gate check, timer
allocation, and in-memory status update; the host probe uses two `Lstat` calls
plus open, `fstat`, `fstatfs`, and close. These runner operations can occur at
20x the former pressure cadence until recovery clears the latch. The separate
per-owner limits above remain unchanged.

Catalog collection transactionally protects current, every service desired or
active catalog reference, and current plus two rollback generations. It scans
at most eleven candidates and deletes one immutable generation per turn;
authority-version claims remain. Generation-schedule collection protects the
current pointer and every running lease, then removes no more than fifteen
chunks plus an empty schedule. V3 service-state reconcile and activation plans
reuse this scheduler ownership; collecting a settled schedule removes its
non-running plan in the same transaction. Its wrapped key cursor reconsiders a
schedule after a lease releases.

Job maintenance covers all seven durable job tables. It deletes at most
sixteen terminal rows older than 30 days, performs a restart-resumable 64-row
physical census, and trims at most sixteen oldest terminal rows when the
lower-bound census exceeds 100,000. Concurrent queue writes mean census status
is `lower_bound`; each deletion still rechecks terminal status and finish time.
Pending, claimed, and running jobs are never candidates.

Source/search and resolver publications currently expose no separate
historical namespace to this controller. The observation owner protects its
current pointer, publishing marker, active cache leases, and one prior complete
generation. It first renames one eligible excess generation out of authority,
then removes at most sixteen regular files/directories per turn; every resumed
turn rechecks those roots and the lease before continuing. The relationship
owner remains exact empty until that pipeline registers publications. Proofs,
tombstones, readers, and crash-stage recovery retain their
explicit existing lifecycle and are never swept by analogy. A malformed owner
is `unavailable`, not permission to widen another collector.

The separate `observation-v2-generations` owner walks the closed `v2/`
namespace under the same backup/publication mutation lock. Its small root
protects current plus one rollback floor; a publishing marker protects its
exact stage and any sealed post-rename candidate. Exact cache leases and the
explicit proof pin providers outrank age, count, pressure, and
collection. One eligible generation or abandoned worker stage is renamed to a
closed `collecting-*` name before deletion. Each turn removes at most sixteen
known regular entries and resumes that collecting name after interruption;
unknown names, symlinks, special files, changed controls, or pin-provider
errors refuse. Its status is the standard bounded source-free owner result—no
repository, generation, path, source, or retained content is exposed.
Publication admission counts both `.stage-*` and `collecting-stage-*` names and
reserves the new stage plus marker before either is created, keeping the
74-entry namespace readable by archive and lifecycle after any interrupted
begin/restart. A cache lease pins its expected repository/generation from the
moment a cold open starts, before full filesystem validation completes.

Capacity admission opens and identity-fences the real data-directory
descriptor; a symlink or changing root is unavailable. Exact no-op indexing
returns before any check. A real whole-search rebuild first performs a
zero-byte hard-watermark probe, streams its already-required source census,
then reserves
`min(48 GiB, 3 × regular declared bytes + source encoded-member bytes)` before
starting `zoekt-git-index`. The completed stage is measured again: one shard
may carry at most 512 MiB logical bytes, one immutable generation at most 256
shards, 16,644 authority files, 48 GiB logical bytes, and 48 GiB allocated
bytes. Current plus one rollback generation may carry at most 96 GiB of each
byte kind, evaluated independently. These are prospective validation bounds,
not a fixed reservation charged to every repository. An unavailable capacity
probe may pass only the initial compatibility probe; the measured replacement
reservation fails closed.

Whole-search children explicitly use the go-git blob reader. The parent
removes every inherited `ZOEKT_DISABLE_CATFILE_BATCH` value and installs
exactly `true`; local shell state cannot silently select batch mode. Each
immutable `phebs-search-generation-receipt-v1` records `go_git`, exact files
offered, zero batch reads, fallback reads equal to offered regular placements,
shard/file counts, and separate logical/allocated totals. Verbose indexing
logs the same source-free mode and counters.

Whole-search publication retains immutable bytes under
`index/search-generations/<repository-hash>/<search-digest>/`. The flat
`index/*.zoekt` view is a hard-linked compatibility view for the shared zoekt
reader; `phebs-search-generation-root-v1` is the current/rollback lifecycle
authority. A transition marker exists before flat replacement. An uncommitted
database transition restores the previous complete generation. If the store
response and its immediate reread both fail, both controls remain: the next
retry or startup selects only the candidate or previous revision set matching
the durable repository row before it may build or roll back. A legacy whole
publication remains eligible for exact committed validation when a newer
marker matches neither durable revision; other recovery errors remain errors.
A committed whole-to-focused posture removes the whole-search root before the
focused publication becomes visible, releasing its immutable generations to
pin-aware collection. Online backup's exclusive index mutation lock waits for
publication/collection, then snapshots current flat authority.
A completed archive is an external snapshot and never pins live generations.

Allocated bytes in a generation receipt are the creation-host observation.
Every deep validation remeasures and enforces the current filesystem's 48-GiB
ceiling; a byte-exact stopped relocation may change `st_blocks` without
changing content identity. Logical bytes, member counts, digests, and shard
limits remain exact identity and policy fences.

The `search-generations` lifecycle owner advances one durable fair repository
cursor per turn. It protects current, rollback, transition candidates, and
active query leases, then rechecks those controls immediately before renaming
one stale generation to `collecting-*`. It removes at most sixteen regular
entries per turn and resumes after restart. Admission reserves eight partial-
stage slots and one namespace-growth slot. A 73-entry bounded recovery prefix
lets an older over-budget namespace drain one prior-process stage or stale
generation per turn. Known `.DS_Store` and AppleDouble regular metadata is
identity-rechecked and removed within the same budget. Symlinks,
special/unknown entries, changed identities, root movement, and active pins
refuse; after a repository is selected, that error cursor advances so a bad
namespace cannot starve healthy repository siblings. Search queries lease the selected
immutable generation until their final fence, so the collector cannot unlink
its retired immutable names while a query still binds them. Underlying mmap
retirement retains zoekt's existing reader-lease behavior.

#### Lifecycle operator status and recovery demo

Administrators can open Settings or request `GET /api/lifecycle-status` to see
the fixed `phebs-lifecycle-status-v1` snapshot. Authorization runs before the
source. The response is capped at 16 KiB and reports only enabled state, fixed
turn/watermark limits, the latest allocated-capacity class, and one latest
source-free result for each of the fifteen owners, including the real
`search-generations` and dark `catalog-v3-generations` and
`relationship-v3-namespaces` owners. The catalog-v3 owner adds
exact latest-turn `logical_bytes`, `root_bytes`, and `member_bytes`; other
owners report zero for those metric kinds. The response contains no cursor,
repository, generation, path, retained content, or raw error. A status request
does not run a turn, probe the filesystem, acquire the mutation lock, or read
the store; it copies the bounded in-memory monitor populated by normal
maintenance and index admission.

Only admitted prospective T42.2 V3 cleanup epochs use larger filesystem
batches: up to 1,024 observation-v2 removals and 64 search removals per turn.
Their status advertises a maximum of 1,024; every other owner still has its
16-unit cap. Ordinary serving remains at sixteen. The selected pending delay
is at most 250ms after each completed turn and checkpoint, not a throughput
guarantee. Retention, current/rollback roots and pins remain protected.
The reported query limit is a nominal scan-planning value, not an SDK-call
meter; selected store accounting separately charges actual submissions.
This profile is selected by authenticated launch wiring, not a user option or
an authority granted by status data. It establishes no ceremony pass.

Catalog-v3 lifecycle authority remains separate from v1/v2. Startup repairs
lifecycle metadata only for a complete strict-valid pre-lifecycle inventory
and refuses more than 64 such roots. Live backup validates every referenced
historical or partially collecting root/member under the existing exclusive
mutation lock and writes no durable pin. Restore repeats that repair and
validation before serving. Collection protects the candidate, every selected
or state-referenced root, and two newest prior roots; an atomic `collecting`
transition removes an eligible root from history before one member edge per
turn drains, with shared content deleted only by its last root. V3 state rows
and repository summaries remain precious across backup/restore; restartable v3
state plans are cleared on restore and reconstructed from the bounded surviving
rows. Indexed desired/active catalog references pin their historical roots.
Reconcile keeps the summary catalog-mismatched until its final CAS; activation
keeps each state prefix atomic with its matching summary and progress plan.
Immutable catalog members remain at most 512 rows, but each write transaction
reserves space for its controls: at most 511 changed state rows plus the plan
for reconcile/removal, or 510 plus summary and plan for activation. A split
member advances its scheduler position only after its final prefix; restart
uses the durable prefix and unchanged-state checks without repacking members.
The durable plan's read totals describe completed chunks, not all failed or
retried reads and not the ceremony's phase-wide attempted-work meter. The
production scheduler runs these workers for repositories with an explicit
service-catalog configuration; only the durable runtime selector makes their
results visible.

A new reconcile schedule can omit removal-only chunks when a bounded census
proves that all actual live service keys are present in the incoming catalog.
Creation rechecks that proof against the unchanged summary, prior plan and
candidate; final reconciliation requires the exact expected live-key set.
Explicitly removed or rejected services still pass through their ordinary
member updates. A real absent key retains the conservative removal scan;
invalid or inconsistent proof refuses. Existing running and repaired plans
keep their original layout. The census limits returned rows, not database
scan work across retained tombstones, and does not freshly recount tombstones.

The v3 read backend strict-opens the selected catalog root and summary before
serving state. A bounded verified cache retains at most eight roots and 128
decoded service members; concurrent cold fills coalesce, and an active detail
or search lease delays eviction through response validation and its final
authorization/authority fence. A current detail opens one service member;
stale detail may add one historical member. Inventory scans at most 500 ordered
state rows and opens only member ranges intersecting that scan. Continuations
are per-process HMAC-authenticated and bind page size, authorization context,
catalog/summary authority, seek incarnation, and the immutable member range.
Cache saturation with only leased entries refuses the new fill rather than
exceeding the bound. Malformed, partial, or unreconciled v3 never falls back to
v2. The shared HTTP, streamed HTTP, and MCP adapters preserve their existing
wire schemas; production routing selects the exact v2 or v3 backend recorded
by the repository-local runtime selector.

The retained source-free receipt at `spike/t354/results.json` binds T32.3's
synthetic 1,000/5,000-service profiles to production-path gates for catalog
churn, coalescing, interrupted stages, reader leases, proof-pin release,
80/90/75 pressure hysteresis, sweep/restart, and live backup/restore. It is a
mechanics receipt, not a supported-scale, SLO, completeness, or release claim.
The ordinary `make dev` cohort runs the default-on controller and exposes the
same Settings view without manufacturing old rows or bypassing root checks.

### Independent source-observation planning ownership

Whole-repository indexing commits the immutable repository source and search
controls before it invokes derived-pipeline callbacks. The selected
service-catalog, service-state, and service-search reconciliation remains first
at that callback seam. Go source-partition planning follows as an independently
owned `go-source-observation-plan` schedule. Once that one-item schedule is
durably enqueued, a later planning refusal cannot roll back, relabel, or rebuild
the already-current search generation. If enqueue itself fails before durable
ownership exists, the indexing callback remains retryable; the committed search
authority is still current, and a duplicate callback coalesces against any
ownership established by the earlier attempt.

Planning diagnostics expose only the following closed disposition, never a
repository, path, object ID, digest, child output, or raw error:

| Disposition | Operational meaning |
| --- | --- |
| `current` | The current observation publication already binds the committed source generation. |
| `active` | The exact planning target already has durable planning or compatible v1 execution ownership. |
| `failed` | The exact planning target settled with a closed terminal refusal or exhausted its bounded retries; no automatic same-generation census is created. |
| `enqueued` | A new one-item, generation-scoped planning schedule was durably committed. |

After an index callback, the process emits only
`observation planning: disposition=<value>`. Startup lists repository controls,
skips deleting, unindexed, and focused-analysis-unit repositories, and repeats
the same bounded enqueue check for each eligible whole repository. This repairs
a crash after source/search commit but before enqueue without opening source
members or Git objects. Startup emits only aggregate `current`, `active`,
`failed`, `enqueued`, and `unavailable` counts; `unavailable` means that the
bounded ownership check failed, without retaining or rendering its repository
or error. A nonzero `unavailable` count is the sole source-free startup signal
that those repositories require attention. Correct the underlying store/control
availability and restart or let the ordinary index callback retry; do not delete
a settled schedule or current publication.

The planning worker owns the expensive source-generation census through the
durable scheduler before it begins. It streams the existing bounded source
generation and writes the existing content-addressed source-partition v1 plan;
it does not start another zoekt child. The long census runs without the
repository mirror lock. For an A→B→A return, the worker fully validates and
pins the historical observation generation against lifecycle collection before
acquiring transition locks. A short final transition acquires the exclusive
index/lifecycle mutation fence and briefly probes the repository mirror lock.
If the mirror is busy, planning releases the exclusive fence and retries; this
cannot form a lock cycle with either index publication's repository-then-shared
order or lifecycle's shared-then-repository order. After both locks are held,
the worker renews the exact chunk lease, confirms the historical manifest
control when applicable, and rechecks both the exact committed source
generation and still-active planning schedule before it may stage observation
execution. A newer commit therefore supersedes stale work, and a stale worker
can neither change the prior complete observation pointer nor contribute a
failure to the newer schedule.

Cancellation releases the planning chunk for later work without consuming an
attempt. Heartbeat or lease loss cancels the handler and grants it no terminal
store write. Reaping binds release to the exact stale heartbeat selected, so a
later successful renewal wins rather than being revoked by old evidence; that
reaper fence and the final exact-lease renewal decide subsequent ownership.
Transient owned failures retain the scheduler's bounded retry behavior. A
closed `limit` or `invalid` pipeline refusal instead settles the exact chunk
terminally, creates no retry successor, and remains visible as `failed`; a
same-source callback returns that disposition rather than repeating the tree
census. Exhausting the bounded transient attempts has the same settled
same-source posture. A genuinely newer source generation receives its own
target. If A returns after A→B→A, the recovery schedule identity also binds
the prior schedule digest, so the re-current A work is distinguishable from
its settled pre-B history.

This ownership split changes no observation execution bytes. Existing
`phebs-source-partition-manifest-v1` plans and current
`go-source-observation` schedules remain strict-readable and continue through
the existing CPU handler. The new IO planning handler only produces or reuses
that v1 input and then hands work to the same execution/publication path. The
long census writes a unique hidden plan stage. Cancellation or a stale final
fence removes only that worker's stage; after the exact fence, the durable
publication marker precedes an atomic same-parent move into the
content-addressed plan path. A stale creator therefore cannot delete a
replacement worker's adopted plan. An interrupted observation stage moves into
the existing bounded lifecycle `collecting-` namespace; if its marker names
current authority, only the marker is cleared and the current generation stays
in place. Before that move, a process-local build fence blocks new v1 handlers
for the exact stage and waits, without the mirror or mutation lock, for every
already-admitted handler to return. Every v1 handler registers before opening
the canonical stage, so an admitted writer drains before rename and a later
writer cannot create a member beneath the absent canonical parent. The
lifecycle owner accepts multiple
bounded `collecting-` generations; closed ordinal suffixes distinguish repeated
pre-publication incarnations of one content generation. Because the rename has
already removed those paths from authority, lifecycle can drain them
deterministically from a newer marker even before the repository has its first
`current.json`, while existing reader pins still outrank deletion. Ordinary plus
collecting generations remain capped at 64. If neither pointer nor marker can
recover the repository identity, lifecycle counts the bounded collecting
inventory as inspected but retains it without advertising perpetual pending
work; a later marker restores pin-safe cleanup authority. A crash-shaped extra
collecting incarnation is drained before an ordinary-only over-limit state is
refused. Once v1 execution owns a plan, the existing settled-only cleanup
posture remains, and every owned planning run now also performs one bounded
schedule/lease-fenced collection pass over that repository's
`observation-plans/` namespace before its census. Collection removes at most
eight superseded plan directories, crash-orphaned staging directories, or
schedule/planning binding controls per pass after examining at most 512 names;
the namespace is closed and each removal advances the bounded scan, so repeated
passes cannot strand an artifact behind a fixed first window. It protects live
registered staging directories, both current planning and execution schedules,
the recovery identities a concurrent enqueue may mint, the current publication
pointer and marker, and any in-process build. The collector renews the exact
chunk lease and confirms all authority inside the same short namespace-mutation
fence used by binding publication and build/stage admission. Authority movement
or lease loss aborts before retirement. Eligible directories are renamed into
a closed collecting namespace under that short fence and recursively drained
after it is released; a crash leaves a bounded restart-visible drain name.
Any collector refusal keeps the owned planning turn retryable rather than
admitting more derived bytes behind an unproved namespace.

That writer fence adds two short process-local mutex operations to every v1
CPU-handler turn (registration and release), holds no mutex across the work,
and adds no per-chunk store or source-control read. Stale-stage quiescence polls
only the process-local admitted-handler count while existing writers drain.

The steady-state planning-ownership path reads bounded controls only: the
at-most-8-MiB source root, at-most-8-MiB observation pointer/manifest and
planning binding controls as applicable, plus generation-schedule point state.
It performs no source-member scan, Git tree census, Git-object read, parser
work, or child process. Startup adds one repository listing and that same
per-eligible-repository control envelope, retaining counters rather than raw
errors. Actual planning is one IO-class chunk with one repository token, at
most five attempts, process concurrency one, and a declared 256-MiB memory / 8
descriptor budget. Its source-partition v1 work remains capped at 16,384
members, 4,096 blobs and placements per member, 64 MiB per member, 4 GiB each
of declared unique-blob and encoded-member bytes, and 8 GiB of temporary spool
bytes. The T40.3 `phebs-source-partition-superroot-v2` contract (not yet the
production planning path) retains every one of those per-member bounds and
evolves only the generation ceiling: at most 16 independently v1-bounded
segments, 16,384 aggregate members, and 64 GiB each of aggregate declared and
encoded bytes, every limit checked before growth and refused under the closed
`aggregate_segments` or generation-byte dimensions. A v2 build may first
fully validate a prior super-root, canonically hash each new member without
materializing it, and hard-link an exact prefix/summary/digest match; explicit
reused/written member and byte counters prove physical reuse, and corrupt prior
authority refuses rather than becoming input. A current publication also invokes the unchanged resolver-enabled
relationship reconciliation seam: bounded catalog/service-state pages and
resolver/current-root controls, with at most one existing relationship-schedule
enqueue. No observation member or source blob is read on that callback path.
Those are refusal bounds, not a supported-scale or latency claim.

T40.4 adds a non-authoritative hierarchical observation stage for the next
migration step. Its small v2 root binds the exact source-partition super-root
and at most sixteen independently validated observation segments. Each segment
retains the existing canonical member, record, unsupported-reason, and
content-addressed observation formats and admits at most 250,000 records; the
root therefore admits at most 4,000,000 records while retaining the existing
20-GiB aggregate encoded-member and segment-charged observation-byte ceilings.
Object counts and bytes are charged per segment: identical objects hard-linked
into two segments remain two logical charges and are never mislabeled globally
unique.

Cold construction requires a completely validated source super-root, reads
each non-reused source member once, writes the root last, and performs a final
complete self-validation. A restart revalidates complete segments, reuses them,
and rebuilds only missing or invalid segments. A completely validated prior v2
stage may supply exact hard-linked member and observation bytes; the builder
reports read, parsed, reused-member, reused-observation, linked-byte, and
written-byte counters. One keyed lookup binary-selects a root prefix range and
opens one segment control, one bounded member, and at most one object. Complete
validation holds at most one segment's 250,000-name object inventory rather
than a generation-wide 4,000,000-name map. An exact-root cache performs the
cold validation once; subsequent leases perform no filesystem reread and pin
only that exact stage digest.

These v2 bytes are not current production authority. No worker, pointer,
startup recovery, backup/archive path, lifecycle collector, or product reader
selects them in T40.4. T40.6 owns those mutations after their recovery and
retention gates can understand both v1 and v2. The 4,000,000-record envelope is
a source-free admission bound selected from the frozen 262,144-blob semantic
profile, not a supported-scale, latency, or release claim.

T40.6 supplies that authority as a separate joint v2 plane without changing
the v1 product pointer. `BeginInventoryPublicationV2` writes a marker before
corpus work and returns closed `source/` and `inventory/` stage directories.
Completion fully validates the source super-root, observation inventory, and
their cross-root binding, reruns the durable worker fence, seals the candidate
in the marker, same-parent-renames the stage, advances current/rollback, and
clears the marker. A stale worker cannot publish. Startup holds the existing
exclusive mutation lock, completes only a fully validated staged or already
renamed candidate, and otherwise leaves the prior root unchanged. An exact
worker may retire an incomplete stage to `collecting-stage-*` and mint a clean
transition; the lifecycle owner drains the retired bytes later rather than
performing recursive deletion under the publication fence.
Republishing the exact current generation returns the unchanged root, including
its existing rollback floor; a same-generation reference mismatch refuses.
After that exact collision is durably committed and its marker is cleared, the
redundant live `.stage-*` is renamed to `collecting-stage-*`; the lifecycle
owner drains it later, so successful completion leaves no live partial stage.

### Partitioned extraction execution

T40.10 registers sparse T40.8 partitions as ordinary durable generation work
under the dedicated `extraction` resource class. The process runs two class
workers, but every schedule reserves one repository token because the selected
Git-object reader holds that repository's exclusive content lock. A worker
heartbeats before waiting for the source lease; its unchanged five-minute
execution deadline begins only after that lease and lock are acquired. A lost
lease or cancellation installs no result. The final attempt may install only a
source-free exhausted result after the scheduler has atomically settled it.

Each domain owns one invisible partition run with its exact T40.9 plan digest
and candidate-manifest digest plus admitted aggregate fact, row, and reference
limits. Active runs are pinned against the legacy 24-hour staged-run sweep. A
candidate replacement aborts and unpins only an active run bound to the old
candidate; a sealed historical run stays `staged` and sealed so exact A→B→A
reactivation remains possible. Successful publication seals the run and swaps
one atomic `extraction_domain_root`; the prior domain root remains authoritative
after retryable, terminal, stale, cancelled, or incomplete work.
T40.11 owns selected/rollback lifecycle and archive policy for these roots and
runs, so administrators should not delete their private controls manually.

Ordinary completion writes one bit to a private, at-most-4-KiB durable bitmap.
Only the final bit causes a single ordered read of at most 490 bounded result
controls and the complete T40.9 root pass. On restart, exact active work or a
fully current settled generation is recognized from reread candidate and
observation references plus pointer-sized execution controls before full
candidate/source/observation validation. This hot reuse performs no Git,
extractor, candidate-member, sparse-index, or evidence append work. A changed
reference, missing pointer, or malformed binding falls closed into the strict
planning path; it never reuses approximate authority.

A present typed input carries one private, digest-bound source-scope control for
every admitted document. Each sorted entry contains the canonical path, full
SHA-256 path identity, immutable Git object ID, and declared size. The scope is
capped at 262,144 entries, 16 MiB of path bytes, 48 MiB per domain, and 256 MiB
per generation. Its
worker reads that control once, reads the selected SCIP index exactly once, and
uses logarithmic lookup to open only SCIP-requested admitted blobs without
reopening a candidate member. An unsafe, absent, out-of-scope, tampered, or
oversized document scope refuses. A deterministic extractor or staging refusal
is first installed as a closed zero-total `terminal_refusal` result and included
in the nonpublishing terminal root; only then does the worker return terminal
status to the scheduler. Private error detail never enters that result.

#### Partition failure diagnostics (T47.2b, opt-in)

That invariant is why a partition refusal can be honestly uninformative: the
receipt projection keeps raw child diagnostics out of the durable job error, so a
staging failure that the classifier cannot name is recorded as
`classification=unknown` and nothing retained distinguishes an evidence append
from a receipt read or a reservation check. `PHEBS_PARTITION_FAILURE_DIAGNOSTICS=1`
is the deliberate, opt-in exception. It writes the full private error chain to the
standard logger at the partition boundary, immediately before the refusal closes
over it, prefixed `partition diagnostics: stage=<stage> failure=<chain>`.

The durable result and the receipt are **unchanged in both states**: private
detail still never enters either, and the gate adds no classification, retry,
refusal, authority or publication behavior. It writes to the serve log only, so
its output is as sensitive as the log it lands in.

**How this relates to the two neighbouring conventions, stated plainly because it
diverges from both.** The house mechanism for bounded pipeline diagnostics is the
`diagnostics:` configuration block documented under "Pipeline diagnostics" above,
whose `jobs`, `candidates`, `extraction` and `extractor_details` components are
enabled in config and require a restart; this gate is an environment variable
instead, so it is not a `diagnostics:` component and does not appear in that
block. Its restart posture matches — the value is read once at process start —
but its surface does not, and whether it should become
`diagnostics.partition_failures` is an open consistency question, not a settled
one. Second, those receipts exclude "source paths, source samples, blob content,
handler error text, credentials, and child stdout/stderr" by rule, and "Closed
pipeline refusals" below records that repository names, paths, object IDs,
digests, child output and raw errors are not part of the refusal projection.
`classification=unknown` is therefore the designed behaviour of a closed
projection rather than a gap in it. This gate emits exactly the excluded class —
raw error text — and is the only place in the product that does so, which is why
its log inherits that sensitivity rather than being ordinary diagnostics output.

Bounds and posture, all measured rather than assumed:

- **Off by default, and provably silent.** With the variable unset or set to
  anything other than exactly `1`, a boundary failure logs zero bytes. Verified
  end to end through the environment, not only by mutating the package variable:
  unset, `0`, `1` and `true` give off, off, on, off.
- **Read once at process start.** The value is captured when the package
  initializes, so toggling it needs a restart; it cannot be flipped on a live
  serve.
- **2,048 bytes per failure, not per line.** The chain is truncated to 2,048
  bytes. A chain containing embedded newlines spans that many physical log lines
  — one 2,000-byte chain with 400 newlines produced 400 lines — so the bound is
  on bytes retained per failure, and the line count follows the error text.
  Truncation slices bytes, so a chain cut mid-rune can emit invalid UTF-8.
- **Bounded per failure, unbounded per run.** Each partition boundary failure
  logs once. Nothing caps the number of failures over a long-lived serve, so
  this is a diagnosis-run switch, not a steady-state setting.
- **Weaker log hygiene than the verbose-index switch.** "Verbose index
  diagnostics" above splits child lines longer than 64 KiB into bounded continued
  records and replaces invalid UTF-8 before logging. This gate does neither: it
  hard-slices at 2,048 bytes and can emit a mid-rune cut. That is a divergence
  from the house treatment of forwarded child output, recorded here rather than
  papered over.

Enable it only for a run whose log is retained under the same custody as the run
itself, attribute the failing staging operation, and disable it afterward. It is
a diagnostic surface, not a product surface: no API, MCP, schema, receipt or
evidence field carries its output, and its absence changes nothing an operator or
consumer can observe.

### Shared source-observation progress and neutral demo

Whole-repository indexing publishes one immutable Go source-observation
generation under `$DATA/observations/`. Each complete generation now binds a
`phebs-observation-operation-receipt-v1` containing only scalar mechanics:
unique admitted blobs, source reads incorporated into successfully published
members, distinct parsed and prior-generation-reused observations, observed
and unsupported blob counts, and a sorted closed unsupported-reason census.
For a complete receipt, `unsupported_reasons` is always an array; a generation
with zero unsupported blobs returns `[]`, never `null`.
The receipt contains no paths, object IDs, source samples, or raw errors.
Failed or interrupted attempts remain visible through scheduler counters and
are not mislabeled as successful-publication reads.

An authorized caller can inspect one exact repository with either transport:

- `GET /api/observation-progress?repository=<canonical-repository>`
- MCP `get_observation_progress` with the same repository input

Both invoke the same `phebs-observation-progress-v1` service and return the
same closed state: `current`, `building`, `failed`, `stale`, or `unavailable`.
The response includes exact source/publication/schedule generation digests,
bounded partition counters, publication totals, and the operation receipt.
A generation created before T36.4 can report `legacy_unavailable` receipt
state; it never becomes an invented zero. The encoded response is capped at
64 KiB.

Repository visibility and current indexed authority are resolved before the
progress reader touches any source, publication, schedule, or count. The
reader repeats source, observation pointer, publishing marker, durable
schedule, repository, and visibility fences before emission. A denied or
deleted repository is indistinguishable from absence and invokes no progress
read.

For observation and relationship schedules, a failed attempt with a later
attempt at the same offset in the same schedule is retry history. When
several offsets fail terminally, the failure report selects the highest
terminal attempt number, then the lowest offset. Only a validated refusal
can supply the classification. Raw worker errors stay private.

If an observation schedule exhausts its attempts, the prior complete
publication remains current. Reconciliation keeps already validated staged
members and creates a domain-separated recovery schedule identity bound to the
same target publication and the terminal schedule digest. It never reactivates
or resets the settled schedule row. Recovery workers retain the T36.3 exact
schedule and source-generation checks before currenting.

Warm current progress acquires the shared validated cache and performs two
repository point reads, two source-control reads, three pointer reads, two
marker reads, four schedule point reads (initial and final checks for both
planning and execution), bounded encoding, and short cache
bookkeeping. It opens no Git child, reads no source/member/observation bytes,
parses nothing, and takes neither the lifecycle mutation lock nor the
publication transition mutex. Cold cache fill performs one complete T36.3
validation pass. One provisional current-generation entry pins lifecycle
identity and shares that pass among concurrent readers. Cancellation or a
failed open removes the provisional entry so a later request can retry; it is
never cached as a valid publication. Atomic replacement of a mutable pointer
and a crossed pointer/cache snapshot return conflict/stale, while stable
malformed controls and immutable publication corruption remain fail-closed.
Authorized 500 responses expose only the fixed control, publication, planning,
schedule, or response projection stage; they never expose a raw cause, path,
repository/source identity, or publication content. A planning-owned read
additionally opens one bounded planning binding; a v1 building or failed read
additionally opens only the bounded
partition-plan manifest. A current reconcile performs one strict schedule point
read and removes the bounded derived plan and binding controls only after that
schedule is durably settled. Search, extraction, scheduler polling, backup, and
lifecycle costs otherwise retain their T36.3/T35 bounds.

The retained [T36.4 receipt](../../spike/t364/results.json) deterministically
parses one neutral Go content identity once and projects it independently to
gRPC caller, Thrift caller, Kafka producer, and Kafka consumer adapters. It
binds named production tests for publication, recovery, cache cost,
authorization, HTTP/MCP parity, backup/lifecycle, and adapter parity. It is a
mechanics demonstration only, not accuracy, completeness, supported scale,
SLO, migration, decommission, extractor-promotion, or release evidence.
`GATE2-V2` remains `NOT_ESTABLISHED`.

### Thrift field-zero development walkthrough

This retained specialized walkthrough is no longer part of `make dev` or
`make dev-api`. An explicit developer invocation may set
`PHEBS_THRIFT_FIELD_DEMO_REPO` to the committed
`docs/fixtures/thrift-field/t225-thrift-field-demo.bundle`. The server accepts
only that clean absolute bundle name, adds it as a generic Git source, and
enables `provisional_thrift_field_extraction` for that process. The bundle then
uses the ordinary sync → zoekt index → extraction path; it is not an HTTP or
UI proof-logic adapter. Ordinary `phebs serve`, operator configuration, and
release defaults remain unchanged and dark.

To exercise the path after starting that explicit invocation:

1. Use the logged first-run setup token if necessary, and wait for the
   `t225-thrift-field-demo.bundle` repository to show an indexed revision on
   **Repos**.
2. Open **Impact**, select **Field**, choose **Thrift**, and enter:
   `contract_scip_package_v1_5e8be5dc2df626800c5990885b6313c96246c7d7822864bb44be094edc1d7783`,
   `health.Meta_Health_Result`, and field number `0`.
3. Build the report. The resolved row is protocol `thrift`, domain
   `scip-thrift-field`, exact tier, and links to `consumer/use.go:6` at
   fixture commit `050c2c5204b24c1968f887310774eee57c46be57`.
   Analysis scope & gaps includes the complete visible
   `scip-thrift-field` coverage row; field 0 admits no other registered field
   domain.

The fixture's `receipt.json` pins its repository commit, bundle and index
digests, two-document/two-occurrence census, canonical identity, and citation.
Its `index.scip` is an authored rule needle whose asserted symbol shape is
separately checked against the T22.2 real-indexer fixture. This walkthrough
demonstrates routing, exact citation, and the digest-bound thriftrw join only;
it is not evidence of completeness, runtime use, compatibility, or extraction
accuracy.

Every query answer over this evidence cites a deterministic coverage
certificate (`coverage-certificate-v3`): the caller's visible repositories
with their indexed revisions, each domain's exact latest published run (run
id, extractor, commit, freshness, protocols, complete source-scope counters and
digest, candidate/exclusion accounting, unresolved/assertion/atom counts, and
gitlink boundary state), its latest extraction attempt (id, input revision,
extractor, status, and failure), latest durable outcome and bounded receipt,
and SCIP index availability. Immutable retained proof bundles keep their
original v1/v2 certificate bytes and remain readable through version-aware
canonical decoding.

Submodule pointers (gitlinks) are repository boundaries, not blobs of the
containing repository: the trusted corpus walker records each one — a count,
a domain-separated digest over every sorted `path`/object-id record, and a
bounded display-safe path sample — into the run's coverage manifest, and
never clones, traverses, searches, or attributes their content to the parent
repository. `corpus_file_count` remains the count of regular blobs. Runs
published before boundary accounting carry no `inventory_policy` marker;
their boundary status is **unknown**, never zero, and the worker replaces
them on the next extraction job even when commit and extractor version match.
The Atlas coverage certificate table shows each run's boundary state
(`N gitlinks` or `unknown`), its bounded path sample, and whether that sample
was truncated. Unknown inventory-policy versions fail closed as `unknown`.
The published failure list is retained in the shape for exactness but is empty
under the atomic publisher, which refuses partial failures. SCIP availability
is current only when the reporting run matches the indexed revision; stale
protocol coverage yields `unknown`. A failed replacement keeps the prior
publication query-visible but records the newer attempt as `aborted`, including
same-commit forced runs and extractor upgrades; killed staged attempts become
`aborted` when swept. The certificate contains no wall-clock field. It never
queries, names, or counts a repository the caller cannot see. The query API
embeds this complete certificate in every proof bundle.

The opt-in registers six read-only query endpoints when the Buf startup probe
succeeds (the first five remain available when compatibility is unavailable):

- `GET /api/find_operation_consumers?operation=/scope.Service/method`
  returns exact-object `CALLS_OPERATION` assertions from both registered
  consumer domains (`grpc-consumer` and `thrift-consumer`); a domain with no
  published run for a repository contributes an honest no-run coverage row,
  never an error.
- `GET /api/find_proto_field_references?lineage=<id>&message=<full-name>&field_number=<n>`
  resolves the canonical field identity in the `scip-proto-field` domain
  and remains protobuf-only.
- `GET /api/find_field_references?lineage=<id>&message=<full-name>&field_number=<n>`
  resolves the same stable identity across every registered field-reference
  domain whose protocol admits `n`. Field `0` selects Thrift; a common
  positive field can return separate protobuf and Thrift rows, each retaining
  its exact predicate, domain, run, and citation.
- `GET /api/find_kafka_topic_usage?topic=<literal>` returns exact-object
  `PRODUCES_TO_TOPIC` and `CONSUMES_FROM_TOPIC` assertions for one topic
  spelling (validated by Kafka's own naming bounds), and the bundle always
  carries `unresolved_census`: per-plane counts of supporting source sites on
  `UNRESOLVED_KAFKA_*` assertions for every frozen shape class, zeros included,
  plus independent producer/consumer published-run counts that say whether
  those zeros were measured. Counts are gathered through bounded
  authorization-scoped per-plane queries; clipped planes are explicit lower
  bounds. The census is topic-independent by construction — a non-literal
  topic cannot be matched to any literal — while whole-file extraction gaps
  remain in the coverage certificate. The endpoint never makes a completeness
  claim.
- `GET /api/list_kafka_topics` (capability `kafka-topic-inventory`) composes the
  topic overview the per-spelling query cannot: it enumerates every distinct
  source-spelled topic in scope across the admitted Kafka planes and returns one
  immutable `list_kafka_topics` proof bundle whose `topic_inventory` annex holds
  the composed rows plus each plane's separate publication, coverage and quality
  state. The bundle carries no assertions and no evidence atoms, because an
  overview row names a topic rather than a source site, so its citations are
  exact assertion identities plus the pinned evidence commit and the per-site
  spans stay with `find_kafka_topic_usage`. A plane no admitted recipe publishes
  is `unavailable` at its plane row, on the census and on every topic row, while
  an admitted plane that found nothing for one spelling is `none`, a measured
  zero; the two are never collapsed, so a producer-only admission cannot make
  consumer zeros read as measurements. Each admitted plane names its own frozen
  site-coverage card and what that card leaves unmeasured. One bounded prefix
  query per published plane and run feeds the composition, and a clipped scan or
  a clipped row list marks the inventory incomplete and names what clipped, so no
  lower bound reads as a corpus total.
- `GET /api/topic_inventory/{id}?page_size=<1-100>&cursor=<opaque>` presents one
  page of that immutable bundle. `id` is the content address
  `list_kafka_topics` returned, `page_size` defaults to 50 and is bounded at
  100, and `cursor` is the checksummed continuation from the previous page of
  the same inventory. Every page re-authorizes the repositories the bundle cites
  and re-verifies its canonical bytes, so a caller that lost access to a cited
  repository gets a 404 rather than its rows, and a cursor minted for another
  inventory is refused. Paging re-reads the persisted bundle and never rescans
  the corpus. Both routes are admitted only by the provisional extraction
  switches: a binary admitted solely by released Kafka planes still serves
  exactly `find_kafka_topic_usage` and bundle reads, so the T55.3/T56.3 release
  evidence keeps describing what that binary serves, and T57.3 owns promoting
  the inventory onto its own measured Topics claim.
- MCP `list_kafka_topics` and `read_topic_inventory` expose the same composition
  on the same admission boundary. Both return one bounded report page rather than
  the raw bundle, because an agent's context window is better served by at most
  100 rows plus the content address and cursor needed to continue:
  `list_kafka_topics` composes the inventory and returns its first page, and
  `read_topic_inventory` pages an already-composed one by `bundle_id`. The
  paging tool is annotated read-only; the composing tool is not, because it
  persists one immutable bundle. Neither is listed under a released-Kafka-plane
  admission, and registration refuses them even if a caller supplies the
  boundary alongside that restriction. There is no UI for the inventory yet:
  that needs Ben's routed presentation handoff.
- `GET /api/get_extraction_coverage?domains=<comma-separated-domains>` returns
  coverage only; omitted domains select these ten domains: `grpc-caller`, `grpc-consumer`,
  `kafka-consumer`, `kafka-producer`, `proto-contract`, `scip-proto-field`,
  `scip-thrift-field`, `thrift-caller`, `thrift-consumer`, and
  `thrift-contract`.
- `POST /api/check_contract_compatibility` accepts a canonical `lineage` and
  `before`/`after` arrays of `{path,content}` `.proto` files. It runs Buf's
  `WIRE` policy and joins affected field identities to visible
  `REFERENCES_PROTO_FIELD` evidence.
- `POST /api/check_wire_compatibility` (MCP `check_wire_compatibility`,
  capability `wire-compatibility`) accepts the same request and returns only
  the Buf verdict: violations, affected field identities, the before/after
  input digests and the run provenance. It reads no store, repository,
  field-reference evidence or proof bundle, so any authenticated caller sees
  only what its own request supplied. It runs in the same single sandboxed Buf
  child per request, with the same input limits and refusal statuses. The
  v0.3.30 package enables this check through its signed WIRE Buf record.
  Buf reports every singular↔repeated change as breaking, including string and message changes
  that protobuf documents as wire-compatible.

  **Historical selections.** The following records, binary bindings and dates
  describe earlier releases. For v0.3.30 use the records in the package and
  follow the [current expiry guidance](#pack-release-status-expiry-suspension-and-rollback-t484).

  **Five released claims with Atlas MCP (T49.4).** This release used
  `spike/t494/release/{selection,artifacts}`. The selection holds Thrift
  contract 1.0.2, producer 1.0.5, consumer 1.0.4, Topics 1.0.3 and Buf
  WIRE 1.0.2, and admits only the binary built from `75803641`
  (`sha256:e6987616…`).

  - Contract Atlas is now served over MCP as well
    (`search_contract_operations`, `get_contract_operation`).
  - This selection supersedes the T53.3 re-bind selection.

  **Five released claims for one binary (T53.3 re-bind).** Use
  `spike/t533r/release/{selection,artifacts}`. The selection holds Thrift
  contract 1.0.1, producer 1.0.4, consumer 1.0.3, Topics 1.0.2 and Buf WIRE
  1.0.1, and admits only the binary built from `2467bd17`
  (`sha256:8aabade0…`). It supersedes the T49.3 selection, which lacks WIRE.

  - Each release_id revokes only its own surface.
  - WIRE expires 2027-01-10, and the others expire 2027-01-12.

  **Released Thrift declarations with Kafka and Topics (T49.3).** Use
  `spike/t493/release/{selection,artifacts}`. The selection holds Thrift
  contract 1.0.0, producer 1.0.3, consumer 1.0.2 and Topics 1.0.1, and admits
  only the binary built from `2467bd17` (`sha256:8aabade0…`). It supersedes
  the T57.3 selection.

  - Thrift admits Contract Atlas (`/api/contract_atlas`, `/contracts`) over
    `thrift-contract` alone.
  - Revoking `rel-phebs.thrift.contract-1.0.0` withdraws only Atlas.
  - All four records expire on 2027-01-12.

  **Released Kafka planes with Topics (T57.3).** Use
  `spike/t573/release/{selection,artifacts}`. The selection holds Topics
  1.0.0, producer 1.0.2 and consumer 1.0.1, and admits only the binary built
  from `dc7632ee` (`sha256:256a85f4…`). It supersedes the T56.3 selection,
  which loads only on `41da6187`.

  - Topics adds `GET /api/list_kafka_topics`, `GET /api/topic_inventory/{id}`,
    the MCP tools `list_kafka_topics` and `read_topic_inventory`, and the
    `kafka-topic-inventory` capability.
  - Revoking `rel-phebs.kafka.topics-1.0.0` withdraws only the inventory.
    Revoking either plane withdraws that plane and Topics, and startup logs
    `release selection: phebs.kafka.topics withdrawn: …`.
  - All three records expire on 2027-01-11.

  **Released Kafka planes (T56.3).** Use
  `spike/t563/release/{selection,artifacts}`. The selection holds consumer
  1.0.0 and producer 1.0.1, and admits only the binary built from `41da6187`
  (`sha256:9dc0ad09…`). It supersedes the T55.3 producer-only selection,
  which loads only on `71924817`.

  - Revoking one release id withdraws only that plane. The other keeps
    serving, and the census names the withdrawn plane unavailable.
  - Both expire on 2027-01-11.

  **Released Kafka producer (T55.3, release 1.0.0).** Point
  `release_selection` at `spike/t553/release/{selection,artifacts}` with the
  same key. The record admits only the binary built from `71924817` with
  `go build -trimpath` (`sha256:8c02e391…`).

  - The server then serves `find_kafka_topic_usage` over the
    `kafka-producer` plane only, with the consumer plane named unavailable,
    plus `proof_bundles/{id}` reads.
  - Revoke `rel-phebs.kafka.producer-1.0.0` to suspend it.
  - It expires on 2027-01-11.

  **Released admission (T53.3, release 1.0.0).** The surface can run with no
  experimental switch, admitted by its signed record:

  ```yaml
  release_selection:
    path: "<repo>/spike/t533/release/selection"
    artifacts_path: "<repo>/spike/t533/release/artifacts"
    keys:
      - id: "ben-phebs-release-2026-10"
        public_key: "S1sOhc+R4AZVKlmSMWfSYmZWhPcvD9KcTUfrGzf1sqE="
  ```

  - **Binary.** The record admits only the binary built from commit
    `e485fc36` with `go build -trimpath` from a clean clone
    (`sha256:837b0f0f…`). Any other build refuses startup.
  - **Concurrency.** At most 4 checks run at once, and others wait up to
    5 s before a retryable 503.
  - **Suspension.** Add `rel-phebs.protobuf.wire.buf-1.0.0` under
    `release_selection.revoked` and restart.
  - **Expiry.** The release expires on 2027-01-10. Revalidate it on any Buf,
    `WIRE` policy, verdict-code or input-limit change.
  - **Signing.** New records are signed with `phebs release-sign`, run by the
    binary being released.

The same opt-in registers the read-only contract-impact report surface and
advertises `contract-impact-report` in `/api/version`'s `capabilities` array
to authenticated callers. `/api/version` remains always-open for deployment
and client compatibility checks, but its anonymous response omits the entire
capabilities array so experimental feature and sandbox state are not disclosed.
`GET /api/contract_impact_report` accepts either one canonical `operation`, or
the complete `lineage`, `message`, and explicitly present `field_number`
identity. An explicit `0` is a Thrift field; omission is not treated as zero.
Field reports use the same per-pack fan-out as `find_field_references`. `POST` accepts
the compatibility request above and is registered only when the Buf probe
succeeds; that state also advertises `contract-compatibility`. A successful
response is `contract-impact-report-v2`: the proof question,
`resolved_evidence`, `matching_call_evidence`, and `extractor_abstentions`
source rows, optional Buf
classification, every visible repository/domain coverage state, the complete
canonical coverage certificate, and the existing caveat. The conclusion names
the exact certificate digest and says only what was found within the stated
evidence scope. A bare operation query is deliberately a union across the
declaration-proven caller and legacy name-matching planes for both protocol
packs; every evidence row therefore carries its exact extractor domain,
protocol, classification, and lineage so equal protobuf and Thrift operation
spellings remain distinguishable. Empty evidence never establishes absence.

Authenticated `/api/version` responses advertise `contract-caller-map` when
the exact Caller Map service, page route, and exact-range citation route are
registered; anonymous version discovery omits it with every other capability.
The same authenticated
response advertises `contract-caller-comparison` when the shared comparison
service, HTTP route, UI sub-route, and MCP tool are available.

Each repository evidence row links to `#/file` with its pinned repository,
commit, path, and line. Coverage rows describe the limits of the search and
may have no source evidence to open. Buf violation spans describe the submitted
source sets, whose contents are digested but deliberately not retained, so the
report does not manufacture links for them. Proposed-change reports therefore
compare the bounded before/after source commitments described below and record
Buf's bundle-local compatibility run; they are not represented as two
repository extraction publications. `GET /api/contract_impact_reports/{id}`
reprojects a saved bundle only after the same current-permission check as
`/api/proof_bundles/{id}`. Expiry, deletion, or access revocation produces the
same fail-closed `404` behavior.

The compatibility request is deliberately source-set based: it can check a
proposed contract before that contract exists in an indexed repository. Paths
must be unique canonical relative slash paths ending in `.proto`; content must
be UTF-8. Each side is capped at 256 files, each file at 4 MiB, both sides at
32 MiB total, the JSON request body at 72 MiB, and the evidence join at 256
distinct affected fields. A larger result fails with `422` rather than
returning a partial consumer inventory. Results retain sorted path and content
digests, not source blobs. For example:

```json
{
  "lineage": "contract_scip_package_v1_...",
  "before": [{"path": "shop/cart.proto", "content": "syntax = \"proto3\"; package shop; message Cart { int32 count = 1; }"}],
  "after": [{"path": "shop/cart.proto", "content": "syntax = \"proto3\"; package shop; message Cart { string count = 1; }"}]
}
```

phebs builds Buf v1.72.0 from the go.mod tool pin and refuses a different
binary. The child can execute only the fixed `buf breaking` operation with
the `WIRE` policy, JSON findings, symlink traversal disabled, and relative
paths inside a fresh private temp tree. It never runs `buf generate`, protoc
plugins, repository scripts, repository binaries, or repository configuration.
Network access and writes outside the temp tree are denied. Wall time is 15
seconds (Buf receives 10), CPU time is 10 seconds, output is capped at 4 MiB
per stream, and memory at 512 MiB. Linux uses bubblewrap namespaces plus a
virtual-memory rlimit; macOS uses Seatbelt plus a process-group RSS watchdog.
Failure to enforce or validate these boundaries leaves the endpoint and MCP
tool unregistered.

The bundle's `compatibility` object contains the WIRE verdict, exact Buf rule,
message and one-based source span, affected `(lineage,message,field_number)`
keys, input commitments, and an `extraction_run` record with engine, pinned
version, exact relative arguments, exit code, and result. That run is local to
the immutable bundle rather than the repository extraction publication table:
caller-provided source sets have no indexed repository revision. A breaking
rule is a spec-level conclusion only for the committed inputs. The affected
consumer list still has the coverage and provisional-evidence limits stated
below; an empty list does not prove absence or migration safety.

Every successful response is a self-contained `proof-bundle-v1`: canonical
question, matching assertions, their resolved atoms and repository
occurrences, coverage certificate, extractor/run bindings, visibility context,
and the provisional-evidence caveat. The `pb_<sha256>` ID commits to the exact
JSON content. Repeating the same query against the same evidence and effective
permission state yields the same ID and bytes. Queries return `HTTP 422` with
an instruction to narrow the question rather than truncate beyond 5,000
assertions or 20,000 distinct evidence references; stored bundle content is
limited to 64 MiB.

`GET /api/proof_bundles/{id}` retrieves an immutable bundle, but the ID is not
a bearer credential. phebs rechecks the current caller's permission to every
repository in the bundle before returning it; removal, repository deletion, or
revoked access makes the old bundle unavailable with `404`. The visibility
context records the stable principal and authorization-provider generation,
plus sha256 digests for the effective permission snapshot and complete visible
repository set. Permission filtering occurs before assertions, counts, or
coverage are computed, so an invisible repository is neither queried nor
named. Bundle scope is the complete visible universe at construction, not only
repositories with matching assertions. Deletion or rename of any repository in
that universe therefore makes the bundle unavailable to everyone, including
its creator; caller-specific loss of access makes it unavailable to that
caller. This is deliberately fail-closed.

The opt-in also registers the authenticated-only `contract-atlas` capability.
`GET /api/contract_atlas` discovers declared services and operations without
requiring a caller to know the canonical operation name. It supports exact
repository, package, protocol (`protobuf` or `thrift`; unknown values reject
before any read), and provisional declaration-lineage filters plus
`page_size` (default 50, maximum 100) and an opaque continuation cursor.
Listing is protocol-major over the registered packs, then repository-major,
so pagination order is deterministic; each row carries its protocol. A row is
identified by repository, declaration lineage, service FQN, and optional
method; equal FQNs in different lineages or repositories remain separate.

`GET /api/contract_atlas/operation` requires the exact `repository`,
declaration `lineage`, and canonical `/scope.Service/method`; the owning
protocol pack is resolved by probing declaration domains, so the identity
needs no protocol parameter. It returns the declaration, request/response
names with typed pack flags (protobuf streaming, Thrift `oneway` presence),
cycle-aware same-file message/field shape including typed
struct/union/exception kind and synthetic status, name-matched registrations
and callers, and separate extractor abstentions. A relationship is called
`proven` only when its own evidence lineage equals the selected declaration
lineage. Other name matches remain `unresolved_name_match`; ambiguous
extractor output remains `extractor_abstention`. SCIP package lineage is not
used as an operation identity.

Every claim-bearing row carries repository, exact extraction commit, path,
byte and line spans, assertion id, run id, and atom id. Every response embeds
the complete `coverage-certificate-v3` and its digest. The server first
filters the visible, non-deleting repository universe, reads only the exact
published run ids in that certificate, and confirms the digest after
projection. A concurrent publication is retried or returns `409`; revisions
are never mixed. Unknown, hidden, and deleting repository scopes all return
the same `404` before evidence is read.

Partitioned declaration roots (T49.3). Every current extraction mode
publishes declarations as an exact partitioned root, not as a legacy published
run, so the certificate shows those runs as `unpublished`. When a repository
has no legacy published declaration run, Atlas reads that domain's current
partitioned root instead, but only if the store's own fence proves it current.
The root's candidate manifest must match the repository's published candidate
pointer, indexed commit and analysis unit, and the run must be the sealed
staged root. Every page and source locator re-checks that fence. Each response
names the roots it read in `exact_authorities` (list) or `exact_authority`
(detail): repository, domain, run id, commit, plan digest and root digest.
The certificate is never rewritten to call them published. Cursors and the
confirm-after-build check bind those roots. A root that changes mid-request
retries or returns `409`. A stale or foreign root leaves that repository
unavailable rather than partially listed. Registrations and callers from
consumer domains still come only from legacy published runs.

The catalog certificate covers every registered declaration and consumer
domain, even when a query filters to one protocol. Adding a dark pack therefore
adds honest no-run coverage rows and changes the certificate digest. Protobuf
fact-detail JSON remains stable because Thrift-only typed fields omit when
absent; whole-response byte identity is not promised across registry growth.

Catalog responses are read-only and ephemeral: they create no proof bundle and
pin no extraction run. Cursors are checksummed and bind the query, stable
principal, authorization-provider generation, permission snapshot, complete
visible-repository set, coverage digest, and assertion position; a changed
binding returns `409`. Fixed limits bound each page, assertion scan, source
locators, message depth (6), expanded nodes (256), fields per message (100),
and joined relationships (200). Responses expose `complete`, `truncated`, and
machine-readable reasons. Ordered list scans include a safe continuation;
bounded detail trees and relationship sets state truncation without implying
that omitted or absent rows do not exist. Like all provisional extraction
surfaces, the Atlas is source evidence, not runtime topology or a completeness,
compatibility, ownership, or accuracy conclusion.

The Contracts navigation item and route appear only for an authenticated
caller whose server advertises `contract-atlas`. Normal production and the
T30.7 `make dev` cohort obtain that capability only from the enabled
store-derived provisional evidence service. An explicit historical-fixture
invocation may instead set `PHEBS_CONTRACT_ATLAS_FIXTURE` to
`docs/fixtures/contracts/contract-atlas.json`. That validated adapter projects
one synthetic service only onto the unique currently visible repository whose
indexed commit equals the reviewed `repository_commit` in the fixture. Missing
or duplicate matches return no rows, so store order cannot attach a synthetic
claim to unrelated content. Its IDL source link opens at that exact indexed
commit. It does not seed,
publish, persist, pin, or claim to validate extraction evidence; every
response says it is synthetic. With neither the environment binding nor the
real evidence service, the capability, HTTP routes, OpenAPI operations, and
navigation item do not exist. Anonymous `/api/version` responses never reveal
the capability even when either source is bound.

Selecting an operation also renders a focused one-hop source-evidence map.
Registration providers appear on one side of the declared operation;
name-bound caller evidence and separately dashed extractor abstentions appear
on the other. Each node is a keyboard-focusable link to its immutable source.
The table immediately below is authoritative and contains the exact same edge
ids and labels; on mobile it replaces the wide diagram. This is not a global
dependency graph: it makes no additional request, adds no hidden data surface,
and does not infer producers, consumers, runtime traffic, ownership, or
deployment topology. An empty neighborhood repeats the visible-repository
count, coverage digest, and relationship completeness state and explicitly
does not claim runtime absence.

Proof-bundle expiry resolves to `0` and is disabled by default. To age-bound
retained answers and their extraction-run pins, set a positive Go duration,
for example:

```yaml
proof_bundles:
  retention: 168h # seven days since the bundle was last materialized
```

Omission or `"0"` retains each `proof_bundle` row and its exact proof pins
indefinitely. Repeating an identical query refreshes only the store lifecycle
timestamp: the canonical JSON, content ID, and returned bytes do not change.
Existing bundles created before this option was available use their creation
time until next materialized, so enabling the policy also makes them eligible
for the same bounded sweeper.
Expired, missing, and unauthorized IDs all return the same `404` response.

When enabled, retention checks once at startup and hourly thereafter, draining
backlogs in bounded batches. Deleting a bundle and only its exact
`proof-bundle:<id>` pins is one transaction; pins owned by another bundle or a
release/migration checkpoint remain. Bundle expiry never deletes evidence.
The independent evidence sweeper decides whether a superseded run made
newly unpinned by that transaction is eligible for reclamation. A published
historical run is not an evidence-sweep candidate, so this setting never
directly or indirectly turns the selected historical-publication posture into
a bounded one.

Declaration and T13.1 operation-consumer lineage is deliberately machine-labeled
`provisional_repo_path_v1_<sha256>` and separates repository paths instead of
guessing descriptor identity. It prevents name-only cross-repository merges,
but a file move fragments lineage and an unrelated contract replacing the
same path can reuse it. The parser does not resolve imports or module roots,
and extension declarations are emitted declaration-locally with an explicit
extendee resolution state instead of guessed extendee lineage; extension
groups and malformed extension constructs still fail closed. These facts must
not drive compatibility, migration, or negative-proof conclusions as though
canonical lineage had been established.

The candidate manifest permits a complete streamed census beyond the old
200,000-file/16 MiB retained-tree ceiling, but one extractor still admits at
most 200,000 planned repository-view paths and 16 MiB of aggregate path text.
Reads remain bounded to 10 MiB per source blob, a separate 64 MiB ceiling for
the fixed root `index.scip`, 512 MiB of distinct reads, 12,500 emitted facts,
and a cooperative 15-minute context deadline. A candidate
Go parser input is further limited to 4 MiB; a protobuf parser input is limited
to 4 MiB, 500,000 lexical tokens, and 128 structural levels. Neither in-process
parser can be preempted inside one parse call, so this is not yet a hard
CPU/memory/process isolation boundary. More than 100 placements of one content
atom also prevents publication. Symlinks are policy-gated during shared
candidate planning. A symlink selected only by a broad enumeration predicate
is skipped and cannot abort planning. An alias selected by a domain's required
predicate is resolved only from Git tree/blob objects at the pinned commit,
never through the host filesystem. Its relative chain is limited to 16 links
and must end at a regular path selected and required by the same domain; only
that independently enumerated final path is retained, read, counted, and
cited. Candidate alias paths consume no retained row.

Absolute or root-escaping targets, unsafe target bytes or paths, missing
targets, directories, gitlinks, cycles, oversized targets, and unsupported
modes are shared publication-integrity failures. Root `index.scip` and
attribution snapshot symlinks remain unconditional failures. Because every
configured domain consumes one commit/unit candidate publication, one such
refusal blocks all configured domains before any extraction run begins. This
is the deliberate shared-planner seam added by T30.4; once admission succeeds,
ordinary parser or domain publication failures retain T19.8's per-domain
isolation and retry behavior. Runs stamped with the prior
`gitlink-boundary-v1` policy are replaced on the next extraction so their
symlink semantics are never treated as current. Gitlinks are still recorded
as census-only repository boundaries and are not traversed, even when their
paths match a candidate suffix. A
non-candidate file whose name cannot be represented safely (control bytes, a
backslash, invalid UTF-8, or a
leading `-`) is included in the published coverage certificate's
`corpus_file_count` but is never readable by extractors; a candidate with
such a name fails the run closed. Re-indexing the same
commit/extractor version short-circuits. Like the rest of phebs's
HEAD-freshness queues, successive index events may coalesce before extraction;
only the latest indexed revision can pass the publication guard. Opt-in
startup backfills indexed repositories even when new indexing is unavailable.
The same opt-in exposes these three proof queries as MCP envelope structured
content; HTTP proof-bundle routes and MCP envelope projection call one shared
proof service. Operational state is also visible through the database and
`phebs_jobs_total` with `kind="candidate_manifest_job"` or
`kind="extraction_job"`.

Each domain logs `inventory started`, inventory file/candidate counts,
`extractor started`, emitted fact count, and either `published` or `aborted`
with the refusal. Contract Atlas, Impact, and Topics surfaces remain
empty until their required domains have a published run; enabling their flags
does not bypass candidate-manifest or extraction admission. A repository view
beyond a planned-path, path-byte, candidate-read, aggregate-byte, fact, or
parser bound is unsupported as one extraction unit: the job retries and then
fails with that bound recorded rather than publishing a partial result.
Focused local domains consume their manifest-v4 unit projection; repository
and caller planes do not silently narrow.

Proof-aware retention checks at startup and hourly while idle, deleting
aborted, superseded, or stale unpinned staged runs in bounded transactional
steps; pinned proof/checkpoint runs and atoms still shared by another run are
retained. Rows migrated from the retracted pre-bound evidence schema, and any
ambiguous duplicate run identity, are quarantined from automatic cleanup for
explicit administrator resolution.

The store separates its exact writer generation from the stable published
evidence format, so a compatible writer upgrade cannot strand a pinned proof
bundle, and mixed-version or rollback writers fail closed. A reopen that
skipped intermediate writer generations retires their rows instead of
upgrading them in place: a skipped-generation published run becomes a
quarantined superseded row, freeing its publication slot so the next
extraction can replace it. Evidence migrations
require exclusive startup: never operate rolling mixed-version writers against
a remote endpoint — the supervised local deployment already provides the
intended single-writer lifecycle.

### Retired Investigations product

T46.1 removed persistent Investigation, Revision, Run, Review, Watch,
Decision, Disposition, Dossier, and Change Workbench workflows from the
running product. No Investigation fixture selector, product capability, UI
page, HTTP route, worker, or export command remains. The former product design
and synthetic receipts remain in
[retained records](../RETAINED_RECORDS.md); they do not describe runnable
operations. The read-only MCP evidence envelope remains available through its
separately registered evidence tools.
The frozen T42 V4 ceremony still expects the retired Investigation lifecycle
owner and therefore refuses selected launch against this 15-owner runtime.
Its historical plan and receipts stay exact; a future ceremony requires a
reviewed versioned 15-owner contract. Ordinary startup is unaffected.

### Metrics


| Metric                         | Type      | Labels                                                             |
| ------------------------------ | --------- | ------------------------------------------------------------------ |
| `phebs_jobs_total`             | counter   | `kind`, `result` (`done`/`failed`/`requeued`/`released`/`reaped`)  |
| `phebs_job_errors_total`       | counter   | `kind`, `class` (`auth`/`oom`/`corrupt-shard`/`extract`/`generic`) |
| `phebs_index_duration_seconds` | histogram | —                                                                  |
| `phebs_index_shard_bytes`      | gauge     | —                                                                  |
| `phebs_focused_index_opened_blobs` | histogram | —                                                               |
| `phebs_focused_index_opened_blob_bytes` | histogram | —                                                          |


Plus standard Go process metrics. Scrape `/metrics` with an authenticated
session or Bearer <redacted> key.

### Shutdown

SIGINT/SIGTERM drains gracefully: the HTTP server stops, claimed/running work
is released to `pending` without consuming an attempt, and the SurrealDB child
is stopped. Kill -9 remains covered by the stale-heartbeat reaper. On Linux
the SurrealDB child is bound to the phebs process with a parent-death signal.
If phebs alone is killed (`kill -9`, or the kernel OOM killer choosing phebs),
the child is killed too, so the next `phebs serve` reclaims the data directory
instead of refusing with "another live server owns the data directory". On
Darwin, stop a stray child yourself after a hard kill.

A running server holds an exclusive lock on `$DATA/.surreal-runtime.lock` from
before its SurrealDB child starts until that child has exited, and the kernel
releases the lock when the process dies. That lock decides whether another
server is live (PHEBS-65). On Linux a leftover `.surreal-runtime.json` is
therefore stale whenever the lock is free, even if the PID it records now
belongs to an unrelated process, which is common after a container restart in
a fresh PID namespace. On Darwin, where the child can outlive phebs, the
recorded child PID still decides. Never delete the lock file. Keep `$DATA` on
a local filesystem, where `flock` locks are enforced.

## Troubleshooting


| Symptom                                                           | Cause                                                                                                  | Fix                                                                                                   |
| ----------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------- |
| `start surreal child: exec: "surreal": executable file not found` | SurrealDB not installed                                                                                | see [prerequisites](./GETTING_STARTED.md#prerequisites)                                                                   |
| log: `zoekt-git-index not found — indexing disabled` or module-identity mismatch | binary absent, not built from the exact linked zoekt module pin, or built without Go metadata | `make build`; overrides must use this source line's exact `zoekt-git-index` build                      |
| log: `phebs-focused-index not found`                               | configured analysis units but focused child is absent                                                  | `make build`, or set `PHEBS_FOCUSED_INDEX=/path/to/phebs-focused-index`                               |
| log: contract compatibility disabled                              | Buf is missing/mismatched, or the OS sandbox cannot be enforced                                        | use `make build` or set `PHEBS_BUF` to the pinned v1.72.0 binary; install `bubblewrap` on Linux        |
| `listen tcp 127.0.0.1:3070: bind: address already in use`         | another phebs (or process) on the port                                                                 | stop it, or `-addr 127.0.0.1:3071`                                                                    |
| `another live server owns the data directory`                     | another phebs holds `$DATA/.surreal-runtime.lock`; on Darwin, also a stray SurrealDB child named by `.surreal-runtime.json` | stop that server or stray child; do not delete the lock file                                          |
| UI shows first-run setup                                          | no users and no OIDC provider                                                                          | copy the ephemeral setup token from the current process log; restarting generates a new token         |
| login succeeds but the UI immediately asks again                  | a `Secure` cookie was used over plain non-loopback HTTP                                                | serve HTTPS, or set `auth.cookie_secure: false` only for deliberate local development                 |
| API or MCP answers `401`                                          | no valid session/key, or a key was revoked/removed                                                     | create a named key in Settings and send `Authorization: Bearer <token>`                               |
| startup fails during OIDC discovery                               | issuer unavailable, wrong URL/private CA, or incomplete provider config                                | verify HTTPS reachability and discovery metadata; loopback HTTP is test-only                          |
| OIDC login says verified email is required                        | provider omitted `email_verified=true`                                                                 | configure the provider's email scope/claim mapping; phebs does not accept unverified email identities |
| code navigation says unavailable                                  | whole-repository posture has no root `index.scip`, or focused posture has no valid unit-bound designation | for focused scope, add an exact supporting SCIP path plus `typed_index`, then sync/reindex; never copy or relabel an unrelated root index |
| code navigation rejects an out-of-unit document                   | the designated SCIP artifact describes source outside the configured unit                              | regenerate the typed index for exactly the unit paths, or explicitly add the required source path to the reviewed unit and reindex |
| code-navigation/history link returns 404 after a repo update      | requested immutable commit is no longer present in the mirror or repo is unindexed/deleting            | use the current indexed commit from Repos, or restore/fetch the referenced object                     |
| GitHub sync reports a rate-limit wait                             | host requested a reset delay; phebs waits at most 1 minute and retries once, then uses the job backoff | use a PAT/App or reduce listing frequency                                                             |
| watch mode "doesn't see my edits"                                 | uncommitted changes are never indexed                                                                   | commit (or amend); the watcher reacts to HEAD and admitted-ref moves                                  |
| a repo temporarily disappears from search during repair           | its shard revision did not match committed DB state                                                    | wait for the forced index job; serving is intentionally fail-closed                                   |
| backup summary has a nonzero `omitted_*` count                    | invalid, incomplete, or orphan focused artifacts were excluded while precious state still succeeded   | retain the backup; restart or reindex so reconciliation replaces the omitted derived publication      |
| a focused repo rebuilds after restore                             | its focused generation was invalid/incomplete at backup time and was omitted as derived state          | let the forced replacement finish; the precious database export remains authoritative                 |
| startup logs `artifact reconciliation: … lifecycle=N`            | a prior process left private build/restore workspace or temporary-marker residue                       | no action if startup continues; phebs reclaimed only prior-process derived residue                     |
| extraction reports `candidate publication is incomplete`         | a stable candidate `.publishing` marker covers an interrupted or active publication, so even a no-op extraction refuses | let reconciliation finish; if the error repeats with phebs stopped, retain logs, move `$DATA/candidates` aside for diagnosis, and restart to rebuild derived state |
| an unselected whole-repository install logs `catalog pointer: malformed or absent pointer: conflict` followed by `partition result collision` | a pre-T41.8a binary misclassified the absent catalog, then its failed downstream callback tried to replace an already-valid extraction result | upgrade to the repaired binary and restart; do not edit the database or derived controls, and configure an explicit service catalog only when service relationships are wanted |
| focused evidence is unpublished after a same-HEAD scope or typed-designation edit | prior evidence belongs to the old unit digest or candidate receipt and exact lookup correctly refuses to reuse it | allow the forced index → candidate → extraction chain to finish; inspect the typed-input and candidate refusal rather than repairing evidence rows by hand |
| repository listing/startup reports `invalid committed analysis unit` | the stored focused claim is malformed or was tampered with, so repository reads fail closed instance-wide | restore a validated backup; without one, keep phebs stopped and escalate to the witnessed atomic row repair above |
| restore rejects a sparse tar member                               | the focused archive uses PAX/GNU sparse expansion, which phebs never accepts                            | recreate the backup with `phebs backup`; do not rewrite or manually extract the archive               |
| repo tagged `orphaned`                                            | no connection claims it anymore                                                                        | re-add the connection, or enable `sync.cleanup_orphans`                                               |
| sync fails with `auth: git …` and retries slowly                  | credential failure, classified `auth` (10 m backoff)                                                   | fix the token; reindex/restart to retry immediately                                                   |
| startup rejects a clone URL containing credentials/query data     | URL secrets are no longer persisted                                                                    | move HTTP credentials to `http_auth`; keep `url` credential-free                                      |

## Resolver namespace catalog contract

T37.1 adds the repository-shared declaration/resolver namespace contract.
T37.2 adds classified RPC caller postings and T37.3 adds Kafka
producer/consumer postings. T37.4 registers their bounded relationship
workload when resolver adapters are enabled, adds atomic repository/service
roots, migrates the relationship lifecycle owner, and adds exact composite
backup/restore. T37.5 delivered HTTP, MCP, UI, comparison, and proof
consumers; its historical Workbench consumer was retired under T46.1.

The catalog admits Go gRPC and Thrift resolver symbols from one exact prior
resolver generation. Identity is partitioned by language, protocol, and import
path and deliberately excludes service and analysis-unit ownership. Ambiguous,
unsupported, unavailable, and conflicting resolution remain explicit records;
operators must never repair these derived bytes or choose a conflict candidate
by editing a member.

Resolver-catalog v2 also separates extraction-run provenance from semantic
authority. Each declaration publication retains its validated `run_id`, and
the exact manifest integrity digest continues to cover that value. The
declaration-set, resolver-generation, and manifest-authority digests instead
canonicalize the same bounded declaration list with only `run_id` cleared.
Caller and relationship generations bind the manifest-authority digest; they
must not bind the exact provenance manifest digest. Repeating identical
extraction content under a fresh run therefore advances the resolver control
and exact manifest receipt without rekeying downstream semantic authority.
The partitioned downstream-upstream envelope follows the same v2 rule: its
serialized domains retain validated `run_id` provenance, while its semantic
digest clears only that field. Historical v1 envelopes continue to validate
with their original run-sensitive digest and are never rewritten as v2.

The supported resolver writer v1→v2 startup migration is destructive only to
derived current pointers: one transaction retires every v1 resolver pointer,
retires its current caller pointer, increments the affected caller revision,
and advances the writer marker. Existing candidate startup backfill then
drives candidate→resolver→caller→relationship rebuilding. Unknown marker or
mixed writer generations refuse startup permanently; do not edit the marker.
Historical v1 filesystem/archive bytes retain their v1 validation algorithm
and remain evidence, while normal lifecycle cleanup reclaims unreferenced v1
artifacts after v2 becomes current.

T41.8a preserves that rebuild for an ordinary whole-repository installation
with no selected service catalog. A missing catalog-current point is typed
not-found, so relationship authority remains explicitly not ready without
failing an otherwise successful extraction, resolver, or caller job; malformed,
duplicate, or catalog/state-mismatched authority still fails closed as a
conflict. If the final scheduler attempt follows a downstream callback failure
after an immutable partition result was installed, exhaustion strict-opens and
reassembles that result through the control-only current-authority fence. It
does not reacquire source or rerun the extractor, and it synthesizes the
existing retryable result only when no valid result exists. Do not delete or
rewrite either the database or derived controls; the repaired restart reuses
the exact completed work.

The cutover is O(indexed repositories) through the existing uncapped startup
backfill and can pay one bounded resolver materialization plus caller and
relationship recovery chain for every affected repository. At steady state,
v2 hashes at most 16 small declaration headers for each semantic identity and
performs one extra at-most-1-MiB manifest canonicalization when sealing. It
adds no source, Git, corpus, shard, or member reread and no new request, lock,
goroutine, child, or concurrency. Exact-current and bounded retention reads
project one additional fixed SHA-256 field. A run-ID-only replay may replace
the exact resolver provenance manifest and advance its control revision; that
can replay the existing bounded caller job and relationship callback, but the
resulting caller-generation and relationship semantic authorities remain
unchanged. Downstream v2 performs one exact provenance hash and one semantic
hash over at most 64 domain headers; only the latter clones and clears the
copied run strings.

When the registered relationship owner invokes the builder, unchanged namespace
members are revalidated and hard-linked, while only changed namespaces receive
new bytes. A complete validation pass precedes the atomic current-pointer swap.
Startup recovery may complete a marked generation only after repeating that
pass; invalid derived bytes leave the prior pointer authoritative and should be
rebuilt from the exact upstream resolver authority. Sparse keyed reads validate
the selected namespace and repeat the current pointer fence. A corrupt sibling
does not authorize fallback or guessing and does not relabel the selected
namespace complete.

An explicit T37.2 build joins one fully validated observation publication to
one exact resolver catalog. It walks observed source records once, reads each
referenced resolver namespace at most once per protocol, and publishes one
path-, revision-, span-, object-, and content-bound occurrence per placement.
Exact receiver authority yields `resolved`; a unique method-only fallback is
kept distinct as `name_match`; dynamic or unsupported receivers, generated
inputs, ambiguous provenance, and every resolver abstention remain classified
`unresolved`. The builder never parses source again, guesses through a
conflict, reads Git or the store, or starts a child process.

T42.1r4 checks that same validated namespace inventory before requesting a
member. A namespace proven absent needs neither a member read nor a retained
negative cache entry; present namespaces still undergo complete member
validation and the unchanged 16,384-read ceiling. Invalid namespace text,
cancellation, and missing or corrupt declared members remain failures. No
service filter or guessed protocol changes the posting classifications.

After upgrading, ordinary reconciliation in both relationship scheduling paths
can replace a terminal schedule from the previous operational build policy
with a bounded successor; do not delete jobs, pointers or publication files to
force recovery. This applies to old-policy terminal refusals generally, not
only namespace refusals. An old active direct schedule may also be replaced
through the existing predecessor-bound path. Exact-current catalog-V3
publications remain reusable; the older catalog-v2 path can still schedule
redundant relationship work because of a separate identity-comparison defect.
This change leaves that behavior unchanged. Historical artifact policies remain
unchanged, and a terminal refusal
under the new policy remains terminal until its governing target changes.

Posting members are split into 256 deterministic buckets per protocol. An
operation lookup validates only the selected member; unresolved inspection
uses the protocol's fixed sentinel bucket. Complete validation still runs
while staging and again after installation, and an identical prior generation
is reused only after that validation. These derived generations have no
independent product authority. T37.4 consumes them only through their exact
generation/root digests, so operators must not edit, promote, or repair them
by hand.

T37.3 adds the parallel unregistered Kafka topic-posting contract. Producer and
consumer evidence remains in separate planes. Literal and same-file-constant
topics retain their decoded source spelling; that spelling is not a broker,
cluster, environment, deployment, or runtime identity. Dynamic expressions,
cross-file or mutable identifiers, invalid literals, and unsupported shapes
remain unresolved records with no topic authority. Exact path, revision,
object/content, byte/line span, library/shape, and source-role citations remain
part of each posting identity.

An explicit Kafka build rereads the validated observation publication once,
writes deterministic topic buckets, and performs complete stage and
post-install validation. Keyed topic and unresolved reads validate only their
selected at-most-128-MiB member after the at-most-8-MiB root. The build starts
no parser, Git or store read, resolver lookup, network request, or child.
The T37.4 worker runs one durable memory-class item after exact observation,
resolver, or catalog publication. It holds the shared mutation/backup lock,
leases the observation generation, pages verified service states, and rechecks
all precious and derived controls before moving the relationship pointer.
The accepted-service desired/incarnation-set digest makes catalog A after
A→B→A distinct from an earlier incarnation even when catalog bytes recur.
Source and declaration-target membership may resolve to zero, one, or many
services. Shared, unowned, proposal, conflict, and rejected claims remain
explicit. One failed service partition does not block repository authority or
unrelated service members, and `all_services_complete` stays false until every
named accepted service is complete or explicitly empty against the same root.

The worker declares one GiB and applies pre-growth resident charges: 128 MiB
resolver, 192 MiB RPC, 128 MiB Kafka, and 512 MiB relationship data. It starts
no Git, network, or parser child. When enabled, its idle scheduler performs one
planner/reaper and one bounded claim probe per second. Ordinary search,
evidence, directory, HTTP, MCP, and UI requests perform no relationship work.

Lifecycle preserves current plus one rollback root and active reader leases,
renames an eligible root before bounded deletion, and deletes a component only
when no surviving relationship root or resolver control references it.
Backup-manifest v7 includes only fully validated current composite authority;
corrupt or in-flight relationship state is counted as omitted and rebuilt
after restore rather than blocking the precious database export. Operators
must continue to treat these roots as derived immutable authority and never
edit or promote them manually.

T41.8 adds a separate `relationship-publications-v3-shadow` namespace and
`relationship-v3-namespaces` lifecycle owner. It remains dark: no current
configuration, HTTP, MCP, UI, search, or relationship request selects it.
Each complete v3 generation has one at-most-256-KiB control root, at most 256
repository buckets, and ordered service-range members holding at most 512
services each. A repository projection with many placement claims is split
into aligned at-most-512-claim fragments, up to eight; nonaccepted and unowned
placement evidence remains present, while only accepted claims create service
references. A current point service or projection inspection reads its pointer
twice, cold-opens and hashes the control root once, and reads and hashes one
required member. Warm reuse removes only the root read and hash. Use the
complete validator—not sparse reads—for publication, recovery, archive, or
operator diagnosis.

The v3 relationship cache has no separate entry-count cap. Within the
at-most-4,096-repository recovered namespace it retains one decoded current
root per accessed repository, plus any replaced root whose lease is still
live; explicit historical roots leave after their final lease. Its one mutex
protects only map reservations, retirement, and reference counts. File I/O and
validation remain outside the mutex. Historical cold fills coalesce, while
concurrent current cold misses can repeat the bounded root read. A changed
pointer replaces that repository's entry; no cache-wide invalidation scan runs.

V3 publication fully validates the staged generation, then installs the exact
catalog-root reference and extraction-run owners before its marker and current
pointer. Startup accepts only canonical controls, reconstructs each valid pin
additively before any complete-set reconcile, and defers both reconciles when
an additional regular generation remains readable outside the current and
rollback audit. Lifecycle then performs the required rename-before-unpin. A
corrupt derived namespace stays invisible without allowing one corrupt sibling
to unprotect a valid catalog root. The owner keeps current plus one rollback
generation, respects exact cache leases, renames a retired generation out of
read authority, releases extraction and catalog pins, and then drains only the
configured delete limit. Shared resolver/RPC/Kafka bytes remain until neither
retained v1/v2 nor v3 roots reference them; a v3-only root union above 64
generations defers rather than widening one lifecycle turn.

The first store upgrade performs the empty-table preflight, schema and index
definitions, marker transaction, and verification read. A later startup does
one marker read, then holds the existing exclusive relationship-mutation lock
across observation and relationship recovery. A retained marker receives one
catalog-reference repair plus bounded extraction-owner repair; the protected
audit repeats those idempotent repairs once per valid v3 root. A complete
current/rollback audit also writes each of at most 16,384 catalog references
once, performs one bounded reference inventory/delete pass, and reconciles the
fixed extraction-owner set.

Reacquiring an exact existing extraction-run pin is read-only when its same
canonical run is still staged, sealed and not quarantined. Its original
`created_at` is retained; pin presence, not that timestamp, protects retention.
An existing valid pin remains admissible after its domain root moves. A new
or mismatched pin still passes the unchanged rooted-or-existing transactional
check, with one additional read-only query before that transaction. Invalid
runs and uncertain reads refuse; the existing publication/recovery/lifecycle
locks and explicit unpin ordering are unchanged.

Each v3 lifecycle turn holds that exclusive lock through its filesystem sweep,
store unpins, and confirmation. It inventories at most 4,096 repository
directories and at most 20,000 direct entries for the selected repository,
inspects at most 64 retirement candidates, validates at most one admitted
generation, and drains only the configured delete limit. The retained-component
union reads and validates at most 64 v3 roots before the existing bounded
resolver/RPC/Kafka sweep; more roots defer the turn.

When v3 is present, live archive full-validates each current generation (at
most 769 files), walks its exact resolver/RPC/Kafka publication trees, and
copies within the shared 20,000,000-entry and 1-TiB limits. A runtime selector
may also retain a non-current v2 or v3 relationship root; archive copies that
exact composite generation and the resolver/RPC/Kafka component generations
named by it, without synthesizing historical current pointers. It then extracts
and revalidates the completed archive once. Restore extracts and validates once
into a stage, installs it, then runs bounded relationship recovery before
serving. A missing v3 namespace adds one presence lookup and no generation or
component read; shared component bytes are deduplicated when legacy, v3, and
selected historical authority coexist. An archive containing only selected
historical relationship generations is valid with no mutable `current.json`;
if that pointer is present, it and its pointed generation must validate. Every
historical root must derive the same repository identity and validate its exact
component roots. The manifest explicitly lists restartable
`relationship-v3-schedules/` bindings as excluded derived state. Do not copy,
edit, promote, or manually delete v3 controls, members, references, or
collecting directories.
Restore syncs every extracted regular file and the staged directory tree
bottom-up before installing any top-level relationship namespace, then syncs
the destination parent after the renames.

T41.9 permits one explicit production selection with
`service_catalogs.<repository>.runtime: v3`; omission and `runtime: v2` retain
the v2 runtime. The dark candidate is never activation authority. Phebs first
reconciles and strict-validates the exact v3 catalog, state summary, search
generation, and relationship root, pins the selected filesystem generations,
then changes all service-aware readers through one repository-local selector
CAS. Search, directory, HTTP, and MCP requests authorize before reading that
selector and never try the other backend when an explicit selection is stale
or unavailable.

If the selector commit response is lost, Phebs performs one bounded exact read
outside the canceled request context. A matching selector completes the
transition. If that read is also unavailable, both the old and prospective
search/relationship generations remain process-pinned until a later exact read
resolves which tuple committed; lifecycle cannot collect either candidate in
the meantime.

Removing the v3 setting is also a complete transition, not a pointer edit.
Phebs keeps v3 selected while it rebuilds and validates the current v2 catalog,
state, search, and relationship tuple; only the final selector CAS returns
traffic to v2. After the irreversible selector floor exists, an explicitly v2
repository also maintains a complete unselected v3 holding tuple aligned with
the current v2 source generation. An explicit v2 target that cannot be mapped
inside the v3 envelope refuses before its selector CAS. A later v3 catalog
replacement first parks the selector on that holding tuple before the candidate
pointer may move, then builds and selects the replacement. Before any v3 state
chunk mutates the selected summary, the same fence parks readers on complete v2
authority; the chunk waits behind live backup and cannot race its exported
database image. The state handler leaves its terminal scheduler lease owned
until the controller has either selected the exact complete target or durably
recorded the next state/relationship continuation. A transient not-ready
handoff defers and replays that same idempotent terminal chunk with zero state
writes; the scheduler alone completes the lease. An implicit-v2 repository
creates no v3 work. Operators should
therefore leave the process running when a requested transition reports
not-ready authority; repair the named upstream catalog, search, extraction, or
relationship failure rather than editing selectors or derived controls.

An exact v3 holding root that lifecycle has already begun collecting is
readmitted by the publication transaction: missing immutable members and root
edges are recreated, its lifecycle cursor returns to historical zero, and only
then may the candidate pointer move.

Startup refuses before serving when any durable selected root is absent,
malformed, or mismatched, including its exact resolver, RPC, and Kafka
component roots. Once any durable selector exists, startup also refuses when
both provisional protobuf and Thrift extraction are disabled, even if the
desired runtime is v2, because reversal and holding repair would otherwise
remain permanently unavailable. Live backup checks the same tuple while
holding its existing exclusive mutation lock, carries selected historical
search and relationship generations, and restore checks the result again after
clearing restartable schedules and derived pointers. Repository deletion
retires the selector, its
current v3 catalog reference, active v3 state and shadow-relationship schedules
and plans, and their current schedule projections only after the durable
deleting fence. Immutable
schedule/plan history and precious state remain lifecycle-owned. If the same
repository name returns with an unchanged target, a bounded new repair identity
is enqueued; no pre-deletion claim can mutate the new incarnation. The
compatibility markers remain. Once any selector has committed, the data
directory carries the irreversible T41.9 floor even after selection returns to
v2. Opening the directory with T41.10 or later separately raises the versioned
v3 source-generation floor once that migration commits, whether or not a
selector exists and even if later startup work fails; the immediately
preceding binary then refuses the directory before serving. Downgrading across
either floor requires a separately designed data migration; changing YAML is
not a downgrade tool.

When resolver adapters are enabled, T37.5 exposes the shared exact reader over
HTTP and MCP. `GET /api/service-relationships` (MCP
`list_service_relationships`) accepts one service key, an optional explicit
repository set, the `all`, `dependencies`, `callers`, or `topics` view, and
optional kind/plane/lookup filters. Omitting repositories selects the complete
visible set and refuses when that set exceeds 32; selecting repositories
explicitly is the bounded remedy. Permission resolution completes before any
relationship pointer or member is opened. Responses distinguish nonempty,
empty, failed, unavailable, and truncated states and repeat exact root,
incarnation, placement, projection, posting, object, digest, and span
authority. Kafka topic values remain source spellings, never broker/runtime
identity.

`GET /api/service-relationship-comparison` (MCP
`compare_service_relationships`) requires the generation and root digest for
both sides. Its cursor pins both immutable generations for five minutes and
reports added, removed, and unchanged exact references. A stale, expired,
reauthorized, or incarnation-mismatched cursor refuses with a restartable
conflict; it never advances against replacement authority. Each response is
capped at 100 rows and 2 MiB. Initial list and comparison scans are explicitly
truncated at 20,000 and 40,000 retained reference identities respectively.

Rows carry an opaque citation accepted by
`GET /api/service-relationship-citation` and MCP
`read_service_relationship_citation`. A citation is valid only while its
reader lease remains in the bounded eight-binding/80,000-reference cache
(normally five minutes, possibly shorter under idle-binding pressure). It
reauthorizes the repository, rejects Git alternates, verifies the exact
immutable object and whole-content digest, and returns only the published byte
span. At most eight relationship requests and two citation blob reads execute
concurrently. Expiry is an expected bounded-state transition: rerun the list or
comparison to mint a current citation.

Proof bundles may carry an optional source-free relationship-root coverage
annex; retained bundles without it keep byte-identical v1 content. A
visible set above 32 produces an explicit relationship coverage gap rather
than a partial root sample. These annexes read root controls only and do not
walk members, source, shards, or Git objects. None of the reader, comparison,
or proof surfaces establishes relationship completeness, runtime
topology, migration/decommission safety, an SLO, or release authority.

The service-directory and relationship MCP tools are read-only and
closed-world; their evidence cannot
authorize an agent Decision, task completion, migration, decommission, or
release action.

Use [Microservice change workflow](./MICROSERVICE_WORKFLOW.md) for the complete
neutral add/modify/migrate/retire operator journey. Start its first run with a
fresh data directory so every authority is published through the ordinary
pipeline; repeat the same run against that directory to verify restart/no-op
behavior. A corrupt or interrupted derived generation remains unavailable
until normal recovery or rebuilding restores a completely validated current
generation. Do not delete control files, edit publication pointers, reuse an
expired citation, or bypass a failed generation fence to make the demo pass.
Epic 39 owns measured replay, operating gates, and any release decision.

### T42.1r3 completed-generation preparation boundary

Ordinary servers leave `Reconciler.RecoveryPreparationEnabled` false. The
in-process `PrepareRecovery` primitive is for separately admitted ceremony
code using the **same live reconciler and runtime**, not a repair procedure.
There is no HTTP endpoint, CLI option, environment variable, polling service,
or binary control transport. Constructing a second reconciler would not share
the locks and is not an authorized substitute. Future T42.2 transport must
separately admit exact controls and arm its failure boundary before newly
enqueued workers can pass it; this primitive does not prove that protocol.

A call binds the exact planning authority, immutable generation, successful
settled predecessor schedule, complete ordered domain roots, and selected
domain/partition ordinal. Missing results, incomplete bitmaps, noncurrent or
mismatched local/store roots, failed/in-flight work, stale authority, and a
replayed predecessor refuse. All result files are validated against the
canonical roots before mutation. No source acquisition, extractor execution,
evidence publication or old-job reset occurs during preparation.

Schedule-only preparation creates the existing native binding and successor
schedule without changing completed controls. Checkpoint preparation first
clears the selected completion bit and decrements its count, then removes the
selected local current pointer and local root, syncing each affected
directory. The canonical result remains available for ordinary checkpoint
reuse. Store roots and their prior roots, sealed evidence, immutable plans and
generation, relationship authority and pins remain unchanged. The same live
repository reconcile shard, selected assembly shard and exclusive publication
fence protect preparation; each mutex acquisition has a five-second bound.
Every lock is released before return, not held while recovery runs.

Any preparation error is terminal for that attempt. It may follow a durable
filesystem prefix or an ambiguously committed schedule transaction; do not
blindly retry, restore old controls, or assume zero writes. Stop the admitted
runner and preserve its exact state for the existing review/teardown policy.
Successful return proves the exact successor binding, not untouched successor
counters: workers may have started already.

The explicit preparation cost is bounded by the existing 64-domain and
490-results-per-domain limits. It re-derives the frozen native v1 generation
identity with one canonical hash over at most 64 ordered plan digests, rather
than accepting agreement among relabeled control files. It opens one generation,
the selected plan and one streamed plan/root/bitmap/current/store-root set per
domain, and at most
31,360 result files (8 KiB each). Plan/root controls retain their 4-MiB bounds;
only the selected plan and the current domain are retained together, not a
whole-generation result cache. It makes four schedule reads (including the
native enqueue predecessor read), three compact candidate/source/observation
confirmations, bounded authority/binding reads,
and the existing publication-fence check. Native enqueue adds one binding
file/sync and its existing schedule/current/repository-state transaction; it
is not a store-level predecessor CAS. Checkpoint adds one atomic completion
write, two unlinks and three parent-directory syncs. Recovery then pays the
ordinary idempotent publication/completion costs; they are not free or part of
the preparation's no-publication claim. Ordinary query, sync, startup, retry,
publication, cache, schema, process and memory/disk behavior is unchanged
because none of those paths enables or invokes preparation. These control
reads must be reconciled prospectively in T42.1r1 before a new freeze.

### T42.2a exact generation-chunk reporting

The private `PHEBS_T421_EXACT_READS=source-free-v1` mode also binds the
observation/catalog, relationship, and partitioned-extraction schedulers to
synchronous generation-chunk reporting. Encode, 4-KiB report-cap, sink-error,
and sink-panic failures cancel the server and retain a nonzero terminal error
after worker join. A rejected start report leaves an already-claimed lease for
stopped-run recovery without running its handler; a rejected settled report
does not roll back a completed chunk. In exact mode, cancellation reports
`released` only on successful durable release, `release_failed` on a release
error, or `stale_fenced` on a lost/stale lease. Already-in-flight work retains its native
cancellation and cleanup semantics. Ordinary mode and historical T40 exact
report mode remain advisory for these chunk reports.

This mode is not an operator repair command or execution authorization. It
does not provide T42.2's remaining controller, real admission verifiers, signed
launcher or complete telemetry. No V2 ceremony command is available yet.

### T42.2b checkout observation prerequisite

The implementation-only `InspectExecutionCheckout` helper measures the exact
selected plan → integration → source lineage and raw checkout inputs. It
requires a dedicated clean checkout: keep build outputs and tools outside it;
ignored files are refused along with ordinary untracked and hidden-index
inputs. It neither removes files nor executes checkout-local filters.

This is a read-only prerequisite, not a freeze command. It holds no mutation
lock, proves no binary came from those bytes, and returns no private freeze
binding. Exact-reference tool provenance, profile admission, controller and
signed launcher remain necessary before a terminal ceremony command exists.

### T42.2c reference-build verification

The implementation-only `VerifyExecutionReferenceTool` rebuilds `phebs`,
`phebs-focused-index`, `buf`, or `zoekt-git-index` from an isolated exact source
snapshot. Provide a clean dedicated source checkout, the actual Git core
executable (not the macOS shim), an explicit Go SDK and already populated
offline module cache, and the supplied binary to compare. It never executes
that supplied binary. Local Git configuration and ignored files cannot enter
the private reference source; module-cache checksum files cannot replace
independent checks against source `go.sum`.

This is potentially expensive uncached build work, not an operator ceremony
command. Its private source/build cache/output is removed after verification;
the supplied binary and module cache remain. Compiler concurrency is serial,
but no hard cache-disk or RSS quota is claimed. Complete external-tool and
host/profile admission, real author/executor commands, controller, launcher
and rehearsal remain open; this helper issues no private freeze binding.

### T42.2d external-image observation

The implementation-only `ObserveExecutionExternalTool` takes one explicit
trusted native Darwin/arm64 image for `git`, `go`, `surreal`, `hdiutil`,
`ssh-keygen`, or `sh`. Git must be the actual core image, not the macOS shim;
Go must match the verifier's toolchain. Only the first three roles are launched,
using fixed read-only version probes in private closed custody. The other
roles must resolve to their fixed platform paths and retain `bound executable`
as an image descriptor, not an invented product version. No keys or volumes
are created and no shell is launched.

This observes trusted inputs; it is not a sandbox for unknown executables or
vendor attestation. Its private probe directory is cleaned, but it holds no
mutation lock or future launch authority. Complete tool/helper dispatch,
host/profile admission, real author/executor/controller, native controls,
launcher and rehearsal remain required. There is still no freeze or ceremony
terminal command to run.

### T42.2k private dispatch bootstrap

The prospective `parent-bound-store-v1` selector additionally requires the
authenticated FD5 store channel. Main claims its concrete SDK owner once;
store initialization, background queries and phase control share that owner.
A store checkpoint must acknowledge before dispatch checkpoint. Resume does
not reopen ordinary workers, and store-close errors now fail shutdown. These
implementation paths are not yet a freeze or ceremony command.

Fresh/current startup uses exact submitted definition/record counts. Empty
candidate-control and API-capability migrations recheck their empty census
transactionally; unsupported positive legacy bulk migrations refuse selected
mode without changing ordinary migration behavior. Relationship-reference
startup cleanup is bounded to 32 positive 512-ID pages. A failure may leave a
committed cleanup prefix: startup fails, and a later exclusive recovery repeats
its census. Do not treat a partial prefix as complete recovery or an online
atomic replacement.

Connection membership changes remain atomic. Bounded replacement/pruning now
rechecks an actual ID census in the transaction; a concurrent change refuses
without deleting a partial set. Larger ordinary sets retain the existing
atomic behavior, while selected ceremony accounting refuses more than 512
submitted deletion/creation operands. This is not a new ordinary repository
limit or evidence that the complete ceremony fits its phase budget.

Repository deletion/reactivation now binds its prior state, retired caller
IDs and pending successor to the same transaction. Concurrent changes refuse
before visibility changes; reactivation still coalesces one forced successor,
and refreshing an already-active repository stays queue-neutral. Queue and
generation writes likewise use actual selected IDs. Generation lifecycle
scans at most five candidates per owner turn, down from eleven, to keep its
extra census calls inside the existing twelve-query ceiling. The unchanged
cadence can therefore need more owner turns; this is not a lifecycle-deadline
or complete ceremony pass.

Service-state prefixes keep the 512-submitted-operand ceiling, including their
plan, selected summary and actual preimage creations. Inactive fixed summary
mutations are omitted from the submitted SQL. Generation retry counts all four
supplied mutation operands even when exhaustion or stale ownership prevents
their effects; affected-row counts are not the ceremony accounting unit.

Candidate-manifest publication and clearing now observe their retirement IDs
and pending successors before the atomic write and reject a changed census
inside that transaction. Publication retries under its existing bounded policy;
clear returns the conflict to its caller. Selected accounting refuses a
transaction above 512 submitted operands; ordinary mode retains its atomic
unbounded fallback. This preserves exact-pointer reuse, control-repair and
successor behavior, but is not proof that cold convergence fits its phase.

Evidence chunk accounting now counts normalized atom, association and assertion
operands plus two run updates and one receipt creation, even for exact replay.
The ordinary 256-fact transport is unchanged. Authenticated selected execution
uses a distinct extraction policy with 169-fact chunks, at most 510 submitted
operands. Its planning reuse identity and publication fence prevent old-policy
results or unfinished runs from being reinterpreted. Same-policy restarts keep
their exact chunk identities. V3 derives the corresponding byte expectations;
retained V1/V2 bytes and all admission ceilings remain unchanged. A submission
above 512 still refuses before writing; never split an existing receipt or
count only newly affected rows to bypass that check. This correction alone
does not establish whole-phase fit or authorize a cold rehearsal or ceremony.
It does not migrate existing data automatically: unchanged candidate backfill
may leave opposite-policy results unavailable until reconciliation is actually
triggered. Neither old runs nor retained custody are silently rewritten or deleted.

Final repository cleanup still commits its store changes atomically after
artifact removal. Bounded cleanup rechecks actual native ID vectors before
writing; it never splits the deletion into online pages to fit accounting.
Oversized ordinary cleanup retains its original atomic behavior; selected
accounting refuses. A failed store transaction does not recreate artifacts
already removed by the caller, so the repository remains unavailable for
safe cleanup retry.

The implementation-only `PHEBS_T422_DISPATCH=parent-bound-v1` selector requires
two exact inherited parent-owned endpoints; setting the variable yourself is
not admission and refuses without them. The selected Phebs lifetime binds its
sixteen source-owned native launch sites to protected parent recipes, while the
corpus author has a separate Git-only program. Invalid endpoints, recipes,
budgets or lost transport cannot fall back to ordinary uncounted launches.
Without the selector, ordinary Phebs behavior remains unchanged.

This wiring is not yet the genuine full admission/launcher or a terminal
ceremony command. It counts permitted controlled launch attempts, not native
process births or successful child outcomes. Dispatch pause is not worker or
store quiescence; the owning executor must drain semantic work before phase
fencing, retain actual input custody and join application/native cleanup.

The optional inherited owner-control mode now drains whole enrolled loop and
HTTP/auth/session turns before dispatch pause. Its observation window and
next-phase preparation window require a private, phase/window-specific parent
token **in addition to** normal API authentication. Missing or stale tokens are
refused before authentication/session work. These windows remain dispatch-open;
they must close and drain before mechanical fencing. Checkpoint-time HTTP is
not allowed. Resume alone does not resume background owners: the parent must
complete the next phase's preparation and explicitly reopen them.

This barrier preserves loop-local scheduler, watcher and lifecycle state. It
does not establish quiescence of native database internals, asynchronous cache
loaders or every process goroutine, and it does not yet implement full recovery
preparation or a pressure wake. No public request header, manually set selector
or local owner result supplies a complete ceremony admission or freeze.

The implemented `spike/t422/cmd/author` command likewise has no standalone or
unmetered mode. Its parent supplies one authenticated bounded private request,
the protected V3 plan, the exact owned source directory and the actual prior
author result. It streams only the requested revision, returns a bounded
source-free result, and waits for acknowledged accounting checkpoint before
closing. Direct invocation refuses; this command is not yet the full ceremony
launcher or a freeze command.

The private `spike/t422/cmd/execute` seam also remains incomplete: execution
stops at the pending-authority boundary after AuthorA. On Darwin its outer
authorization handoff requires an already nonblocking pipe or socket whose
write deadline can be enforced. Ordinary blocking pipes, terminals and regular
files refuse before inner preparation starts; a general shell-output adapter
is still pending. Cancellation interrupts a connected authorization client
while it waits for peer closure. Failed or uncertain reference builds retain
their scratch for inspection instead of claiming successful cleanup. These
component checks do not establish a runnable full ceremony or authorize one.

The decoded parent-bound V3 execution recipe deliberately leaves contract
compatibility unavailable: its compatibility child budget is zero, so it skips
Buf discovery and startup sandbox validation. Its closed read recipes never
request compatibility. This does not change ordinary or older exact startup,
does not omit Buf from required protected tool admission, and does not allow an
accidental compatibility launch to fall back to uncounted execution. The
prospective V3 execution profile records this selection explicitly; manually
setting an environment variable cannot select it without genuine bootstrap.

Selected startup refuses an unavailable required index child before HTTP
serving, instead of remaining healthy with indexing disabled. Some background
workers may already have started; the refusal returns through their existing
cancellation and joins. Ordinary startup keeps its warning-and-serve behavior.
The private V3 index build is accepted only with genuine selected bootstrap,
the parent-supplied image digest and the exact admitted replacement metadata;
it is not an ordinary alternative to the direct module pin.

In a selected checkpoint restart, epoch-four extraction scheduling waits for
the parent's existing authenticated recovered-state request. Health does not
prove recovery and does not release this wait by itself. This avoids spending
the native callback's five-second report deadline while startup or the parent's
custody checks are still running. The phase deadline continues to run, canceled
or invalid readers fail closed, and no extra request or retry is introduced.
The checkpoint hit retains its already-admitted final read ordinal; stale-only
and return-only readers keep their smaller caps. These implementation fixes
do not supply a full native rehearsal, freeze or ceremony command.

Failed native rehearsals also log private pre-parent-teardown observations,
first inspection refusal stage/ordinal/cause, custody-check failure details when
observed, and separate cleanup errors. Preserve these with the retained server
log; a generic stop error alone does not identify the trigger. The observations
are sequential, not a global first-failure ordering. An absent callback record
does not exclude a deadline expiring after its return; ordinal zero denotes no
exact GET ordinal (including preparation POST). Request URLs are omitted from
the new HTTP transport-error record. A nonzero attempted GET ordinal can be
refused before HTTP dispatch; it does not prove ordinal consumption. These
diagnostics do not authorize a retry or change public evidence classification,
admission limits or deadlines.

The joined-output reader treats the exact first-run setup-token diagnostic as
ordinary payload, even when random token characters resemble telemetry. It
still requires genuine bindings, complete records and native shutdown evidence;
malformed/embedded telemetry and partial output remain failures. Preserve the
original private log rather than editing it to obtain a pass. Such logs can
contain setup credentials and must not be published. A corrected parser replay
does not establish later native phases or authorize freeze.

Selected return-A startup now waits for the authenticated authored commit to
become the indexed commit before preparing its new service catalog. It keeps
the prior authority while waiting and does not perform an interim B-source
census or publication. The same guard covers subsequent worker callbacks and
stays in effect through that server's stale/checkpoint phases. A missing or
malformed return-source binding refuses launch; do not reuse an older private
wrapper/server combination or raise the one-census allowance.

Each rehearsal server's health deadline is now anchored immediately before
its admitted Start, including admission, bootstrap and stdin delivery time.
Delaying or omitting the first health call does not grant another window.
The timer is retired on successful health or joined cleanup; phase and native
callback deadlines remain unchanged. Focused tests of these corrections do
not replace a reviewed exact-source native rehearsal or establish freeze.

Service-state-v3 scheduling now checks the persisted plan before claiming a
later chunk. Before a terminal schedule failure, a deferred prerequisite leaves
later unapplied chunks unclaimed instead of consuming retries on out-of-order
work. Existing terminal settlement/repair and independent-stage priority remain
unchanged. This does not clean obsolete prior-state snapshots: the current
early rehearsal epochs park that lifecycle owner. A
preimage-backlog failure therefore remains a stop, not a reason to raise a
budget, manually delete database rows or repeat the same rehearsal. Preserve
the original custody until the cleanup handoff and its accounting are approved,
implemented and reviewed.

Ben subsequently approved prospective selector-handoff cleanup. The new
opt-in V3 policy runs one authenticated cleanup command after successful final
authority and drained ordinary owners in cold, physical B, logical B and return
A; physical B first completes its search-retention observation. It keeps the
lifecycle runner parked and retains the sixteen-delete batch cap. Each batch
holds the existing exclusive mutation lock through its exact-selector check
and transaction; native reads/writes and
turn results are reported separately from F's read-only ledger. Completion
requires empty preimage inventory in the same transaction. A selected snapshot,
orphan record, selector change, exhausted bound or report failure stops the run
without retry. No catalog root, current state or retained plan is deleted.
Omitted-policy plans keep their old behavior and are not silently upgraded.
The optional native rehearsal now constructs the prospective policy explicitly;
use a newly committed, reviewed source only after its focused gates pass.
Retained failed custody must not be edited or reopened as a running database.
This correction does not establish a full rehearsal, whole-work receipt or
freeze.

Prospective V3 receipts now keep incomplete store evidence explicit through
the existing unavailable-metrics list: transaction count, submitted-row count
and per-transaction row maximum are one all-or-none family. A retained positive
prefix is not reset to zero after transport loss or hard death. Refused work
before actual submission does not invent an attempt or a cap-plus-one result.
A separately observed resource crossing remains visible, but incomplete store
evidence prevents a resource-only diagnosis. This failure vocabulary does not
implement the complete store collector or make the launcher ready. The
512-row per-transaction cap and retained V1/V2 evidence stay unchanged;
170 logical-phase transactions remains the omitted-policy baseline. The
explicit selector-cleanup policy adds one attempted transaction there, for 171.

Ben approved a subsequent, separately versioned logical whole-store policy.
New prospective plans use `BuildPlanV3WithLogicalStoreWork`; both prior V3
constructors remain unchanged. Logical B then admits at most 100,001 actual
transactions and 51,200,002 submitted rows, including its existing one-turn
cleanup. This reuses the established whole-process refusal allowance; it is not
a promise that every retry schedule completes within it. The 512-row
transaction cap and other phase/read/dispatch limits remain unchanged.
Only authenticated epoch-two input enables at most 64 selection iterations per
ordinary job-claim call. Exhaustion returns the native error or `ErrConflict`
to the existing runner's polling loop, without pretending the queue is empty.
There is no operator environment/config override. An old sealed plan is not
upgraded by running a newer binary; use newly reviewed exact-source preparation.
Scoped test success does not establish a completed rehearsal or freeze.

The separate `PHEBS_T422_EMPTY_PRESSURE_VOLUME=1` developer test selects only
an empty native APFS custody check, not the checkpoint rehearsal or ceremony.
It uses a fresh sparse image with `-layout NONE`, verifies exactly 96 GiB of
filesystem capacity and enables filesystem ownership. Its small workspace
write/read is removed before the empty-only teardown. Non-forced detach must
succeed before the exact image is removed; no recursive mounted cleanup is
available. A failed or uncertain check retains its private root for explicit
operator handling. Never force-detach or recursively remove that root to turn
a failed check into a pass. This empty selector does not supply full launcher
accounting or prove populated replay cleanup.

The separate `PHEBS_T422_VOLUME_CUSTODY_REHEARSAL=1` developer test exercises
only a tiny populated APFS fixture with protected input and retained native Git
probe scratch. It requires non-forced detach without thawing that input; it
does not manufacture successful epoch evidence. The optional epoch harness can
separately select `PHEBS_T422_PRESSURE_VOLUME_REHEARSAL=1` to place its existing
preparation and execution workspace on the owned mount. Volume removal then
requires the bound latest successful joined run, closed input owners and the
existing source lease; failure retains the image and root without recursive
mounted cleanup. Go/Git preparation commands also join their complete owned
sessions; marked probe/build scratch remains until detach. Bootstrap volume
creation HOME/TMP remains outside the mount. Existing selectors are unchanged
when the volume option is absent. Neither option adds ballast/pressure phases,
complete launcher accounting or a freeze result; a full bound native rehearsal
has not yet established this release path.

The parent-bound V3 backup component can retire epoch four's store admission
while retaining only its live native database endpoint for backup. The server
cannot resume work in phase twelve; a separately admitted backup process owns
the export, and the old server must join before restore. Failed or uncertain
process joins retain custody. This is not an operator-selectable mode or a
ceremony command: full pressure/backup/restore orchestration and freeze remain
pending. Ordinary `phebs backup` behavior is unchanged.

Selected archive commands now bind their actual work reports separately from
server owners and retain each joined command's observed prefix. A bound zero
is distinct from missing coverage; later command/protocol failure keeps prior
counts but refuses completeness. These per-command reports do not grant extra
phase allowances or establish a complete archive/restore ceremony phase.

The private restored-server startup handoff retains the deadline established
before backup and transfers only successfully joined native archive custody.
Its startup/Health/stop path does not establish restored authority, archive
comparison, lifecycle completion or product-query acceptance. It is not an
operator ceremony command; ordinary serving and restore commands are unchanged.

Prospective V3 byte measurements use explicitly non-atomic custody traversals,
not point-in-time filesystem snapshots. Logical totals sum regular-file
apparent sizes; allocated totals sum linked entries' native 512-byte blocks,
including directory/symlink metadata and each hard-link path without following
symlinks. They are not unique physical or APFS clone-exclusive usage. Phase
values retain the maximum completed traversal total; a later failed required
sample retains that prior value but makes coverage unavailable and stops the
run. Numerical limits and pressure geometry, delta checks and tolerances are
unchanged. This approved prospective contract is not a completed sampler,
rehearsal pass or ceremony freeze; V1/V2 remain exact.

## Developing phebs


| Target               | Does                                                                                                                                                    |
| -------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `make dev`           | build UI + pinned whole/focused zoekt and Buf children; explicitly select `PHEBS_DEV_COHORT=whole` for both retained neutral bundles/catalogs through ordinary whole indexing, evidence, catalog, default-on bounded lifecycle, and caller-overlay paths; expose administrator lifecycle pressure/owner status in Settings without seeding historical rows; explicitly disable synthetic response fixtures; run with embedded UI |
| `make dev-api`       | backend-only loop over the same explicit whole-repository neutral cohort and real store-derived paths (placeholder UI page, fast)                                           |
| `make build`         | version-stamped `./phebs` plus same-module `bin/zoekt-git-index`, `bin/phebs-focused-index`, and `bin/buf`; pass `VERSION=vX.Y.Z` for a release                                    |
| `make clean`         | from a verified phebs checkout working directory, remove `phebs`, `coverage.out`, the three named `bin/` children, `ui/dist`, and reserved `dist/.build-*`, `dist/phebs-*`, and `dist/.phebs-*.tmp-*` outputs; preserve data, configuration, dependencies/caches, other `bin`/`dist` entries, and custom release roots outside those namespaces |
| `make release`       | assemble a new host-native `dist/phebs-<version>-<target>` directory and canonical digest manifest; requires v-prefixed `VERSION`                       |
| `make verify-release` | reject any manifest, payload, mode, symlink, missing-file, or extra-file drift in `RELEASE_BUNDLE`                                                      |
| `make smoke-release` | run the verified bundle from empty state through auth, sync, index, search, pinned browse, and default-dark Contract Atlas checks                       |
| `make test`          | verify generated glossary projections, then `go test ./... -timeout=60m`; before running tests it fails if `surreal` is absent from `PATH`, and the runtime-only `PHEBS_SURREAL` override does not satisfy test discovery. Only exact `PHEBS_SKIP_SURREAL_TESTS=1` explicitly retains the engine-backed skips; any other nonempty value is rejected. The per-package timeout matches `ci-go`'s general allowance; `ci-go` runs `spike/t421` beside the rest under its own 120 minutes (its enclosing CI job allows 150), and child tests build pinned zoekt and Buf binaries |
| `make t20-closure`   | run the opt-in Epic 20 empty-data scale/failure journey and write its reference-machine receipt to `/private/tmp` by default                       |
| `make ui-test`       | Vitest UI tests (`cd ui && npm test`) — streaming, keyboard nav, facets, file tree                                                                      |
| `make lint`          | verify generated glossary projections, then run golangci-lint                                                                                          |
| `make ui`            | production UI build only                                                                                                                                |
| `make db-server`     | SurrealDB in server mode via docker compose (testing only)                                                                                              |
| `make verify-glossary` | regenerate the canonical Go, TypeScript, schema, MCP, and MANUAL glossary bytes in memory and reject checked-in drift                                |

`make dev PHEBS_DEV_COHORT=focused` and `make dev-api PHEBS_DEV_COHORT=focused`
retain the focused `orders-service` Search/evidence demo; its services and
relationships remain unavailable because a focused index is not direct whole
source/search authority. The default whole mode also makes T307's external
caller and bulk sentinel searchable. Explicit empty/unknown cohort selectors
refuse. Direct demo environment binding without a selector preserves legacy
focused behavior; ordinary serve without demo environment is unchanged. Whole
mode refuses configured analysis units, never removes them. When switching
modes on existing development data, wait for ordinary reindex/publication
reconciliation or select a fresh data directory; no manual manifest repair is
required or admitted.

Compatibility, indexer and search test bootstraps remove only their own
temporary fallback-tool directories after normal test returns and joined build
failures. Discovered tools and their directories are not removed. Forced
termination or a cleanup error can still leave temporary outputs; historical
directory names alone do not authorize deleting them.

`make clean` is not an index, candidate, evidence, backup, or database cleanup
command. It never reads configuration or follows `DATA`/`RELEASE_ROOT`, and no
other target invokes it implicitly. The three listed `dist` prefixes are
reserved build-output namespaces; `dist/release` packaged archives are
preserved. Run it after changing to the repository root. A `make -f` invocation
from a non-checkout directory refuses without mutation; from another verified
phebs checkout, that working checkout remains authoritative and only its owned
outputs are removed.

The hosted release gate runs four independently visible local-equivalent
targets: `make ci-static`, `make ci-go`, `make ci-race`, and `make ci-ui`.
`make ci` runs all four sequentially. The live Go targets require the exact
pinned `surreal` on `PATH`; hosted CI downloads the exact 3.2.0 Linux archive
and verifies its committed SHA-256 before any store test starts.

An annotated release tag may be created only when its exact `main` commit has
a successful **push** run of all five named jobs in
`.github/workflows/ci.yml`, including the release job; the tag commit and run
SHA must match byte-for-byte, and tags are never force-moved. Release notes
must link the run and checksum and state that Contract Atlas and proof
features are default-dark, provisional, and do not establish the closed
`NOT_ESTABLISHED` accuracy gate.

The canonical evidence vocabulary is `internal/glossary/glossary.json`.
Run `go generate ./internal/glossary` after
an approved source change; do not edit its generated Go, TypeScript, schema,
MCP, or marked MANUAL projection directly. `make verify-glossary` is
network-free and is also part of the ordinary test, lint, and static CI gates.
The generated TypeScript and MCP description inputs are contracts for later
tickets; T21.4 does not render help or register tools.


Live UI development: run `make dev-api`, then `cd ui && npm run dev` — Vite
serves on :5173 and proxies `/api` to :3070.
### Extraction progress

`GET /api/extraction-progress?repository=<name>` returns a bounded operational
view of partitioned extraction for one authorized indexed repository. The
response reports `unavailable`, an active/settled/superseded schedule state, or
`current`, together with total, materialized, pending, running, succeeded,
failed, domain, and current-domain counts. Authorization denial is a 404 and
precedes extraction-control reads. A schedule or repository-authority change
during the read returns 409; malformed controls or an invalid projection return
500.

The endpoint is diagnostic, not historical authority. It reads two exact
schedule points, one small generation inventory, and at most one current
pointer per configured domain. It does not read candidate members, source or
observation content, partition results, domain roots, or evidence payloads.

The repository-status extraction job is also diagnostic orchestration state,
not extraction-generation authority: its projection intentionally contains no
candidate, source, observation, plan, schedule, or generation identity. Under
V15, if a generation-bound schedule is active, keep waiting — live scheduler
actors can still settle and publish without the job; if it is settled with
failed partitions and complete counters, use that schedule terminal; and if it
is fully `current`, validate the exact extraction and downstream
caller/relationship authorities instead of letting the unbound job row poison
them. In every other schedule state — `unavailable`, settled successful
awaiting promotion, superseded, or incomplete settled counters — no actor
remains to finish the pipeline, so the failed or canceled latest job is
conclusive and stops the ceremony with a typed terminal rather than pending to
the four-hour deadline. The job row's exact validated terminal refusal follows
the same rule: it substantiates a bound-refused stop only in those conclusive
states. A V15 job-plane stop additionally confirms on a second identical
five-second probe, so a poll that races the schedule enqueuer or the final
promotion write converges instead of sealing a spurious terminal. The job
status and attempt count remain in operational evidence. Fresh ceremony plans,
observations, and receipts use V15 for this rule; V14 retains its historical
job-first predicate and validation, and receipt coherence checks are
outcome-restricted, so waits stopped for other reasons (diagnostic limit,
deadline, server exit) retain a terminal-shaped final projection as evidence
without failing to seal.

The ordinary path adds no operation kind or work. On the exceptional V15 edge
where a failed/canceled job accompanies a current schedule, the inspector now
continues into existing bounded validation that the former terminal skipped:
exact extraction-authority validation that globs at most 64 retained generation
controls; each matching generation status opens up to 64 domain plans, checks
at most 490 expected partition-result records per domain, and reads domain-root
and current authority, stopping at the first complete generation (about
2,007,040 result checks at the full envelope). It then makes one caller-
generation progress request and the applicable relationship-root and service-
catalog authority checks. The full extraction scan is memoized on the
extraction probe digest for the life of one convergence wait, so while the
schedule and job projection are unchanged the five-second poll re-reads one
digest instead of repeating the scan; the scan re-runs only when the probe
digest changes. It adds no source/content, candidate-member, corpus, shard, or
Git read, and no write, transaction, child, goroutine, lock, retry, startup,
sync, no-op, or publication-transition work.

### Relationship convergence classification

T40.13 V16 and later plans use the V16 relationship observer contract. After
caller authority is current, the inspector no longer treats every
relationship-root error as an undifferentiated control failure. It records one
source-free boundary: `current_control`, `authority_incomplete`,
`authority_mismatch`, `successor_absent`, or
`successor_settled_without_current`. The class is part of the probe digest and
is retained in the convergence transition, observation, and receipt.

An absent or mismatching root is paired with the current bounded
`service-relationship` schedule. Active schedule authority stays pending. An
exact settled failure retains its typed refusal or terminal outcome. Settled
success without matching current authority, malformed schedule/control state,
or an absent successor is terminal. A non-refusal terminal is accepted only
after the same exact class/root/schedule probe repeats on the next five-second
poll; the V16 receipt records exactly two confirmations. This distinguishes a
real stranded pair from the enqueuer, current-pointer, and final-settlement
races without waiting for the four-hour deadline.

The exact extraction scan is cached on both the extraction probe digest and the
relationship generation against which it was checked. A newly appearing or
changed relationship root forces one fresh extraction/root parity scan; later
polls over the same pair reuse it. That scan has the existing worst-case
envelope: at most 64 retained generation controls, each with up to 64 domain
plans and 490 partition-result records per domain plus domain-root/current
authority, stopping at the first complete generation (about 2,007,040 result
checks at the full envelope). A missing/mismatching root adds one bounded
current-schedule projection per poll. A stable valid root adds no schedule read
and no repeated scan. There are no new production requests or writes, source,
candidate-member, corpus, shard, Git, or content reads, child processes,
goroutines, locks, retries, startup/sync/no-op transitions, or storage.

`t40r1-neutral-27` remains immutable V15 stopped evidence. Its source-free
package is
`sha256:291336d632150b1c0101da65ab2621f7c410d218a08ef53da1d065c5c2a1a758`.
Both cold profiles and structural warm-noop converged; structural delta B moved
from relationship `pending` at 3,250,113 ms to generic `control` 4,974 ms later
and retained that unclassified shape through the deadline. Its retained
extraction counters are the last extraction-stage projection, not proof that
the pipeline remained at extraction after inspection moved downstream. V16 is
a prospective classification/revalidation correction; it does not
retroactively pass or diagnose neutral-27's destroyed private state. V15 and
earlier receipt validation and serialized bytes remain unchanged.

### Derived-publication lock liveness

Extraction source leases include the repository work lock. For a newly
executed partition, that lease now ends immediately after the immutable result
file and its directory sync are durable. Domain assembly, the exclusive
derived-publication fence, current-pointer publication, and downstream
settlement therefore run without the repository lock. Replayed installed
results still open no source lease. This preserves exact result and authority
validation while removing the repository-lock-to-publication-fence wait edge.

The startup artifact audit holds the shared backup/mutation fence.
Each repository lock has a 250-ms wait limit. The first busy mirror stops
the audit and releases the fence. Startup treats this as a failed
trust-boundary audit.

Live orphan cleanup runs separately from sync jobs. It keeps discovery
serialized through the pass and takes the reload and backup locks for
one repository at a time. It probes the mirror lock for up to 250 ms,
rechecks ownership and checks legacy shard metadata before marking the
repository as deleting or canceling pending jobs. A busy mirror releases
the fences for that repository. Other candidates proceed and the worker
retries the failed repository with backoff. A retry repeats the orphan
census and the checks for eligible repositories without repeating network
discovery. The 250-ms limit covers only the mirror lock wait.

Relationship unavailable transitions and relationship build chunks acquire
their shared mutation fence through 25-ms probes with 10-ms retry delays and a
five-second total deadline. Immediate acquisition remains one lock call. Under
continuous contention the operation makes at most about 143 probes and returns
a typed deferral. An unavailable-authority reconcile returns that outcome to
whichever lease-owning runner invoked the publication callback: resolver and
caller callbacks defer their ordinary job, while observation and extraction
callbacks defer their generation chunk, all without consuming an attempt. A
direct startup reconcile remains a reported failure because no runner or
scheduler lease owns it. A relationship build returns the same outcome to the
generation scheduler. The scheduler moves the exact chunk from running to
delayed pending, decrements the repository-wide running token, and leaves its
attempt and materialized counters unchanged. The chunk is ineligible while `not_before` is
in the future, and another ready stage may claim the released token. The delay
is the scheduler store-call timeout plus one poll interval, leaving one full
poll interval after any successful response even when the store call consumed
its timeout envelope; its absolute fence is recomputed inside every Surreal
conflict retry. The token stays intentionally
repository-wide, and attempt/backoff, memory, descriptor, and concurrency
ceilings are unchanged.

Startup service-catalog reconciliation visits the installation repository
list serially and invokes relationship reconciliation for each current,
published, or legacy-imported selected repository. That existing list has no
installation-wide cardinality cap. A current matching relationship root still
returns before mutation-lock acquisition. An unavailable transition under a
persistent exclusive fence may now spend up to five seconds per eligible
repository before recording that repository's failure and continuing, so the
startup edge is O(repositories) and can add up to five seconds times the
eligible repository count. Startup retains no waiting goroutine or repository
token after each bounded failure.

The extraction path adds no read, write, hash, heap allocation, or child process
and shortens one held lock. Uncontended reconciliation adds no scan or write and
bounds its opposite-order wait. A busy orphan requires no visibility
change or rollback. Relationship contention adds bounded lock
syscalls plus one same-row deferral transaction under a scheduler or ordinary
job owner. A deferred upstream publication callback may repeat that owning
handler's existing bounded work at its runner or scheduler cadence; direct
startup pays the serial bound above. No goroutine, lease heartbeat, retry
successor, failed attempt, or repository token remains pinned by build-lock
acquisition.
These are production liveness fences, not evidence that neutral-27 encountered
a particular private lock state.

New non-Kafka extraction plans use the version-2 domain-result contract: each
partition retains the 64-MiB candidate-member reservation ceiling while the
cumulative domain input is bounded independently at 1 GiB. New
`kafka-producer` plans use version 3 with measured aggregate reservations of
262,144 facts, 524,288 rows, 262,144 references, and 256 MiB each of canonical
and encoded output. Version 3 separately retains 64-MiB per-partition canonical
and encoded backstops. Existing version-1 and version-2 plans keep their exact
serialized identities and original validation during restart, recovery,
archive, and downstream reads. This transition requires no operator migration
or configuration change.

### T40.13 V17 interruption lifecycle evidence

The retained `t40r1-neutral-28` source-free package is immutable V16 stopped
evidence, not a gate pass. Its package digest is
`sha256:ba1a583b08494d932ee1e769161e1e4ee9343720b72d8fc30b26245f98597f5b`
and its exact source is `26ca6d7e0375eb82be8731a4a6779a88107b8d86`.
Cold, warm-noop, delta B, and return A converged; interruption stopped as
generic `operational_failure`. V16 did not retain an interruption substage, so
operators must not infer whether backup, restore, ephemeral-control discovery,
first stop, or restart failed.

Fresh T40.13 freezes use V17. After the live interruption backup is restored
and exact A is verified, the harness deliberately advances the local semantic
source A→B. It consumes generation lifecycle reports incrementally from the
measured start offset of that server log. The trigger is satisfied only by an
`extraction-partitions` start whose immutable generation binds exact revision B
and whose current local-store projection still matches identity, repository,
stage, generation, attempt, and `running` status. The stop is commanded at
that durable lease boundary; because the graceful drain may settle or release
the selected lease before process exit, the receipt does not assert an
interrupted lease. Instead, after the offline B→A return and restart, the
harness re-projects the trigger chunk and requires a recovered, non-running
fate within a bounded window, recording it as `trigger_recovered_state` —
a lease still running after restart fails the phase as a recovery regression.
The restart must also recover exact A authority, retain no partial derived
publication state (including the hashed `relationship-publications` layout),
and carry its `interruption-restart` startup observation: a substage at or
past restart convergence refuses to validate without it, closing the
neutral-28 missing-startup gap. A B-bound schedule that settles before any
lease is selectable stops the wait immediately with a typed unsatisfiable
result instead of idling to the trigger deadline, and one transient store or
authority read failure retries on the next poll rather than aborting the
ceremony.

The V17 observation and receipt record the last closed interruption substage
and the trigger's source-free stage, generation digest, chunk digest, explicit
attempt, phase-relative wall time, and recovered post-restart state. They
exclude repository paths, source
content, worker identity, lease tokens, store timestamps, raw errors, logs,
credentials, and responses. V17 reuses the V16 relationship inspection
contract. The pointer-backed diagnostic is absent from V1–V16, preserving
their validation and serialized bytes.

This is ceremony-only work. It removes the V16 once-per-second shallow
filesystem marker scan and adds one local semantic A→B update plus one offline
B→A update, each through one bounded `git update-ref` child. The existing
production pipeline runs only until the first exact
running B extraction lease. Log input is read in 64-KiB increments, with a
1-MiB partial-line and 400,000-report per-poll ceiling. Lifecycle stages are a
closed set; non-extraction reports are validated and discarded. Every 250-ms
poll examines only still-active extraction reports, revalidates each exact
generation/revision binding, and performs one bounded source-free lease read
per candidate until selection. Settled reports and authoritative non-running
states remove candidates. Independently of stale prior-revision lifecycle
entries, one current-schedule progress projection runs at most every five
seconds; an exact B-bound settled schedule seals
`interruption_trigger_unsatisfiable` immediately. After restart, recovery opens
one local source-free reader and performs at most one 30-second-bounded trigger
lease projection per second for five minutes before closing it. A successful
projection is followed by one bounded filesystem pass over the three derived
roots (at most one repository and 4,096 controls per directory, including the
observation-v2 directory) and the one-repository/4,096-control hashed
relationship-publication directory. The receipt adds one fixed-size diagnostic
object.

There is no new production request, sync tick, startup/restart owner, retry or
no-op path, publication transition, authority, API/store schema, cache, lock,
worker concurrency, admission or safety bound, child process, disk allocation,
or release claim. A failed V17 run should be classified from its retained last
substage; it must not be relabeled from the previous phase's last progress
snapshot. The substage vocabulary is one closed ordered list shared by the
recorder and the validator, so a mismatch can cost precision but never an
unsealable observation; `recovery_verification` covers the post-restart lease
and partial-state checks and `teardown` covers final metering, the last server
stop, and safety enforcement, so a post-convergence failure is never
misattributed to restart convergence. Lifecycle log validation is
version-gated: V16 execution keeps its frozen extraction-only fatal contract,
while V17 checks structure fatally and validates-then-discards vocabulary
drift, because the store lease projection — not the log — is the selection
authority. Neutral-28 remains `unclassified` and cannot pass retroactively.

### T40.13 V18 authoritative interruption trigger diagnostic

`t40r1-neutral-29` remains immutable V17 `unclassified` evidence. Its verified
source-free package is
`sha256:4ba484f9b22902edda41179d0b790cec018c2ecc12fa7baaed66049c8315fcd8`;
it binds source `5707856b2ce72404fff7eca34a384e69b9e1169b`, plan
`sha256:c18621ef92664c042103592dfbfd12918a7eb4e974fa0f6a9041168b60ba22b7`,
observation
`sha256:d44420f7e179c54d76bb125a1396b90aaf3ac3ce60a59b36279d8d544ce0c825`,
and receipt
`sha256:3049b7a452f1932bfcf21d734cb7afb8c4a61a4a9f3ab202aa26eb9af8cfdd51`.
The interruption stopped at `active_lease_wait` without trigger fields. That
record proves only that V17 did not select a lifecycle-discovered B extraction
lease within 90 minutes; it does not prove that such a schedule existed or
identify an upstream boundary.

Fresh plans use V18. Both local-store readers, the lifecycle cursor, and the
exact inspector are opened before the A→B source transition. The trigger reads
one running chunk directly from the
exact current `extraction-partitions` schedule, then rechecks the current
schedule, exact chunk identity, and local runtime before accepting it. The
generation must still bind revision B. Lifecycle logs remain incrementally
parsed for closed structural corroboration, but their start/settle timing is no
longer discovery authority. Alongside lease selection, the existing exact V16
inspector records the last source-free stage, closed class, probe digest,
phase-relative wall time, and digest-change count. A terminal projection seals
`interruption_progress_terminal`; a no-trigger deadline with retained progress
seals `interruption_trigger_deadline`; complete convergence or an exact
B-bound settled extraction schedule seals `interruption_trigger_unsatisfiable`.
No raw error, response, path, worker, token, timestamp, log, credential, or
source is retained. V1–V17 validation and bytes remain unchanged.

Lease selection is independent of the exact inspector: one inspector and one
schedule-progress projection may run on their own local-store connection while
the selector continues sampling. The goroutine is canceled and joined before
either connection closes. Stale-worker uses the same exact-current selector
instead of lifecycle timing. This is ceremony-only read/evidence work. The log keeps its 250-ms cadence and
64-KiB read, 1-MiB partial-line, and 400,000-report-per-poll bounds. The exact
current-running selector runs at most four times per second, with a two-second
call bound, and performs bounded
current-pointer, one-row, current-schedule, identity, and runtime-fence reads.
The exact inspector runs at most every five seconds with a 30-second call
bound. Before extraction it performs the existing bounded authority reads and
requests. At the extraction boundary its existing worst envelope is at most 64
generation controls × 64 domains × 490 partition-result slots, stopping at the
first complete generation and retaining the relationship-pair memo for the
life of the inspector. It adds no source/content/candidate-member/corpus/shard
or Git read and no write. Five fixed-size scalar/digest fields are added to the
V18 observation/receipt. Production request, sync, startup, retry/no-op,
publication, worker, authority, schema, API, cache, lock, concurrency, bound,
memory/disk ceiling, and release behavior are unchanged. Neutral-29 cannot
pass retroactively; a fresh freeze and execution require separate approval.

The opt-in production-binary readiness rehearsal uses distinct fresh semantic
repositories for interruption and stale-worker, then retains the structural
delta/return, live-backup/offline-restore, lifecycle, and authorized-query
checks. Its first run after this correction selected the lease but then exposed
a failed B extraction schedule during the return-to-A restart. That is a
production stale-authority retry blocker to correct on a stacked branch; do not
weaken the rehearsal or freeze while it fails. Pressure and scale remain
outside this small-corpus rehearsal and receive no claim from it.

### T40.13 V19 prior-gate recovery closure

Fresh freezes use V19 after the combined production-binary rehearsal closed
the earlier-gate defects. Extraction authority-fence contention is bounded to
five seconds using 25-ms probes and 10-ms waits; it returns the exact generation
chunk to delayed pending without consuming an attempt. Reconciliation replaces
a stale active extraction schedule even when exact prior domain authority is
already current. Whole-search return-to-A reactivates validated retained A
authority instead of rebuilding it, and a caller publication pointer for a
different generation enters normal repair rather than completing the job.

Restore treats schedules, current-schedule pointers, repository generation
tokens, and extraction-domain roots as restartable state. After database import
it clears those tables and lets ordinary recovery remint them; immutable
outcomes remain retained. Offline verification still proves the exact archived
source, search, observation, caller, and relationship bytes. Online validation
then compares product semantics while allowing caller and relationship control
identities to be reminted. Current extraction progress permits bounded retry
materialization above the logical partition total, but still requires zero
pending/running/failed, exact successes and current domains, and the frozen
attempt ceiling.

The ordinary uncontended/no-op path adds no query. Contention adds only the
bounded probes and one non-consuming deferral. Search reactivation performs one
retained-generation validation and pointer transition under the existing
mutation lock, with no Git/source read, zoekt child, or shard rebuild. Restore-
only cleanup performs bounded full deletes over four generation-schedule tables
and extraction-domain roots. The ceremony-only stale-worker diagnostic performs
one exact current-schedule supersession write. While the opt-in rehearsal is
pending, source-free schedule diagnostics read one bounded progress projection
at most every 30 seconds; asynchronous partial controls are allowed five minutes
to clear at 250-ms cadence before failure. The combined semantic, structural,
and stale-worker rehearsal passed in one process. This establishes readiness
mechanics only—not pressure, scale, SLO, accuracy, release, migration, or
decommissioning—and does not pass any prior ceremony retroactively.

### T40.13 neutral-31 caller publication repair and V20 terminal fence

Neutral-31 is immutable V19 stopped evidence. Its verified source-free package
is `sha256:7e6301197b505dfd07718e97caf2565ead7037d70fb65a5d3098f5b91ab72543`
at source `5434bb382182251f356040eee15ac8766e2292d2`. Structural cold settled
extraction, reached caller generation, and then retained one unchanged caller
projection until the four-hour convergence deadline. A synthetic
production-binary rehearsal localized the stop without retaining private
source: all eight caller pairs and admission were complete, but the publication
transaction rejected the canonical downstream-authority V2 envelope because
its store-side validator still understood only V1.

Caller publication now uses the shared canonical V1/V2 validator and requires
the decoded authority to be usable and to match the generation repository and
upstream digest exactly. A V2 publication therefore commits through the same
transaction and ownership fences as V1; malformed provenance, unknown schemas,
repository drift, digest drift, unusable roots, noncanonical bytes, and
envelopes above the shared 256-KiB ceiling still fail closed. Historical V1 authorities remain
valid. This is a validator compatibility repair, not a new authority or
migration.

Fresh ceremony schemas advance to V20. If caller progress is `missing` or
`stale` while its exact pair projection is complete, all settled pairs
succeeded, and none were refused, V20 treats the absent publication as a
terminal candidate. It seals `caller_generation_terminal` only after the same
source-free probe repeats five seconds later. A publisher that wins the race
changes the probe and convergence continues. V19 and earlier retain their
historical pending classification and receipt validation.

Publication attempts validate the at-most-256-KiB upstream envelope.
V2 performs a canonical decode/marshal plus one provenance and one semantic
SHA-256 over at most 64 bounded domain headers before the existing transaction;
V1 retains its semantic hash. There is no new query, lock, transaction, retry,
startup scan, sync tick, child, source/Git/content/candidate/corpus/shard read,
cache invalidation, or concurrency. Ordinary convergence polling is unchanged.
Only the complete/all-success-but-unpublished V20 edge adds one caller-progress
request after five seconds. The upstream ceiling is the one production bound
changed by the subsequent maximum-shape audit; all other safety ceilings remain
unchanged. Neutral-31 does not pass retroactively, and this correction alone
does not authorize integration, freeze, execution, release, or any scale/SLO
claim.

### T40.13 caller maximum-shape and restart-repair audit

The post-neutral-31 production audit found that the downstream-authority model
admits a canonical 64-domain envelope larger than the store's former 64-KiB
limit. The exact maximum-shaped model fixture is 138,832 bytes. Authority
validation, caller-generation construction, and caller publication now share a
256-KiB ceiling, so every structurally valid V1/V2 authority fits while an
unrelated opaque payload remains bounded. A real Surreal publication test
commits and reopens the 64-domain V2 envelope, and a historical V1 envelope
passes the same transaction and current-pointer path.

The same audit seeded the durable neutral-31-shaped restart state: one failed
caller job at its final attempt, complete upstream candidate and resolver
authority, and no caller pointer or publication marker. The existing candidate
startup backfill exact-republishes its current pointer, the candidate
transaction repairs the resolver successor, and the resolver current/no-op
callback creates a fresh zero-attempt caller successor while retaining the
failed history row. No second caller-wide startup scan is added. A caller
current-pointer callback failure remains retryable, and its next warm turn
replays relationship reconciliation before the caller job can finish.

V2 validation can decode and canonically marshal at most 256 KiB twice around
the existing store transaction and performs the existing provenance and
semantic SHA-256 passes; V1 performs its historical semantic pass. The raw
authority is retained in the caller pointer and scalar startup summary, so the
existing installation-wide pointer-summary query can carry up to the product
of its 65,536-pointer ceiling and this per-authority ceiling (16 GiB before
JSON/SDK overhead) in the theoretical all-maximum shape. That pre-existing
all-pointer startup design is now explicitly recorded as a follow-up capacity
boundary; the T40.13 ceremony uses one repository and does not establish that
installation envelope. Ordinary nine-domain publications remain far below the
new ceiling and add no query, lock, write, retry, worker, source/Git/content
read, or concurrency. No wire schema, digest, API/OpenAPI field, retry policy,
or ceremony claim changes.

### T40.R1 pre-ceremony readiness closure

The post-neutral-31 readiness review closed two production defects before the
next ceremony. First, the generic job runner (indexing, extraction,
caller-leaf, resolver, and sibling queues) no longer kills a healthy handler
on its first transient heartbeat error: a confirmed-beat lower bound tolerates
client-side store errors until the existing `StaleAfter` cutoff, exactly as
the generation scheduler has done since the ceremony-21 correction, while a
lease fence remains definitive. This removes the path where one slow
surrealkv beat consumed a retry attempt mid-turn and a short degradation
window chained into permanent job failure in a frozen corpus. The reaper's
durable cutoff is unchanged; a row reaped during a tolerated error window
still surfaces as definitive lease loss on the next successful beat.

Second, the repo row now carries a caller-leaf job projection beside the
indexing and extraction ones: job creation links `latest_caller_job` inside
the existing queue transactions, and `/api/repo-status` serves `last_caller_job`
(status, attempts) under the same unavailable/exact discipline. Evidence and
operators can now distinguish a dead caller pipeline (settled failed job, no
pending successor) from a live slow one without reading queue tables. The
projection adds one bounded repo-row link write per caller job creation and
one bounded sub-projection to the existing repo-status query; no new query,
lock, retry, or concurrency.


### V21 caller evidence freeze-readiness correction

The declaration-independent caller progress route now serves schema
`caller-generation-progress-v2`. After repository authorization, it reads one
repository-keyed caller-job projection and returns `caller_job_state` plus the
live linked job's status and attempts beside the existing bounded caller
generation progress. The ceremony consumes that one response; it does not add
an installation-wide `/api/repo-status` request to each caller-generation
poll. The separate repository-index inspection retains its older status read.

The targeted store read selects one repository and its linked live caller job.
It performs no repository inventory, connection expansion, job-history scan,
source/Git/content/candidate/corpus/shard read, or write. It is one bounded
query inside the already rate-limited caller-progress request and replaces the
former second HTTP request and its installation-wide status materialization.
The response remains capped at 32 KiB and retains at most 32 typed refusal
summaries.

Fresh V21 receipts record generation-digest validity, the complete pair
counters, those bounded refusal summaries, and the caller-job projection.
Receipt validation derives caller terminal and exact bound-refusal outcomes
from the same mutually exclusive predicates as the inspector. Active work
holds non-refusal terminals, current complete/all-success authority is not
terminal, missing/stale incomplete authority without a settled dead job stays
pending, and an exact admission refusal cannot be relabeled as a generic
terminal.

During upgrade, enqueue transactions also repair `latest_caller_job` when a
pre-cutover pending caller row is coalesced. That is one repo-row update inside
the existing enqueue transaction, with no new job, history scan, attempt, or
startup migration. Every generic enqueue/successor transaction evaluates one
constant-time caller-kind/existing-row conditional, and each domain caller
transaction evaluates one projection conditional; a non-caller enqueue or an
already-current projection reads or writes no additional row. No lock,
concurrency, cache, source read, child-process, memory/disk ceiling, or startup
scan changes. Finally, the custody execution marker is created with an
exclusive atomic write only after read-only preflight succeeds. A failed
prerequisite is retryable; successful preflight still permits exactly one
state-mutating execution.

### T40.R1 resolver job projection

The repo row now links its latest resolver-catalog job
(`latest_resolver_job`) beside the indexing, extraction, and caller-leaf
projections, written by every creation path including the seven domain
fan-out transactions; coalescing into an exact pre-cutover pending row
repairs the marker. `/api/repo-status` serves it as `last_resolver_job`, and
caller-generation progress v3 returns it beside the caller projection through
the same bounded single-repository request. Operators and evidence can now
distinguish a caller successor that will never be minted (settled dead
resolver job) from one that is merely late (active resolver job), without
reading queue tables. Each creation adds one bounded repo-row link write
inside its existing transaction; the progress request gains one single-record
query and no installation-wide scan, new lock, retry, or concurrency.
Historical
caller-generation-progress v2 responses remain valid.

### T40.R1 V22 interruption recovery and lifecycle retention

Neutral-32 stopped honestly at `interruption/recovery_verification`, but its
five-minute row-presence proof ran after roughly eighteen minutes of restart-A
convergence. The restarted server had already reaped the selected B extraction
lease. Two later extraction incarnations then placed that retired schedule
beyond the retained-two generation policy, and the enabled five-second
pressure lifecycle sweep deleted the schedule and chunks before the proof
opened its reader. Repeated `not found` therefore proved neither a running
lease nor failed recovery.

Fresh V22 execution records the selected chunk's exact schedule digest and
runs recovery verification immediately after the restart reaches HTTP ready,
before restart-A convergence. A present exact chunk must leave `running`.
When the chunk is absent, the reader fences the current schedule pointer around
an exact-digest lookup. Only two consecutive, one-second-separated projections
of a digest that is non-current beside a distinct current successor and either
absent or retained as settled/superseded seal the typed `collected` fate.
Missing-current or current/active selected
authority, pointer movement, digest/scope mismatch, store error, or a
still-running chunk keeps polling and fails at the fixed five-minute bound.
Restart-A convergence follows this proof; the existing partial-derived-state
clear oracle then runs under a separate `partial_verification` substage.

The V22 observation also records the generation-schedule lifecycle owner's
latest bounded status immediately after recovery and after A convergence:
state, completeness, at most 64 scanned candidates, at most 16 deletions, and
the backlog bit. These are point-in-time last-cycle counters, not cumulative
deletion totals. V17–V21 keep their historical substage order and validation.

Cost reuses the existing exact chunk selection at trigger capture and moves
the one-second recovery poll. Each chunk/current-schedule store read inherits
the existing at-most-64 retryable-query loop. Only after `not found`, one poll
adds current schedule, one direct exact-digest lookup, and current confirmation
(at most 129 physical store queries if both current reads exhaust their retry
allowance); the outer loop can begin at most 300 polls inside five minutes,
while 30-second per-call deadlines reduce that count under slow failures. Each
of the two `/api/lifecycle-status` requests serializes the monitor's at-most-32
in-memory owner summaries and retains one; it performs no store or disk read.
There are no
new production writes, lifecycle mutations, source/Git/content/candidate/
corpus/shard scans, locks, job attempts, child processes, authority changes,
or admission/concurrency limits. Neutral-32 remains stopped; use a separately
reviewed V22 freeze for any future execution.

## T40.R1 V23 ceremony-oracle operations

Fresh V23 ceremonies require one complete process-observed lifecycle owner
cycle before the runner may take its one-hour idle interval. If the durable
rotation cursor resumes in the middle, startup can run the suffix and then one
full cycle—fewer than 64 turns for the at-most-32-owner controller—at the
existing five-second backlog cadence. Healthy steady state and pressure-
accelerated cadence are unchanged; every owner keeps its existing scan,
delete, query, lock, and cursor bounds.

Execution preflight runs `du` twice over prepared custody (allocated and
apparent bytes) before writing the executed marker. This is a full filesystem
namespace/metadata scan with no file-content read. It ensures the 82% pressure
target can still be reached inside both the 80-GiB ballast limit and the
remaining 96-GiB total custody allocation. The ballast phase remains the sole
writer and requires lifecycle `collect`; an observed 81–83% is accepted for
shared-filesystem snapshot movement. A deadline while entering `collect` is a
typed production-pressure `reduce`; collection-cycle deadline is a typed
frozen collection-review `cohort_experiment`. Post-removal pressure recovery
is classified separately below.

After a stale-worker lifecycle `completion_failed`, the harness reads the exact
selected chunk every 250 ms until it is canceled by the reaper, is proven
collected under the exact retired schedule, or the existing 20-minute bound
expires (at most 4,800 outer reads). Any different settled state or unknown
settled vocabulary fails immediately. Normal `stale_fenced` completion adds no
store-read tail. Collection and authorized-query refresh
their stable semantic baselines after successful re-projection; this hashes
already-open bounded fields and adds no request.

Each authorized endpoint has at most three attempts. Transport failures and
HTTP 409 wait one second between attempts; the HTTP client keeps its existing
30-second request timeout. The complete two-profile suite has at most ten
endpoint checks because either relationship response may carry a citation. It
therefore permits at most 30 requests and 20 seconds of retry delay if each
check succeeds only on attempt three; the first terminal failure stops later
queries. Evidence retains only the frozen profile, query name, failure class,
numeric status when applicable, and attempts. It never retains URL, response,
credential, or raw error text. V1–V22 validation remains historical, and this
operational hardening changes no product API, authority, admission, or release
posture.

Post-review V23 corrections keep that evidence sealable under correlated
faults. A lifecycle owner may report `error/unavailable` while retaining the
bounded counters from a successful sweep that lost its final CAS; V23 records
those counters, while V22 keeps its zero-only contract. Authorized-query
diagnostics survive a simultaneous meter-finalization failure or review/total-
wall ceiling, but a local inspector/setup failure is not attributed to an
endpoint. The historical one-attempt unauthorized probe still treats every
non-401 response as its frozen exact oracle.

Before destructive teardown, a completed run validates its entire known
evidence shape against a synthetic successful teardown record. The real
teardown metrics are recorded and validated again afterward. Schema drift now
retains custody on both stopped and otherwise-successful paths.

Pressure entry and pressure recovery are distinct decisions. Failure to enter
production `collect` remains the frozen substantiated `reduce`; delayed disk
reclaim after ballast removal is the unsubstantiated
`pressure_recovery_deadline_expired`. The pressure restart snapshot uses the
same stable semantic authority as collection and authorized-query, so a valid
relationship re-mint does not become drift.

For fresh V23 interruption evidence, `pending` is reclaimable rather than
recovered: it waits beside `running` for a closed chunk fate or the existing
twice-corroborated collection proof. V22 preserves its historical pending
acceptance. stale-worker remains log-only unless it sees
`completion_failed`; only then does it poll the exact row at 250-ms cadence.
If the row has already been collected, one exact retention projection must
bind its selected schedule digest, prove a distinct current successor, and
show the selected schedule absent or settled/superseded before the harness
records the stale fence. Current, active, malformed, moving, or unreadable
authority fails closed. Each recovery store call is bounded by 30 seconds.

The two lifecycle evidence snapshots retry transient HTTP/status/shape errors
inside their existing 30-second windows: at most one five-second request per
one-second loop, so immediate failures start at most 30 requests per snapshot.
Interruption can use its existing 300 one-second outer polls when a selected
row remains pending. After `completion_failed`, stale-worker adds at most 4,800
outer store polls/20 minutes; a missing row adds its exact retention read.
These are harness-only reads and validation. They add no production work,
source/Git/content/corpus read, persistent schema, authority, lock, write,
attempt, allocation, or release authorization.

## T40.R1 V24 interruption requeue evidence

Neutral-33 passed cold, warm-noop, delta-B, and return-A, then stopped at the
immediate interruption recovery check. V23 could not pass that check on the
normal recovery path: before B-schedule supersession, release, deferral, or
reaping returns the interrupted current chunk to pending stale priority with
its lease cleared. V23 rejected every pending row, while done/failed needed the
row to run and canceled/collected needed later supersession.

Fresh V24 records `requeued` only after two consecutive one-second projections
bind the exact trigger identity, schedule, repository, stage, generation, and
attempt to `pending`, stale priority, and no lease. A never-run priority-zero
row, any leased row, `running`, identity drift, a single sample, or a read
failure cannot pass. Closed fates and the twice-corroborated collected proof
are unchanged. The projection exports priority and a lease-presence boolean;
it never exports the lease token, worker, timestamps, or errors.

The recovery loop keeps the same one row read per second, 300-start/five-minute
ceiling, and 30-second call deadline. Requeue adds one confirmation second and
two scalar copies, not another query. There is no production write, retry,
lock, worker, queue, authority, API/OpenAPI, persistent-schema, source/Git, or
corpus-read change. V22 still accepts its historical pending fate, V23 still
refuses it, and V1-V23 evidence remains frozen.

## T40.R1 V25 ceremony feasibility and evidence firewall

On Darwin, V25 process accounting uses bounded native parent traversal and one
kernel task-all-info record per accepted root or descendant. PID, PPID, start
identity, command class, and resident bytes therefore come from one observation.
A child that exits before its record is read is absent from that accepted
250-ms sampled-lifetime observation. One attempt inspects at most 128
descendant candidates across the whole traversal, including disappeared or
drifted candidates. A descendant task-all-info `EPERM` adds one privilege-free
short BSD read only to prove that the PID is missing or no longer belongs to the
parent that discovered it; only that reuse/reparent transition is absent from
the sample. Root task-all-info `EPERM` is always sticky. A still-parented denied
child, invalid record, parent/class/identity
drift, other permission/system failure, duplicate, or overflow remains
fail-closed. If
the sole process `Wait` owner marks root exit while a
sample is being observed, that attempt commits nothing and the sampler takes
exactly one fresh handoff observation under the same two-second deadline. A
root already known exited must have no descendants. This changes neither the
durable custody-lease absence proof nor Linux's bounded split-observation retry.

Fresh V25 freezes a twelve-hour total ceremony review ceiling. This value is
derived from the retained neutral-33 phase timings and applies only to the
source-free mechanics ceremony; it is not a production timeout or SLO. The
pressure preflight also projects a frozen 72-GiB pre-pressure custody peak onto
the current filesystem. The projected host must remain below the 80% lifecycle
soft watermark and retain enough of the existing 96-GiB custody envelope to
reach the ballast target. Refusal happens before the executed marker, so free
host space and rerun preflight rather than starting a doomed ceremony.

Extraction transitions from an existing schedule use a predecessor-bound
operational schedule identity while retaining the exact content generation as
the binding target. This makes A→B→A and settled-successor recovery legal under
immutable scheduler rows. Lifecycle owner errors retry at the existing
five-second backlog cadence. A stale-worker `heartbeat_failed` report waits for
the same exact canceled/retired store proof as `completion_failed`, and parent
cancellation remains cancellation rather than a fabricated trigger deadline.

Before custody deletion the executor now rebuilds and validates the complete
plan-bound receipt in memory. The driver also supports:

```sh
./spike/t4013/run-large-mac-ceremony.sh seal <ceremony-id>
```

Use `seal` only after execution produced `observation.json` and private custody
is absent. It rebuilds a missing receipt, resumes an incomplete derived seal,
verifies a complete seal/package, and never rewrites a differing final seal.
Before freeze or seal, an existing Ed25519 private key must derive the same
canonical identity as its public-key file; a partial or mismatched pair is a
hard stop.

`manifest.json.tmp`, `SHA256SUMS.tmp`, and `SHA256SUMS.tmp.sig` are bounded
transaction stages, not disposable residue. The driver validates each stage
against the frozen run, durably syncs it through the ceremony root, and resumes
the exact manifest, authenticated signature, and checksum authority in that
order. A crash may therefore leave zero, one, two, or all three final names.
Rerun `seal` with the same key and checkout; do not delete, rename, or hand-edit
either a stage or final. A complete seal is recognized only after the exact
ten-file inventory and full evidence verification pass. A differing existing
final is retained and refused rather than overwritten. If a crash interrupts
stage creation before validation, the next `seal` durably discards only that
invalid non-authority stage and regenerates it from the frozen inputs.

## T40.R1 neutral-34 relationship-stage cleanup

A relationship root build owns its `.stage-*` directory until publish closes
it. If the late schedule fence, extraction pin, or pre-commit publish step
fails, the runtime now removes and durably syncs that unpublished stage before
returning. Successful publication remains immutable; startup repair and the
relationship lifecycle sweep remain fallback cleanup rather than the normal
failure path. This adds no healthy-path filesystem work beyond one closed-state
check and changes no operator command, schema, authority, or gate deadline.

## T40.R1 V25 pre-freeze readiness protocol

Use a clean checkout at the exact reviewed commit and run:

```sh
./spike/t4013/run-large-mac-ceremony.sh preflight
```

This is the required cheap host/module/command gate before requesting a freeze.
It performs the prospective V25 host-bound freeze in temporary output,
including the exact ceremony filesystem's projected pressure and atomic
evidence operations, verifies a fresh custody-local module graph, and prebuilds
the exact V25 freeze, promotion, Prepare, Execute, Cleanup, lock, and receipt
commands. It removes the private module and build caches before returning. It
does not run the
process-launching production/harness packages, focused real-tool proof, or
semantic/stale-worker rehearsals inside ceremony preflight; those remain branch
gates on the exact reviewed commit. A capacity, module, command-build, or
filesystem-protocol refusal is a pre-freeze stop: do not create a ceremony ID,
signing key, plan, or custody, and do not weaken the envelope. Move the
ceremony root to an adequate local filesystem or free independently reviewed
space, correct the module/tool state, then rerun the same command.

Execution may leave `observation.json.teardown` or
`observation.json.teardown.tmp` only after it has durably recorded an
incomplete teardown transition. If custody still exists, stop: retain it for
the separately reviewed purge and do not run `seal`. If custody is absent,
`execute` and the explicit `seal` command both route through
`t4013-receipt`, which gives the checkpoint precedence over any provisional
observation, reconstructs a conservative stopped observation, and retires the
checkpoint before source-free sealing. Do not delete or hand-edit any of these
files. A persistent frozen-toolchain mismatch must be corrected before resume;
the harness will keep the checkpoint rather than publish unsound evidence.

V25 alone uses the closed Git/Go execution contract. V1-V24 keep their prior
archive and ambient execution behavior so retained evidence remains
reproducible. Private server shutdown is process-session bounded; any forced kill
or surviving descendant is an execution failure, not a successful phase.
The V25 total clock begins when the executor is entered, including its admission
preflight. Concurrent executor/resume publication is refused. A wrapper signal,
abnormal execution child with retained custody, refused cleanup, or incomplete
preparation leaves its operation lock and private state for review.

V25 now creates `<workspace>.t4013-supervision` before its first operation
child. Its controller lock is crash-released, while one descriptor-64-or-higher
lease is inherited by every supported descendant until the controller proves
drain. PID reuse, session escape, and intermediate process exit therefore do
not authorize deletion. If the controller dies in `live` or `finalizing`, the
state is live while any descendant holds the lease and indeterminate after the
last lease closes; it never becomes drained from lock freedom alone. Teardown
binds the exact checkpoint, covers finalizer children with the same lease,
deletes custody, reaches terminal, and retires supervision through recoverable
`.retiring`/`.retired` transitions while the external prepared/checkpoint
controls remain authoritative. It removes those controls only after exact
retirement is durably confirmed.

Do not remove, rename, or hand-edit the supervision directory, its
`.creating.<token>` stage, `.retiring` directory, or `.retired` state. Do not
substitute `ps`, `pgrep`, port freedom, or elapsed time for the kernel lease.
Keep the run lock, closed execution-control root, prepared/checkpoint controls,
logs, and any custody together when a command reports live, indeterminate,
mismatched, or malformed supervision. The supported V25 driver uses prebuilt
direct operation roots with no outer `go run`. Receipt resume may complete exact
drained/terminal authority; any supervision path surviving that recovery
refuses further publication and seal. Historical V1–V24 bytes and normal
supported CLI flow remain historical; direct legacy Destroy intentionally
tightens symlinked cleanup-root and stable/retiring/retired V25-supervision
refusal.

V25 uses the persistent regular file `<run-root>/.t4013-operation.lock` as the
one custody-mutation lock for direct Prepare, Cleanup, Destroy, Execute, Resume,
and the supported shell. Do not remove it as stale: file existence carries no
liveness claim, and the kernel lock is crash-released only after every inherited
descriptor closes. The shell re-executes V25 execute/seal under this lock and
passes the exact descriptor through its closed environment. A busy lock means
another operation or surviving descendant still owns the run; retain all state
and retry only after the kernel admits the lock.

Each mutator uses preliminary bounded authority bytes only to locate the run,
then acquires the lock before custody/output preconditions and revalidates the
same exact bytes under it. Limits are 64 KiB for a plan, 256 KiB for prepared
authority, 4 KiB for cleanup control, and 260 KiB for a teardown checkpoint.
Prepared output is invalid inside custody or the reviewed module checkout.
Do not bypass these boundaries or hand-edit a prepared/checkpoint identity.

V25 commits a bounded Go execution-core subset: Go, Git/core, SurrealDB,
compiler/linker/asm, six system tools, and the reviewed Go/Git trees. It
rehashes retained host and custody-built paths at their named check boundaries;
a changed file, symlink, or PATH selection is a hard refusal. These are
pathname checks, not atomic executed-byte proof: they detect pre-check and
persistent drift but cannot detect a transient replacement restored after the
launch or prove the bytes the kernel executes after the final check.

Run V25 only on one dedicated, single-operator host. Before preflight, disable
automatic/manual package, OS, and tool updates and stop every other same-UID
writer/process; keep that state through source-free packaging. Export the exact
attestation for every operational command:

```sh
export PHEBS_T4013_HOST_STABILITY_ATTESTATION=dedicated-single-operator-host-with-tool-mutation-disabled
```

The Bash interpreter and builtins plus driver's `awk`, `basename`, `chmod`,
`cmp`, `cp`, `date`, `df`, `dirname`, `du`, `env`, `find`, `grep`, `lsof`,
`mkdir`, `mktemp`, `pgrep`, `ps`, `readlink`, `rm`, `rmdir`, `sed`, `shasum`,
`sort`, `ssh-keygen`, `sysctl`, `tar`, `uname`, `uniq`, and `wc` utilities are
an enumerated trusted host TCB rather than plan-committed executed identities.
Existing path/content/tree checks remain defense in depth. An adversarial
same-UID boundary requires a separately reviewed atomic snapshot/fd-execution
design; V25 does not authorize it. Full Go/Git tree hashing remains limited to
fixed admission and terminal snapshots.

The shell driver is the only supported V25 ceremony admission path. Direct
`cmd/t4013-*` binaries are low-level library/harness interfaces and historical
construction references, not V25 operational procedures; do not use them to
admit, freeze, execute, resume, or seal a ceremony.

V25 Prepare also writes `.t4013-execution-controls.json` inside custody and
binds its digest in `prepared.json`. Its HOME, XDG config/cache/data, temporary,
module, build, PATH, and Git exec selections are fixed; shell startup controls
and ambient Go/Git configuration are absent. Do not edit or replace that
manifest or its `.t4013-execution/{home,tmp}` directories. Execute reopens the
same bounded manifest before mutation and each serve, backup, or restore start.
A fresh private module cache is checksum-verified and hashed under the fixed
100,000-entry/2-GiB tree limit, compared once after offline private builds, and
then removed together with the build cache. Their absence before runtime is an
enforced state, not a cleanup suggestion.

The shell mirrors these controls beneath the ceremony root. It ignores ambient
`CLOSED_*` values unless adopting the live inherited operation-lock descriptor,
fixes system PATH after exact Go/Git/Surreal discovery, and revalidates its
small digest-bound manifest after lock re-exec. On a proved normal exit it
removes only that exact private root; an unproven child exit retains the whole
root with custody for review. Never point a `CLOSED_*` variable at a shared
host cache, and never delete retained controls independently.

Treat every transferred `*-source-free.tgz` as hostile until verification
passes. `verify-bundle` requires exactly one identity recorded through a
separate reviewed channel; the package's `.sha256` sidecar, `signer.pub`, and
`allowed_signers` files are transfer material, not authority:

```sh
REVIEWED_SIGNER_FINGERPRINT='SHA256:<reviewed-freeze-fingerprint>'
./spike/t4013/run-large-mac-ceremony.sh verify-bundle \
  /absolute/path/to/<ceremony-id>-source-free.tgz \
  --reviewed-signer-fingerprint "$REVIEWED_SIGNER_FINGERPRINT"

# Alternative when the exact package digest itself was reviewed out of band.
REVIEWED_PACKAGE_DIGEST='sha256:<64-lowercase-hex-digits>'
./spike/t4013/run-large-mac-ceremony.sh verify-bundle \
  /absolute/path/to/<ceremony-id>-source-free.tgz \
  --reviewed-package-digest "$REVIEWED_PACKAGE_DIGEST"
```

The verifier reads at most 4 MiB of package bytes and consumes at most 1 MiB
of expanded tar bytes. It accepts only one `evidence/` directory and exactly
one regular non-link entry for each fixed evidence basename. The existing
64-KiB plan and 256-KiB observation/receipt limits apply; signer material is
capped at 1 KiB and the remaining small envelopes, manifests, and signatures
at 4 KiB each. It creates no extraction output until every header, duplicate,
type, link, per-file, aggregate, and trailing-stream check passes. It then
authenticates the checksum manifest before hashing its exact eight listed files
and verifies the frozen plan with the same trust root. Its private temporary
root is removed on success, error, INT, TERM, or HUP. Do not inspect a rejected
temporary tree or retry with an identity copied from the rejected bundle.

Do not request a freeze yet. T40.13i and later prerequisites must close the
remaining medium/low gates. `go mod verify`, the exact
filesystem projection, bounded package/race/docs gates, focused real-tool
proof, and both real-binary rehearsals must pass from one clean commit in their
designated branch-gate or preflight boundary. Passing those gates is readiness
evidence only; freeze and execution each still require Ben's separate explicit
authorization and a fresh, unconsumed ceremony identifier.

## T40.R1 neutral-35 stop and V26 executable-image accounting

Preserve `t40r1-neutral-35` and its verified source-free package unchanged.
The run converged its structural observer, then stopped because V25 could not
measure a coherent same-process executable-class transition. Do not relabel it
as a pipeline failure or pass, reuse its identifier, rerun its frozen plan, or
delete its signed evidence. Teardown already proved that derived and scratch
source custody was not retained.

Fresh V26 phase metrics count a coherent same-PID/start-token class change as a
new sampled executable-image epoch and retain only six bounded transition
directions. These facts contain no executable path, command, token, source, or
child output. A missing transition field means zero; any V1–V25 evidence with a
nonzero transition field is invalid. A same-snapshot class disagreement is
still an ambiguous measurement failure, not an exec epoch.

Receipt construction, observation resume, and returned-bundle rebuilding must
reject an observation whose schema is not the exact schema selected by the
frozen plan. Each transition direction also requires a retained sampled epoch
for both its source and destination class; aggregate child counts alone are not
sufficient evidence.

Before requesting another freeze, run the deterministic Darwin exec regression,
the complete T40.13 package and race package, the real-launcher proof, the
production-path readiness rehearsal, full `internal/store`, documentation,
glossary, shell-syntax, whitespace, vet, and independent review gates on one
clean exact commit. The nominal `t40r1-neutral-36` identifier is not selected
by this guidance. After integration, run standalone dedicated-host preflight;
then request separate freeze authorization, frozen-plan review, and exact-ID/
digest execution authorization in that order.

T40.13m cleared those gates on exact clean code commit
`97772bb69fba77feb06fa79317b401d1e0815575`; independent review found no
critical, high, medium, or actionable low issue. This is integration readiness,
not permission to select `t40r1-neutral-36`, freeze a plan, or execute it.

## T40.R1 neutral-36 stop and V27 restart data accounting

Preserve `t40r1-neutral-36` and its signed source-free evidence unchanged. The
run binds source `acc5a23f046229c580b972bcbb0107f2f7062882`, plan
`sha256:e2403ee87df84383e47b5b78a1f7fc1085425da3ec1b5af5f3214fa4e03ca9e7`,
observation
`sha256:141750ff0ae7da9af7e006bfb59cc260ff973abe02509e2e269474dea7c8d22d`,
receipt
`sha256:9d9ec605ad90ccd1010a920cb86c405656851349d85ccb0ac2243b18606e6ee6`,
and package
`sha256:e5ec0c04338b17d91064c160f34a1a78b6ba174773107bfd592d2bf80f0e0677`.
Preflight, cold, warm no-op, delta B, and return A succeeded. Interruption
selected an attempt-zero `extraction-partitions` chunk, returned the source to
A, then stopped after 6,059,839 ms at `restart_start` with
`failed_phase_measurement_unavailable` and an unsubstantiated `unclassified`
decision. The signed V26 bytes do not identify which data gauge failed or
retain its private raw error. Do not call this a process or pipeline failure,
infer recovery, treat it as a pass, reuse its ID or plan, or start another
ceremony from its generic code. Recovery verification and all later mechanics
phases did not run. Teardown completed in 187,542 ms with
`derived_data_retained=false` and `scratch_source_retained=false`.

V27 makes a restart meter begin at one coherent data boundary. When the first
server's phase meter finishes successfully, it may return a private
`dataMeasurementBoundary` containing only the raw end allocated-byte value and
canonical workspace. The immediately following restart may consume that value
exactly once and only for the same workspace. The handoff is process-private:
it is never serialized, signed, logged, or accepted from a plan, prepared
manifest, observation, or receipt. A missing boundary takes one allocated-only
gauge before launching the server. The allocation sampler and meter wall clock
start from that prelaunch value. If the prelaunch gauge fails, no expected or
active meter exists; after process launch, the meter is tracked before health
so a health failure remains completely inventoried. Each strict allocated or
logical gauge retains the existing 30-second deadline.

A stopped V27 observation and receipt may contain one optional
`data_measurement_failure` and only with this exact source-free shape:

```json
{
  "schema": "t4013-data-measurement-failure-v1",
  "scope": "custody",
  "gauge": "allocated",
  "reason": "deadline",
  "deadline_ms": 30000
}
```

`gauge` may instead be `logical`. The projection has no path, command, output,
process identity, source identity, or raw error. It is valid only on a stopped
V27 `failed_phase_measurement_unavailable` result, is absent on success, and
must be absent from V1–V26. Unknown values, a second diagnostic, or a diagnostic
on another outcome fail validation and returned-bundle rebuilding.

Archive/restore uses the logical and allocated maxima already merged from the
backup, restore, and restarted-server meters. It does not replace those peaks
with a terminal workspace re-gauge. Readiness coverage must exercise the two
real `startServer` meters in order, prove both finish with
`metersExpected == metersTracked == 2`, leave no active meter, and retain two
healthy `http_ready` startup records with bounded digest, attempt, wall, and
RSS facts while both meters retain positive logical and allocated bytes. The
two exact meters perform five sequential strict gauge boundaries—one more than
the prior rehearsal—with at most three `/usr/bin/du` attempts per boundary, an
individual 30-second cap, at most 15 child attempts, and at most 150 seconds
aggregate. Relative to the prior rehearsal this sequence also adds one private
server launch/health cycle with its process and allocation samplers. The real
interruption path falls from 20 to 16 gauge boundaries (at most 60 to 48 child
attempts); archive/restore falls from 18 to 15 (at most 54 to 45). Production
ceremony server count is unchanged. A V27 start moves one allocation-sampler
goroutine ahead of the existing bounded four-executable revalidation and
launch; it probes capacity at 1 Hz during that prelaunch window. Observation,
receipt, and teardown-checkpoint decode performs one extra bounded raw-JSON
presence check so historical absent fields remain distinct from explicit
`null`. V27 receipt decode also performs one bounded canonical JSON re-encode
and byte comparison so duplicate keys cannot create a second diagnostic. These
are evidence-boundary CPU/temporary-allocation costs, not extra I/O or product
steady-state work.

The first V27 readiness attempt exposed a distinct restart-recovery invariant,
not a reason to extend the 12-minute bound. Exact A domain pointers had been
reactivated while `generation_schedule_current` still targeted a settled B
generation, leaving `/api/extraction-progress` permanently `settled` rather
than `current`. Both completed-generation reconcile and the exact-authority
reuse fast path now call the shared schedule-coherence check. If an existing
active or settled schedule targets another nonzero generation, the runtime uses
the existing immutable transition enqueue; completed roots are replayed from
their bounded controls and neither source nor an extractor is reopened. For a
zero-applicable generation, it instead retires the exact mismatched current
schedule. An active schedule becomes superseded, a settled schedule remains
settled, immutable rows/chunks remain lifecycle-owned, and exact domain roots
remain product authority. The current projection becomes absent, so
`/api/extraction-progress` returns the established `unavailable` state. This
path writes no binding and does not misreport a control transition as one
partition. Focused tests cover active and settled predecessors, both reused and
newly completed zero-work authority, no orphan binding, a concurrent-successor
fence, and zero repeat content work. The settled-B → reused-A test separately
proves a fresh A-target binding and current progress. The corrected real-binary
rehearsal passed all structural A→B→A/restore, semantic interruption/restore,
and stale-worker cases.

An active schedule already targeting the exact authority keeps its prior early
return. Absent-schedule reuse adds a second bounded current-schedule query and
no binding read. Settled reuse adds that query plus two pointer-sized binding
reads, one during initial target resolution and one during the repeated
coherence check. On a nonzero mismatch, reuse totals three
schedule-query/binding-read pairs: two before enqueue and one confirming pair
inside it. Completed reconciliation totals two: one before enqueue and one
inside. Enqueue then adds one pointer-sized binding write and one bounded
schedule transaction while the existing repository shard lock is held. A
zero-work mismatch stops before enqueue: reuse performs two pairs and completed
or new reconciliation performs one. The exact retirement transaction then
performs current and schedule point reads, updates status only when active, and
deletes only the matching current row; a concurrent successor causes a stale
refusal without mutation. Later workers reuse immutable result controls under the existing
chunk, retry, repository-token, retention, memory, and disk bounds. No
corpus/shard/member scan, source lease, extractor execution, new goroutine, new
lock, API shape, persistent schema, topology, or service-bound work is added.

T40.13n implementation, exact-tree gates, and independent review are complete.
Exact source commit `b5d6b74da8644811c5e1bfffd658b73661797ee2` is
functionally clean; review found one low cost-record issue, corrected in the
source-identical wording above. The complete package (97.258s), race package
(109.786s), real-launcher proof (60.902s), 20 repeated V27/schema/accounting
runs (248.065s), semantic (124.67s), stale-worker (31.30s), structural
(138.58s), and full `internal/store` gates (1065.618s standalone; 1109.512s in
the uncached repository run) passed. Module verification, vet, lint,
documentation, glossary, shell syntax, whitespace, and every `internal/`
package also passed. One earlier structural attempt was invalid after a
host-native process-sampler `EPERM`; no process survives and the retained
diagnostic root is
`/var/folders/wc/7grj940960386yt8vjsvv4dm0000gn/T/phebs-t4013-readiness-3094976911`.
The bounded rerun on the same tree passed. The extra uncached repository
aggregate remains red only on inherited T30.6m retention-component budgets,
Git-2.54 T32.3 bytes on this Git-2.50.1 host, and T32.4 pre-repin bindings; all
four assertions reproduce at the exact base commit. Do not reauthor those
fixtures as part of T40.13n or claim the aggregate passed.

Do not select a fresh identifier or request a freeze. Ben must separately
authorize integration. Only after integration may a clean
exact-main dedicated-host `preflight` run. If it passes, select a fresh,
unconsumed identifier and distinct signer, request freeze authorization, review
the frozen plan/digest and signer fingerprint, then request separate exact-ID/
digest execution authorization. A failed gate, preflight refusal, plan drift,
or retained/indeterminate custody is a stop; do not weaken a bound, reuse an ID,
seal surviving custody, or hand-delete supervision or teardown authority.

## T40.R1 neutral-37 stop and T40.13o recovery closure

Preserve all three recent ceremony packages and their identifiers. They are
different stopped outcomes, not repetitions of one meter failure:

| Run | Contract and exact authority | Terminal boundary | Total wall |
|---|---|---|---:|
| `t40r1-neutral-35` | V25; source `158dc6c9d87c26e4e7fc6a2f2ce38cc900da2119`; plan `sha256:d9c1a646a7722c0d6496d1866c3a1450cbcbdfbf5c17c340d324173fe2ea543c` | cold measurement stop | 63.325 min |
| `t40r1-neutral-36` | V26; source `acc5a23f046229c580b972bcbb0107f2f7062882`; plan `sha256:e2403ee87df84383e47b5b78a1f7fc1085425da3ec1b5af5f3214fa4e03ca9e7` | `interruption/restart_start` | 327.939 min |
| `t40r1-neutral-37` | V27; source `3d6ecf294e655c9121ea57cdec24b23b91a1cf4e`; plan `sha256:52b6c9d519358d84c34cbdb5b49bc44eff22005298e4a281ed3a598d82896f5b` | `interruption/partial_verification` | 317.565 min |

Neutral-36's signed generic measurement-unavailable result cannot establish a
pipeline failure or scale pass. Neutral-37 proved the selected lease was
requeued before its later partial-verification stop, and exact teardown then
retained neither derived nor scratch-source custody. Its reconciled controlling
signed attribution is
`recovery/direct_recovery_failed/p6_investigation/substantiated`. Do not infer
the retained owner or kind, a simultaneous evidence-capture failure, or whether
the final partial-clear result came from deadline expiry or a scanner error;
V27 did not sign those distinctions. The V26 meter-ordering defect existed
before neutral-35, so do not describe the chronology as each preceding fix
introducing the next defect.

T40.13o corrects two V27 typed-nil paths. A nonmatching
`dataMeasurementDeadlineCause` must not enter `errors.Join`, and the sanitizer
must not dereference a nil matched deadline. The differential boundary is
simple: V26 and V27 produce the same classification for every nondeadline
cause; V27 differs only when a real typed allocated/logical data-gauge deadline
exists.

Relationship and resolver publication now check cancellation once before the
commit point. New stage bytes are completely validated during build, and an
existing installed target is completely validated before marker creation. Once
`publishing.json` may exist, publication finishes the bounded
marker→pointer→marker-removal sequence without a second full validation or a
late cancellation branch. Hard death or control I/O still leaves the existing
marker/pointer recovery authority.

Extraction stage recovery runs before extraction workers. It accepts only
package-owned raw generation, restore, and sparse stage names and exact bounded
trees. It atomically renames every valid raw stage into a retired namespace and
durably syncs the parent before any worker starts. Startup never deletes,
drains, or promotes a stage to collecting: retirement preserves its bytes and
modification time for the frozen grace/count policy.

The real `partial-stages` lifecycle owner first evaluates retired stages. A
retired stage becomes eligible when it is at least 24 hours old or older than
the newest two retired stages for its repository and kind. Lifecycle then
atomically moves that stage to collecting and syncs the parent, so the age/count
decision is not reset by a crash. Collecting stages drain unconditionally
across bounded turns and restarts under every controller limit. A raw stage
created after startup may belong to a live writer, so lifecycle leaves it
untouched and reports lower-bound completeness. This ownership includes
package sparse-candidate residue even though the ceremony attribution scanner
below deliberately excludes the candidate namespace.

Startup observes cancellation before each raw-stage collision preflight and
before each rename. It stops mutating when cancellation is observed and still
parent-syncs any already-renamed prefix before returning, leaving restartable
retired custody.

Fresh plan, observation, and receipt contracts use V28. Only a stopped
`interruption/partial_verification` may retain this paired source-free shape:

```json
{
  "retained_partial_owner": "extraction_publication",
  "retained_partial_kind": "stage_directory"
}
```

The owner vocabulary is `observation_publication`,
`extraction_publication`, `relationship_publication`, `resolver_namespace`,
`rpc_caller_postings`, or `kafka_topic_postings`. Kind is
`publishing_marker` or `stage_directory`. Both fields must appear together.
V1–V27 require them absent; V28 rejects null, incomplete, unknown,
duplicate-hidden, mixed-case-hidden, or outcome-incoherent fields in direct
observations, receipts, and teardown checkpoints. The scanner visits the six
roots in that fixed order, marker before stage, under the existing bounded
partial-verification poll and deadline. It retains no path, entry name,
timestamp, raw error, source, or content.

Cost remains isolated. Publication removes one redundant full validation and
adds one constant cancellation check. V28 adds one bounded six-root scan per
existing ceremony partial-verification poll. Extraction startup acquires and
holds the existing shared lifecycle-mutation lock once for one bounded pass: at
most 2,000,000 charged work operations, stats, and stage candidates, eight
scanner-charged peak descriptors, and 510,000,000 name bytes. That budget
excludes the one existing mutation-lock descriptor. It reads names, types, and metadata,
not file content, performs no hash pass, and only renames plus parent-syncs raw
stages; it never deletes them. Startup inventories at most 4,096 regular plus
4,096 sparse repository namespaces and may retain those 8,192 bounded
identities. Each scheduled lifecycle turn acquires that existing shared lock
once and holds it while inventorying at most 4,096 repositories in one
publication or sparse phase. Either path accepts at most 20,000 direct
entries from one selected repository directory and retains at most one extra
entry only to detect overflow. Each turn also admits at most 64 stage candidates,
sixteen removals, 256 stats including descriptor-open stats, eight peak
descriptors, and 1 MiB of names. A clean completed pass reports
exact and returns to the normal idle cadence. Raw post-start residue reports
lower-bound but does not advertise permanent five-second backlog. Scheduled
lifecycle alone selects eligible retired stages, promotes and syncs them, and
performs bounded unconditional collecting drains. Product queries and requests,
repository sync ticks, source/corpus/shard reads, hashing, caches, workers,
or children gain no work. No new lock primitive is added. New non-reused generation construction adds
one synchronous result-directory fsync for each accepted domain, zero through
64 serial syncs, before the existing final staging-directory sync and rename.
Exact reuse/no-op performs none; an absent-generation rebuild retry repeats the
same bounded syncs. Restore already had per-domain syncs and is unchanged.
The new syncs extend the existing one-of-64 reconciler shard-mutex hold.

The pre-review tree passed 20 deterministic V28/typed-nil repetitions (1.495s), the
complete T40.13 package (103.560s), full package race (113.820s), focused
publication race, real-launcher custody proof (62.074s), every uncached
`internal/` package including standalone `internal/store` (983.068s), and all
module/vet/lint/docs/glossary/shell/whitespace gates. In the first 233.93s
complete readiness attempt, semantic and stale-worker passed; structural alone
met host-native process-sampler `EPERM` after healthy startup. No PID/session
survived, diagnostic root
`/var/folders/wc/7grj940960386yt8vjsvv4dm0000gn/T/phebs-t4013-readiness-403545186`
remains retained, and the one bounded structural rerun passed in 194.515s. Do
not select another identifier or request a freeze yet. Independent review of
exact commit `704c2360e75e8a7d7068cbf3cd49b492a84cb50d` found critical/high 0,
medium 1, and low 1; the cancellation and cost-record findings above are now
corrected. The corrected tree passed 20 cancellation repetitions (0.597s), full
extraction normal/race (7.560s/9.354s), lifecycle (0.615s), command (12.288s),
and all static/docs gates. Two structural confirmations then met the same
host-native sampler `EPERM` after healthy `http_ready` (82.405s and 80.245s).
PIDs 79356/81088 are gone; retain diagnostic roots
`/var/folders/wc/7grj940960386yt8vjsvv4dm0000gn/T/phebs-t4013-readiness-2026572958`
and
`/var/folders/wc/7grj940960386yt8vjsvv4dm0000gn/T/phebs-t4013-readiness-180141300`.
Do not attempt a third bounded retry. Fresh review of exact corrected source
`710f66f440464c4dabf1723f98134cb941c07232` found critical/high/medium 0 and
one low lock-cost wording gap. Source-identical documentation commit
`c4dfdabbd594b5f841b92058923343382d6cf5aa` corrected it and passed exact
re-review with all severity counts zero. No code-review finding remains; a
later host-clean structural confirmation is still required. Integration,
exact-main preflight, fresh-ID selection, freeze, frozen-plan review, and exact
ID/digest execution remain separate explicit decisions.

## T40.R1 neutral-38 warm-noop stop and V29

Keep all neutral-38 public evidence, its source-free archive, operation-lock
file, and signer. Its V28 source is
`b79406d12f517caed08f07120ca91b0ac1fbe471` and its plan digest is
`sha256:da1804e13afb7b04a45a462552b75627ebb3a6e58bbe95c03c4fbad8080d2506`.
Preflight and cold passed; phase 3 `warm_noop` stopped because the complete
phase meter sampled two Git lifetimes. The healthy `warm-noop` startup record
sampled those same two lifetimes. Authority, index, and publication remained
unchanged, and teardown destroyed both derived and scratch-source custody.

This is a V28 ceremony-oracle mismatch. Production boot deliberately enqueues
connection freshness work; do not disable that production path or reinterpret
neutral-38 as a pipeline or phase-6 failure. V29 accepts startup Git only when
the complete warm phase count equals the paired healthy-startup count. Any
additional sampled Git lifetime after health, index child, publication
mutation, authority/snapshot movement, or missing reuse still stops exactly.
Historical V1–V28 plans retain their previous predicate.

Before a fresh freeze, run the exact V29 helper/model tests and the complete
real-binary readiness suite. Structural readiness now invokes production
`warmNoop` after cold convergence, so this boundary costs minutes rather than
the 79m56s exact cold ceremony. Continue with the complete package/race,
launcher, `internal/`, standalone `internal/store`, module, vet, lint, docs,
glossary, shell, and whitespace gates plus recorded independent review. Only
then integrate, run exact-main preflight, and freeze the fresh identifier.
Freeze and execution remain separate authorizations.

Current preparation record: exact implementation commit
`06b6e61e2316b33b5cad326e9efa2c9b97194309` passed independent review with
critical/high/medium/low all zero after the reviewer-selected custody, bound,
and cost corrections. Deterministic V29, package/race, real-launcher, all
`internal/`, standalone store, module, vet, lint, docs, glossary, shell, and
whitespace gates pass. One pre-review structural rehearsal crossed production
`warmNoop` with startup/phase Git counts 3/3. The final content has not passed
its host gate: a fresh-module network timeout stopped before launch, then one
unchanged retry reached healthy `http_ready` and hit the intentionally sticky
Darwin native sampler `EPERM`. Retain diagnostic roots
`phebs-t4013-readiness-2696656312` and `phebs-t4013-readiness-2146731620`;
PID 66440 is gone and no process survives. Do not retry again in the same host
state, relax root denial, integrate, or freeze. Resume with one later host-clean
complete exact-commit readiness run.

## T40.R1 neutral-39 source-free stop and V30

Retain neutral-39's sealed source-free package at digest
`sha256:681aef5bb4ebe77c63ed564f5dfe499609a76738c3172b7a58e9c9f87d6a43cb`
and record only that execution returned status 1. The last useful wrapper
monitor line reported `prepare/admission` and unknown custody age. Its later
terminal-summary `jq` expression failed because of shell quoting; repair that
monitor separately before reuse. This output did not disturb execution and
does not recover the private cause. Do not label neutral-39 `EPERM`, assign it
to phase 6 or any other phase, or infer a pipeline failure from unavailable
source-free evidence.

V30 keeps successful startup log inspection and health/stage observations when
the process sampler alone fails. Zero process counters in that projection mean
unavailable, not measured zero, and carry
`process_sampling_unavailable=true`. A process-only failure seals
`failed_phase_process_sampling_unavailable`; an allocation-only failure seals
`failed_phase_allocation_sampling_unavailable`. Mixed measurement failure keeps
`failed_phase_measurement_unavailable`. V1–V29 parsing, validation, and
outcome meanings remain exact.

For V30 warm restart, do not evaluate the paired startup/phase Git oracle at
HTTP health or the first successful reuse report alone. Within the existing
revalidation deadline, incrementally track phase-local candidate and job
lifecycle reports. Require a candidate reuse report whose decision is
`warm_noop`, `cold_reuse`, or `marker_recovery` and whose outcome is `done`;
reject released, failed, or requeued work. Treat claimed, started, deferred, and
yielded as unresolved persisted work; each observed job must later report
`event=done,outcome=success`. Re-inspect exact authority on every attempt. Once
all jobs resolve, require one existing five-second convergence interval with no
new candidate or job report. Finish the phase meter exactly once at that settled
boundary. Refresh paired startup process counters from that single finished
`PhaseMetrics` sampler snapshot—do not take a second process sample—and refresh
only log/stage/wall observations there. Settle the atomic warm→delta handoff of
the finished process window and exact log EOF with a bounded post-reset tail
scan: any candidate/job report or partial tail refuses the boundary, complete
unrelated lines advance the warm EOF, and later exact claimed/started reports
are delta. Then require complete phase Git count to equal
the refreshed startup count. This bounded quiescence tolerates
health-before-sync/reuse but still rejects every sampled Git lifetime after the
boundary. V1–V29 keep their frozen warm behavior.

V30 ceremony servers set exact-control reporting for candidate output and the
sync, fetch, candidate, extraction, resolver, caller, and index job runners.
Each report is written synchronously. Any encode, size-cap, sink, or panic
failure latches cancellation; after background workers join, the server returns
a nonzero terminal error. Without exact-control mode, ordinary runtime sinks
remain advisory and never change queue or handler outcome.

For phase 7, remove ballast first and then establish the recovery fence. Accept
normal recovery only after all 14 owner attempts are newer than that fence in
one coherent sorted cycle and one final exact-normal capacity observation is
newer than the latest owner. Then re-inspect protected authority and require it
unchanged. Do not infer that capacity stayed normal throughout that cycle or
wait for the production runner to become hourly-idle eligible.

Independently, production idle recovery brackets the sorted cycle-start owner
with exact-normal capacity observations and requires every result through the
ensuing sorted cycle to be error-free and drained. Only that clean path costs at
most 28 turns for the selected 14-owner inventory and at most 64 under the
existing 32-owner controller bound. During `collect`/`refuse` and the latched
recovery, those turns are separated by at most 250 milliseconds, so their
scheduled delay is at most seven or sixteen seconds, respectively, plus sweep
work. Any owner error/backlog or transient `PressureUnavailable`/other
non-exact capacity removes the 28/64 bound and keeps the 250-millisecond cadence
latched until a later clean cycle. A retry that has never observed pressure
retains the ordinary five-second cadence.

For phase 8, compare restored product content with the V30 comparator. Only
`IndexedCommit`, `RelationshipGeneration`, and `RelationshipRootDigest` may
differ. `CallerGeneration`, `RelationshipSemanticDigest`, and every other
product field must remain equal. The restored
readiness rehearsal uses the same comparator and requires all 14 owners fresh
and `state=ok`; an all-`not_run` status is not readiness. Require exact,
drained results for the 13 non-`durable-jobs` owners. Require `durable-jobs` to
remain truthfully `lower_bound`, permitting backlog while live writers exist,
and require exact capacity after the latest owner.

Phase 9 restarts the server to force a phase-local lifecycle cycle. Require the
sorted frozen 14-owner inventory to be fresh and report `state=ok`. Thirteen
non-`durable-jobs` owners must be exact with no backlog; `durable-jobs` must be
`lower_bound` and may retain backlog because live writers prevent an exact
oracle. Require exact capacity observed after the latest owner. Preserve
unchanged current stable authority and seal only the bounded per-owner
name/state/completeness/scanned/deleted/backlog projection.
Do not interpret nonzero `deleted` as a required live oracle and do not claim
this phase individually proves rollback, active-lease, marker, or store-pin
survival. Run the mandatory `internal/lifecycle`, `internal/store`, and
publication regression gates for those protection semantics.

V30 changes no product query/request, repository sync tick, retry/no-op,
publication, lock, cache, persistent schema,
memory/disk bound, or child-process path. Production lifecycle scheduling adds
the pressure-recovery suffix-plus-full-cycle and the fail-closed capacity retry
described above; healthy normal hourly cadence is unchanged. Ceremony phase 9
adds one restart, existing status polling, and fixed validation of 14 rows; it
makes no 28/64 turn claim and remains governed by the fixed phase deadline.
Truthful `durable-jobs` backlog does not block either V30 lifecycle waiter. In
the pressure-recovery waiter, an error/backlog keeps the 250-millisecond latch;
the later unpressured phase-9 restart retains ordinary five-second progression.
Row validation is 13 exact/drained predicates plus one durable-job lower-bound
predicate. Warm
restart adds incremental phase-local candidate/job lifecycle parsing,
exact-authority reinspection per attempt, one
existing five-second quiet interval, one finished-metrics startup refresh
without a second process read, one bounded post-reset log-tail scan, and the
atomic process/log-EOF handoff under the unchanged revalidation deadline. Phase
7 adds one existing protected-authority inspection after recovery. Only
exact-control mode adds synchronous per-report log writes for candidate output
and all seven job runners. Ordinary startup adds one closed exact-control
environment lookup and branch; when absent it allocates no report channel or
sink and adds no persistent work. Ordinary steady-state reporting remains
advisory. No production request, job, child, or new deadline is added.

The pre-review focused and bounded regressions, complete package/race,
real-launcher custody, production-path readiness, every `internal/` package
including full store, module verification/compilation, vet,
repository-pinned lint, documentation, glossary, shell, and whitespace passed
on 2026-08-25. Independent review of exact commit
`4b40beb28e1549a4d269a7a7e0d9ed604c775c4b` recorded 0 critical, 0 high, 3
medium, and 3 low findings. Its correction tree passes focused repeated and
parallel review for the whole-cycle capacity latch, exact stale-reap refusal,
post-delete process-sentinel sealing, settled warm-cursor handoff, absent-mode
allocation, and fourteen-owner wording. Exact correction commit
`ec4f2500d1b68dcbe539667d5833fdf694bc5adc` then passed the complete machine
gate, but re-review recorded 0 critical, 0 high, 0 medium, and 2 low findings:
the settled warm cursor lacked deterministic close on two pre-confirmation
failures, and this guide plus the backlog contradicted the startup lookup cost.
The next correction keeps the proven FD under unconditional phase-meter finish
cleanup and fixes both cost sentences; focused normal/race, docs, and glossary
pass. Do not merge, run exact-main preflight, select or freeze a fresh
identifier, or execute another ceremony until a new exact commit passes the
complete gate and recorded independent review. No later authorization is
established by this implementation record.

Exact source commit `50df638ad065814f4a9ea75c4f7493a622df3de0`
implements that cleanup-boundary correction and passed fresh independent review
with critical/high/medium/low all zero. Its package/race, real-launcher,
command, module/compile, vet, pinned lint, documentation, glossary, shell, and
whitespace gates pass. It is not freeze-ready: the complete readiness run and
one bounded unchanged confirmation both reached healthy structural `http_ready`
before sticky Darwin root-sampler `EPERM`; the complete run's semantic and
stale-worker legs passed. Do not retry or reconcile a denied root: an
unobservable interval can hide a descendant lifetime. No rehearsal process
survives. The exact full internal run separately timed out in fresh store
schema application after 1320.596s; its exact isolated subtest passed in
11.349s, but a later host-clean full internal/store pass is still required.
Keep integration, exact-main preflight, identifier selection, freeze, and
execution blocked until both host gates pass.

### T40.13r Darwin denied-descendant sampler availability

Supersede the preceding `root-sampler EPERM` wording. The retained refusal
proves PID 554 was a still-parented descendant of the healthy startup root; it
does not preserve that PID's path, name, or UID. Do not retroactively invent
those fields. A separate bounded live-host probe establishes the relevant
mechanism: `/bin/ps` is setuid-root on this Darwin host, the production
compatibility checker launched it every 50 ms for RSS accounting, and coherent
task-all-info inspection of that live helper returns `EPERM` while short BSD
identity remains readable.

T40.13r removes the helper rather than relaxing evidence. Darwin compatibility
RSS accounting now lists at most 128 members of only the Buf process group and
reads each accepted member's coherent resident bytes in-process. Darwin
ceremony private-session custody also uses bounded native all-PID enumeration,
`getsid`, and short zombie-state records; Linux retains its existing `ps`
implementation. The root/descendant sampler still fails immediately and
stickily on a live denied descendant. Operators must not retry, ignore, run as
root, or relabel that failure.

The compatibility monitor retains its 50-ms cadence, 512-MiB ceiling, and
three-consecutive-error process-group kill while introducing a 128-member
process-group bound. Session custody introduces an 8,192-non-kernel-host-PID
bound while retaining the 1,024-session-member bound, 10-ms shutdown polling,
and existing deadlines.
Invalid, duplicate, oversized, permission-denied, or
overflowed native records fail closed; a vanished process, coherent process-
group departure, or confirmed zombie is omitted. A later serial exact-candidate
`internal/store` run passed in 1003.037s. Before integration, require focused
normal/race and session-custody checks, static/documentation gates, a fresh
independent exact-diff review, and one host-clean exact-commit readiness
rehearsal. Do not select or freeze `t40r1-neutral-40` from this correction.

Exact gate result (2026-08-26): implementation commit
`9bee810cd692d831993ff2e4784fb067f628b768` passed focused native/custody,
changed-package normal/race, static, and documentation gates and independent
review with critical/high/medium/low all zero. One unsandboxed host-clean
structural rehearsal crossed the former denied-descendant boundary and passed
in 373.567s with exact clean teardown. The serial `internal/...` command hit
the default ten-minute package alarm while the store package opened a fresh
engine; every completed package passed, and the exact standalone full store
package passed under `-timeout 30m` in 993.780s. No SurrealDB child or
port-65499 listener remains. T40.13r is therefore eligible for an integration
request, but operators must not infer authority to merge, run exact-main
preflight, select an identifier, freeze, or execute a ceremony.

Complete-readiness correction: independent review correctly rejected treating
the structural leg alone as the whole suite. The source-identical branch then
passed `semantic` and `semantic-stale-worker` together in 390.868s. Preserve
the earlier 373.567s structural result because the intervening commit changed
documentation only and no compiled, embedded, fixture, or harness input. All
three legs are green for implementation commit
`9bee810cd692d831993ff2e4784fb067f628b768`; no rehearsal process or
port-65499 listener remains. Exact-HEAD documentation re-review is still
required before requesting integration, and no merge or ceremony authority is
implied.

### T40.13s neutral-40 phase-6 recovery

`t40r1-neutral-40` stopped honestly in phase 6. Keep its private custody for a
separately reviewed purge and do not execute against it again. The retained
closed attribution is `observation_publication` / `stage_directory`; this is
not a scale pass and says nothing about phases 7–11.

The production cause is the exact same-generation collision path described
above: it validated the already-current immutable generation and completed the
authority transition but left the redundant stage in the live `.stage-*`
namespace. T40.13s moves that stage to the existing collecting namespace only
after the root, marker removal, and first directory sync are durable, then
syncs the rename. A mismatch still refuses and deletion remains lifecycle work.
The companion harness correction accepts valid retained-partial attribution in
V28 and later; V1–V27 remain unchanged and closed.

Only that collision path adds one same-filesystem rename, one directory sync,
and a later bounded lifecycle deletion. If worker retry or startup recovery
reaches the collision, those two operations extend its existing exclusive
mutation-lock hold without acquiring another lock. Ordinary new-generation
publication, collision-free retry/recovery, reuse/no-op, query, sync, store,
authority, caches, memory, and children are unchanged. Require focused
package/race, documentation, and independent review before deciding on one
small phase-6 rehearsal. This ticket does not authorize a merge, fresh freeze,
ceremony execution, release, Epic closure, or scale/SLO claim.

Exact gate result (2026-08-26): implementation commit
`0e5eba0109e632b9a1bd8f24c9f876aca5146e68` passed affected-package normal and
race tests, focused harness race, 20 focused repetitions, vet, documentation,
glossary, whitespace, and independent working-tree review after its one low
cost-wording correction. The exact-clean command

```sh
PHEBS_T4013_READINESS_REHEARSAL=1 go test ./spike/t4013 \
  -run '^TestProductionPathReadinessRehearsal$/^semantic$' \
  -count=1 -v -timeout=35m
```

passed. The phase-6 first and restart meters were 8,889 and 6,961 ms; the final
data gauges were 219,816,960 logical and 220,921,856 allocated bytes. The
interruption boundary and partial-state-clear oracle passed, followed by live
backup/offline restore and restored lifecycle/query verification. The semantic
subtest took 295.38s and the whole command including private tool builds took
456.36s for the top-level rehearsal test; the package command completed in
456.991s. Success removed its temporary workspace and no matching process
remains. This closes only the T40.13s focused gate. Before any new full
ceremony, review and run the phase-7 stale-worker boundary independently; do
not touch retained neutral-40 custody.

Focused Phase-7 result (2026-08-26): the separately run
`semantic-stale-worker` selector emitted `semantic stale-worker boundary
passed`; its subtest completed in 32.22 seconds, the top-level readiness test
in 197.17 seconds, and the package command in 197.835 seconds. Successful
cleanup removed that run's private workspace. The retained terminal record
does not bind an exact HEAD and clean-checkout proof, so exact candidate
attribution remains open. This is not prior-phase handoff, full-scale custody,
release, or SLO evidence.

### Focused T40.13 Phase-8 pressure rehearsal

Human Phase 8 is `pressure` (`phaseOrder[7]`). There was no existing focused
production-path selector: the ordinary `structural` readiness leg skips
pressure and continues to archive/restore. Use only the bounded wrapper:

```sh
./spike/t4013/run-phase8-pressure-rehearsal.sh
```

The wrapper permits one run at a time, requires at least 32 GiB available on
the `/private/tmp` backing filesystem, and mounts a Spotlight-disabled 16-GiB
APFS sparse image as the test's `TMPDIR`. The test refuses any larger or
already-pressured guest filesystem both before profile authoring and
immediately before ballast; its test-only allocation envelope is also capped
at 16 GiB. Do not invoke the underlying selector with host `TMPDIR`: at the
2026-08-26 host capacity it would otherwise request about 57 GiB of real
ballast.

The rehearsal reaches structural A→B→A-return and calls the production
pressure coordinator. Pass requires
`structural pressure collect/recovery boundary passed`, followed by `PASS`.
Success proves real APFS `collect` entry, the pressure restart, all production
lifecycle owners, unchanged protected authority, checked ballast removal, a
fresh coherent V30 normal cycle with final exact-normal capacity, complete
metering, and shutdown. It does not prove the two-million-owner corpus,
root-volume ballast scale, Phase 1–7 handoff, signed custody/evidence, or later
phases.

Success non-forcibly detaches and deletes the sparse image. Failure attempts a
non-forced detach and retains the image; if detach fails, it reports and leaves
the unique mount and exclusive lock intact. That retained image contains private logs,
credentials, and synthetic source. Do not share, delete, or rerun against it
before review. Hard death may leave
`/private/tmp/phebs-t4013-phase8.lock`; prove the wrapper and all rehearsal
processes absent before removing it. Because the rehearsal builds the working
tree, repeat it unchanged on an immutable clean commit before using the pass as
candidate evidence.

The 2026-08-26 audit found about 142.4 GiB free against an approximately
168.7-GiB V25 projected minimum before operating margin. Even a focused Phase-8
pass leaves the next full ceremony disk-blocked until that projection passes.

The first focused run reached real APFS `collect` and removed ballast, then
expired after 947.94 seconds with `observation-v2-generations` still draining:
410 deletion units remained after nine selected-owner turns. The detached
diagnostic image was reviewed, proved free of a live process, mount, and lock,
then permanently purged, reclaiming about 15.7 GiB. Read-only inspection of the
retained full structural custody counted 1,546 deletion units in generation A
and 1,547 in B. The larger tree needs 97 turns at the unchanged sixteen-delete
bound; a one-second fair-rotation delay cannot fit the ten-minute recovery
deadline. The correction caps only collect/refuse and latched pressure recovery
at 250 milliseconds. Its deterministic real-collector regression reserves at
most 350 seconds of scheduled delay for the exact 1,547-entry shape after worst
alignment and two fresh cycles. Runtime work and status observation consume the
remaining headroom, so this is not a pass or SLO. Require an immutable clean
commit, focused gates, and independent review before rerunning the wrapper.

Exact focused result (2026-08-26): the corrected wrapper subsequently passed
from clean commit `37fba2896f500104fa8283914ed19b8a003e3a24`. It emitted
`structural pressure collect/recovery boundary passed`; the subtest completed
in 252.48 seconds, the top-level readiness test in 310.35 seconds, and the
package command in 311.030 seconds. The correction commit is integrated into
`main`; a later read-only host check found no matching Phase-8 diagnostic path
or live rehearsal/Surreal process. This supersedes only the focused-rerun
requirement. Prior-phase handoff, the full corpus/root-volume shape, signed
custody, later phases, release, closure, and scale/SLO claims remain open.

### Focused T40.13 Phase-9 archive/restore rehearsal

Human Phase 9 is `archive_restore` (`phaseOrder[8]`); the V30 lifecycle text
that calls `collection` “phase 9” uses zero-based indexing and describes human
Phase 10. Run only the dedicated selector:

```sh
PHEBS_T4013_READINESS_REHEARSAL=1 \
PHEBS_T4013_ARCHIVE_RESTORE_REHEARSAL=1 \
go test ./spike/t4013 \
  -run '^TestProductionPathReadinessRehearsal$/^structural-archive-restore$' \
  -count=1 -v -timeout=35m
```

The rehearsal reaches small structural A→B→A-return and calls the unchanged
production archive/restore coordinator. Require
`structural archive/restore authority boundary passed` followed by `PASS`.
That result covers live backup, server stop, offline restore, restored-boundary
inspection, restored startup and convergence, the V30 product comparator,
exact Phase-9 metrics, and shutdown. It does not cover Phase-8 handoff residue,
the full structural corpus, signed ceremony custody, human Phase 10 collection,
or later phases.

This rehearsal needs no sparse image, ballast, or fixed lock. A successful run
removes its temporary workspace. A failure reports and retains one exact
private `phebs-t4013-readiness-*` root containing logs, credentials, synthetic
source, backup, and derived state. Do not share or rerun against it; first prove
the rehearsal processes and listener absent, then review and purge only that
exact root. Because the selector builds the working tree, an immutable clean
commit and unchanged exact-commit pass are required for candidate evidence.

First focused result (2026-08-26): the working-tree Phase-9 subtest passed in
88.70 seconds, the top-level readiness test passed in 147.32 seconds, and the
package command completed in 147.917 seconds. Its exact two-meter/two-server
accounting and final shutdown checks passed. Successful cleanup removed the
private workspace; a separate host check found no matching Phebs/Surreal
process. This claim covers only the current run; older retained readiness roots
remain untouched. This run preceded the immutable implementation commit, so
operators must repeat the unchanged selector on the clean commit before
candidate attribution.

### Focused T40.13 Phase-10 collection rehearsal

Human Phase 10 is `collection` (`phaseOrder[9]`). Run only the dedicated
selector:

```sh
PHEBS_T4013_READINESS_REHEARSAL=1 \
PHEBS_T4013_COLLECTION_REHEARSAL=1 \
go test ./spike/t4013 \
  -run '^TestProductionPathReadinessRehearsal$/^structural-collection$' \
  -count=1 -v -timeout=35m
```

The rehearsal authors the existing small structural profile at A-return before
its first server launch, converges that clean phase-entry state, and calls the
unchanged production V30 collection coordinator. Require
`structural collection fresh-cycle boundary passed` followed by `PASS`. The
result covers the real stop/restart, all sorted 14 lifecycle owners fresh after
restart, the 13 exact/drained predicates plus the truthful `durable-jobs`
lower-bound predicate, exact capacity observed after the latest owner,
unchanged stable authority, bounded collection evidence, exact two-meter/two-
server accounting, and shutdown.

Do not add A→B→A to this fixture. That transition creates same-generation
collecting residue whose drain belongs to the separately passing Phase-8
rehearsal; adding it without reproducing the Phase-8 handoff would manufacture
a Phase-10 timeout. This clean-entry selector does not prove Phase-8 or Phase-9
handoff residue, the full structural corpus, eligible deletion, individual
rollback/lease/marker/store-pin roots, signed ceremony custody, or later
phases.

No sparse image, ballast, or fixed lock is used. A successful run removes its
temporary workspace. A failure reports and retains one exact private
`phebs-t4013-readiness-*` root containing logs, credentials, synthetic source,
and derived state. Do not share or rerun against it; first prove the rehearsal
processes and listener absent, then review and purge only that exact root.
Because the selector builds the working tree, an immutable clean commit and
unchanged exact-commit pass are required for candidate evidence.

Exact focused result (2026-08-26): the unchanged selector passed from clean
commit `15487bbf15b602b04d81fbae6b989777b5cac44d`. The Phase-10 subtest completed
in 147.89 seconds, the top-level readiness test in 205.45 seconds, and the
package command in 206.121 seconds. It emitted the required boundary marker,
removed its successful workspace, retained no diagnostic root, and left no
matching Phebs/Surreal process. That commit is integrated into and pushed as
`main`. This remains clean-entry focused evidence; the separately recorded
Phase-9 exact-commit rerun and all broader custody, scale, and release gates
remain open.

### Historical T40.13 Phase-11 authorized-query rehearsal

This pre-T40.13x contract is retained only to interpret the 2026-08-26 result.
The same selector now owns the combined Phase-9→10→11 gate documented in the
next subsection; use only that current command and marker.

The rehearsal converges semantic A, starts structural A-return while the
semantic port is occupied, then stops semantic, re-reserves that port, and
converges structural before calling the unchanged production V30
authorized-query coordinator. It required the historical marker
`authorized-query dual-profile boundary passed` followed by `PASS`. A pass
covers the production semantic restart, stable semantic and structural
authority revalidation, the fixed unauthenticated, search, service-inventory,
relationship, and citation oracles, exact control-read and two-meter accounting,
at least the three mandatory query-member reads, and shutdown. Existing unit
tests retain the separate retry, terminal-response, and source-free
failure-projection coverage.

That was a clean Phase-11 entry, not a replay of Phase 8, 9, or 10. It did not prove
handoff residue, full structural corpus, signed ceremony custody, release, or
scale claim. No sparse image, ballast, archive, or fixed lock is used. Success
removes the temporary workspace. Failure reports and retains one exact private
`phebs-t4013-readiness-*` root. A query failure logs the bounded source-free
projection when present. Do not share or rerun against it; first prove all
rehearsal processes and listeners absent, then review and purge only that exact
root. The shared 30-minute test context and 35-minute command timeout bound the
healthy rehearsal profiles, not the production ceremony's combined phase
ceilings. It is superseded and must not be rerun as the current candidate gate.

Exact focused result (2026-08-26): the unchanged selector passed from exact
clean commit `c2e6eed8faab01854f3af94264ec3054487c877e`. It emitted
`authorized-query dual-profile boundary passed`; the Phase-11 subtest completed
in 44.46 seconds, the top-level readiness test in 104.93 seconds, and the
package command in 105.614 seconds. Both stable-authority waits, every fixed
query/citation oracle, exact control-read and two-meter accounting, the
mandatory query-member minimum, listener transfer, semantic restart, and final
shutdown checks passed. The `readiness pending` messages in the transcript were
bounded nonterminal convergence observations and were superseded by the pass.

The exact-HEAD and clean-worktree guards passed. Successful cleanup retained no
current-run diagnostic root, and a separate host check found no matching
Phebs/Surreal process. Treat this as closure of the focused Phase-11 exact-run requirement
only. It does not establish Phase-8/9/10 handoff residue, full structural scale,
signed ceremony custody/evidence, a complete ceremony, release, Epic closure,
or a scale/SLO claim. The earlier Phase-9 exact-clean rerun remains formally
open. This result record changes documentation only after the tested commit.

### T40.13x combined Phase-9 through Phase-11 rehearsal

After the neutral-43 Phase-11 stop, the authorized-query selector also crosses
the production archive/restore boundary and Phase-10 structural restart before
issuing the Phase-11 searches:

```sh
PHEBS_T4013_READINESS_REHEARSAL=1 \
PHEBS_T4013_AUTHORIZED_QUERY_REHEARSAL=1 \
go test ./spike/t4013 \
  -run '^TestProductionPathReadinessRehearsal$/^authorized-query$' \
  -count=1 -v -timeout=35m
```

Require
`archive/restore, collection restart, and authorized-query boundary passed`
followed by `PASS`. The selector checks that no search publication marker is
present and that store, source manifest, search root, and receipt revisions
remain exact before and after the first structural search. It then runs the
unchanged unauthenticated and authorized dual-profile query oracles. A fixed
warming 409 is retried at most three times: the first retry remains one second;
when the first search response was exact warming and the second attempt remains
retryable, the final attempt is deferred by the reader's ten-minute cache-task
ceiling. Other 409 responses keep the one-second cadence unless they are the
second retryable response after first-attempt warming; a 500 is terminal on
its first attempt, and cancellation during either wait is recorded as the
transport/deadline stop rather than the preceding response. V1–V31 retain their
historical reason classification, context, retry cadence, and wait-cancellation
evidence. The explicit later search is single-attempt; the 35-minute Go alarm
leaves cleanup margin beyond the rehearsal's internal 30-minute context.

Exact corrected-tree result (2026-08-29): the selector logged the first
structural search as a single-attempt success and the explicit later search as
a second single-attempt success, preserved exact authority, emitted the required
combined marker, and retired its successful workspace. The selected subtest
took 184.94 seconds and the package 238.435 seconds. This remains a small
real-binary regression, not a full-size ceremony; it does not replay Phases 1–8
or Phase 12 and authorizes no merge, freeze, execution, release, Epic closure,
or scale/SLO claim.

### T40.13y combined Phase-9 through Phase-12 rehearsal

Use this final bounded handoff gate before another expensive ceremony. Run only
from the committed exact-clean T40.13y branch:

```sh
PHEBS_T4013_READINESS_REHEARSAL=1 \
PHEBS_T4013_LATE_PHASE_TEARDOWN_REHEARSAL=1 \
go test ./spike/t4013 \
  -run '^TestProductionPathLatePhaseTeardownRehearsal$' \
  -count=1 -v -timeout=35m
```

The selector creates a unique `phebs-t4013-late-teardown-*` parent with
`custody/`, external `evidence/`, and a sibling sentinel. It uses the production
run-root lock, frozen V32 host bindings, prepared publication, supervision,
checkpoint, deletion, and terminal-publication protocol. Its receipt-valid
fixture is deliberately hybrid: completed Phase 1–8 and the global full-profile
oracle are synthetic, while every Phase 9–12 phase/startup/wait/collection/
query/teardown field is cleared and then supplied by the real bounded
coordinators. The truncated fixture is separately required not to seal as a
completed receipt.

Require exactly eleven startup rows and fourteen convergence waits before
teardown, no active meter or loopback reservation, structural live and semantic
stopped, unchanged search authority, and successful pre-delete receipt
validation. Phase 12 must perform the shutdown; do not add a manual stop between
the query phase and teardown. A pass ends with the exact source commit,
`Phase 9 through Phase 12 custody retirement boundary passed`, and `PASS`.

The test has a 30-minute context and 35-minute command alarm. The first search
may use the existing V32 warming retry schedule; the separate T40.13x
post-phase search is intentionally absent because it is outside Phase-11
metering. Success proves nonzero teardown gauges, durable custody absence,
completed terminal receipt, protocol retirement, sibling/module preservation,
lock custody through simulated Execute return, and terminal clean HEAD.

On any failure, stop. The reported private parent may contain credentials,
synthetic source, backup, store data, logs, and external protocol authority.
Custody itself may already be absent after a post-delete failure. Do not rerun,
resume, share, or purge until process/listener absence and the exact checkpoint,
stage, and supervision commit point have been reviewed. A pass remains bounded
handoff evidence only: it does not prove Phase 1–8, full-corpus deletion cost,
signed ceremony custody/evidence, hard-death recovery, a complete ceremony,
release, Epic closure, or scale/SLO.

Exact result (2026-08-29): clean implementation commit
`1f589e3ece12d60a625fa28fbad06156419359a5` passed in 244.12 seconds for the
test and 244.816 seconds for the package, emitted the required completed-handoff
marker, removed the successful private parent, left no matching process or
port-65499 listener, and kept the checkout clean. This clears the bounded
Phase-9→12 handoff gate only. Integration, exact-main preflight, freeze, and any
full ceremony remain separate decisions.

### Neutral-44 pressure-stop disposition

Preserve `/Users/ben/phebs-t4013-ceremony/t40r1-neutral-44` and its source-free
package digest
`a20d9a8b895ed0a727fe616f1d68ff994d9530409d8688ffbd55e168eccf1655`.
The sealed V32 run passed through stale worker and stopped at Phase 8 with
`lifecycle/production_pressure_gate_refused`, `reduce`, and `substantiated`
before `pressure-restart` or ballast creation. Teardown completed with no
derived or scratch-source custody. Archive/restore, collection, authorized
query, and Phase 11 did not run.

The receipt retains execution-preflight availability `194,309,509,120` on a
`494,384,795,648`-byte volume. Its nominal zero-workspace margin below the
frozen upper boundary is at most 230,893,179 bytes; the prepared-workspace
allocation, Phase-8 capacity sample, and selected inner refusal arm were not
sealed. Record host freeing as the operational diagnosis, not an exact cause or
product-capacity finding.

Neutral-44 is consumed. After T40.13z integration, use neutral-45. Before
exact-main preflight, review stale artifacts and preserve all evidence and
unresolved commit points. Keep one owner-only, regular, same-volume, fully
allocated reservation stable across preflight, freeze, execution, and package
review. Do not create a sparse file or delete the current reservation without a
verified replacement. Re-measure after cleanup; availability must remain in
`181,130,218,415..194,540,402,299`, with at most `190,000,000,000` decimal
bytes as the operating target. Then run:

```sh
export PHEBS_T4013_HOST_STABILITY_ATTESTATION=dedicated-single-operator-host-with-tool-mutation-disabled
./spike/t4013/run-large-mac-ceremony.sh preflight
./spike/t4013/run-large-mac-ceremony.sh freeze t40r1-neutral-45
```

Freeze stops for independent plan-digest and signer-fingerprint review. Do not
execute without the later explicit execution authorization.

### Neutral-45 post-query oracle-stop disposition

Preserve `/Users/ben/phebs-t4013-ceremony/t40r1-neutral-45` and its source-free
package digest
`0b6c398e56b87c888c34cfb65ec4253ce0cfbaa7f18ff6e9957b85a7486d665e`.
The sealed V32 run completed all eleven production phase bodies before
finalization returned `authorized_query/oracle/exact_gate_failed`; stopped
teardown completed with no derived or scratch-source custody. It is not a
complete ceremony, pipeline failure, product-capacity result, or scale/SLO
pass, and it must not be rerun or relabeled.

The retained semantic publication reports 262,144 records and 262,144
observed blobs. The validated `records = observed + unsupported` invariant
therefore proves zero unsupported blobs. The frozen 131,072 is a separate
count of gap classifications inside successfully parsed observations.
T40.13aa corrects only that V32 finalizer type conflation and preserves
`Explicit.GapFacts=131072`; V1–V31, receipt schemas, product behavior, and
resource ceilings remain unchanged.

The neutral-44 section's command naming neutral-45 is now historical and
superseded. Neutral-45 is consumed. Do not preflight or freeze neutral-46 until
T40.13aa is independently reviewed and integrated, the exact-main gates pass,
and a separate freeze authorization is given. Retain the same stable
same-volume reservation and complete
`181,130,218,415..194,540,402,299` availability window, targeting at most
`190,000,000,000` decimal bytes. Freeze still stops for plan and signer review
and never authorizes execution.

#### Exact T40.13aa candidate record

Exact implementation commit
`06df07ec4a7e3db7145874e0d1d9208883908bad` passed the full normal/race,
static, documentation, and zero-finding independent review gates. Its unchanged
host-network T40.13y run passed the real Phase 9–12 handoff and custody
retirement in 246.48 seconds. One earlier invocation stopped before launch
because its isolated module cache could not resolve `proxy.golang.org`; after
confirming no matching process, its private diagnostic root was purged.

The exact semantic-scale run emitted `t4013-take19-semantic-fit-v5` with
`freeze_ready=true`, exact totals `262144/0/180224/360448/9`, a 2,083,618 ms
cold wall, 3,427,647,488-byte peak RSS, and 3,346,604,032 allocated bytes. It
then passed and removed its private workspace. These records make the
implementation eligible for a separate integration request. They do not
authorize merge, exact-main preflight, neutral-46 freeze, or execution.

### Neutral-46 operator-interruption disposition

Preserve `/Users/ben/phebs-t4013-ceremony/t40r1-neutral-46` as an unsealed
interruption record. Its exact source is
`d148af0225a3b462db8d64c2a37934a27d45ce7e`, plan digest is
`adfc861dd34189e1981288bd981e4e8d98cf05f83eba7c7ebf76c5583728f9ad`,
freeze-envelope digest is
`d210bf55638dfbaef063a1cc1832991e3db158890ce62575bdfc259f6bdc43af`,
and signer fingerprint is
`SHA256:1uhz9vtR4Ec0NnrtFxRlxbl7dLFdyLU0OSzO6hlEZgM`.

The corrected execution command entered the one-shot Execute boundary, then
received an operator-requested SIGINT before any teardown checkpoint or
source-free observation. Exit 130 retained prepared control
`sha256:c34ca87a72b479f092efbdfa2c976f071243978aad020d9c7ef60891f82f5baf`
and live-phase execute supervision
`sha256:ab10a4d45f47be04e4ff282cb35f8acc0bbdea8d70a7242bade2cff7496d8eed`.
It is neither resumable nor sealable. Do not rerun `execute`, run `seal`, edit
the controls, or invent an observation.

Process, listener, controller-lock, descendant-lock, and operation-lock review
found no surviving owner. Exact kernel-lock admission then authorized the
reviewed purge of only `t40r1-neutral-46/custody`; the parent was synced and
absence proved twice. Preserve `evidence/`, `private/prepared.json`,
`custody.t4013-supervision/`, `.t4013-operation.lock`, `signing/`, and the
host-pressure reservation. Neutral-46 is consumed. After T40.13ab integration,
neutral-47 is the first admissible identifier; rerun preflight and freeze it,
then stop for independent plan/signer review before any local execution.

### Neutral-47 completed-gate disposition

Preserve the sealed source-free package at
`/Users/ben/phebs-t4013-ceremony/t40r1-neutral-47/t40r1-neutral-47-source-free.tgz`.
Its independently recomputed digest is
`7130d80bd6c4b59ae8d4cfe0fdefd456d6287a6aef35781577b53ce2acb6c2e0`.
It binds exact source `fb88c1d7fed7f32c1c3dd07303268366535cfa0c`, plan
`sha256:44fe9383a2011fbe0be15460e96294cf011b4e01da4c7e4e6e7965281295c810`,
freeze envelope
`sha256:43ec1d76a48a741398bb65728aaecf3caf96be40f74c52b6d0d7cc619e29df07`,
and signer `SHA256:6wAVXoPkI8zOwWbEjbZ6TCqVlj3TnbMUZS2Bf4LROKM`.
Observation, receipt, and manifest digests are respectively
`cb66267d19dad7063a11eb32b7bffb074c71fdf8dd13f6dc58c3e49069dba156`,
`3f6a45fccb47119518041a6ec87cabfa3c596bf5fd3d261dcbaaf48c9d20522b`,
and `0a7eb408d374a7ad9001132c966fbfbc80d13fa9632279ce7a1f3d408f1cb2b0`.

Independent verification passed the freeze signature, evidence signature,
checksum inventory, source-free evidence validator, and returned-bundle
validator. The V32 receipt records `outcome=completed`, substantiated
`decision=continue`, and `reason=all_exact_mechanics_passed`. All 12 phases and
16 checks passed exact oracles, all 11 server startups were healthy, and all
14 convergence waits ended `converged/complete`. Interruption completed with
the selected lease `requeued`; archive/restore, fresh collection, semantic and
structural authorized queries, and exact totals passed. Teardown completed,
and the run root retains no custody, supervision, prepared control, derived
data, scratch source, or ceremony process.

This is the T40.13 mechanics-gate pass. Do not relabel it as a target SLO,
supported service scale, accuracy/completeness, migration, decommissioning,
release, or private-rerun authorization. Preserve the package and signer.
Retire the host-pressure reservation only through a separate reviewed cleanup;
Epic 40 closure/demo disposition and Epic 41 progression are separate actions.

### Focused T40.13 Phase-12 teardown rehearsal

Human Phase 12 is `teardown` (`phaseOrder[11]`). Run only its destructive-to-a-
fresh-temporary-root selector:

```sh
PHEBS_T4013_READINESS_REHEARSAL=1 \
PHEBS_T4013_TEARDOWN_REHEARSAL=1 \
go test ./spike/t4013 \
  -run '^TestProductionPathTeardownRehearsal$' \
  -count=1 -v -timeout=20m
```

The test creates one unique `phebs-t4013-teardown-*` parent with sibling
evidence, run-root lock, and sentinel paths, and makes only its `custody/`
child a recursive data-deletion target. Named external prepared, checkpoint,
and supervision protocol artifacts are intentionally retired, and successful
test cleanup removes the private parent after assertions. The working-tree toolchain, both bounded prepared profiles,
execution controls, synthetic source, and derived data live inside that child.
The observation and schema-valid synthetic V30 prepared publication live
outside it. Only the prepared manifest copies use the frozen ceremony profile
identities; authored bytes retain their bounded projection identities. A receipt-valid V30
source-free fixture stands in for already completed Phases 1–11; it is not a
replay or proof of those phases.

Before authoring or building anything, the selector binds `HEAD` and refuses
all modified, staged, or untracked files. It repeats that check before
destructive entry and after terminal retirement. Successful output prints
`teardown exact source commit: <commit>` immediately before the pass marker, so
retain both lines with the terminal `PASS`.

The selector takes the production run-root lock, transitions real
prepare→execute supervision, launches one structural Phebs/Surreal session to
`http_ready`, performs terminal host-tool and completed-receipt prevalidation,
then calls the unchanged `execution.teardown()` coordinator. Require
`teardown custody retirement boundary passed` followed by `PASS`. That marker
means process/session shutdown, nonzero logical and allocated measurements,
terminal checkpoint retirement, exact custody deletion plus durable absence, final
observation publication, completed receipt validation, terminal descendant
drain, supervision/prepared/checkpoint retirement, sibling preservation, and
lock lifetime all passed. Negative cancellation, hard-death, delete,
publication, checkpoint-before-delete ordering, and resume paths remain under
the deterministic unit/atomic gates.

The test context is 15 minutes and the command timeout is 20 minutes. It pays
seven bounded Git control invocations, private module hydration/verification
and four builds, two bounded profile
authors without convergence, one structural server launch/stop, two serial
whole-custody `du` walks under their existing 30-second bounds, recursive
deletion, small bounded atomic publications, fsyncs, descendant drains, and
host-tool revalidation. The evidence reserves do not sleep. These are focused
fixture costs, not a full-custody teardown bound.

Success removes the exact temporary parent after assertions. Failure attempts
tracked-server shutdown and retains the entire exact parent. Do not assume
custody itself survives every failure: checkpoint/stage/supervision authority
can correctly remain outside custody after a post-delete failure. Do not rerun,
resume, share, or purge the retained root until its processes are proven absent
and its exact commit point is reviewed. The selector proves no prior-phase
handoff, full corpus, signed custody/evidence, complete ceremony, release, Epic
closure, or scale/SLO claim. Require an immutable clean commit, bounded gates,
independent review, and an unchanged exact-commit run before full-ceremony
planning.

The first exact-clean attempt at commit
`cbbb873d251b56c0a2cd645ab02c99ee3a60d90a` stopped before prepared
publication, supervision, or supervised Phebs/Surreal server launch because the
copied manifest labels still used the projection-profile names. Review found no matching process and
purged the retained 207 MiB temporary root. The correction maps only those
copies to the existing frozen profile constants and adds a fast schema
invariant; no production validator or authored profile is relaxed.

The corrected selector passed unchanged from exact clean commit
`81d0a7a73214dbfa906e01eb3a8d611e8e950b2a`:

```text
teardown exact source commit: 81d0a7a73214dbfa906e01eb3a8d611e8e950b2a
teardown custody retirement boundary passed
--- PASS: TestProductionPathTeardownRehearsal (87.79s)
PASS
ok github.com/bmeddeb/phebs/spike/t4013 88.348s
```

All selector assertions passed, and successful cleanup left no matching
temporary root or process. Treat this only as focused Phase-12 exact evidence.
At that point, the Phase-7 and Phase-9 exact-clean reruns and all full-ceremony,
release, closure, and scale/SLO claims remained open. This source-identical result record
grants no integration, preflight, freeze, execution, or push authority.

Exact Phase-7 rerun (2026-08-26): the unchanged `semantic-stale-worker`
selector passed under fixed-HEAD and clean-worktree guards at commit
`ce6212974f40fc452a124345c751a2b5bd473f9f`. It emitted
`semantic stale-worker boundary passed`; the subtest took 32.52 seconds, the
top-level readiness test 91.40 seconds, and the package command 92.025 seconds.
The pending and HTTP-409 lines were bounded nonterminal convergence
observations superseded by the terminal pass. Successful cleanup removed the
current workspace, and a separate check found no matching rehearsal process.
This closes only Phase-7 exact attribution. Phase-9 exact-clean attribution and
all full-ceremony, release, closure, and scale/SLO claims remain open. This
source-identical record grants no integration, preflight, freeze, execution,
or push authority.

Exact Phase-9 rerun (2026-08-26): the unchanged
`structural-archive-restore` selector passed under fixed-HEAD and
clean-worktree guards at commit
`0d4cd82132bca5a0c48d1d1df9e377a0720c4bb9`. It emitted
`structural archive/restore authority boundary passed`; the subtest took 89.04
seconds, the top-level readiness test 148.55 seconds, and the package command
149.292 seconds. The final active relationship-progress row was a bounded
nonterminal convergence observation superseded by the terminal pass. Exact
two-meter/two-server accounting, shutdown, and successful current-workspace
cleanup passed; a separate check found no matching rehearsal process. This
closes Phase-9 exact attribution and the separately identified Phase-7/9
reruns. Cross-phase handoff, complete signed ceremony, release, closure, and
scale/SLO claims remain open. Integration, exact-main gates, fresh-ID
selection, freeze and frozen-plan review, execution, and push remain separate
actions requiring their own authorization.

### Reviewed neutral-40 custody retirement

On 2026-08-26 the first exact-main prospective preflight stopped before freeze:
138.13 GiB available did not satisfy V30's 168.69-GiB projected minimum. A
separate read-only purge review reverified neutral-40's plan digest and freeze
signature and proved no matching process, listener, mount, or lock holder
remained. After explicit operator approval, the exact whole
`t40r1-neutral-40/custody` directory was removed with bounded retries,
parent-directory sync, durable absence checks, and sibling revalidation. The
retired namespace accounted for 48,978,554,880 allocated bytes (45.61 GiB).

Keep `evidence/`, `private/prepared.json`, `custody.t4013-supervision/`, the
operation lock, ceremony root, and signing key. The deletion is irreversible
without an independently verified backup and removes later private forensic or
resume capability. The preserved signed freeze envelope contains no sealed
observation or receipt: it proves the frozen plan, source, digest, signer, and
time only, not the reviewed phase-6 cause. Cleanup alone establishes no phase
pass, host readiness, fresh freeze, release, closure, or scale/SLO claim.

### V30 host-pressure window reservation

V30 pressure admission has both a lower and upper available-space boundary.
The 72-GiB pre-pressure projection must remain below the 80% soft watermark,
and the later ballast must still fit inside the unused portion of the 96-GiB
custody ceiling while reaching the 82% target. On the current
494,384,795,648-byte volume, that yields an exact preflight window of
181,130,218,415 through 194,540,402,299 available bytes. More free space can
therefore refuse pressure reachability just as too little space refuses normal
pre-pressure growth.

After the neutral-40 purge, 197,643,706,368 available bytes exceeded the upper
boundary. The dedicated owner-only ceremony-root sibling
`t40r1-neutral-41.host-pressure-reservation.bin` has a 7,000,000,000-byte
logical size and 7,013,421,056 allocated bytes. It is outside every run root
and is neither custody nor evidence. With it present, exact-main prospective
preflight passed after reporting 190,598,098,944 available bytes.

Keep the reservation path and bytes unchanged from preflight through execution
and source-free package review. Do not include it in returned evidence, move it
into a run root, or infer this size on another host; ordinary filesystem use
changes the window, so always rerun preflight. Remove the reservation only
after separately reviewed terminal package disposition, with a durability and
absence check. This workaround changes no frozen limit and proves no ceremony
result.

### Neutral-41 sealed stop and V31 data-gauge budget

`t40r1-neutral-41` ran exact source
`a28e0573f0089c22dda610ad1bf065328d47865d` from frozen V30 plan
`sha256:8799f5e63f61b44ecea7b3e08f607922715589a0832b0b2802f75824ad9fd507`.
The returned bundle verified, and the sealed source-free package digest is
`sha256:8b29e86c7227752964addd1c5dc06c729ed53288d0371b6926c78dc4dc555423`.
It proves Phases 1–6 passed. Phase 7 completed stale-worker fencing and
convergence before its terminal exact allocated-data `du` exceeded the
30,000-ms deadline. Phases 8–11 did not run. Teardown proved no retained
custody, process, or listener. After separate review and approval, the
7,000,000,000-byte host-pressure reservation was removed, its parent synced,
and durable absence verified.

Do not call this a pipeline failure or scale pass, and never reuse
`t40r1-neutral-41`. Preserve its signed source-free package. T40.13t advances
only a fresh ceremony to V31. It keeps exact `du` as the sole strict logical
and allocated meter; no estimate, `statfs` delta, cached value, or fallback may
satisfy a phase fence. Each gauge receives 300,000 ms, so one serial
allocated/logical pair has a strict 10-minute aggregate reserve. Every strict
call path must pass and propagate that same bound. Meter or measured-command
begin and finish can consume two pairs; the V27 restart start uses one
allocated-only gauge plus its finish pair. All remain inside the unchanged
12-hour ceremony ceiling.

On a deadline, fresh V31 evidence may emit only the closed path-free
`t4013-data-measurement-failure-v2` projection with the exact gauge,
`reason=deadline`, and `deadline_ms=300000`. V1–V30 schemas and predicates stay
unchanged. Before another freeze, require focused timeout, projection,
round-trip, strict-caller, historical-version, and neutral-41 rejection/
neutral-42 admission tests, followed by one exact full-profile replay through
Phase 7's terminal gauge. The correction changes no production path or
steady-state cost. During a ceremony each complete pair retains two serial
gauges. Each gauge permits the unchanged maximum of three serial
`/usr/bin/du` attempts inside its one deadline: a healthy first-attempt pair
launches two children, while a completed retrying pair may launch six. Only
the pair's maximum wait reserve changes; earlier completion returns
immediately.

Neutral-41's clean teardown retained no physical custody to remeasure. The
frozen 2,294,916 count describes logical Git-tree owners, not physical custody
files, and its successful Phase-6 byte maxima do not bound Phase 7's directory,
hardlink, cache, or concurrent-work shape. Do not substitute an empty-file or
sparse-payload APFS fixture, and do not treat the small `semantic-stale-worker`
rehearsal as full-shape evidence. A new freeze remains forbidden until the
exact full-profile Phase-7 replay exists, passes, and proves clean teardown.

Run that replay only from its separately reviewed exact-clean commit on the
dedicated Darwin host. This is the supported entry path: it materializes and
verifies the committed wrapper in a private directory outside the checkout,
with the entire bootstrap under fixed `/usr/bin/env -i` and
`/bin/bash --noprofile --norc`.
Do not invoke the live worktree copy directly.

```sh
/usr/bin/env -i \
  HOME=/dev/null PATH=/usr/bin:/bin:/opt/homebrew/bin LC_ALL=C LANG=C TZ=UTC \
  PHEBS_T4013_PHASE7_REPLAY_REVIEWED_COMMIT=REPLACE_WITH_REVIEWED_40_HEX_COMMIT \
  /bin/bash --noprofile --norc -c '
    set -euo pipefail
    umask 077
    checkout="$(cd "$1" && pwd -P)"
    expected="$PHEBS_T4013_PHASE7_REPLAY_REVIEWED_COMMIT"
    [[ "$expected" =~ ^[0-9a-f]{40}$ ]]
    bootstrap="$(/usr/bin/mktemp -d /private/tmp/phebs-t4013-phase7-bootstrap.XXXXXX)"
    runner="$bootstrap/run-phase7-full-profile-replay.sh"
    cleanup_bootstrap() {
      status=$?
      trap - EXIT
      /bin/rm -f -- "$runner" || status=1
      /bin/rmdir -- "$bootstrap" || status=1
      exit "$status"
    }
    trap cleanup_bootstrap EXIT
    closed_git() {
      /usr/bin/env -i HOME=/dev/null PATH=/usr/bin:/bin LC_ALL=C LANG=C TZ=UTC \
        GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null \
        GIT_ATTR_NOSYSTEM=1 GIT_NO_LAZY_FETCH=1 GIT_NO_REPLACE_OBJECTS=1 \
        GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0 \
        /usr/bin/git -c core.hooksPath=/dev/null -c core.attributesFile=/dev/null \
          -c core.excludesFile=/dev/null -c core.fsmonitor=false "$@"
    }
    blob="$(closed_git -C "$checkout" rev-parse \
      "$expected:spike/t4013/run-phase7-full-profile-replay.sh")"
    [[ "$blob" =~ ^[0-9a-f]{40}$ ]]
    closed_git -C "$checkout" cat-file blob "$blob" > "$runner"
    [[ "$(closed_git -C "$checkout" hash-object --no-filters "$runner")" == "$blob" ]]
    /bin/chmod 700 "$runner"
    export PHEBS_T4013_PHASE7_REPLAY_CHECKOUT="$checkout"
    export PHEBS_T4013_HOST_STABILITY_ATTESTATION=dedicated-single-operator-host-with-tool-mutation-disabled
    printf 'Phase 7 replay bootstrap: %s\n' "$bootstrap"
    source "$runner"
    main "$expected"
    trap - EXIT
    /bin/rm -f -- "$runner"
    /bin/rmdir -- "$bootstrap"
  ' phase7-bootstrap /Users/ben/phebs.com
```

When `/private/tmp` is not the desired backing volume, add an explicit
`PHEBS_T4013_PHASE7_REPLAY_PARENT=/absolute/private/path` assignment to the
leading `/usr/bin/env -i` invocation. It must be outside the source
checkout. The wrapper prints the fresh run root before authoring. It binds the
canonical Go driver, clears ambient Go
workspace/overlay controls, and uses fresh private build and module caches. It
also binds Git, creates a fresh owner-only shared clone detached at the exact
commit with closed system/global config, attributes, hooks, excludes,
fsmonitor, and replacement objects, and compiles and runs only from that clone.
The Go child inherits the same closed Git environment for VCS stamping and
module fallback. The original checkout supplies Git
objects; the external bootstrap supplies the separately blob-verified wrapper,
and no unverified live source bytes become executable authority. The wrapper's
pre/post blob checks are later drift fences. It rejects modified, untracked, or ignored files in the private
source before and after execution, so ignored files and index flags in the live
checkout cannot change the replay binary.
Clone, checkout, and Go each run synchronously below a shell sentinel that
remains the owned process-group leader until the direct workload exits. The
wrapper stops that pinned group, requires an exact snapshot containing only the
live sentinel, resumes it, and releases it through a parent-held descriptor for
its private FIFO. Any dead, extra, malformed, or uninspectable member retains
the sentinel, control root, and fixed lock. A nested launcher installs
terminating traps before it emits ready; the parent retries an interrupted
ready read and forwards a latched signal only after consuming ready.
Deterministic before-ready and after-ready regressions prove a signal cannot
cross into an unstarted workload. Per boundary this adds one sentinel shell,
one nested launcher shell,
two FIFOs, one
parent-held read/write release descriptor, one parent read-only notification
descriptor, three empty-marker creates, one status write plus rename, two
notification writes, one release write, one marker unlink, and normally one full-host process
snapshot. Fail-closed quiescence permits at most 100 snapshots and roughly one
second of ten-millisecond waits per child. The sentinel alone holds the
notification writer while its workload runs with that descriptor closed, so
completion or hard death wakes the blocking parent read with a record or EOF
and launches no polling process. Exact job comparison adds one short
command-substitution Bash child at drain entry and one more only when a signal
handler enters. Clone, checkout, Go, and recursive
private-cache/source retirement make four such boundaries. Hydration and
compilation retain their already-documented lack of a wrapper deadline.
The printed owner-only bootstrap contains only the reviewed wrapper. Success
removes it; a refusal, failure, or signal after wrapper admission retains it
beside the reported replay state for the same post-absence housekeeping review.
Cache hydration and compilation precede the Go test alarm and have no separate
wrapper wall deadline. Inside the test binary, plan observation plus exact
two-profile preparation has a four-hour deadline; execution then receives the
unchanged independent 12-hour ceiling; the test alarm is 20 hours from binary
start.

INT, TERM, and HUP are forwarded to the child process group. Any child failure,
surviving group, cancellation, measurement error, or uncertain teardown retains
the run/control roots, exact source clone, and
`/private/tmp/phebs-t4013-phase7-full.lock`. Do not
rerun, share, or purge those paths before process-absence review. A valid result
requires the terminal line `Phase 7 full-profile replay: PASS`, emitted only
after result hashing, private-cache retirement, and atomic publication of the
exact commit, result path, and digest to `completion` inside the retained fixed
lock. The wrapper must also return zero and that marker must match the result.
A result or marker without terminal success is not a pass. The retained lock
prevents a hard-death window from admitting a second expensive replay and must
be retired only after separate result and process-absence review. Even a valid
replay proves only the Phase-7 pre-freeze gate; it does not establish a complete
ceremony, scale/SLO, freeze, or release authority.

### V32 full-profile Phase-7 result disposition

The exact-clean replay at source
`968311621f389643365587f4ae588ba83c832e68` returned terminal PASS after
21,281.087 seconds. Its source-free v2 result is
`sha256:0e17da4500e8000713ca8e3abc6f97041772b3d78bdb2bf3661589f5e5b84c75`,
bound to plan
`sha256:8784172854b86275d55705e920e6bf6e0499910e3d254c961a41639a0f5a3005`
and cleanup observation
`sha256:6eaef4eb7cea706c2e9b5874a5e09e0e3978e6cdb6363fd316263c9650a8a426`.
All seven phases through stale worker succeeded, pressure never started, and
clean stopped teardown retired custody and supervision.

The separate result review matched all three files and the completion marker,
verified six recognized progress-retry conflicts across five converged waits,
and found no replay, Phebs, SurrealDB, listener, holder, or mount. Preserve the
byte-identical result at
`spike/t4013/t4013u-v32-full-profile-phase7-replay.json` before retirement.
The reviewed temporary deletion scope is exactly the successful result root
`/private/tmp/phebs-t4013-phase7-full.1NOZ2Z`, the fixed
`/private/tmp/phebs-t4013-phase7-full.lock`, and the owner-only
`/private/tmp/phebs-t4013-phase7-v32.host-pressure-reservation.bin`. The
reservation has a 62,500,000,000-byte logical size and 62,500,003,840 allocated
bytes. Remove those paths only after the retained result is durable, sync
`/private/tmp`, and verify exact absence plus the restored filesystem capacity.
Do not include older unrelated bootstrap records in that deletion.

This disposition closes the replay lock only. It authorizes no new freeze,
ceremony, release, scale/SLO claim, or Epic closure.

### T42.2 pressure sequence rehearsal selector

After the signed `t42r1-neutral-4` run stopped at the restored fifth-server
launch, retain its private failure record and public freeze as a stopped run.
The archive import completed; a later launch refusal does not turn that
import into a complete phase or scale pass. T42.2v's private diagnostic names
the rejected restored-start stage under the existing failure classification.
Use the real pressure-sequence rehearsal and a fresh signed freeze after any
cause correction; never reuse the neutral-4 identifier.

The first T42.2v disposable pressure rehearsal stopped during its initial
ballast transition under the historical V3 plan; it did not reach restore.
Its source-free log and plan are retained at
`/private/tmp/t422-pressure-rehearsal-failure.ZvbXep`, and its failed volume
was normally detached after custody review. The following opt-in rehearsal
used V4 and its matching protected build/reference-admission schema.
Capture its full terminal output: the previous generic pressure-volume error
and server log alone cannot isolate the refused native predicate. V4 does not
relax the first ballast target or its 4,096-byte tolerance.

The current reviewed candidate selects V5. Its first disposable rehearsal
passed backup and restore, then stopped during owner drainage after the tail
read became ready; final F was never issued. The prospective correction lets
only epoch five's initial phase-twelve owner drain wait through the original
deadline. All other control exchanges retain their 30-second bound. Preserve
the failed image and repeat the full rehearsal only from reviewed exact source;
this stopped prefix is no archive-completion or ceremony pass.

The V5 archive tail now has a stronger prospective readiness condition: it
checks the selected relationship against current restored inputs and waits for
the V3 relationship schedule to be absent or successfully settled. A dangling
or cross-scope current schedule pointer refuses. An old
settled schedule alone cannot pass if its inputs are stale. The phase deadline
above bounds only the following join of all owners. Final F still verifies the
full restored authority and caller-continuity commitment. This amendment
requires fresh review and a full rehearsal before any freeze.

For an authenticated T42.2 semantic launch, the seven job runners use a
15-second lease heartbeat and a 60-second stale cutoff. This allows a slow
native store reply during the disposable rehearsal while preserving the
four-beat stale margin and exact accounting refusal. Ordinary serving and
T40.13 exact-report launches retain their existing 5/20-second policy.

A V5 restored (epoch-five) launch also opts into one phase-14 search warm.
After phase-14 F and before the first product query, the harness POSTs
`/api/t422/search/warm` once. The server completes the whole-repository
search cache fills a first all-code and first selected service query would
otherwise start inside their 10-second query wall (about a minute on the
fixed corpus), bounded by the product's 10-minute warming timeout, and
answers with source-free generation identities; the selected digest must
match F. Any
refusal is terminal. The command is refused outside that opted-in launch and
phase, and the query corridor and its exact accounting are unchanged.

T46.1 retired the Investigation lifecycle owner. V5 therefore expects the
fifteen owners the product registers in every pressure, recovery, archive,
and collection cycle and in lifecycle status. V1 keeps its frozen fourteen-owner
set and V2–V4 keep their sixteen-owner sets as history. The parent rejects an
old V4 launch at its historical sixteen-owner validation.

The private optional epoch-one rehearsal now recognizes
`PHEBS_T422_PRESSURE_SEQUENCE_REHEARSAL=1`. It requires both the checkpoint
restart and pressure-volume selectors, along with their existing predecessor
selectors, before allocating custody. It prepares one empty ballast inode
before AuthorA, then uses the owned 96-GiB volume for the fixed 80/90/75
sequence after checkpoint recovery. Each pressure phase retains its original
target and mutation predicates. Prospective V3 gives pressure-80 twenty-five
minutes for its post-cleanup 150-second sampled stabilization gate;
pressure-90 and pressure-75 remain twenty minutes. The test's pressure
allowance is therefore sixty-five minutes. Historical V1/V2 deadlines remain
exact. Run only from a reviewed exact source and with the separately verified
pinned environment and disk prerequisites.

After pressure-80's real lifecycle cleanup is drained and requests are fenced,
the V3 parent anchors the first valid non-ballast `Used - Allocated` sample,
continues sampling at the existing 50-ms cadence for at least 150 seconds, and
requires a later valid sample within the 4,096-byte allocation-unit tolerance.
Intermediate movement within the frozen pre-pressure `Used` envelope remains
in the fixed diagnostic aggregate but does not restart the interval. An
out-of-envelope sample, persistent anchor shift, custody or ballast-allocation
drift, authority loss, cancellation or phase-wall expiry refuses. This gate
precedes the first ballast mutation and does not relax its delta check, receipt
continuity or the one-shot rule. Endpoint stabilization is not proof of
continuous stability.

Before each ballast mutation, the parent reuses the phase's required native
workspace sample to project both logical and per-linked-path allocated bytes
through all remaining targets. It refuses known insufficient headroom before
allocation, including a later pressure-90 excess discovered before pressure-80.
Filesystem-used bytes are not interchangeable with that workspace gauge:
hard-link aliases count at each path. The nominal geometry margin is not a
live headroom guarantee. A forecast is not a measured sample or a pass; all
actual post-mutation measurements and the unchanged ceilings still apply.
The private refusal identifies the projected target and byte operands. Preserve
the actual prefix; do not raise limits or rerun merely to bypass the refusal.
For V5 only, a ballast add may take up to 30 seconds of read-only settlement
after its sole allocation. It still requires the same 4,096-byte target and
delta checks; persistent drift retains the failed volume. V1–V4 keep their
immediate post-add observation.

Prospective V3 now has an explicitly approved 128-GiB per-linked-path allocated
ceiling, independently of its unchanged 96-GiB pressure volume and 128-GiB
logical ceiling. Its derived 42.08-GiB nominal margin is not physical free
space; physical target slack remains about 10.08 GiB. All actual samples and
early headroom checks still apply, and the 120-GiB host-free-space prerequisite
is unchanged. Historical V1/V2 retain their 96-GiB allocated ceiling. This policy
does not establish archive/restore fit or authorize another rehearsal.

Success requires the complete terminal test result and joined cleanup, not a
returned sample or final authority response alone. A failure retains the exact
volume, ballast and diagnostics; do not automatically rerun or delete them.
This selector does not execute the ceremony or establish archive/query,
whole-executor measurement, signed launcher, freeze or scale claims. The full
pressure rehearsal is still a pending gate; no command is presented here as
ready to run merely because the selector exists.

Partitioned extraction waits when the indexed source, candidate commit and
published observation source have not converged. This ordering mismatch is a
dependency deferral, not a reason to widen work limits or rebuild against mixed
inputs. Corrupt or missing installed controls remain errors. A successful
phase response alone does not prove its work budget: joined-output validation
can still refuse the epoch, as the retained `22c0268b` run did at checkpoint.

Prospective V3 freeze review must keep two runtime records distinct. The
execution profile admits the selected five chunk attempts and 56 target
aggregate partitions; protected runtime facts separately report native
capacities eight and 131,072. A cross-substitution is a refusal, not permission
to raise a bound. Historical V1/V2 profile bytes are unchanged.

Prospective V3 also retains current-generation and retained-prior reuse only
from fenced production exits. An empty reuse lane is known zero only after that
phase's final-authority report completes; product queries use the second final
read. These private records are incomplete evidence until the later phase
measurement author consumes them, and do not by themselves establish reuse or
authorize a freeze.

Prospective V3 also proves the frozen zero unsupported-source count from the
fully validated inventory-v2 authority. Confirmed-current reuse derives the
count from its already-read authority; fresh, prior-member and completed-root
replay report the validated root after publication and before notification.
Every report must be zero, every parsing phase needs one, and a sixth report in
one phase refuses. This does not mean all source languages are supported, and
the record is not a phase metric or freeze authorization by itself.

### T42.2p prospective V4 pressure continuity

V4 will retain a fresh native sample at each pressure boundary and permit that
sample to differ from the prior phase endpoint by at most the signed
`InterphaseDriftToleranceBytes` value of 65,536. The bound applies separately,
in either direction, to available filesystem bytes and linked-data allocated
bytes at 80-to-90 and 90-to-75. It is not carry-forward: the receipt keeps both
observed endpoints, checks each boundary independently and grants no cumulative
credit. Exactly 65,536 is a selected 16-block policy margin, not a measured
maximum for APFS, SurrealKV or the host.

The retained evidence supports only the measured shape. `64f2f455` recorded
10,255 valid samples and 74 adjacent changes across a 12,288-byte `Used` range,
with equal first and last values and a three-block `Bfree` range; aggregates do
not prove two levels, lockstep counters or a causal owner. `e8d2cd35` recorded
8,192-byte opposite-direction `Used`/`Available` movement at an interphase
boundary while linked-data allocation stayed exact. Its final ballast removal
also used the full existing 4,096-byte mutation tolerance. The separately
observed 61,472,768-byte persistent release is exactly 938 times the V4
allowance and remains a refusal.

V4 does not change the 80/90/75 targets, their 4,096-byte tolerance, the
one-shot add/shrink checks, exact ballast/data allocation equality, the
150-second anchored endpoint gate, pre-pressure envelope, cancellation,
authority, event order or phase walls. V4 recovery removal instead uses the
same signed 65,536-byte bound for its volume delta; V1/V2/V3 retain 4,096.
Plan, freeze, receipt and pressure-transition schemas
advance independently so retained V1, V2 and V3 artifacts continue to validate
byte-for-byte; the new freeze scalar must be absent from those historical JSON
encodings. A complete audit of every V3-only author, freeze, profile, launcher,
composer and validator route is required before V4 is runnable.

The implemented create-only author accepts `-schema v4` with the existing
`-repository-root`, exact `-source-commit` and new `-out` arguments. That option
does not grant readiness or retry authority. T42.2p implementation and
independent review precede renewed T42.2n exact-tree acceptance, and T42.2o may
author/seal only V4 after both close. Do not run another pressure or signed-
readiness rehearsal under this ticket. A failure still retains exact custody
for review and is never an automatic retry or disposal authorization.

### T42.2q source-free Jev shadow

This operator-only spike is separate from the ceremony. It cannot start,
resume, stop, retry, seal or classify a live run. Build its reviewed allowlist
out of band; adjacent `.sha256` files and bundle-internal checksums are not an
independent trust root. The strict input is one JSON object:

```json
{"schema":"t422q-reviewed-bundle-allowlist-v1","bundles":[{"package_path":"/absolute/reviewed/source-free.tgz","package_digest":"sha256:<reviewed-package-digest>"}]}
```

Project only authenticated returned bundles into a create-only private JSONL
file:

```sh
go run ./spike/t422q/cmd/t422q-shadow project \
  -allowlist /absolute/path/to/reviewed-allowlist.json \
  -output /absolute/private/path/episodes.jsonl
```

The projector reuses the returned-package authenticator, decodes the canonical
plan and receipt, collapses repeated closed diagnostics and deletes its private
temporary extraction root before returning. It never discovers bundles or
trusts an adjacent sidecar. Episode facts and final resolution remain local;
only each episode's `model_input` object is eligible for egress.

Load `JEV_KEY` into the command environment without placing it in a file,
argument, log or artifact, then run the pinned shadow classifier:

```sh
go run ./spike/t422q/cmd/t422q-shadow classify \
  -allowlist /absolute/path/to/reviewed-allowlist.json \
  -output /absolute/private/path/predictions.jsonl
```

The classifier deliberately re-authenticates and reprojects the allowlist; an
operator-edited episode file can never reach the network. Classification is
serial, gives each request 30 seconds, bounds the Jev phase to 30 seconds per
projected episode plus one minute, and never retries a 429, 529 or ambiguous
transport result. It opens the create-only output before extraction or paid
calls, and deletes that output if the all-or-nothing attempt fails.
An uncatchable process death or power loss can instead leave a zero-byte 0600
output sentinel. Treat it as an ambiguous consumed attempt: retain it, do not
overwrite it or automatically rerun, and use a new output path only after an
explicit operator disposition.
The exact response model must be `jev-1.13.0`; malformed, oversized, partial,
extra-field or out-of-range output fails the pilot attempt. Every prediction
also binds the exact `t422q-jev-questions-v1` contract. Predictions are
external advisory metadata under TM-10 and TM-15. They must not be copied into
a ceremony package or used to suppress an existing stop/retry/review gate.
Keep human labels separate and blinded to predictions until adjudication.
Use `t422q-human-label-v1` JSONL keyed by `episode_id`; each row assigns the
whole receipt to `development` or `test`, records both
`observation_terminal` and `repair_required` booleans, and uses
`basis=human_adjudication`. Set both answers to `null` to abstain. The report
keeps abstention denominators, and any development or test abstention blocks
`shadow_go`. Keep every episode from one receipt in one split; authenticated
measurement dates must put every development receipt strictly before every test
receipt. The realized live corpus has 25 episode-bearing groups, so the earlier
oldest-20/newest-10 plan is impossible. No adjudication is required for its
operational `shadow_no_go`. If a separately authorized diagnostic evaluation
is still useful, freeze the oldest 15 groups through 2026-08-21 as development
and the newest 10 groups from 2026-08-22 as test before revealing labels. That
post-screen diagnostic cannot authorize a no-action GO.

After adjudication, evaluate without another API call:

```sh
go run ./spike/t422q/cmd/t422q-shadow evaluate \
  -episodes /absolute/private/path/episodes.jsonl \
  -predictions /absolute/private/path/predictions.jsonl \
  -labels /absolute/private/path/labels.jsonl \
  -output /absolute/private/path/calibration-report.json
```

The evaluator scores `observation_terminal` and `repair_required` separately;
each test axis needs both classes and positive receipt-equal Brier skill. Its
zero-error false-benign bound is conditional on independently justified receipt
groups, which the retained inventory does not establish. `shadow_go=true`
means only that the frozen no-action pilot criteria passed. It is not permission
to change a ceremony or automate classification.

Offline cost remains bounded: projection reads one at-most-4-MiB package and
one at-most-1-MiB expanded receipt at a time, may retain up to 128 MiB of
expanded temporary custody plus 4,096 projected episodes, and always attempts
to remove that custody. JSONL rows are at most 16 KiB, classification makes at
most 4,096 serial calls, and evaluation is linear in at most 4,096 rows. No
product request, sync, startup, retry/no-op,
publication, store/schema operation, lock, cache, corpus/shard read or child
process is added.

### T42.2r offline error-site census

Run the census only from the repository root and before any model call:

```sh
go run ./spike/t422r/cmd/t422r-sweep census -root "$PWD" > /private/tmp/t422r-error-sites.jsonl
```

The CLI checks clean `HEAD` before analysis and rechecks it before successful
return. Its first JSONL row is a header that binds the source commit, analyzer
build and resolved/unresolved counts. It then follows typed package-local calls
across sibling files from the four repository-status and progress polling roots
and writes deterministic rows for reachable Phebs-owned 400–599 constructors
and unresolved boundaries. The initial census finds 50 statically resolved
sites plus 37 explicit unresolved boundaries. Those gaps block completeness
and calibration; the resolved set is not a high-volume corpus.

Review static `unnameable_inline` rows and policy-fixed `real_fault` rows
locally. Do not send them to Jev, copy the worklist into the T42.2q classifier,
or edit `progressRetryConflictDetail` from generated output. A candidate fence
change is a separate human-authored and reviewed ticket. Any incomplete type
load, unresolved overflow or changed census requires review rather than a paid
fallback. No model invocation is authorized until a separate volume and egress
contract is reviewed.

### T42.2s source-hunk hazard shadow

Project one exact clean base/HEAD pair into a private, source-bearing review
file. The output must be outside the repository and must not already exist:

```sh
go run ./spike/t422s/cmd/t422s-shadow project \
  -root "$PWD" \
  -base <EXACT_40_HEX_ANCESTOR> \
  -output /ABSOLUTE/PRIVATE/PATH/t422s-hunks.jsonl
```

Review every eligible source excerpt and every local `review_reason`. Create a
separate allowlist using `phebs-t422s-reviewed-allowlist-v1`, the exact
`base_commit` and `head_commit` from the header, and only reviewed
`hunk_id`/`content_sha256` pairs. Do not treat projection as approval to send
source. Binary, generated, mode-only, over-16-KiB, over-400-line, and uncertain
hunks are deliberately ineligible rather than truncated.

The following command documents the prospective classifier interface only. Do
not run it until independent review has closed the exact implementation,
schema, question digest, volume, and allowlist and Ben has explicitly accepted
the new TM-10/TM-15 source egress:

```sh
go run ./spike/t422s/cmd/t422s-shadow classify \
  -root "$PWD" \
  -base <EXACT_40_HEX_ANCESTOR> \
  -allowlist /ABSOLUTE/PRIVATE/PATH/t422s-reviewed-allowlist.json \
  -output /ABSOLUTE/PRIVATE/PATH/t422s-predictions.jsonl
```

Classification recomputes the clean exact pair and matches the reviewed
commit, hunk, and content identities; it never consumes the projected JSONL.
`JEV_KEY` is environment-only. Each selected hunk makes one serial 30-second
request containing all six hazard questions and no provenance. There is no
retry. Predictions contain probabilities, not commands or gate decisions.
Union any later human-approved routes with mandatory deterministic checks;
never use a low score, ambiguity, or failed request to suppress a check.

Both outputs are owner-only and create-only. A normal error removes the new
file; hard process death can leave an empty or partial sentinel. Treat that
path as a consumed ambiguous attempt: inspect it, never overwrite it, and do
not automatically retry. No output is evidence, a receipt, readiness, freeze,
or permission to consume a ceremony identifier.

### T42.2 retained V3 plan authoring

For retained V3 reproduction only, select `-schema v3` on
`go run ./spike/t421/cmd/author` with the existing `-repository-root`, exact
`-source-commit` and new `-out` path arguments. The command requires a clean
checkout, builds the launcher's corrected V3 plan and creates a private file
without replacing an existing artifact. It must not author the next freeze or
execution candidate. Omitting `-schema`, or selecting `v2`, retains the
historical V2 author; `v4` selects the separate prospective V4 author.

This create-only plan seal is separate from the live execution freeze and its
signature. Preserve retained V1/V2 artifacts. The author option alone supplies
no host/tool admission, execution authorization or readiness result.

### T42.2 returned launcher output

The admitted launcher emits its canonical authorization line first. After
execution and cleanup, it emits one authenticated package as `T422PKG1`, a
four-byte big-endian length, and that many package bytes, then closes output.
The length must be positive and at most four MiB. A collector must preserve the
binary package exactly and reject missing, truncated, duplicate or trailing
output. Receipt decision and process exit must agree: a verified stopped
receipt accompanies a nonzero exit. Receiving an authorization line alone is
not a completed run or returned package.

Before a signer claim exists, a failed inner preparation may instead send one
canonical JSON line on the private inner-to-outer pipe. Its schema is
`t422-source-free-preclaim-failure-v1`, its `stage` is one closed last-attempted
preparation stage, and `cleanup` is `clean` or
`retained_or_unavailable`; the complete line is at most 256 bytes. The outer
retains a freshly encoded copy as its only stderr line only after exact EOF,
natural inner status one, an empty joined session, and unchanged pipe, held
image, process identity and deadline. It publishes nothing on stdout. Unknown,
noncanonical, trailing or zero-exit rows remain the ordinary generic failure,
and a preparation with any signer-claim custody emits no pre-claim row.

This row is unsigned private troubleshooting retained by the attended
controller. The stage means only the operation being attempted when refusal
returned; it does not identify the exact predicate or cause. Cleanup describes
the bounded pre-admission abort only. Neither field is authorization, a freeze,
a receipt, evidence, readiness, retry permission or a gate waiver. Preserve
the controller root and never reuse or automatically retry its selected formal
identifier.

The outer launcher verifies all signatures, exact inventory and full receipt
semantics before publishing the package. It accepts only an already nonblocking
FIFO/socket as external stdout; ordinary shell redirection to a regular file,
a terminal or a blocking pipe refuses before inner launch. The private inner
pipe has separate owned deadline handling. This transport does not establish
readiness for unsupported output sinks.

Stopped cleanup can retain the pressure image, generated source or derived
workspace when the existing custody checks refuse removal. Preserve that
receipt and custody for review; do not force detach, replace a failed outcome
with a passed one, or automatically retry. No completed native launcher
readiness, ceremony or freeze is implied by the presence of this implementation.

The `1539d96f` optional epoch rehearsal failed after 4,876.67 seconds in stale
lease recovery: the recovery itself completed, but phase seven exhausted its
1,000 accepted store transactions before tail readiness. Cleanup also required
forced session removal and retained its mounted image. Keep the private log and
image together for disposition review; a quiet process list does not make that
teardown successful. The current source correction preserves shutdown signal
handling through command and accounting closure and checks current downstream
publications before queuing redundant jobs. It does not supply a rehearsal pass.
Before a new attempt, review retained custody and remeasure the unchanged
120-GiB host-free-space prerequisite; never rerun against the failed workspace.

The three classified failed-start/rehearsal images were subsequently normally
detached and removed under their held operation locks at Ben's request. Their
private diagnostic prefix and cleanup record remain retained. This disposition
does not turn the failed native run into clean teardown or a passed phase.

Before admission, an ordinary preparation refusal now attempts bounded cleanup
of its actual owned workspace. It first closes holders and verifies the source
lease, then uses one non-forced detach; changed paths, active borrowers,
consumed admission state or uncertain custody retain the image. Cleanup cannot
renew the outer deadline; its cleanup context is capped at one minute and the
original outer deadline. Existing close and filesystem calls remain cooperative.
After admitted work, the
observed phase-15 teardown remains authoritative. A released operation lock is
removed only after exact inode validation and an otherwise empty parent check.

The signed readiness harness uses an explicitly selected rehearsal, fresh
ephemeral signer namespace, and the exact formal executor candidate named by
`PHEBS_T422_PRODUCTION_EXECUTOR`. That path must be canonical and absolute; its
owner-only parent and executable must already be immutable modes 0700 and 0500.
The harness copies that image, independently rebuilds and byte-compares it from
protected source/SDK/module custody, launches the verified copy, and rechecks the
original immutable identity and digest after clean teardown. It therefore tests the bytes
later named by the attended controller, not a separately built lookalike. The
plan, integrated-main and execution-source commits must be supplied in their
correct roles. Healthy, authorization-refusal, wait-cancellation, signer-path
replacement and native busy-detach checks remain distinct evidence. No selector
automatically retries a failed run. An inner-session sweep alone does not prove
separately sessioned children are gone after hard inner death; retain that
custody for exact diagnosis and disposition. These checks do not authorize
formal ceremony execution or establish V4 acceptance until their terminal gates
pass.

The signed-readiness harness is now implemented. Its explicit
`PHEBS_T422_SIGNED_LAUNCHER_REHEARSAL` selector accepts `healthy`,
`reject-authorization`, `cancel-wait`, `replace-signer-namespace` or
`orphan-preparation`. The separate tiny custody gates use
`PHEBS_T422_HELD_SOURCE_LEASE_REHEARSAL=1` and
`PHEBS_T422_BUSY_DETACH_REHEARSAL=1`. Run each once, serially, with its exact
source and private log retained. A timeout or signal termination cannot be
reported as an intended ordinary refusal.

Before selecting a ceremony identifier, run the sole opt-in producer from the
clean exact-main checkout with the same explicit production inputs used by
readiness (shown with placeholders that must be replaced by canonical absolute
paths and the exact 40-hex commits):

```sh
source_checkout=/absolute/path/to/clean-exact-main-phebs.com
plan_source=<plan-source-commit>
exact_main=<exact-main-commit>
go_root=/absolute/path/to/pinned-go
module_cache=/absolute/path/to/module-cache
production_git=/absolute/path/to/git
candidate_path=/private/tmp/t422-executor-<unique-label>/t422-execute
driver_root=$(/usr/bin/mktemp -d /private/tmp/t422-executor-driver.XXXXXX) || exit 1
/bin/mkdir -m 700 "$driver_root/bin" "$driver_root/home" \
  "$driver_root/tmp" "$driver_root/cache" || exit 1
/bin/ln -s "$production_git" "$driver_root/bin/git" || exit 1
(
  cd -P "$source_checkout" || exit 1
  /usr/bin/env -i \
    CGO_ENABLED=0 GOENV=off GOWORK=off GOFLAGS=-mod=readonly GOTOOLCHAIN=local \
    GOOS=darwin GOARCH=arm64 GO386=sse2 GOAMD64=v1 GOARM=7 GOARM64=v8.0 \
    GOEXPERIMENT= GOFIPS140=off GOCACHEPROG= \
    GOPROXY="file://$driver_root/proxy" GOSUMDB=off GOTELEMETRY=off \
    GOROOT="$go_root" GOMODCACHE="$module_cache" GOCACHE="$driver_root/cache" \
    GOPATH="$driver_root/home/go" GOMAXPROCS=2 HOME="$driver_root/home" \
    TMPDIR="$driver_root/tmp" TMP="$driver_root/tmp" TEMP="$driver_root/tmp" \
    PATH="$driver_root/bin" LANG=C LC_ALL=C TZ=UTC \
    GIT_ALLOW_PROTOCOL=file GIT_NO_REPLACE_OBJECTS=1 \
    GIT_NO_LAZY_FETCH=1 GIT_TERMINAL_PROMPT=0 GIT_OPTIONAL_LOCKS=0 \
    GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1 \
    GIT_TEMPLATE_DIR=/dev/null GIT_CONFIG_COUNT=4 \
    GIT_CONFIG_KEY_0=core.fsmonitor GIT_CONFIG_VALUE_0=false \
    GIT_CONFIG_KEY_1=core.untrackedCache GIT_CONFIG_VALUE_1=false \
    GIT_CONFIG_KEY_2=core.hooksPath GIT_CONFIG_VALUE_2=/dev/null \
    GIT_CONFIG_KEY_3=core.commitGraph GIT_CONFIG_VALUE_3=false \
    PHEBS_T422_PREPARE_EXECUTOR="$candidate_path" \
    PHEBS_T422_PRODUCTION_REPOSITORY="$source_checkout" \
    PHEBS_T422_PLAN_SOURCE_COMMIT="$plan_source" \
    PHEBS_T422_INTEGRATED_MAIN_COMMIT="$exact_main" \
    PHEBS_T422_PRODUCTION_COMMIT="$exact_main" \
    PHEBS_T422_PRODUCTION_GOROOT="$go_root" \
    PHEBS_T422_PRODUCTION_MODULE_CACHE="$module_cache" \
    PHEBS_T422_PRODUCTION_GIT="$production_git" \
    "$go_root/bin/go" test ./spike/t421 \
      -run '^TestPrepareExecutionSignedReadinessExecutor$' \
      -count=1 -p=1 -timeout=30m -v
) || { echo "retain failed producer driver: $driver_root" >&2; exit 1; }
case "$driver_root" in
  /private/tmp/t422-executor-driver.*) /bin/rm -rf -- "$driver_root" ;;
  *) exit 1 ;;
esac
```

The closed outer invocation prevents ambient Go workspace, flag, toolchain,
proxy, cache-program and user Git configuration from changing the producer.
The producer admits the exact commits, makes its own protected one-commit,
no-tags source and dependency custody, and uses the frozen serial Go recipe with
a closed workspace-local `file://` proxy. Do not substitute a direct `go build`
or literal `GOPROXY=off`: Go 1.26 may then name the main module from an ambient
matching pseudo-version `.info` rather than the admitted tagless Git source. It
creates the previously absent `/private/tmp/<name>` parent, publishes only
`t422-execute`, syncs both, makes the executable and parent owner-immutable at
modes 0500 and 0700, prints their exact path and digest, and removes its build
scratch. Keep that output protected, run `reject-authorization` with its exact
path in `PHEBS_T422_PRODUCTION_EXECUTOR`, and require a matching validated
handoff plus clean teardown. Only that same unchanged path may then be embedded
in the reviewed attended controller. A digest from another readiness-built
executable, or a public verifier run against the same ambient cache, is not this
gate. A producer failure after final-parent creation retains that exact path for
inspection and forbids reuse. After a failed preparation is dispositioned, or
after the controller and all retained evidence no longer require a successful
one, clear `uchg` from the exact file and parent, remove the exact file with
`rm`, then remove the now-empty parent with `rmdir`; never recursively delete or
reuse that path.

An outer stop, including cancellation after a live handoff, must leave the
inner's existing pre-admission abort time to finish. Its cooperative wait is
capped at eighty seconds and clipped to the original deadline: this covers the
abort's one-minute ceiling, the command's five-second unwind, its six-second
forced-session unwind and scheduling margin. The ordinary joined-session check
remains five seconds. If the cooperative wait expires, the existing failed
forced classification may use its separate six-second allowance. Do not impose
the ordinary five-second bound on a stop, retry detach, or use force; expiry
retains exact custody for review.

Before spawning a rehearsal bootstrap shell, enter a surviving primary checkout
in the current Terminal shell (`cd -P /Users/ben/phebs.com || exit 1` on the
recorded host). After preparing the fresh detached worktree, run its existing
exact-source command inside a subshell that first explicitly enters that
worktree by absolute path and stops if `cd` fails. Leave a worktree before any
authorized removal. This avoids inheriting a deleted cwd; it does not diagnose
which command emitted a prior unretained warning or authorize another rehearsal.

Plan-authoring and execution-source commits may differ along the required
ancestry. Profile admission checks tool revisions and the Zoekt build recipe
against the protected execution source, retaining the separate plan-source
binding. A failure before the signed handoff has not exercised the selected
authorization-refusal injection. An ordinary nonzero exit with a joined, empty
session does not itself prove forced cleanup; preserve the original readiness
failure and separately inspect retained custody.

A successful authorization client does not establish successful execution.
If the launcher exits without an authenticated returned package, preserve the
private log and named operational/signer roots. A populated workspace and its
timestamps do not identify the stopped phase. The September 15 `df3d850d`
healthy rehearsal stopped after 5,599.25 seconds with both known launcher
sessions empty but no stopped package; it remains failed and unattributed.
Do not automatically rerun or detach its retained mounted workspace.

After an admitted failed run and joined resource observer, the launcher now
tries to retain `execution-failure.txt`, `execution-failure-server.log` and
`execution-failure-response.body` in its existing private operational root.
It also retains `execution-failure-backup.log` and
`execution-failure-restore.log` from the actual archive owner, including after
restored startup changes the current server. Each stream requires its own
native join; absent or unjoined output creates no log. Current server, backup
and restore logs share a 64-MiB cap in that order, with per-stream retained
sizes and truncation identified. Summary and response each retain their
separate 64-KiB cap. Private archive completion/checkpoint scalars and the
first encountered operation error help locate a refusal; a later relay error
can explain an earlier cancellation without proving global causal order.
These are unsigned private troubleshooting files,
not public evidence. Existing files are never overwritten. Missing, closed or
replaced custody makes diagnostics unavailable; successful runs create none.
An error after successful root removal cannot recreate that root to save logs.

The summary also copies the actual epoch-four owner's four retained ballast
records after its server joins, even if a restored server later becomes
current. Indices 0–3 mean pressure 80, pressure 90, pressure 75, and removal.
Each row preserves attempted/completed/fence-present flags and raw before/after
used, available and allocated bytes. Incomplete or unattempted fields may be
zero; these rows do not certify a sample, mutation or receipt. An existing
owner's unavailable snapshot is marked; no volume is resampled for this diagnostic.
A rounded 75-percent volume display does not prove agreement with the frozen
byte target and its 4,096-byte tolerance. Post-stop filesystem observations
must not be substituted for missing in-run values.

For each shrink and V5 add, `pressure_settlement_index` adds the count and
first/last of samples that passed the existing custody, logical, and allocation
checks, Used minimum/maximum, Used-change count and largest adjacent Used
difference. Raw `free_blocks` is `Fstatfs.Bfree` in the frozen 4,096-byte
block units. It is copied from the same call that supplies `Bavail` and is
diagnostic only. Its extrema and before/after values are retained too. Zero
samples means no valid settlement sample, not zero capacity, and emits no
`pressure_settlement_endpoint_index`
rows. An invalid terminal mutation After can differ from
the last valid settlement sample. These summaries are updated in memory on
successful and failed attempts but written only in the private failure summary.
They add no sampling, request or mutation and do not enter the public receipt.
Observed large steps cannot distinguish a discrete release from gradual changes
between ticks. Changing `Bavail` with stable sampled `Bfree` distinguishes those
counters, not the owner/cause; unchanged linked-file allocation also cannot rule
out database work or delayed release. Do not relax frozen pressure rules on
the strength of this diagnostic.

The September 16 `2340ca7c` rehearsal published its archive and then failed
in backup completion before restore. A published manifest does not prove
the final measurement or command/accounting closure succeeded. Its backup
child output was lost, so the precise predicate remains unknown; the mounted
workspace was initially retained and could not be reused by another attempt.
Ben later explicitly authorized cleanup: compact diagnostics, the attempted
plan, manifest and public signing records remain at
`/private/tmp/t422-retained-failure-2340ca7c.WIXZpz`. After fresh custody checks,
ordinary native detach and exact disposable-root removal completed; the image,
archive payloads, bootstrap copies and ephemeral private key were deleted, and
the clean detached checkout was removed. No matching process or mount remains.
This operator disposition is not a signed successful teardown or readiness pass.

The orphan selector injects hard death only after observing a real protected
Git child and its distinct native session. Its private record distinguishes
launcher refusal and retained image custody from separate harness termination
of that observed orphan. Missing the child is an unestablished rehearsal.
Held-lease and busy-detach fixtures intentionally retain their mounted image
after proving refusal; review and classify that exact custody before a later
disposition. Do not report those negative tests as clean full-launcher teardown.

## Neutral managed-index feasibility harness (T45.1a)

`spike/t451a` is an opt-in development harness. Its reviewed neutral acceptance
record is [retained with the spike](../../spike/t451a/results.json), including
complete native receipts and the SDK cold-build reproducibility limitation.
The [review correction record](../../spike/t451a/review-results.json) separately
binds the corrected source, fresh native receipt/log, and exact driver response.
It runs only compiled-in neutral fixtures and fixed
containment probes; it has no target-repository argument or server API.
The owning decisions and limits are in `PLAN.md`, and acceptance criteria are
in `docs/BACKLOG.md`. A boundary probe is not a planner or target-feasibility
pass.

The native driver gate invokes the owned endpoint directly with its fixed
mode-31, empty-environment request. It does not run `packages.Load`, exercise
`GOPACKAGESDRIVER` discovery, or run scip-go. T45.1b first needs the independently
reviewed neutral request-contract/discovery prerequisite in BACKLOG; the current
endpoint would reject the standard caller's environment and type-loading mode.

Ordinary tests need no container daemon:

```sh
go test ./spike/t451a/...
```

Native tests require an explicitly named local Docker Unix socket, an already
present immutable Linux image matching the controller architecture, and a parent directory visible at the same
absolute path to the host and daemon. A Colima VM may not expose the host's
temporary directory; the harness refuses an absent daemon-side bind source.
It never pulls an image, enables network, changes daemon configuration, or
starts unrelated services. The daemon must support cgroup v2, the required
kernel limits, seccomp, and AppArmor. Run rehearsals serially.
The current machine uses amd64. Containment probes select
`neutral-probes-linux-amd64-v1`; that profile cannot admit a compiler plan.
Cross-architecture images refuse before container creation. A local empty
scratch image is sufficient for containment because the static, digest-bound
helper is supplied through the read-only input mount; compiler cohorts need
their complete sealed image and offline tool inputs. Docker 29's exact
`name=apparmor,profile=default` info label is accepted alongside the older
`name=apparmor`, while container inspection still requires `docker-default`.
The recipe explicitly mounts `/dev/shm` with noexec/nosuid/nodev, 16 MiB, and
the existing 1,048,576-inode ceiling so host-sized defaults cannot silently
change the verified envelope.
The fixed neutral profile uses one CPU, 3 GiB memory without swap, and 2 GiB
aggregate tmpfs data. Tmpfs consumes that same memory allowance. Provision a
dedicated test daemon with headroom (the development VM has 4 GiB RAM); do not
resize or restart a shared daemon to run the harness.

The current-host containment result is retained in
[`amd64_boundary_rehearsal_1.json`](../../spike/t457/amd64_boundary_rehearsal_1.json).
Its eight probes passed on exact source
`f26ac239ec57a7119bffe600390857364f997a64`, including required task/output/memory
refusals and exact cleanup. It does not prove the compiler cohort or the
separate controller-hard-death gate.

The explicit native selectors are `TestNativeBoundary`,
`TestNativeControllerDeath`, and `TestNativePlan`. Supply
`-t451a-native-socket`, `-t451a-native-image`, and `-t451a-native-parent` after
`go test ... -args`. The controller-death test takes five minutes: it first
witnesses a detached descendant, kills only its controller, then requires the
independent watchdog to stop the exact container before recovery cleanup.
An unwitnessed child or missing terminal proof fails the test.

The plan selector additionally requires `-t451a-native-bundle`,
`-t451a-native-manifest`, and `-t451a-native-bundle-sha256`. Prepare the offline
tool tree separately; the canonical manifest enumerates every regular file's
relative path, byte count, SHA-256, and executable bit. The importer refuses
missing, extra, linked, unsafe, oversized, or mismatched entries before starting
a container. It copies the complete admitted tree for every run. Compiler
headers remain in a digest-bound ZIP until bounded Linux extraction, since
some legitimate Linux filenames collide on case-insensitive host filesystems.
Do not substitute an online dependency fetch for a failed offline admission.
The selected SDK and driver must both use Go 1.25.0. The closed launcher checks
the frozen driver digest and build metadata; a different compiler can change
Go release-tag selection even when the source version is unchanged.

Receipts contain closed status, identities, resource facts, and cleanup state.
They distinguish kernel memory peaks and limit events from sampled RSS/process
counts. Deliberate memory/task/output probes must record their named refusal
and successful exact cleanup; they do not emit a successful plan. Raw neutral
Bazel diagnostics are for local debugging and are not receipt authority.
An unavailable resource sample records its first closed failure stage; it
remains STOP and must not be replaced by a later healthy observation.
The plan test accepts `-t451a-native-receipt` to retain its full receipt in a new
file; it refuses to overwrite an existing file. A successful receipt includes
the complete neutral plan and closed launcher invocation. Ordinary test logs
omit that larger payload. To verify `output_sha256` and `output_bytes`, compact
the retained `neutral_evidence` JSON without changing its string escapes, then
append one newline; this reconstructs the worker's exact JSON output.
New receipts also retain base64 `response_wire`. Decode it to recover the
driver's exact response bytes and verify `response_sha256` and `response_bytes`;
JSON reformatting would lose that byte identity. The original retained receipts
predate this field and remain unchanged; their response-digest difference still
has no established cause.
Repeated configured labels must be represented in
the plan and refused by the pinned driver before its execution; ordinary Go
loading must exactly match the sealed package, document, and import sets.
This driver-equality check selects only `//lib:alias`: two packages and an
853-byte response in the original runs. Generated/proto/cgo/test cases are
planner/oracle checks; the split root is refused before driver execution.
The retained runs reproduce the canonical repository mapping exactly. SDK cgo
cache artifacts may vary across cold builds and remain bound by each run's
full seals; do not compare those seals as a byte-reproducible-build guarantee or
discard SDK hashes to make two receipts match.

Interrupted cleanup retains a private sibling `.t451a-container.json` owner
record and its copied inputs. Use the spike command's `recover` operation with
the exact socket, image, and `--inputs` directory from that owner. Recovery
checks daemon and container identity, stops/removes only that exact owner,
and confirms absence before clearing the journal. Preserve inputs when that
proof fails; do not use daemon-wide pruning or container-name guesses.

### Protobuf field-input qualification

The [T51.1 qualification](../../spike/t511/README.md) records a finite public
Go proto3 Open-API field population and separate authored controls. It binds
committed source/generated/SCIP bytes, scip-go0.2.7 and header-reported generator
versions, with exact numeric field/descriptor/source witnesses. Evaluator Git
commits are distinct from upstream source provenance. SCIP read/write roles are
reported as supplied by the indexer; assignment syntax does not establish a
semantic write classification. Declaration repository/path and SCIP module
package lineages remain distinct and require explicit exact witnesses to join.
This result does not activate fields: stable registration/source fencing and
product operating/signed promotion remain pending under T51.2/T51.3.

T51.2 subsequently implements the isolated stable reader and source/version
fences, with bounded normal/race and joined store integrations. Its declared
header recipe remains the public 1.36.11/5.27.1 control; authored 1.36.12/7.36.2
controls do not widen admission. T51.3 still owns operating and production
signature promotion. Existing historical qualification/measurement bytes are
preserved; no metadata or timing sample is relabelled as a production release.

### Caller unit-attribution cutover (T50.3a)

T50.3a advances resolver packs to1.2.0 and includes a bounded, exact committed
consumer-unit projection. Retained1.1.1 catalogs cannot satisfy current caller
worker/read admission; ordinary reconciliation builds the new generation.
During that transition, unavailable evidence stays explicit. Historical backup,
restore and lifecycle custody still recognize old artifacts. Missing unit
snapshots remain unavailable; invalid snapshots fail materialization atomically.
Only admitted repository-overlay source path/OID mappings annotate caller facts;
this supplies no focused-local, runtime ownership or deployment claim.

### Apache Thrift field-input qualification

The [T52.1 qualification](../../spike/t521/README.md) binds unchanged Apache
Thrift0.14.1 generated Go/tag inputs, real scip-go0.2.7 committed indexes and
two public handwritten sources, with separate authored controls. Its finite
33 public/11 authored positive sites and negative/unsupported controls agree
with exact numeric field and citation witnesses. References remain derived
with source_binding=none; external IDLs do not create an automatic declaration/
SCIP lineage bridge. Field0 is retained as an explicit result-slot control.
Raw SCIP read roles include source writes, so semantic read/write accuracy is
unmeasured. This supplies no runtime-use, deployment, managed generation,
scale or broad generator coverage claim. T52.3 registration/operating/signing
remain pending; the independent thriftrw recipe gets its own T52.2 result.

### Exact operation Impact view (T54.2)

When the server admits the independent operation Impact claim and its released
protobuf Caller Map dependency, select **Inspect operation impact** from an
exact protobuf operation in Contracts or Caller Map. The link includes the
protocol, repository, declaration lineage and canonical operation. A bare
operation name cannot select this view.

The view shows one bounded page of the same static Caller Map evidence and
its source scope. Filters, grouping and the opaque continuation cursor remain
in the URL. **Source authority and scope** discloses the exact publication and
scope below the rows. Source chips read only the existing authorized immutable
byte range; an expired or changed citation offers a row refresh. A changed
cursor offers **Restart from first page** while retaining the selected endpoint
and filters.

The report preserves syntax/heuristic resolution, extractor abstentions and
ambiguous or unavailable unit attribution. An unavailable unit may retain a
supplied ID-only candidate with `mapping_has_no_attribution`; that candidate
does not establish an owner, service or deployment. **Exact empty** means no
matching static evidence in the exact filtered scope. **Unavailable** has no
caller total and cannot establish zero callers. Neither state proves runtime
absence, completeness, migration completion or safe retirement.

Field references, proposed changes, implementations, WIRE verdicts, matching
syntactic calls and saved reports remain named unavailable in this shape,
even if another product is selected. The retained experimental v2 Impact
forms and saved bundles use their existing capability and routes separately.
This view creates no durable report or historical pin.

HTTP clients use `GET /api/operation_impact_report` with
`shape=operation_callers`, `protocol=protobuf`, `repository`, `lineage` and
`operation`, plus the existing Caller Map filters. `page_size` defaults to50
and admits at most100; continuation requires the exact returned cursor and
same query/page size. MCP clients use `build_operation_impact_report` with
the same inputs and `declaration_lineage` spelling, then
`read_operation_caller_citation` for a returned citation. Both return
`contract-impact-operation-v1`, containing the unmodified `caller_page`, a
generation/query-bound conclusion and six fixed unavailable sections. Mixed
field/change/bundle inputs refuse instead of broadening the report.

The report calls the shared exact Caller Map service once and adds fixed
metadata. It adds no worker, source scan, second Atlas query, durable store,
cache or child process. Existing authorization, source/current-generation,
permission, paging and citation fences still govern every request. The UI
validates the complete bounded page before displaying rows; a crossed or
malformed response displays an error and retains no partial facts. This
implementation alone establishes no composed quality, operating, scale or
production-signing result.

HTTP schema-envelope metadata is accepted without broadening the supported
report shape. Malformed metadata and unknown report fields still fail closed.

### Newly discovered repositories and evidence coverage (T51.3a)

A visible repository can be discovered before its first HEAD is indexed.
During that interval, proof and extraction-coverage responses retain it in
the visible repository census, omit an indexed commit, mark each requested
domain `unpublished` and keep SCIP availability `unknown`. They return no
facts, extractor witness or exact publication authority for that repository.
Raw `/api/evidence` similarly counts the visible repository without adding a
published repository row. These are unavailable publication states, not
evidence of zero callers or field/topic uses.

Once indexing completes, ordinary extraction/source selection can advance the
answer. A source, publication or permission change during a response still
conflicts and requires a fresh request. Malformed nonempty commit metadata and
storage failures remain errors; they are not converted into unpublished
coverage. Authentication, source/version checks, immutable saved proof bytes
and citation access remain governed by their existing boundaries.

### Independent Thrift field registration (T52.3)

When a verified signed Apache and/or thriftrw field recipe is selected, use
`GET /api/find_field_references` or MCP `find_field_references` with the exact
SCIP package lineage, message and explicitly present field number. Thrift
admits0 through32767; field0 does not activate protobuf. Protobuf's independent
recipe retains its1-through536870911 bounds and reserved19000-through19999
exclusion. A Thrift-only selection exposes the neutral field tool and route;
protobuf-only discovery remains unavailable. Independent Kafka selections may
coexist without exposing Impact, compatibility or other provisional products.

Raw evidence, direct proof calls, HTTP/MCP, citation atoms and retained bundle
reads share the exact selected-set version fences. Authorization, current
source/candidate/root checks and permission confirmation still precede serving
facts. Missing SCIP reports an explicit gap, a stale or wrong-version native
root remains unpublished/unavailable, and unsupported selected input fails
before emission. Zero rows never establish absence or safety. Source opens use
the cited exact commit and ordinary repository authorization.

Withdraw one generator by the existing signed-selection suspension, retirement,
expiry or revocation mechanism and restart. The surviving recipe remains
selected; its changed shared-domain version forces ordinary re-extraction.
Until that generation publishes, current evidence is unavailable. Former-set
bundles fail current recipe admission while their immutable bytes and retention
ownership remain intact. No automatic declaration/SCIP identity translation is
performed. Registration alone establishes no operating limits, managed-runtime
support or scale result. The v0.3.30 package includes separate signed
records for Apache Thrift and thriftrw field references.

### Comparison on small screens (T50.3c)

Comparison source cards and long unit IDs fit narrow screens. Citation chips
retain the complete path in their accessible name/title; focus a chip and
press Enter to open its exact cited bytes. Unit identity wrapping and source
presentation change no evidence, scope, current-generation or absence rules.

T50.3 now retains a finite direct comparison outcome and unsigned release drafts
under `spike/t503/requalification-after-mobile-fix/` and
`spike/t503/release/artifacts/`. These drafts grant no production activation;
use only an exact owner-approved signed release selection. Prior stops, sampled
resource limitations and supplied-unit caveats remain in the retained addendum.

T51.3 retains its finite field outcome and unsigned drafts under `spike/t513/`.
Native zero extras is limited to eleven queried positive identities; previous
full-stream negative quality remains separate. Generated facts imply no recall
or semantic-write guarantee. These drafts grant no production activation.

T52.3 retains independent Apache/RW finite operating results and unsigned drafts
in `spike/t523/release/`. Revoking Apache rebuilds the surviving RW domain;
old both-version proofs refuse while retained custody remains. Field0generated
facts are transport/source witnesses without a recall/absence guarantee.
These drafts grant no production activation or signature.

During startup or publication replacement, operation Impact may show the current
indexed source scope beside an absent or older caller generation. This remains
unavailable with no rows, totals or declaration; it is not zero callers. Exact
current evidence requires matching source commit and analysis-unit digest.

Current comparison and field artifact evidence is reconciled under
`spike/t484/current-product-evidence/`. Reuse is limited to the exact unchanged
mechanism and retained source scope. Backup restores generic caller/resolver
custody; native extraction roots are derived, cleared and unavailable until an
ordinary exact rebuild. A disposable draft signer/load check grants no
production trust. Before production signing, review final approved bytes and
derive their exact census with the binary being released; any byte change
invalidates the draft census. The existing production key remains unavailable.

Operation Impact retains its own direct finite source-quality/ordinary-runtime
result and unsigned release artifacts at `spike/t543/success/` and
`spike/t543/release/`. Other report sections remain unavailable. Source/row
authority does not promote syntax evidence into runtime impact or completeness.
Native responsive journey frames and four separate neutral canonical frames
have distinct scopes; no Noble or legacy-v2 equivalence is implied. Drafts
grant no production activation; final approved bytes must be re-censused and
signed/verified with the released binary when the existing key is available.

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
