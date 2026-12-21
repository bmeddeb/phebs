# Getting started

[← User guide](../MANUAL.md)

Install the required tools, build one local binary, and establish the first
administrator. Configuration beyond the minimal checked-in example belongs in
the [configuration guide](./CONFIGURATION.md).

## Install the signed package

For Linux amd64, follow the [v0.3.30 installation instructions](../../README.md#install-a-release-linux-amd64).
The package includes the executable, helpers and all 16 signed evidence
packs. Use SurrealDB 3.2.0 by default or follow the
[PostgreSQL 18 setup guide](./OPERATIONS.md#single-node-postgresql-server).
The PostgreSQL profile runs without a SurrealDB executable.

## Prerequisites

The following quickstart builds from source with the default backend.

phebs builds and runs on 64-bit platforms only: Linux amd64 and arm64, and
macOS arm64 and amd64. 32-bit targets such as `linux/386` and `linux/arm` are
not supported, and are not built, tested or released; other operating systems
are out of scope on the same basis. The published release bundle is
`linux-amd64`. `make release` refuses any target outside that supported set
before doing any build work, and then requires the target to be executable on
the host so it can be smoke-tested there.

| Requirement                        | Why                                                                  | Install                                                                                |
| ---------------------------------- | -------------------------------------------------------------------- | -------------------------------------------------------------------------------------- |
| `git`                              | clone/fetch mirrors, serve file content                              | usually present                                                                        |
| `surreal` (stable SurrealDB 3.x)   | the state/queue database child                                       | `brew install surrealdb/tap/surreal` or `curl -sSf https://install.surrealdb.com \| sh` |
| Go ≥ 1.26                          | build from source                                                    | go.dev/dl                                                                              |
| Node ≥ 24                          | build the web UI                                                     | nodejs.org                                                                             |
| `universal-ctags` *(optional)*     | symbol search (`sym:`) at index time                                 | `brew install universal-ctags`                                                         |
| language SCIP indexer *(optional)* | precise definitions/references/hover; commit its `index.scip` output | [scip-code.org](https://scip-code.org/)                                                |
| `bubblewrap` *(Linux, optional)*    | network/filesystem namespace for the Buf compatibility child | distribution package `bubblewrap`; macOS uses built-in `sandbox-exec`                 |

Release verification uses the exact tool versions recorded in
`.go-version`, `.node-version`, `.golangci-lint-version`, and
`.surrealdb-version`. Ordinary development supports the broader prerequisite
ranges above, including package-manager builds that append SemVer build
metadata such as `3.2.3+20260721.40522d1`; the runtime still records the exact
reported SurrealDB version string and executable SHA-256 for backup/restore
identity. The `make ci-*` targets fail early when the release toolchain does
not match.

Experimental evidence features are opt-in under `experimental:`. Contract
Atlas requires `provisional_proto_extraction` or
`provisional_thrift_extraction` for its corresponding declaration lane.



## Build and run

```bash
git clone <your-clone-of-phebs> && cd phebs
make build          # builds the UI, whole/focused zoekt and Buf children, and ./phebs
./phebs version     # 0.2.1-dev for an ordinary source build
chmod 600 phebs.yaml
./phebs serve -config phebs.yaml
```

`make build VERSION=vX.Y.Z` creates a release-identified binary. The same
exact value is printed by `phebs version`, returned by `/api/version`, written
to backup manifests, and included in startup logs. Release builds refuse a
non-SemVer `VERSION`.

UI builds also include the user guide. After signing in, open
`/documentation/docs/README.md` and follow its index/manual/task-guide links.
`/documentation/` redirects to that index. Markdown, SVGs and the example YAML
come from the binary's build snapshot; rebuild/restart updates them. Known
references to excluded repository bytes get an explicit repository-only page
and public repository link. Non-UI builds contain no embedded documentation.

For an image used by signed pack-release selection, use a clean checkout:

```bash
make release-binary VERSION=v0.2.1
```

This builds the UI and produces `./phebs` with the actual Git commit and
`vcs.modified=false`. It refuses tracked edits or untracked source files;
preserve those edits and build from a separate clean worktree. It never stashes
changes or hides `history.txt`. Ordinary `make build` remains available for
development with local edits.

The pinned Go 1.26.5 toolchain does not recognize worktrees' `.git` files, so a
direct `go build` there may omit VCS metadata even with `-buildvcs=true`.
The release builder uses a disposable standalone local clone for that case,
checks out the exact selected commit, and copies the already-built ignored UI
output. It borrows Git objects locally without network access, then removes the
temporary checkout. Before replacing the requested binary, it reads Go's actual
build metadata and checks the commit, clean state and unchanged source checkout.
It never injects a revision through linker flags. `make release` uses the same
builder; release signing and its existing key remain separate.

For a clean source rebuild, run `make clean` from the repository root before
`make build`. The clean target removes only standard repository-local
binaries, the UI bundle,
coverage output, and the reserved default release stage/bundle/temp
namespaces. It does not touch repository data, configuration, backups,
`ui/node_modules`, Go/npm caches, `dist/release` packaged archives, custom
`RELEASE_ROOT` locations outside those reserved `dist` namespaces, or
runtime-derived publications.

To assemble and exercise the distributable directory with the exact pinned
release toolchain:

```bash
make release verify-release smoke-release VERSION=v0.2.1
```

The result is `dist/phebs-v0.2.1-<goos>-<goarch>/` containing `phebs`,
same-module `bin/zoekt-git-index`, `bin/phebs-focused-index`, and `bin/buf`
children, `LICENSE`, `README.md`, the ready-to-run
`phebs-otel-demo.yaml`, and `release-manifest.json`. The canonical manifest
binds the version, source
commit, target, Go toolchain, stable installed modes, sizes, and SHA-256
digest of every payload. `verify-release` rejects missing, additional,
symlinked, mode-changed, or byte-modified payloads. The manifest is an
integrity inventory, not a signature or independent proof of who built it.

`smoke-release` requires `git` and the exact `.surrealdb-version` binary on
`PATH`. It verifies the bundle before starting anything, creates an empty
temporary data directory and local Git fixture, then proves bootstrap login,
sync → index → search, and immutable source/folder browsing. It also removes
all development fixture variables and requires the authenticated capability
list and `/api/contract_atlas` route to retain the default-dark posture. The
temporary repository and data directory are deleted after shutdown.
