# phebs user guide

phebs is self-hosted code search and static change-impact analysis in one Go
binary. This page routes each task to its owning guide so setup, product
workflows, and operations do not compete in one long document.

## Choose a task

| Task | Guide |
|---|---|
| Install prerequisites, build, and complete first-administrator setup | [Getting started](./guides/GETTING_STARTED.md) |
| Install [v0.3.30](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30) or upgrade signed packs | [Installation](../README.md#install-a-release-linux-amd64) and [release IDs and expiry](./guides/OPERATIONS.md#pack-release-status-expiry-suspension-and-rollback-t484) |
| Configure PostgreSQL 18 or move an existing SurrealDB installation | [Single-node setup](./guides/OPERATIONS.md#single-node-postgresql-server) and [offline transfer](./guides/OPERATIONS.md#offline-transfer-from-surrealdb) |
| Configure authentication, connectors, synchronization, and repository discovery | [Configuration and connections](./guides/CONFIGURATION.md) |
| Search, browse, use SCIP/history, call HTTP/MCP, or evaluate the experimental workflows | [Product workflows](./guides/WORKFLOWS.md) |
| Run the complete neutral service-centered change walkthrough | [Microservice change workflow](./guides/MICROSERVICE_WORKFLOW.md) |
| Back up, restore, secure, monitor, troubleshoot, or develop phebs | [Operations and development](./guides/OPERATIONS.md) |
| Review every available option | [Annotated configuration](./config.example.yaml) |

Behavior changes update the guide that owns the affected task in the same
change. Architecture and rationale belong in [PLAN.md](../PLAN.md); active work
and acceptance criteria belong in [BACKLOG.md](./BACKLOG.md).

## Product at a glance


phebs mirrors Git repositories to local disk, builds
[zoekt](https://github.com/sourcegraph/zoekt) trigram indexes and serves
code search through the web UI and OpenAPI HTTP API. One process manages
sync and indexing workers, an optional Buf compatibility child and the
in-process searcher.

By default, phebs supervises SurrealDB 3.2.0 for state and jobs. The
[PostgreSQL 18 profile](./guides/OPERATIONS.md#single-node-postgresql-server)
uses a dedicated database on the same Linux amd64 host. Both profiles
keep Git mirrors and indexes on local disk. See the
[architecture overview](../README.md#architecture) and [PLAN.md](../PLAN.md).

Managed SCIP navigation can be explicitly installed with a digest-bound local
`managed_scip` configuration on Linux. Its administrator generation workflow,
offline provisioning requirements and current bounds are in the
[configuration guide](./guides/CONFIGURATION.md#install-a-managed-scip-runtime-t4510).

Indexing is **HEAD-only by default**: the default branch of each repo (or, for
watched local repos, whatever branch is checked out). An explicit per-repo
allowlist can add up to seven branch/tag revisions, selected with `rev:`.
For a repository with an `analysis_units` entry, search shards contain only
the configured primary and supporting paths at each admitted revision; status
reports `focused`. Repositories without an entry retain whole-repository
search and extraction. A focused repository may explicitly designate one
supporting SCIP artifact as `unit-bound`; without that designation it never
falls back to repository-root `index.scip`. The candidate planner gates
experimental extraction on one current streamed HEAD manifest. Local evidence,
coverage, and source citations consume only the unit records and are keyed by
the exact indexed commit plus unit digest.
Repository-wide caller discovery remains a separately labeled overlay owned
by the T30.6 caller-overlay sequence. T30.6a emits one bounded,
non-authoritative extraction-operation report per repository job; T30.6b now
persists exact-generation per-domain outcomes so settled unavailable and
terminal generations do not blind-retry across restart; and T30.6c bounds the
complete post-lock job and cumulative mirror hold while scheduling
never-attempted domains ahead of oldest retryables. Candidate source-lane
classification is now consumed by focused local evidence: ordinary `go_test`
rows are excluded before blob open and exact `_test.go` SCIP documents are
removed after complete typed-artifact safety accounting. Empty-unit extraction
and focused search retain shipped behavior. The bounded resolver worker now
materializes ordered gRPC/Thrift catalogs from exact candidate and published
declaration generations using only committed Go module, layout-snapshot, and
generated-attribution inputs; ambiguous or unsupported authority stays
explicit. Its direct-caller projection additionally reads each mapped,
candidate-declared generated `base`-lane Go blob once during materialization;
leaf execution never reopens that generated source. Direct caller-leaf
execution now processes one exact `base`-lane domain/leaf pair at a time, opens
no source outside that leaf, and durably retains results or per-record
abstentions without making an incomplete generation visible. Authorized Caller
Map reads and comparison consume the atomically published complete generation;
the shared scope panel
labels it `repository-overlay` beside focused Search and local evidence.

An optional `service_catalogs` entry can now ingest one explicit normalized
committed or operator multi-service authority for a repository. Publication is
fenced to the exact indexed HEAD and a complete regular-file census; invalid
replacement input preserves the previous authority. Without a v2 selection,
an indexed `analysis-unit-v1` scope imports as one digest-identical service
with its primary/supporting/typed roles and explicit unowned complement. These
catalog generations now reconcile independent desired/active/status rows,
monotonic incarnations, and retained removed tombstones. Catalog and lifecycle
state are durable and backup-safe. Authorization-first bounded inventory and
exact detail are available through HTTP and MCP. The capability-gated
repository → Services directory renders that same source-free authority and
lifecycle state, including conflicts, removed identities, roles, unowned and
shared summaries, exact deep links, and explicit non-claims. When their
reviewed experimental authorities are present, exact service-scoped search,
static relationship lists and comparisons, citation reads, and matching MCP
reads are also available. They fail closed when authority is unavailable or
changes: no service request falls back to
All code and no static evidence is relabeled as runtime topology. The
administrator Settings view also exposes the bounded lifecycle controller's
enabled state, allocated disk-pressure class, fixed per-turn limits, and
source-free owner census; it does not list cursors, repositories, generations,
paths, content, or raw errors. Epic 39 owns measured validation and any release
decision for these experimental surfaces.

## Evidence boundary

Search, browsing, authentication, SCIP, and history are shipped product
surfaces. Contract Atlas, Caller Map, Impact, and Kafka evidence are signed
evidence packs: since `v0.3.0` the Linux amd64 release package turns its
sixteen records on by default (`release_selection.package_default: off` keeps
an install dark), while a source build without signed records stays dark or
fixture-bound as described in the [workflow guide](./guides/WORKFLOWS.md).
Each pack is bounded by its signed claim card and expiry. Static evidence does not establish
runtime use, complete coverage, compatibility, migration completion,
decommission safety, or extraction accuracy.

Investigations and Change Workbench have been retired. PHEBS supplies
read-only evidence through its MCP tools; Cortana owns change organization,
investigation workflow, and human decisions.

For the complete documentation inventory and authority map, see
[docs/README.md](./README.md).
