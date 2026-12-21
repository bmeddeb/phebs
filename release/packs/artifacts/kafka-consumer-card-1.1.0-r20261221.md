# Claim card: phebs.kafka.consumer 1.1.0 (site coverage)

**PHEBS-109 renewal, 2026-12-21.** Validation expires 2027-03-20T23:59:59Z.
Kafka consumer extraction, partitioned bindings and topic postings.
See `kafka-consumer-validation-1.1.0-r20261221.json` for current integration evidence.
Earlier measurements, binary identifiers and reviewer statements below describe
the prior qualification. The claim and withdrawal triggers are unchanged.

1.1.0 (PHEBS-57, 2026-12-01) binds topics spelled as an imported same-module const, and
supersedes `kafka-consumer-card-1.0.4.md`. 1.0.4 re-bound this claim to binary `75803641`
(T49.4: Contract Atlas MCP served with Atlas alone); that served-path evidence stays historical.

**Claim.** In a non-test Go file importing a round-one library, the
`kafka-consumer` extractor (`kafkago` 1.2.0, implementation revision 1) reports every consumer site of the frozen T23.1
KD4 shapes:

- a segmentio `ReaderConfig{Topic:}`, and each element of a literal
  `GroupTopics` list;
- sarama's receiver-untyped `.Consume(ctx, topics, handler)` and
  `.ConsumePartition(topic, …)`, counted only in files importing sarama.

Each site gets exactly one row at the exact span of its topic expression:
`CONSUMES_FROM_TOPIC topic:<literal>` for a string literal, a same-file
const, or an imported same-module const (`module-const`, below), or `UNRESOLVED_KAFKA_CONSUMER
unresolved:<class>`. A file importing both sarama eras abstains
`ambiguous-library-import`.

**Imported constants (PHEBS-57, Ben's option A).** A topic written as
`pkg.Name` binds `module-const` when `pkg` is an import of a Go package that
Go builds from this repository: the import path lies inside the importing
file's own module (the deepest `go.mod` above it), or inside a module that
module's `go.mod` replaces with an unversioned relative directory whose
`go.mod` declares that module path. That package's non-test files must all
parse, share one package clause, and declare `Name` at package level as a
const whose own initializer is a string literal (typed or untyped), once, or
again with the same value. The lookup is by import path, module root and
package clause, never by name across the repository. Anything else, including
a local variable that shadows the import, a file with a dot import, a
vendored importer, iota or expression initializers, a const defined by
another const, and a package or `go.mod` outside the site's extraction
partition, stays `selector-expr`. Only files in the site's partition are
consulted: for a package that straddles a partition boundary, a conflicting
declaration in a file outside it is not seen.

Group ids keep the 1.0.x rule (literal or same-file const only).

The served surface (`find_kafka_topic_usage`, HTTP and MCP, capability
`kafka-topic-usage`) returns consumer evidence and the consumer census over
the caller's visible repositories. It names an unreleased producer plane
unavailable.

**Non-claims.**
- No runtime, cluster or broker identity.
- No dataflow. Cross-file resolution is only the `module-const` rule above:
  no vars, struct fields, parameters, wrapper functions or go.work.
- No franz-go or confluent-kafka-go.
- Group ids are detail, never identity.
- `Consume` and `ConsumePartition` are heuristic: the receiver type is not
  checked.
- No completeness of topics.
- Topic-name precision is unmeasured: no literal consumer topic exists in
  the measured population.
- Known minor inconsistency: a non-literal `GroupTopics` value is classed
  `non-literal-expr` rather than by its syntax (1 of 640 measured sites).

**Quality.** T56.1, sealed: 640 of 640 consumer sites covered across real
production history (17 repositories, 2,790 file versions), with class
agreement 639 of 640, 0 extra rows and 0 wrong topics.
1.1.0 adds no truth population. A `module-const` row replaces exactly one
`selector-expr` abstention at the same span; every other site keeps its 1.0.x
row. Topic-name precision of the new rows is not measured.

**Operating envelope (this host: 12 CPUs, 16 GB; 10 T57.3 round-2 repositories; five releases on one binary).**

| Measure | Value |
|---|---|
| Cold start to both planes published | 44 s |
| Restart, or recovery after SIGKILL, to published | 3.9 s |
| Online backup | 138 MiB |
| Restore | 27 s |
| Data dir | 358 MiB |
| Topic query p95 | 333 ms |
| Inventory p95 (every page) | 347 ms |
| Peak session RSS | 353 MiB |

**Authorization.** Anonymous requests are refused (401). A member's census
covers only its visible repositories, and a bundle covering repositories it
cannot see is not readable to it (404).

**Owner.** Ben Meddeb, with Claude as lead implementer.

**Reviewer and adjudicator.** Claude, as named by Ben. This is not an
independent human review.

**Expiry and revalidation.** The release expires 2027-03-20T23:59:59Z. It
must be revalidated on any `kafkago` change, library-path addition, or
census/surface schema change.

**Suspension.** Revoke the release_id. This withdraws the consumer plane
only; a released producer plane keeps serving.
Revoking this release also withdraws `phebs.kafka.topics`, whose combined
claim needs both planes.
