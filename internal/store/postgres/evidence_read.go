package postgres

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func (s *Store) LatestPublishedRun(ctx context.Context, scope store.ExtractionScope) (*store.ExtractionRun, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	r, err := evidenceOne[store.ExtractionRun](ctx, s, "SELECT metadata FROM phebs.evidence_run WHERE scope=$1 AND status='published'", scope.PublicationKey())
	if err != nil {
		return nil, err
	}
	if r.Scope() != scope || r.Status != "published" || r.ValidateCoverage(r.Coverage) != nil {
		return nil, errEvidence
	}
	return r, nil
}

func (s *Store) LatestExtractionAttempt(ctx context.Context, scope store.ExtractionScope) (*store.ExtractionAttempt, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	rows, err := readRows(ctx, s, errEvidence, "SELECT payload,status FROM phebs.evidence_attempt WHERE scope=$1", func(row pgx.CollectableRow) (store.ExtractionAttempt, error) {
		var raw []byte
		var status string
		var a store.ExtractionAttempt
		if err := row.Scan(&raw, &status); err != nil {
			return a, err
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, err
		}
		a.Status = status
		return a, nil
	}, scope.PublicationKey())
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		return &rows[0], nil
	}
	r, err := s.LatestPublishedRun(ctx, scope)
	if err != nil {
		return nil, err
	}
	return &store.ExtractionAttempt{RunID: r.ID, Repo: r.Repo, Commit: r.Commit, UnitDigest: r.UnitDigest, Domain: r.Domain, Extractor: r.Extractor, Status: r.Status, StartedAt: r.StartedAt}, nil
}

const publishedEvidence = "r.status='published'"

// A sealed run is invisible to ordinary queries. Join the live pointer,
// candidate and indexed state in the same snapshot as the requested facts.
const partitionEvidence = `r.status='staged' AND NOT r.refused AND r.domain=@domain AND r.head=@head AND r.unit=@unit
 AND r.plan=@plan AND r.seal=@seal AND r.candidate=@candidate
 AND (@extractor='' OR convert_from(r.metadata,'UTF8')::json->>'extractor'=@extractor)
 AND EXISTS(SELECT FROM phebs.evidence_root x JOIN phebs.repo b ON b.name=x.repo
 JOIN phebs.candidate_manifest c ON c.repo=x.repo
 WHERE x.run_id=r.id AND x.repo=r.repo AND x.domain=r.domain AND NOT b.deleting AND b.head=r.head
 AND coalesce(convert_from(b.analysis_unit,'UTF8')::json->>'digest','')=r.unit
 AND c.payload=r.binding AND convert_from(c.payload,'UTF8')::json->>'manifest_digest'=r.candidate
 AND convert_from(c.payload,'UTF8')::json->>'policy_digest'=@policy)`

func partitionArgs(p store.PartitionedAssertionAuthority) pgx.NamedArgs {
	return pgx.NamedArgs{"repo": p.Repository, "run": p.RunID, "domain": p.Domain, "head": p.Commit, "unit": p.UnitDigest, "plan": p.PlanDigest, "seal": p.RootDigest, "candidate": p.CandidateManifestDigest, "extractor": p.ExpectedExtractor, "policy": p.CandidatePolicyDigest}
}

func (s *Store) checkPartition(ctx context.Context, args pgx.NamedArgs, continued bool) error {
	rows, err := readRows(ctx, s, errEvidence, "SELECT r.id FROM phebs.evidence_run r WHERE r.repo=@repo AND r.id=@run AND "+partitionEvidence, pgx.RowTo[string], args)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		if continued {
			return store.ErrConflict
		}
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) ListPartitionedAssertions(ctx context.Context, q store.AssertionQuery, p store.PartitionedAssertionAuthority) ([]store.Assertion, error) {
	limit, err := p.PageLimit(q)
	if err != nil {
		return nil, err
	}
	args := partitionArgs(p)
	if err := s.checkPartition(ctx, args, q.After != nil); err != nil {
		return nil, err
	}
	rows, err := s.assertions(ctx, q, limit, partitionEvidence, args)
	if err != nil {
		return nil, err
	}
	if err := s.checkPartition(ctx, args, true); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *Store) ListAssertions(ctx context.Context, q store.AssertionQuery) ([]store.Assertion, error) {
	limit, err := q.PageLimit()
	if err != nil {
		return nil, err
	}
	return s.assertions(ctx, q, limit, publishedEvidence, pgx.NamedArgs{"repo": q.Repo, "run": q.RunID})
}

func (s *Store) assertions(ctx context.Context, q store.AssertionQuery, limit int, visibility string, args pgx.NamedArgs) ([]store.Assertion, error) {
	query := `SELECT a.payload FROM phebs.evidence_run r JOIN phebs.evidence_assertion a ON a.run_id=r.id WHERE r.repo=@repo AND ` + visibility
	if q.RunID != "" {
		query += " AND r.id=@run"
	}
	if q.Scope != nil {
		query += " AND r.scope=@scope"
		args["scope"] = q.Scope.PublicationKey()
	}
	for _, f := range []struct{ key, value string }{{"predicate", q.Predicate}, {"subject", q.Subject}, {"object_value", q.Object}, {"lineage", q.Lineage}} {
		if f.value != "" {
			query += " AND a." + f.key + "=@" + f.key
			args[f.key] = []byte(f.value)
		}
	}
	if q.ObjectPrefix != "" {
		query += " AND substring(a.object_value FROM 1 FOR octet_length(@prefix::bytea))=@prefix"
		args["prefix"] = []byte(q.ObjectPrefix)
	}
	if c := q.After; c != nil {
		query += " AND (a.predicate,a.subject,a.object_value,a.id,a.run_id)>(@ap,@asub,@ao,@aid,@ar)"
		args["ap"], args["asub"], args["ao"], args["aid"], args["ar"] = []byte(c.Predicate), []byte(c.Subject), []byte(c.Object), c.ID, c.RunID
	}
	args["limit"] = limit + 1
	rows, err := readRows(ctx, s, errEvidence, query+" ORDER BY a.predicate,a.subject,a.object_value,a.id,a.run_id LIMIT @limit", decodeEvidence[store.Assertion], args)
	if err != nil {
		return nil, err
	}
	if len(rows) > limit && !q.AllowTruncate {
		return nil, store.ErrResultLimit
	}
	return rows, nil
}

func (s *Store) ListReverseAssertions(ctx context.Context, input store.ReverseAssertionQuery) (*store.ReverseAssertionPage, error) {
	q, limit, err := input.Normalize()
	if err != nil {
		return nil, err
	}
	query := `SELECT a.payload FROM phebs.evidence_assertion a JOIN phebs.evidence_run r ON a.run_id=r.id
 WHERE r.repo=$1 AND r.id=$2 AND r.status='published' AND md5(a.predicate)=md5($3::bytea) AND md5(a.object_value)=md5($4::bytea)
 AND a.predicate=$3 AND a.object_value=$4 AND (octet_length($5::bytea)=0 OR a.lineage=$5)`
	args := []any{q.Repo, q.RunID, []byte(q.Predicate), []byte(q.Object), []byte(q.Lineage), limit + 1}
	if c := q.After; c != nil {
		query += " AND (a.lineage,a.subject,a.id)>($7,$8,$9)"
		args = append(args, []byte(c.RowLineage), []byte(c.Subject), c.AssertionID)
	}
	rows, err := readRows(ctx, s, errEvidence, query+" ORDER BY a.lineage,a.subject,a.id LIMIT $6", decodeEvidence[store.Assertion], args...)
	if err != nil {
		return nil, err
	}
	page := &store.ReverseAssertionPage{Assertions: rows[:min(len(rows), limit)]}
	if len(rows) > limit {
		last := rows[limit-1]
		page.Next = &store.ReverseAssertionCursor{Repo: q.Repo, RunID: q.RunID, Predicate: q.Predicate, Object: q.Object, QueryLineage: q.Lineage, RowLineage: last.Lineage, Subject: last.Subject, AssertionID: last.ID}
	}
	return page, nil
}

func (s *Store) ResolvePartitionedEvidence(ctx context.Context, p store.PartitionedAssertionAuthority, atom string) (*store.EvidenceResolution, error) {
	if _, err := p.PageLimit(store.AssertionQuery{Repo: p.Repository, RunID: p.RunID}); err != nil {
		return nil, err
	}
	args := partitionArgs(p)
	if err := s.checkPartition(ctx, args, false); err != nil {
		return nil, err
	}
	result, err := s.resolve(ctx, p.Repository, p.RunID, atom, partitionEvidence, args)
	if check := s.checkPartition(ctx, args, true); check != nil {
		return nil, check
	}
	return result, err
}

func (s *Store) ResolveEvidence(ctx context.Context, repo, id, atom string) (*store.EvidenceResolution, error) {
	return s.resolve(ctx, repo, id, atom, `(r.status='published' OR (r.status='superseded' AND EXISTS(SELECT FROM phebs.evidence_pin WHERE run_id=r.id)))`, pgx.NamedArgs{"repo": repo, "run": id})
}

func validEvidenceID(id string) bool {
	return strings.TrimSpace(id) != "" && len(id) <= store.MaxEvidenceIdentityBytes && utf8.ValidString(id)
}

func (s *Store) resolve(ctx context.Context, repo, id, atom, visibility string, args pgx.NamedArgs) (*store.EvidenceResolution, error) {
	if !validEvidenceID(repo) || !validEvidenceID(id) || !validEvidenceID(atom) {
		return nil, errEvidence
	}
	args["atom"], args["limit"] = atom, store.MaxEvidenceOccurrences+1
	result := new(store.EvidenceResolution)
	rows, err := readRows(ctx, s, errEvidence, `SELECT a.payload,o.payload,r.head FROM phebs.evidence_run r
 JOIN phebs.evidence_occurrence o ON o.run_id=r.id JOIN phebs.evidence_atom a ON a.id=o.atom
 WHERE r.repo=@repo AND r.id=@run AND o.atom=@atom AND `+visibility+" ORDER BY o.id LIMIT @limit", func(row pgx.CollectableRow) (store.SnapshotEvidence, error) {
		var raw, place []byte
		var head string
		var o store.SnapshotEvidence
		if err := row.Scan(&raw, &place, &head); err != nil {
			return o, err
		}
		if json.Unmarshal(raw, &result.Atom) != nil || json.Unmarshal(place, &o) != nil || result.Atom.ID != atom || o.AtomID != atom || o.Commit != head || o.Repo != repo || o.RunID != id || o.VisibilityScope != "repo:"+repo {
			return o, errEvidence
		}
		return o, nil
	}, args)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, store.ErrNotFound
	}
	if len(rows) > store.MaxEvidenceOccurrences {
		return nil, store.ErrResultLimit
	}
	result.Occurrences = rows
	return result, nil
}
