# Release pack inputs (T48.6)

After `make release VERSION=…`, `make release-package VERSION=… RELEASE_KEY=/path/to/key.pem`
signs every template here
for the exact `runtime/phebs` of the release it builds. It then lays out the
default-on package:

```text
<package>/runtime/...             the verified release bundle
<package>/packs/artifacts/*       a copy of artifacts/
<package>/packs/selection/*.json  one signed record per template
```

With no `release_selection.path` configured, that runtime admits the records
against the in-tree trust anchor.

- `artifacts/` holds the 57 published artifacts from
  `v0.2.1-experimental.20261020`, byte for byte, plus the three
  `change-impact-*-1.0.0` artifacts PHEBS-41 added, the three
  `thrift-caller-map-*-1.0.0` artifacts PHEBS-42 added and the three
  `thrift-caller-comparison-*-1.0.0` artifacts PHEBS-44 added on 2026-11-25, the three
  `thrift-operation-impact-*-1.0.0` artifacts PHEBS-45 added on 2026-11-26, and the nine
  `thrift-caller-map-*-1.1.0`, `thrift-caller-comparison-*-1.1.0` and
  `thrift-operation-impact-*-1.1.0` artifacts PHEBS-46 added on 2026-11-26 (the 1.0.0
  artifacts keep their bytes), and the twelve `thrift-contract-*-1.1.0` and
  `thrift-caller-map-*`, `thrift-caller-comparison-*` and
  `thrift-operation-impact-*-1.2.0` artifacts PHEBS-47 added on 2026-11-27, and the nine
  `thrift-caller-map-*`, `thrift-caller-comparison-*` and
  `thrift-operation-impact-*-1.3.0` artifacts PHEBS-48 added on 2026-11-27, and the nine
  `caller-map-*`, `caller-comparison-*` and `operation-impact-*-1.1.0` artifacts
  PHEBS-49 added on 2026-11-28 (the 1.0.0 artifacts keep their bytes), and the twelve
  `protobuf-atlas-*-1.1.0` and `caller-map-*`, `caller-comparison-*` and
  `operation-impact-*-1.2.0` artifacts PHEBS-50 added on 2026-11-28, and the three
  `thrift-contract-*-1.2.0` artifacts PHEBS-52 added on 2026-11-29, and the nine
  `thrift-caller-map-*`, `thrift-caller-comparison-*` and
  `thrift-operation-impact-*-1.4.0` artifacts PHEBS-56 added on 2026-11-29, and the eighteen
  `caller-map-*`, `caller-comparison-*` and `operation-impact-*-1.3.0` and
  `thrift-caller-map-*`, `thrift-caller-comparison-*` and
  `thrift-operation-impact-*-1.5.0` artifacts PHEBS-56 option B added on 2026-11-29, and the six
  `kafka-producer-*` and `kafka-consumer-*-1.1.0` artifacts PHEBS-57 added on 2026-12-01, and the eighteen
  `caller-map-*`, `caller-comparison-*` and `operation-impact-*-1.4.0` and
  `thrift-caller-map-*`, `thrift-caller-comparison-*` and
  `thrift-operation-impact-*-1.6.0` artifacts PHEBS-51 added on 2026-12-01. The records bind their
  digests and the complete census, so never edit, add or remove a file
  without re-qualifying the affected pack.
- `templates/` holds one `PackRelease` template per pack, derived from the
  v0.2.1 records. `release-sign` derives every binding (executable,
  implementation, artifact digests and root) from present fact and ignores
  template digests. Re-signing for a new binary is a rebind, so bump
  `release_version` and `release_id` for each new package. Claims, approvals
  and expiry stay as the owning ticket qualified them.

## December 2026 renewal

[PHEBS-109](https://kite.meddeb.me/phebs/browse/PHEBS-109/) adds a new card,
manifest and validation result for each of the 16 templates. Files ending in
`-r20261221` record the bounded checks on `a23461ac` and retain the earlier
claim scope. The 174 earlier artifacts keep their original bytes. Each new
record version advances one patch from the published v0.3.29 package.

[v0.3.30](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30) shipped the
renewed records on December 21, 2026. Its 222 artifacts include the 174
preserved files and 48 new ones. Admission stops at
2027-03-20T23:59:59Z or earlier on withdrawal. The original approval records
describe the unchanged claims. Historical measurements keep their original
scope. See the new validation files for commands, counts and log digests.

The renewal applies to the v0.3.30 executable. The records shipped
in v0.3.29 still expire January 10–16, 2027. Review the
[upgrade and revocation instructions](../../docs/guides/OPERATIONS.md#pack-release-status-expiry-suspension-and-rollback-t484)
before replacing a package.
