package postgres

import (
	"context"
	"encoding/json"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.RetentionStatusStore = (*Store)(nil)
var _ store.DerivedRetentionStore = (*Store)(nil)

// No user-supplied identifiers. Project just one nullable scalar per row,
// leaving large proof bodies, manifests and evidence payloads on the server.
var inventory = map[store.RetentionComponent]string{
	store.RetentionExtractionRun:        "SELECT NULL::bigint FROM phebs.evidence_run ORDER BY id",
	store.RetentionEvidenceChunk:        "SELECT NULL::bigint FROM phebs.evidence_chunk ORDER BY run_id,id",
	store.RetentionExtractionDomainRoot: "SELECT NULL::bigint FROM phebs.evidence_root ORDER BY repo,domain",
	store.RetentionSnapshotEvidence:     "SELECT NULL::bigint FROM phebs.evidence_occurrence ORDER BY run_id,id",
	store.RetentionAssertion:            "SELECT NULL::bigint FROM phebs.evidence_assertion ORDER BY run_id,id",
	store.RetentionEvidenceAtom:         "SELECT NULL::bigint FROM phebs.evidence_atom ORDER BY id",
	store.RetentionExtractionAttempt:    "SELECT NULL::bigint FROM phebs.evidence_attempt ORDER BY scope",
	store.RetentionExtractionOutcome:    "SELECT coalesce(octet_length(convert_from(payload,'UTF8')::json->>'receipt'),0)::bigint FROM phebs.evidence_outcome ORDER BY repo,domain",
	store.RetentionProofBundlePin:       "SELECT NULL::bigint FROM phebs.evidence_pin WHERE owner LIKE 'proof-bundle:%' ORDER BY run_id,owner_key",
	store.RetentionOtherEvidencePin:     "SELECT NULL::bigint FROM phebs.evidence_pin WHERE owner NOT LIKE 'proof-bundle:%' ORDER BY run_id,owner_key",
	store.RetentionProofBundle:          "SELECT octet_length(content)::bigint FROM phebs.proof_bundle ORDER BY id",
	store.RetentionCallerPublication:    "SELECT canonical_bytes FROM phebs.caller_publication ORDER BY repo",
	store.RetentionCallerAdmission:      "SELECT (convert_from(payload,'UTF8')::json->>'canonical_bytes')::bigint FROM phebs.caller_admission ORDER BY repo,generation",
	store.RetentionCallerLeafOutcome:    `SELECT CASE WHEN succeeded THEN (convert_from(payload,'UTF8')::json #>> '{receipt,canonical_bytes}')::bigint ELSE 0 END FROM phebs.caller_outcome ORDER BY repo,generation,domain,prefix`,
}

func (s *Store) CollectCoreRetention(ctx context.Context, req []store.RetentionComponentRequest) ([]store.RetentionComponentResult, error) {
	if err := store.ValidateCoreRetentionRequests(req); err != nil {
		return nil, err
	}
	results := make([]store.RetentionComponentResult, 0, len(req))
	for _, r := range req {
		sql, ok := inventory[r.Component]
		args := []any{r.ScanIdentities}
		if !ok {
			sql = "SELECT NULL::bigint FROM phebs.job WHERE kind=$2 ORDER BY id"
			args = append(args, string(r.Component))
		}
		metrics, err := readRows(ctx, s, errLifecycle, sql+" LIMIT $1", pgx.RowTo[*int64], args...)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		result := store.RetentionComponentResult{Component: r.Component, Err: err}
		if err == nil {
			result.Summary = store.CoreRetentionSummary(r, metrics)
		}
		results = append(results, result)
	}
	return results, nil
}

func (t publicationTable[T]) retentionPage(ctx context.Context, s *Store, limit int) ([]T, error) {
	return readRows(ctx, s, errPublication, "SELECT repo,payload FROM "+t.table+" ORDER BY repo LIMIT $1", func(row pgx.CollectableRow) (T, error) {
		var zero T
		var repo string
		var raw []byte
		if err := row.Scan(&repo, &raw); err != nil {
			return zero, err
		}
		v, err := t.decode(repo, raw)
		if err != nil {
			return zero, err
		}
		return *v, nil
	}, limit)
}

func (s *Store) CollectDerivedRetention(ctx context.Context, req []store.RetentionComponentRequest) (store.DerivedRetentionCollection, error) {
	var out store.DerivedRetentionCollection
	if err := store.ValidateDerivedRetentionRequests(req); err != nil {
		return out, err
	}
	for _, r := range req {
		result := store.RetentionComponentResult{Component: r.Component}
		result.Err = s.derivedPage(ctx, r, &out, &result.Summary)
		if ctx.Err() != nil {
			return store.DerivedRetentionCollection{}, ctx.Err()
		}
		if r.Component == store.RetentionCallerArtifacts {
			out.CallerErr = result.Err
		} else {
			out.Results = append(out.Results, result)
		}
	}
	return out, nil
}
func (s *Store) derivedPage(ctx context.Context, r store.RetentionComponentRequest, out *store.DerivedRetentionCollection, sum *store.RetentionComponentSummary) error {
	bound := func(n int) int {
		sum.ScannedIdentities = n
		sum.Truncated = n == r.ScanIdentities
		sum.ReportedIdentities = int64(min(n, r.ReportedIdentities))
		return int(sum.ReportedIdentities)
	}
	switch r.Component {
	case store.RetentionCandidatePublication:
		rows, err := candidates.retentionPage(ctx, s, r.ScanIdentities)
		if err != nil {
			return err
		}
		out.CandidateAuthorities = rows[:bound(len(rows))]
	case store.RetentionResolverPublication:
		rows, err := catalogs.retentionPage(ctx, s, r.ScanIdentities)
		if err != nil {
			return err
		}
		out.ResolverAuthorities = rows[:bound(len(rows))]
	case store.RetentionFocusedRepositoryState:
		rows, err := readRows(ctx, s, errRepository, "SELECT name,head,analysis_unit FROM phebs.repo ORDER BY name LIMIT $1", func(row pgx.CollectableRow) (store.RetentionFocusedRepositoryAuthority, error) {
			var a store.RetentionFocusedRepositoryAuthority
			var raw []byte
			if err := row.Scan(&a.Repository, &a.IndexedCommitHash, &raw); err != nil {
				return a, err
			}
			if raw != nil && (json.Unmarshal(raw, &a.IndexedAnalysisUnit) != nil || a.Validate() != nil) {
				return a, errRepository
			}
			return a, nil
		}, r.ScanIdentities)
		if err != nil {
			return err
		}
		out.FocusedPartial = len(rows) == r.ScanIdentities
		for _, a := range rows {
			if a.IndexedAnalysisUnit != nil && len(out.FocusedAuthorities) < r.ReportedIdentities {
				out.FocusedAuthorities = append(out.FocusedAuthorities, a)
			}
		}
		if out.FocusedPartial && len(out.FocusedAuthorities) == 0 {
			return store.ErrRetentionComponentUnavailable
		}
		bound(len(out.FocusedAuthorities))
	case store.RetentionCallerArtifacts:
		rows, err := readRows(ctx, s, errCaller, "SELECT "+callerColumns+" FROM phebs.caller_publication p ORDER BY p.repo LIMIT $1", pgx.RowToStructByPos[callerPointer], r.ScanIdentities)
		if err != nil {
			return err
		}
		values := make([]store.CallerGenerationPublicationSummary, len(rows))
		for i, p := range rows {
			values[i], err = p.parse()
			if err != nil {
				return err
			}
		}
		selected := values[:bound(len(rows))]
		if len(selected) > 0 {
			current, err := s.CallerGenerationPublicationSummariesAuthorityCurrent(ctx, selected)
			if err != nil {
				return err
			}
			if !current {
				return store.ErrRetentionComponentUnavailable
			}
		}
		out.CallerAuthorities = selected
		out.CallerScannedIdentities = len(rows)
		out.CallerTruncated = sum.Truncated
	}
	return nil
}
