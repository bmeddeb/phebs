# Claim card: phebs.grpc.caller.comparison 1.4.0 (protobuf caller comparison)

**PHEBS-109 renewal, 2026-12-21.** Validation expires 2027-03-20T23:59:59Z.
Comparison of declaration-bound gRPC callers and exact citations.
See `caller-comparison-validation-1.4.0-r20261221.json` for current integration evidence.
Earlier measurements, binary identifiers and reviewer statements below describe
the prior qualification. The claim and withdrawal triggers are unchanged.

Owner: Ben Meddeb. Distribution: default-on in the release package. Claim
1.2.0 (PHEBS-50, 2026-11-28) inherits the gRPC Caller Map's declared-descriptor
attribution. Claim 1.3.0
(PHEBS-56, 2026-11-29) inherits the Caller Map's resolution of a call through an
interface declared in the caller's own file when every one of its method signatures equals that of exactly
one generated client type in the repository. Claim 1.4.0
(PHEBS-51, 2026-12-01) inherits the Caller Map's 10 MiB generated-source bound
(4 MiB before). This card
supersedes `caller-comparison-card-1.3.0.md`; earlier artifacts keep
their bytes.

**Qualification.** Bounded integration tests and the `ci-static`, `ci-go` and
`ci-race` gates on the exact head, under Ben's 2026-11-08 acceptance rule. No
independent blind-label round, precision, recall, attribution accuracy,
completeness, capacity or scale claim is made.

**Scope.** Exact static caller comparison between two protobuf/gRPC
endpoints, each an exact Contract Atlas identity. Each side's evidence is
exactly the gRPC Caller Map's (`phebs.grpc.caller.go` claim 1.4.0): resolved Go
callers related through an authored snapshot or, since claim 1.1.0, through
an embedded descriptor equal to exactly one committed `.proto`, or, since claim
1.2.0, to the generated descriptor itself when no committed `.proto` at its
source path is equivalent, and explicit abstentions. Callers are classified neutrally as `old_only_evidence`,
`both_evidence`, `new_only_evidence` or `unresolved`, at occurrence or unit
level, with per-side generations, declarations and readable citations. The
surfaces are unchanged: the authenticated `/api/compare_operation_callers`
route, the MCP tool `compare_operation_callers` and the caller comparison
view. Unsupported pairs and unavailable, stale, failed, partial, ambiguous or
overflow inputs keep their refusal or gap states.

**Recipe.** The released gRPC Caller Map recipe (`proto-contract@5.0.0`,
`grpc-caller@1.6.0-released.1`, resolver pack 1.8.0 with
`protoc-gen-go-embedded-descriptor-equal-declared-v2`), served by
`compare_operation_callers@caller-comparison-v2`.

**Non-claims.** Everything the gRPC Caller Map 1.4.0 card excludes. No
runtime use, migration completion, complete inventory or safe-retirement
claim. Empty results never prove caller absence.

**Limits.** The existing serving bounds apply unchanged; the Caller Map's generated-source
bound is 10 MiB (claim 1.4.0).

**Evidence.** `caller-comparison-validation-1.4.0-r20261221.json` records the commands
and results. The signed release binds the running binary, the recipe
registry and these artifacts.

**Expiry and withdrawal.** The record expires 2027-03-20T23:59:59Z. Removing
the consumed Caller Map withdraws this claim on restart. Revoke the release
ID and restart to withdraw it.
