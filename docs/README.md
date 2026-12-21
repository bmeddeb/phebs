# phebs documentation

This page is the documentation index. Pick the shortest path that matches what
you are trying to do; the ownership table below identifies which document wins
when two pages appear to overlap.

## Start here

| Goal | Read |
|---|---|
| Understand the product | [Project README](../README.md), then [VISION.md](./VISION.md) |
| Upgrade to [v0.3.30](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30) | [Package installation](../README.md#install-a-release-linux-amd64) and [signed pack renewal](./guides/OPERATIONS.md#pack-release-status-expiry-suspension-and-rollback-t484) |
| Install, configure, or operate phebs | [MANUAL.md](./MANUAL.md), then its task guide |
| Plan or implement a change | [ROADMAP.md](./ROADMAP.md), then [BACKLOG.md](./BACKLOG.md) and [PLAN.md](../PLAN.md) |
| Evaluate a pilot | [PITCH.md](./PITCH.md), then [PILOT_CHARTER.md](./PILOT_CHARTER.md) |
| Compare phebs with other code search tools | [COMPARISON.md](./COMPARISON.md) |
| Review an evidence pack | [EVIDENCE_PACK_CARD.md](./EVIDENCE_PACK_CARD.md) and [PACK_MANIFEST.md](./PACK_MANIFEST.md) |

## Content ownership

| Information | Authority | Maintenance rule |
|---|---|---|
| Public overview and first successful run | [Project README](../README.md) | Keep short; link to detail instead of repeating it |
| User-visible behavior, workflows, and operations | [MANUAL.md](./MANUAL.md) and its task guides | Update the owning guide with every behavior change |
| Annotated configuration | [config.example.yaml](./config.example.yaml) | Canonical option names, defaults, and examples |
| Current sequencing | [ROADMAP.md](./ROADMAP.md) | Summarize current posture and next decisions |
| Active and proposed work | [BACKLOG.md](./BACKLOG.md) | Tickets and acceptance criteria are the merge bar |
| Completed ticket history | [BACKLOG_COMPLETED.md](./BACKLOG_COMPLETED.md) | Append through a reviewed archive move; do not rewrite completed narratives |
| Architecture and decisions | [PLAN.md](../PLAN.md) | Append dated ADR rows; do not rewrite historical decisions |
| Product direction | [VISION.md](./VISION.md) | Describe direction, not current behavior or setup |
| Interface philosophy, discipline, and design language | [DESIGN_CHARTER.md](./DESIGN_CHARTER.md) | Governs presentation only; it cannot broaden authority, claims, or caveats |
| Pilot authority and claims | [PILOT_CHARTER.md](./PILOT_CHARTER.md) | Downstream documents cannot broaden its authority |
| Validation records | [`spike/t111/`](../spike/t111/) | Sealed evidence: never rewrite, relocate, or summarize as a new result |
| Positioning against alternative tools | [COMPARISON.md](./COMPARISON.md) | Date every external claim; re-verify before editing; stay fair and factual |

## User guides

- [Getting started](./guides/GETTING_STARTED.md) — prerequisites, build, first
  run, and administrator setup.
- [Configuration and connections](./guides/CONFIGURATION.md) — authentication,
  connectors, synchronization, webhooks, watch mode, and cleanup.
- [Product workflows](./guides/WORKFLOWS.md) — demos, search, UI,
  SCIP/history, HTTP, and MCP.
- [Microservice change workflow](./guides/MICROSERVICE_WORKFLOW.md) — standalone
  neutral All code → service → relationship → proof → MCP demo.
- [Operations and development](./guides/OPERATIONS.md) — storage, backup,
  security, extraction operations, metrics, troubleshooting, and contributor
  commands.
- [Annotated configuration](./config.example.yaml) — exhaustive accepted
  options and defaults.

## Product and interface contracts

These documents specify product concepts and transport shapes. They do not
replace the user manual.

- [VISION.md](./VISION.md) — product direction and sequencing.
- [DESIGN_CHARTER.md](./DESIGN_CHARTER.md) — interface philosophy, design
  discipline, and the shared design language for every product surface.
- [MCP_ENVELOPE.md](./MCP_ENVELOPE.md) — shipped read-only evidence envelope;
  generated schemas live in [`../schemas/`](../schemas/).
- [INVESTIGATIONS.md](./INVESTIGATIONS.md) and
  [INVESTIGATION_DOMAIN_CONTRACT.md](./INVESTIGATION_DOMAIN_CONTRACT.md) —
  retained historical product design; Investigations were retired under T46.1.
- [PITCH.md](./PITCH.md) — bounded pilot proposal.

## Evidence-pack contracts

- [EVIDENCE_PACK_CARD.md](./EVIDENCE_PACK_CARD.md) — capability and validation
  template.
- [PACK_MANIFEST.md](./PACK_MANIFEST.md) — manifest schema and lifecycle.
- [PROTO_GRPC_PACK_CARDS.md](./PROTO_GRPC_PACK_CARDS.md) — Protobuf/gRPC
  declaration, consumer, exact-caller, and field-reference pack cards.
- [PROTOBUF_DECLARATION_IDENTITY.md](./PROTOBUF_DECLARATION_IDENTITY.md) — T49.1
  Protobuf declaration identity/input contract: resolves the provisional
  repo/path versus descriptor/module gate, freezes the scorable fact surface and
  states the declaration side of the `DeclarationLineage` join with T47.2.
  Scoring is unsealed (T49.1b); grants no release or accuracy claim.
- [THRIFT_PACK_CARDS.md](./THRIFT_PACK_CARDS.md) — Thrift declaration,
  consumer, and field-reference pack cards.
- [KAFKA_PACK_CARDS.md](./KAFKA_PACK_CARDS.md) — Kafka producer and consumer
  pack cards.
- [CALLER_QUALITY_PROTOCOL.md](./CALLER_QUALITY_PROTOCOL.md) — prospective
  caller-quality preregistration draft for the Epic 47 Caller Map recipe.
- [DECLARATION_QUALITY_PROTOCOL.md](./DECLARATION_QUALITY_PROTOCOL.md) — T49.1b
  machine-oracle protobuf declaration round (unsealed draft until Ben seals it).
- [KAFKA_PRODUCER_QUALITY_PROTOCOL.md](./KAFKA_PRODUCER_QUALITY_PROTOCOL.md) —
  T55.1 producer site-coverage round, sealed and passing; §9 records the signed
  `rel-phebs.kafka.producer` release result.
- [KAFKA_CONSUMER_QUALITY_PROTOCOL.md](./KAFKA_CONSUMER_QUALITY_PROTOCOL.md) —
  T56.1 consumer site-coverage round, sealed and passing independently of the
  producer number; §9 records the signed `rel-phebs.kafka.consumer` release
  result.
- [GRPC_IDENTITY_QUALITY_PROTOCOL.md](./GRPC_IDENTITY_QUALITY_PROTOCOL.md) — T58.3a
  Go gRPC identity round: grpcgo's emitted operations against a go/types
  oracle, frozen before selection.
- [THRIFT_DECLARATION_QUALITY_PROTOCOL.md](./THRIFT_DECLARATION_QUALITY_PROTOCOL.md) —
  T49.2 Thrift declaration identity round against the pinned Apache Thrift
  reference compiler, frozen before selection.
- [TOPICS_QUALITY_PROTOCOL.md](./TOPICS_QUALITY_PROTOCOL.md) — T57.3 combined
  Topics composition: round 1 census-exact but row-vacuous, round 2 passing
  41/41 topics; §9 records the signed `rel-phebs.kafka.topics` release.
- [GRPC_CONSUMER_QUALITY_PROTOCOL.md](./GRPC_CONSUMER_QUALITY_PROTOCOL.md) —
  T58.1 Go gRPC syntactic consumer/registration site-coverage round. **Unsealed
  draft:** the population list, oracle-independence posture and thresholds are
  proposed and nothing has been enumerated, scored or sealed.

These packs remain experimental-dark unless the manual and capability response
explicitly say otherwise. Their retained validation result is not an accuracy
or completeness claim.

## Pilot governance and preparation

Read [PILOT_CHARTER.md](./PILOT_CHARTER.md) first. The remaining documents
prepare or record narrower parts of that process and grant no authority by
themselves.

- [PILOT_PREREQS.md](./PILOT_PREREQS.md) — prerequisite ownership and status.
- [THREAT_MODEL.md](./THREAT_MODEL.md) — trust boundaries.
- [NEGATIVE_TEST_DESIGN.md](./NEGATIVE_TEST_DESIGN.md) — authorization and
  integrity test matrix.
- [SIZING_ASSUMPTIONS.md](./SIZING_ASSUMPTIONS.md) — capacity worksheet.
- [RESTORE_PROCEDURE.md](./RESTORE_PROCEDURE.md) — backup and restore
  acceptance design.
- [ACCURACY_GOLD_PROTOCOL.md](./ACCURACY_GOLD_PROTOCOL.md) — preregistered
  internal-validation protocol.
- [DECISION_RECORDS.md](./DECISION_RECORDS.md) — validation and continuation
  decision templates.
- [ATTRIBUTION_HOP_SHEETS.md](./ATTRIBUTION_HOP_SHEETS.md) — attribution label
  sheets.
- [CURRENT_WORKFLOW_BASELINE_PROTOCOL.md](./CURRENT_WORKFLOW_BASELINE_PROTOCOL.md)
  — manual-versus-phebs workflow comparison.
- [NO_CONFLICTING_DEPENDENCY_STATEMENT.md](./NO_CONFLICTING_DEPENDENCY_STATEMENT.md)
  — Gate 0 dependency worksheet.
- [EXTRACTOR_BRIDGE_WORKSHEET.md](./EXTRACTOR_BRIDGE_WORKSHEET.md) — typed
  benchmark to pure-reader identity bridge.
- [GATE0_READINESS.md](./GATE0_READINESS.md) — descriptive readiness audit.
- [GATE0.md](./GATE0.md) — synthetic Gate 0 fixture and bypass boundary.
- [GATE0_REHEARSAL.md](./GATE0_REHEARSAL.md) — synthetic ceremony rehearsal.

## Retained engineering records

[RETAINED_RECORDS.md](./RETAINED_RECORDS.md) classifies and indexes sealed
validation evidence, non-sealed spikes, deterministic fixtures, the design
handoff, and planning history. Retained records explain decisions or preserve
test inputs; they are not current user instructions or product claims.

The retained
[T30.4 candidate-planner measurement](../spike/t304/README.md) records the
prospective local resource gates and deterministic publication observation
that selected the production partition bounds.

The retained
[multi-unit large-monorepo exploration](./MULTI_UNIT_MONOREPO_EXPLORATION.md)
preserves the discussion that informed the selected microservice-first PLAN
decision. Architecture and sequencing now live in PLAN, ROADMAP, active Epic
32, and draft Epics 33–39; the retained record itself remains neither an ADR
nor a scale claim.
