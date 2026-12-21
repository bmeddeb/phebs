# Claim card: phebs.thrift.caller.comparison 1.6.0 (Thrift caller comparison)

**PHEBS-109 renewal, 2026-12-21.** Validation expires 2027-03-20T23:59:59Z.
Comparison of declaration-bound Thrift callers and exact citations.
See `thrift-caller-comparison-validation-1.6.0-r20261221.json` for current integration evidence.
Earlier measurements, binary identifiers and reviewer statements below describe
the prior qualification. The claim and withdrawal triggers are unchanged.

Owner: Ben Meddeb. Distribution: default-on in the release package
(PHEBS-44, 2026-11-25; claim 1.1.0 inherits thriftrw/YARPC callers, PHEBS-46,
2026-11-26). Claim 1.2.0
(PHEBS-47, 2026-11-27) reads declarations from thriftrw's embedded IDL too. Claim 1.3.0
(PHEBS-48, 2026-11-27) also follows client-typed struct fields declared in another
file of the same Go package. Claim 1.4.0
(PHEBS-56, 2026-11-29) makes a call through a locally declared client interface an
explicit abstention instead of silence when its file imports the client's thriftrw
module package. Claim 1.5.0
(PHEBS-56, 2026-11-29) inherits the Caller Map's resolution of a call through an
interface declared in the caller's own file when every one of its method signatures equals that of exactly
one generated client type in the repository. Claim 1.6.0
(PHEBS-51, 2026-12-01) inherits the Caller Map's resolution of methods inherited
through `extends` and its 10 MiB generated-source bound (4 MiB before). This card
supersedes `thrift-caller-comparison-card-1.5.0.md`; earlier artifacts keep
their bytes.

**Qualification.** Bounded integration tests and the `ci-static`, `ci-go` and
`ci-race` gates on the exact head, under Ben's 2026-11-08 acceptance rule. No
independent blind-label round, precision, recall, attribution accuracy,
completeness, capacity or scale claim is made.

**Scope.** Caller comparison between two Thrift endpoints: an old and a
replacement operation, each an exact Contract Atlas identity (repository,
declaration lineage, operation) with `protocol=thrift`. Each side's evidence is
exactly the Thrift Caller Map's (`phebs.thrift.caller.go` claim 1.6.0):
resolved Go callers of Apache-Thrift-generated and thriftrw/YARPC clients, and
explicit abstentions. The comparison
classifies callers neutrally as `old_only_evidence`, `both_evidence`,
`new_only_evidence` or `unresolved`, at occurrence or unit level, with per-side
generations, declarations and readable citations.

The surfaces are the existing protobuf caller comparison's, for Thrift pairs:

- the authenticated `/api/compare_operation_callers` route;
- the MCP tool `compare_operation_callers`;
- the Caller comparison view;
- the capability `contract-caller-comparison`.

**Implementation.** The exact caller comparison service
(`caller-comparison-v2`) unchanged, bound as
`compare_operation_callers@caller-comparison-v2+thrift-pairs`. The claim
carries no extractor. It is admitted only beside the current released Thrift
Caller Map recipe (`thrift-contract@1.2.0` plus
`thrift-caller@1.6.0-released.1`) as the running extractors; an experimental
Thrift caller generation never backs it.

**Pairs.** Under any released comparison claim a pair is compared only when
both endpoints share a protocol whose own claim is released: Thrift pairs under
this claim, protobuf pairs under `phebs.grpc.caller.comparison`. Mixed protobuf
and Thrift pairs answer 503 under every released claim. This supersedes, for
Thrift pairs only, the "caller comparison stays protobuf-only" line of
`thrift-caller-map-card-1.0.0.md`; that card's claim is otherwise unchanged.

**Non-claims.**

- No mixed protobuf/Thrift (migration) comparison.
- Kitex, fbthrift and other generators, and thriftrw/YARPC clients whose committed
  `.thrift` has a different SHA-1, are not resolved, so their callers
  are absent or unresolved on both sides.
- No name-matching consumer evidence (`thrift-consumer`, T58 NO-GO).
- Operation Impact stays protobuf-only.
- No migration-completeness, runtime-use, deployment or safe-retirement claim.
  `old_only_evidence` does not prove a caller still needs the old operation,
  and an empty side never proves caller absence.

**Limits.** The existing comparison, Caller Map, request and citation bounds
apply unchanged. The Caller Map's generated-source bound is 10 MiB (claim
1.6.0). No latency, memory, service-count
or repository-size envelope is claimed.

**Evidence.** `thrift-caller-comparison-validation-1.6.0-r20261221.json` records the
commands and results. The signed release binds the running binary, the claim
registry and these artifacts.

**Expiry and withdrawal.** The record expires 2027-03-20T23:59:59Z, the expiry
of the Thrift Caller Map it reads. Revalidate on comparison, caller,
declaration or resolver algorithm or schema changes, admission, source or
authorization changes, or a supported-bound change. Revoke the release ID and
restart to withdraw it; revoking the Thrift Caller Map also withdraws it. No
experimental switch is needed or used.
