# Claim card: phebs.grpc.caller.go 1.2.0 (gRPC Caller Map)

Owner: Ben Meddeb. Distribution: default-on in the release package. Claim
1.2.0 (PHEBS-50, 2026-11-28) also resolves callers of protoc-gen-go-grpc
clients whose `.proto` is not committed or is stale, to the declaration
`proto-contract` 5.0.0 reads from the generated descriptor itself. This card
supersedes `caller-map-card-1.1.0.md`; the 1.0.0 and 1.1.0 artifacts keep
their bytes.

**Qualification.** Bounded integration tests and the `ci-static`, `ci-go` and
`ci-race` gates on the exact head, under Ben's 2026-11-08 acceptance rule. No
independent blind-label round, precision, recall, attribution accuracy,
completeness, capacity or scale claim is made.

**Scope.** Go callers of generated gRPC clients in the same repository as the
declaration they were generated from. A resolved row needs a call to one
generated client method, one wire operation and one declaration lineage,
related in one of three ways:

- *Authored snapshot (claim 1.0.0).* Exactly one direct `generated_path` →
  `declaration_path` mapping (or generator invocation) for the generated file
  in the repository-root `generated-from-snapshot.json`. An explicit mapping
  or invocation root always governs the file.
- *Embedded descriptor equal to a committed `.proto` (claim 1.1.0,
  PHEBS-49).* For a client file no snapshot governs: the client file is
  protoc-gen-go-grpc (or legacy `plugins=grpc`) output with exactly one
  `// source: S` line; its directory holds exactly one protoc-gen-go
  descriptor literal named S in the same package clause, declaring every
  operation the client file calls; and exactly one `proto-contract`-declared
  `.proto` at S or ending in `/S` parses, without linking, to an equivalent
  descriptor with one lineage.
- *Declared descriptor (claim 1.2.0, PHEBS-50, Ben's option B).* When the
  same checks find no committed `.proto` at S, or only copies that differ
  (`proto_declaration_not_declared` or `proto_descriptor_mismatch`), and
  `proto-contract` declared that descriptor file, the declaration is the
  `*.pb.go` itself, under its own lineage.

Several equivalent committed copies, a missing or duplicated descriptor, or a
descriptor that does not declare a called operation stay explicit
abstentions. phebs never infers the relation from names, paths or
directories. When a committed `.proto` is stale, Contract Atlas shows both
its declaration and the generated one; the callers bind to the generated one,
which is what the client was built from.

The surfaces are unchanged: the authenticated exact Caller Map, progress and
citation routes, the MCP tools `list_operation_callers` and
`read_operation_caller_citation`, the Caller Map view from a protobuf
operation in Contract Atlas, and the capability `contract-caller-map`.

**Recipe.** `proto-contract@5.0.0` with `grpc-caller@1.6.0-released.1`. The
caller algorithm is `grpc-caller` 1.6.0 unchanged. It resolves through the
shared resolver catalog at resolver pack version 1.8.0, whose materialization
policy names the descriptor rule
`protoc-gen-go-embedded-descriptor-equal-declared-v2`.

**Non-claims.**

- No YARPC, Connect or other non-gRPC protobuf clients.
- gRPC calls through struct fields declared in another file are not
  followed.
- No name-matching consumer evidence (T58 NO-GO).
- No deduplication of a committed and a generated-only declaration of the
  same service.
- Caller comparison and operation Impact are their own claims
  (`phebs.grpc.caller.comparison`, `phebs.contract.impact.operation`).
- No runtime execution, deployment, complete inventory or safe-retirement
  claim. Empty results never prove caller absence.

**Limits.** At most 4,096 `*.pb.go` candidates per catalog, each within the
existing 4 MiB generated-source bound and the existing input blob budget; a
decoded descriptor is at most 4 MiB; declared `.proto` files pass the
existing protobuf preflight. Over the candidate bound one unsupported row is
written and nothing is bound. All other bounds are unchanged, and no latency,
memory, service-count or repository-size envelope is claimed.

**Evidence.** `caller-map-validation-1.2.0.json` records the commands and
results. The signed release binds the running binary, the recipe registry
and these artifacts.

**Expiry and withdrawal.** The record expires 2027-01-15T23:59:59Z. Revalidate
on caller, declaration or resolver algorithm or schema changes,
admission/source/authorization changes, or a supported-bound change. Revoke
the release ID and restart to withdraw it; no experimental switch is needed
or used.
