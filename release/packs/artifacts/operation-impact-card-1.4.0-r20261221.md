# Claim card: phebs.contract.impact.operation 1.4.0 (protobuf operation Impact)

**PHEBS-109 renewal, 2026-12-21.** Validation expires 2027-03-20T23:59:59Z.
Operation reports over the released gRPC caller evidence.
See `operation-impact-validation-1.4.0-r20261221.json` for current integration evidence.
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
supersedes `operation-impact-card-1.3.0.md`; earlier artifacts keep
their bytes.

**Qualification.** Bounded integration tests and the `ci-static`, `ci-go` and
`ci-race` gates on the exact head, under Ben's 2026-11-08 acceptance rule. No
independent blind-label round, precision, recall, attribution accuracy,
completeness, capacity or scale claim is made.

**Scope.** For one authenticated exact protobuf endpoint and explicit source
filters, `operation_callers` returns a bounded page of the gRPC Caller Map's
declaration-bound evidence (`phebs.grpc.caller.go` claim 1.4.0), with exact
source, generation and scope, unchanged row resolution and supplied-unit
uncertainty. `evidence_present`, exact filtered `exact_empty` and
`unavailable` stay distinct. The surfaces are unchanged:
`GET /api/operation_impact_report`, the MCP tool
`build_operation_impact_report` and the operation report view. Field,
proposed-change, implementation, WIRE, matching syntactic-call and saved-report
sections remain unavailable.

**Recipe.** The released gRPC Caller Map recipe (`proto-contract@5.0.0`,
`grpc-caller@1.6.0-released.1`, resolver pack 1.8.0 with
`protoc-gen-go-embedded-descriptor-equal-declared-v2`), served by
`build_operation_impact_report`.

**Non-claims.** Everything the gRPC Caller Map 1.4.0 card excludes. No result
establishes runtime impact, global caller absence, migration completion or
safe retirement.

**Limits.** The existing serving bounds apply unchanged; the Caller Map's generated-source
bound is 10 MiB (claim 1.4.0).

**Evidence.** `operation-impact-validation-1.4.0-r20261221.json` records the commands
and results. The signed release binds the running binary, the recipe
registry and these artifacts.

**Expiry and withdrawal.** The record expires 2027-03-20T23:59:59Z. Removing
the consumed Caller Map withdraws this claim on restart. Revoke the release
ID and restart to withdraw it.
