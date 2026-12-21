# Claim card: phebs.protobuf.contract 1.1.0 (protobuf declarations)

**PHEBS-109 renewal, 2026-12-21.** Validation expires 2027-03-20T23:59:59Z.
Protobuf declarations, descriptor parsing and Contract Atlas.
See `protobuf-atlas-validation-1.1.0-r20261221.json` for current integration evidence.
Earlier measurements, binary identifiers and reviewer statements below describe
the prior qualification. The claim and withdrawal triggers are unchanged.

Owner: Ben Meddeb. Claim 1.1.0 (PHEBS-50, 2026-11-28) adds declarations read
from the descriptor protoc-gen-go embeds in generated Go. This card
supersedes `protobuf-atlas-card-1.0.0.md`; the retained qualification
artifacts (`qualified-protobuf-atlas-*-1.0.0`) keep their bytes and still
describe the 1.0.0 measurements of committed `.proto` declarations.

**Qualification.** Bounded integration tests and the `ci-static`, `ci-go` and
`ci-race` gates on the exact head, under Ben's 2026-11-08 acceptance rule. No
independent blind-label round, declaration accuracy, recall, completeness,
operating envelope or scale result is claimed.

**Scope.** Source-declared protobuf services, operations, messages, fields
and supported declaration-local extensions from two sources:

- *Committed `.proto` files* (claim 1.0.0, unchanged). Each blob is parsed
  independently, without import linking.
- *Embedded descriptors (claim 1.1.0, PHEBS-50, Ben's option B).* Each
  `*.pb.go` (not `*_grpc.pb.go`) is read for top-level protoc-gen-go
  descriptor literals (`file_*_rawDesc`, or the legacy gzipped
  `fileDescriptor_*`), decoded within 4 MiB into `FileDescriptorProto`s. A
  descriptor named S is declared unless a committed `.proto` at S, or ending
  in `/S`, parses without linking to an equivalent descriptor (package,
  syntax or edition, imports, `go_package`, messages, fields, oneofs, enums
  and services, under the PHEBS-49 comparison). So it is declared when the
  `.proto` is not committed, and also when every committed copy differs
  (stale generated code). A committed copy that does not parse governs.
  The facts use the same predicates, objects and detail schemas as a
  committed file; the subject is the `*.pb.go`, the lineage is the
  file-scoped provisional lineage of the `*.pb.go` path, the rules are
  `proto-descriptor-*-v1`, and every citation is the descriptor literal's
  bytes. A type reference to a name the same descriptor declares is
  `same_file`; any other stays unresolved, as an imported reference in a
  committed file does. A literal that does not decode, or an extension group,
  is one explicit file gap.

A repository can therefore have a committed and a generated-only declaration
of the same service: when the committed `.proto` is stale, both are shown,
each under its own path and lineage, and they are not merged or ranked.

**Recipe.** `proto-contract@5.0.0` alone (candidate view
`proto-contract-paths-v2`: `.proto` and `*.pb.go` except `*_grpc.pb.go`),
admitted by a verified signed `phebs.protobuf.contract` selection. The
surfaces are unchanged: the `/contracts` page, `GET /api/contract_atlas`,
`GET /api/contract_atlas/operation`, the MCP tools
`search_contract_operations` and `get_contract_operation`, and the
`contract-atlas` capability.

**Non-claims.**

- No canonical descriptor or module identity and no cross-file import
  linking.
- No deduplication of a committed and a generated-only declaration of the
  same service.
- Whether a committed copy governs is decided inside one extraction
  partition. A repository whose `proto-contract` candidate view exceeds one
  execution partition (2,048 files) may declare a generated file whose
  equivalent `.proto` sits in another partition.
- No descriptors from generators other than protoc-gen-go, or from a
  literal that is not one top-level string or byte-slice expression.
- No gRPC or Thrift callers, implementations, caller comparison, Contract
  Impact, field references, Kafka or WIRE verdict. No runtime use, complete
  inventory or safe-retirement claim. Empty results never prove interface
  absence.

**Limits.** Decoded descriptors at most 4 MiB; every other source, parser,
candidate, publication, paging, detail and citation bound is unchanged. No
latency, memory, repository-size or service-count limit is measured or
widened.

**Evidence.** `protobuf-atlas-validation-1.1.0-r20261221.json` records the commands and
results. The signed release binds the running binary, the recipe registry
and these artifacts.

**Expiry and withdrawal.** The record expires 2027-03-20T23:59:59Z.
Revalidate on any `protodecl` or descriptor-reader change, any Atlas schema or
relationship-scoping change, or a supported-bound change. Revoke the release
ID and restart to withdraw it.
