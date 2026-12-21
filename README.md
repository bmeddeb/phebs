<div align="center">

<img src="./docs/phebs-banner.svg" alt="phebs — Self-hosted code search and static change-impact analysis." width="960">

<img src="./docs/phebs-demo.gif" alt="Demo: sign in, search indexed code, open a match in the file view, and review repositories." width="960">

*pronounced **"febz"***

**Self-hosted code search and static change-impact analysis for microservice repositories.**

**[phebs.com](https://phebs.com)** · [How it compares](./docs/COMPARISON.md)

[![ci](https://github.com/bmeddeb/phebs/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/bmeddeb/phebs/actions/workflows/ci.yml)

</div>

---

> Phoebe was the first moon discovered by comparing photographs: one meaningful
> signal in a large static corpus. That is the job.

## Why phebs?

Migration work starts with deceptively simple questions:

- What contract is changing?
- Where is it declared and implemented?
- Which source locations call it?
- What else could be affected?
- What could the analysis not resolve?

phebs puts code search, repository browsing, SCIP navigation, Git history, and
static contract evidence in one self-hosted application. Evidence links to an
immutable repository, commit, file, and source span. Ambiguous relationships
remain candidates or abstentions instead of being promoted into callers.

Static evidence complements runtime telemetry: it can reveal dormant, rare, or
unexercised code paths that a trace did not observe. It does not prove that code
executed in production.

## What is available?

| Surface | What it answers | Posture |
|---|---|---|
| Search and repositories | Find, browse, sync, and index source across GitHub, GitLab, Gitea, generic Git, and local repositories | Shipped |
| Storage | Keep the default SurrealDB backend or use a dedicated PostgreSQL 18 database on the same host | [Shipped in v0.3.29](https://github.com/bmeddeb/phebs/releases/tag/v0.3.29) |
| Code intelligence | SCIP definitions/references/hover plus Git blame, history, commits, and bounded diffs | Shipped |
| Auth, API, and MCP | Browser sessions, revocable keys, optional OIDC, permissions, audit, OpenAPI, and stateless MCP | Shipped |
| Contract Atlas | Browse protobuf/gRPC and Thrift services, operations, message shapes, and implementations | Signed evidence pack, on in the release package |
| Caller Map | Find declaration-bound static gRPC and Thrift callers, name matches, unresolved sites, and old-versus-replacement differences | Signed evidence pack, on in the release package |
| Contract impact | Inspect operation consumers, protobuf/Thrift field references, compatibility previews, proof bundles, and coverage | Signed evidence pack, on in the release package |
| Kafka topics | Find literal and same-module-constant producers and consumers with a first-class unresolved-site census | Signed evidence pack, on in the release package |

The [v0.3.30 Linux amd64 package](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30)
renews all 16 signed evidence packs. They run by default and expire on
**March 20, 2027 at 23:59:59 UTC**. If you run v0.3.29, [upgrade before
January 10](./docs/guides/OPERATIONS.md#pack-release-status-expiry-suspension-and-rollback-t484)
to keep WIRE Buf and Protobuf Change Impact available.

Each record binds a claim to the released executable. Use
`release_selection.package_default: off` to disable the package defaults
or revoke individual release IDs. Source builds contain no signed records.

The packs understand committed protobuf/gRPC and Thrift IDL, IDL embedded in
generated Go (protoc-gen-go, thriftrw), generated gRPC, Apache Thrift and
thriftrw/YARPC clients, SCIP field references, and Kafka topics. Each claim is
limited to the source shapes its signed card names, and none claims
completeness or accuracy.

A repository is indexed whole or configured with one exact analysis unit. An
optional `service_catalogs` entry can instead declare many services per
repository as logical views over shared repository generations (`runtime:
v3`, opt-in). A combined test on 2,031,604 files and 10,000 services converges
on the release, and a one-file commit rewrites only the changed service; this
is a measured test, not a supported scale or SLO. See the
[roadmap](./docs/ROADMAP.md#next-two-million-owner-and-10000-service-convergence).

## Reading static evidence

phebs keeps evidence classes separate:

- **Resolved caller** — a supported source shape was tied to one exact contract
  identity under the pack's documented rules.
- **Name match** — source text matches an operation name but is not proven to
  call that contract.
- **Unresolved candidate** — a supported call shape was found, but ambiguity or
  missing identity prevented a safe binding.
- **Coverage certificate** — the exact analysis scope, repositories,
  revisions, extraction runs, durable outcomes and bounded receipts,
  failures, exclusions, caller progress, and unresolved counts that bound an
  answer.

An empty result is meaningful only in the context of that coverage. Current
answers identify focused-local evidence separately from repository-overlay
callers. Immutable proof bundles retain their original certificate bytes;
live answers use the current versioned certificate shape.

## Install a release (Linux amd64)

Download [`phebs-v0.3.30-linux-amd64.tar.gz`](https://github.com/bmeddeb/phebs/releases/download/v0.3.30/phebs-v0.3.30-linux-amd64.tar.gz)
and [`SHA256SUMS`](https://github.com/bmeddeb/phebs/releases/download/v0.3.30/SHA256SUMS)
into the same directory. Run `sha256sum -c SHA256SUMS`, then extract the
archive into a new directory. Keep `runtime/` and `packs/` together. Follow
`INSTALL.md` for prerequisites, the release ID mapping, upgrade and rollback.
See [GitHub Releases](https://github.com/bmeddeb/phebs/releases/latest) for
the latest package.

### Choose a storage backend

**SurrealDB 3.2.0 is the default.** Leave `storage` out of the server
configuration to keep using it.

**PostgreSQL 18 is supported from [v0.3.29](https://github.com/bmeddeb/phebs/releases/tag/v0.3.29).**
Run one Linux amd64 phebs process with a dedicated database on the same
host and a persistent local data directory. This setup needs no SurrealDB
executable. Remote databases and multiple writers are outside the supported
configuration.

- For a **new installation**, follow the [PostgreSQL setup guide](./docs/guides/OPERATIONS.md#single-node-postgresql-server)
  to configure separate migration and runtime roles, set
  `storage.backend: postgresql`, and run `migrate-postgres` before startup.
- For an **existing SurrealDB installation**, back up first and follow the
  [offline transfer procedure](./docs/guides/OPERATIONS.md#offline-transfer-from-surrealdb).
  Changing the backend setting alone does not move your data.

## Five-minute local start from source

This quickstart uses Git, Go 1.26+, Node 24+, and SurrealDB 3.2.0. Exact tool versions
are pinned in the repository. A source build serves search, browsing, SCIP,
history, auth, API, and MCP; the evidence packs stay dark without a signed
release package.

```bash
git clone https://github.com/bmeddeb/phebs.git
cd phebs

make build
chmod 600 phebs.yaml
./phebs serve -config phebs.yaml
```

Open <http://127.0.0.1:3070>. On first start, use the one-time setup token from
the server log to create the administrator.

The checked-in `phebs.yaml` indexes a public repository. To connect your own
checkout, use one exact absolute or quoted home-relative path:

```yaml
connections:
  - name: my-service
    type: git
    url: "~/src/my-service"
    watch: true
```

Home-relative paths are portable across engineers; wildcard repository
discovery is deliberately not supported. See the
[annotated configuration](./docs/config.example.yaml) and
[user manual](./docs/MANUAL.md) for connectors, authentication, deployment,
backup, and troubleshooting.

## Try the microservices workflows

The OpenTelemetry demo is the quickest public-corpus evaluation:

```bash
./phebs serve -config phebs-otel-demo.yaml
```

Open <http://127.0.0.1:3071>. The
[workflow guide](./docs/guides/WORKFLOWS.md#opentelemetry-microservices-evaluation) also covers the
Jaeger/Thrift and Kafka demo configurations.

For the retained neutral focused-service cohort—focused Search and local
evidence beside repository-overlay callers:

```bash
make dev
```

This cohort demonstrates product behavior through ordinary pipelines. It is
not public-corpus accuracy evidence.

## Architecture

phebs is one Go application with an embedded React UI. It serves zoekt
in-process and supervises local helpers for index construction and optional
Buf compatibility. It supervises SurrealDB when using the default backend.
With PostgreSQL, you manage the database separately. Both backends keep
repository files and search indexes on local storage.

![phebs architecture: clients, the single Go binary, supervised child processes, repositories, and derived indexes](./docs/phebs-architecture.svg)

Repositories are read at immutable commits. Generated Go may live under
`gen/`, handwritten code under `src/`, and IDL under a separate `idl/` tree.
Optional committed snapshots can add build-unit, deployable, owner, layout,
and generated-from attribution. Git submodules remain explicit repository
boundaries rather than silently traversed content.

Architecture decisions live in the dated [PLAN.md](./PLAN.md) ledger.

## Evidence and safety posture

Each signed pack ships with a retained validation artifact for its claim
version, and each release passes `ci-static`, `ci-go` and `ci-race` on its
exact commit plus a native run on Linux amd64. That is release evidence, not
an accuracy result: the retained external Go/gRPC validation gate is
`NOT_ESTABLISHED`. No Contract Atlas, Caller Map, Impact, Topics, proof-bundle,
or coverage result establishes:

- runtime use or complete caller coverage;
- compatibility or migration completion;
- decommission safety;
- extraction accuracy.

Unsupported, ambiguous, configuration-driven, failed, stale, and excluded
states remain visible. Permission filtering happens before evidence resolution,
and hidden repositories are not serialized into proof material.

## Documentation

- [User manual](./docs/MANUAL.md) — install, workflows, operations, and
  troubleshooting.
- [Documentation map](./docs/README.md) — every contract, pilot artifact,
  fixture, and retained record.
- [Product vision](./docs/VISION.md) — long-term direction and boundaries.
- [Roadmap](./docs/ROADMAP.md) — current posture and next decisions.
- [Backlog](./docs/BACKLOG.md) — active work and ticket acceptance criteria.
- [Architecture decisions](./PLAN.md) — append-only ADR ledger.

## Technology and license

phebs is an independent Go application. Its technical foundation is Git for
repository access, [zoekt](https://github.com/sourcegraph/zoekt) for search,
[SurrealDB](https://surrealdb.com) or [PostgreSQL](https://www.postgresql.org/)
for state and jobs, and
[huma](https://github.com/danielgtaylor/huma) for the OpenAPI HTTP API.
The embedded UI uses TypeScript, React, Vite,
[Base Web](https://baseweb.design), and [CodeMirror](https://codemirror.net).

Licensed under [Apache-2.0](./LICENSE).
