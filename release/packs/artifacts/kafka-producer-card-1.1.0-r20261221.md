# Claim card: phebs.kafka.producer 1.1.0 (site coverage)

**PHEBS-109 renewal, 2026-12-21.** Validation expires 2027-03-20T23:59:59Z.
Kafka producer extraction, partitioned bindings and topic postings.
See `kafka-producer-validation-1.1.0-r20261221.json` for current integration evidence.
Earlier measurements, binary identifiers and reviewer statements below describe
the prior qualification. The claim and withdrawal triggers are unchanged.

1.1.0 (PHEBS-57, 2026-12-01) binds topics spelled as an imported same-module const, and
supersedes `kafka-producer-card-1.0.5.md`. 1.0.5 re-bound this claim to binary `75803641`
(T49.4: Contract Atlas MCP served with Atlas alone); that served-path evidence stays historical.

**Claim.** In a non-test Go file importing a round-one library (sarama under
`github.com/Shopify/sarama` or `github.com/IBM/sarama`, or
`github.com/segmentio/kafka-go`), the `kafka-producer` extractor (`kafkago` 1.2.0, implementation revision 1) reports
every producer site of the frozen T23.1 KD4 shapes:

- `ProducerMessage{Topic:}`;
- `Writer{Topic:}` and `WriterConfig{Topic:}`;
- a `Message{Topic:}` passed directly to `WriteMessages`.

Each site gets exactly one row at the exact span of its Topic expression:

- `PRODUCES_TO_TOPIC topic:<literal>` for a string literal (`literal`), a
  same-file const with a literal initializer (`same-file-const`), or an
  imported same-module const with a literal initializer (`module-const`,
  below), within Kafka's naming bounds;
- otherwise `UNRESOLVED_KAFKA_PRODUCER unresolved:<class>` with the correct
  frozen shape class.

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

The served surface (`find_kafka_topic_usage`, HTTP and MCP, capability
`kafka-topic-usage`) returns literal-topic evidence and the per-class
unresolved census over the caller's visible repositories. It names the
consumer plane unavailable whenever that plane is not released.

**Non-claims.**
- No runtime, cluster, broker or environment identity.
- No dataflow. Cross-file resolution is only the `module-const` rule above:
  no vars, struct fields, parameters, wrapper functions or go.work.
- No franz-go or confluent-kafka-go.
- Sites with no Topic key are not reported.
- No completeness of topics: production topics are almost always
  configuration-driven, so unresolved sites dominate by design.
- Topic-name precision is effectively unmeasured: only 4 of 762 measured
  sites named a literal topic.
- No consumer evidence: the consumer plane is its own release (`phebs.kafka.consumer`).

**Quality.** T55.1, sealed: 762 of 762 producer sites across real
production history (17 repositories, 2,790 file versions) were covered with
the right state and class. There were 0 extra rows and 0 wrong topics.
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
must be revalidated on any `kafkago` recognition or version change, on a
library-path addition, or on a census/surface schema change.

**Suspension.** Add the release_id to `release_selection.revoked` and
restart.
Revoking this release also withdraws `phebs.kafka.topics`, whose combined
claim needs both planes.
