package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

// Verify the receipt ledger independently against both the accumulated deltas
// and the physical rows. Duplicate facts can share a claim or an occurrence.
func verifyEvidence(ctx context.Context, tx pgx.Tx, r stagedRun, c *store.CoverageManifest) error {
	var ledger evidenceTotals
	var occurrences, claims, refs, edges, atoms, peak, unresolved int64
	err := tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(facts),0),coalesce(sum(rows_count),0),coalesce(sum(refs),0)
 FROM phebs.evidence_chunk WHERE run_id=$1`, r.ID).Scan(&ledger.chunks, &ledger.facts, &ledger.rows, &ledger.refs)
	if err != nil {
		return evidenceError(ctx, err)
	}
	limits := r.EvidenceLimits()
	if ledger != r.totals || ledger.facts > limits.Facts || ledger.rows > limits.Rows || ledger.refs > limits.References {
		return store.ErrConflict
	}
	err = tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(n),0),coalesce(max(n),0)
 FROM (SELECT count(*) n FROM phebs.evidence_occurrence WHERE run_id=$1 GROUP BY atom) o`, r.ID).Scan(&atoms, &occurrences, &peak)
	if err != nil {
		return evidenceError(ctx, err)
	}
	err = tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE unresolved),coalesce(sum(refs),0),
 coalesce(sum(json_array_length(a->'supporting')+coalesce(json_array_length(a->'contradicting'),0)),0)
 FROM (SELECT unresolved,refs,convert_from(payload,'UTF8')::json a FROM phebs.evidence_assertion WHERE run_id=$1) x`, r.ID).Scan(&claims, &unresolved, &refs, &edges)
	if err != nil {
		return evidenceError(ctx, err)
	}
	if occurrences+claims != ledger.rows || refs != ledger.refs || edges != refs || peak > store.MaxEvidenceOccurrences {
		return store.ErrConflict
	}
	if c != nil && (claims != int64(c.AssertionCount) || atoms != int64(c.AtomCount) || unresolved != int64(c.UnresolvedCount)) {
		return store.ErrConflict
	}
	return nil
}

func publicationRun(ctx context.Context, tx pgx.Tx, id, partitionDomain string) (stagedRun, error) {
	var repo, head, unit string
	if err := tx.QueryRow(ctx, "SELECT repo,head,unit FROM phebs.evidence_run WHERE id=$1", id).Scan(&repo, &head, &unit); err != nil {
		return stagedRun{}, evidenceError(ctx, err)
	}
	if err := checkPublicationRepo(ctx, tx, repo, head, unit); err != nil {
		return stagedRun{}, err
	}
	// A sealed run can be replayed while it and the current root are
	// both pinned. Under the repository lock, prelock every run touched
	// by root_delta in the same order as proof and relationship cleanup.
	if partitionDomain != "" {
		if err := evidenceExec(ctx, tx, `SELECT id FROM phebs.evidence_run
 WHERE id IN ($1,
   (SELECT run_id FROM phebs.evidence_root WHERE repo=$2 AND domain=$3),
   (SELECT prior FROM phebs.evidence_root WHERE repo=$2 AND domain=$3))
 ORDER BY id FOR UPDATE`, id, repo, partitionDomain); err != nil {
			return stagedRun{}, err
		}
	}
	r, err := lockEvidence(ctx, tx, id)
	if err != nil {
		return r, err
	}
	if r.Repo != repo || r.Commit != head || r.UnitDigest != unit {
		return r, store.ErrConflict
	}
	// A retained seal permits replay after the attempt is replaced, but
	// republication still requires the exact original candidate bytes.
	var current []byte
	err = tx.QueryRow(ctx, `SELECT (SELECT payload FROM phebs.candidate_manifest WHERE repo=$1)
 WHERE $3 OR EXISTS (SELECT FROM phebs.evidence_attempt WHERE run_id=$2 AND status='staged')`,
		repo, id, r.PartitionSealed).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !bytes.Equal(current, r.binding)) {
		return r, store.ErrConflict
	}
	if err != nil {
		return r, evidenceError(ctx, err)
	}
	return r, nil
}

func (s *Store) PublishExtractionRun(ctx context.Context, id string, c store.CoverageManifest) error {
	return s.publishEvidence(ctx, id, c, nil)
}

func (s *Store) PublishExtractionRunWithOutcome(ctx context.Context, id string, c store.CoverageManifest, outcome store.ExtractionDomainOutcome) error {
	o, err := outcome.Prepare()
	if err != nil {
		return err
	}
	if o.Disposition != store.DomainOutcomePublished || o.RunID != id || o.Generation.CandidateManifestDigest != c.CandidateManifestDigest {
		return store.ErrConflict
	}
	return s.publishEvidence(ctx, id, c, &o)
}

func (s *Store) publishEvidence(ctx context.Context, id string, c store.CoverageManifest, o *store.ExtractionDomainOutcome) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := publicationRun(ctx, tx, id, "")
		if err != nil {
			return err
		}
		if r.PartitionPlanDigest != "" {
			return store.ErrConflict
		}
		if err := r.ValidateCoverage(c); err != nil {
			return err
		}
		var decl store.ResolverCatalogDeclarationPublication
		if c.CandidateManifestDigest != "" {
			p, err := candidates.lookup(ctx, tx, r.Repo)
			if err != nil {
				return err
			}
			if p == nil || p.ManifestDigest != c.CandidateManifestDigest || p.HeadCommit != r.Commit || p.UnitDigest != r.UnitDigest {
				return store.ErrConflict
			}
		}
		if o != nil {
			if o.Scope != r.Scope() || o.Generation.Extractor != r.Extractor {
				return store.ErrConflict
			}
			if err := saveOutcome(ctx, tx, *o); err != nil {
				return err
			}
			if c.CandidateManifestDigest != "" {
				decl = store.ResolverCatalogDeclarationPublication{Domain: r.Domain, RunID: id, GenerationDigest: o.Generation.Digest}
			}
		} else if err := evidenceExec(ctx, tx, "DELETE FROM phebs.evidence_outcome WHERE repo=$1 AND domain=$2", r.Repo, r.Domain); err != nil {
			return err
		}
		if err := verifyEvidence(ctx, tx, r, &c); err != nil {
			return err
		}
		now := time.Now().UTC()
		r.Coverage, r.Status, r.PublishedAt = c, "published", &now
		raw, err := json.Marshal(r.ExtractionRun)
		if err != nil {
			return errEvidence
		}
		if err := evidenceExec(ctx, tx, "UPDATE phebs.evidence_run SET status='superseded' WHERE scope=$1 AND status='published'", r.Scope().PublicationKey()); err != nil {
			return err
		}
		if err := evidenceExec(ctx, tx, "UPDATE phebs.evidence_run SET metadata=$2,status='published',candidate=$3 WHERE id=$1", id, raw, c.CandidateManifestDigest); err != nil {
			return err
		}
		if err := evidenceExec(ctx, tx, "UPDATE phebs.evidence_attempt SET status='published' WHERE run_id=$1", id); err != nil {
			return err
		}
		return evidenceChanged(ctx, tx, r.Repo, r.Domain, decl, o != nil)
	})
}

func matchesControl(o store.ExtractionDomainOutcome, p store.CandidateManifestPublication) bool {
	g := o.Generation
	return o.Scope.Repository == p.Repository && o.Scope.Commit == p.HeadCommit && o.Scope.UnitDigest == p.UnitDigest && g.CandidateManifestDigest == p.ManifestDigest && g.CandidatePolicyDigest == p.PolicyDigest && g.CandidateControlRevision == p.ControlRevision
}

func saveOutcome(ctx context.Context, tx pgx.Tx, o store.ExtractionDomainOutcome) error {
	repo := o.Scope.Repository
	if o.Generation.CandidateManifestDigest != "" {
		p, err := candidates.lookup(ctx, tx, repo)
		if err != nil {
			return err
		}
		if p == nil || !matchesControl(o, *p) {
			return store.ErrConflict
		}
	}
	o.RecordedAt = time.Now().UTC()
	raw, err := json.Marshal(o)
	if err != nil {
		return errEvidence
	}
	if err := evidenceExec(ctx, tx, `INSERT INTO phebs.evidence_outcome(repo,domain,scope,repair,payload) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(repo,domain) DO UPDATE SET scope=excluded.scope,repair=excluded.repair,payload=excluded.payload`, repo, o.Scope.Domain, o.Scope.PublicationKey(), o.CandidateControlFailure, raw); err != nil {
		return err
	}
	if o.CandidateControlFailure {
		_, err = enqueueTx(ctx, tx, store.JobCandidate, repo, true, true)
	}
	return err
}

func (s *Store) RecordExtractionDomainOutcome(ctx context.Context, outcome store.ExtractionDomainOutcome) error {
	o, err := outcome.Prepare()
	if err != nil {
		return err
	}
	if o.Disposition == store.DomainOutcomePublished {
		return store.ErrConflict
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		scope := o.Scope
		if err := checkPublicationRepo(ctx, tx, scope.Repository, scope.Commit, scope.UnitDigest); err != nil {
			return err
		}
		if o.RunID != "" {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM phebs.evidence_attempt a JOIN phebs.evidence_run r ON r.id=a.run_id WHERE a.scope=$1 AND a.run_id=$2 AND a.status IN ('staged','aborted') AND r.plan='')`, scope.PublicationKey(), o.RunID).Scan(&ok); err != nil {
				return evidenceError(ctx, err)
			}
			if !ok {
				return store.ErrConflict
			}
		} else if o.Disposition == store.DomainOutcomeRetryableFailure {
			var raw []byte
			err := tx.QueryRow(ctx, "SELECT payload FROM phebs.evidence_outcome WHERE repo=$1 AND domain=$2", scope.Repository, scope.Domain).Scan(&raw)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return evidenceError(ctx, err)
			}
			if err == nil {
				var prior store.ExtractionDomainOutcome
				if json.Unmarshal(raw, &prior) != nil {
					return errEvidence
				}
				if prior.Generation.Digest == o.Generation.Digest && (prior.Disposition != store.DomainOutcomeRetryableFailure || prior.RunID != "") {
					return store.ErrConflict
				}
			}
		}
		if err := saveOutcome(ctx, tx, o); err != nil {
			return err
		}
		return evidenceChanged(ctx, tx, scope.Repository, scope.Domain, store.ResolverCatalogDeclarationPublication{}, false)
	})
}

func (s *Store) LatestExtractionDomainOutcome(ctx context.Context, scope store.ExtractionScope) (*store.ExtractionDomainOutcome, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	o, err := evidenceOne[store.ExtractionDomainOutcome](ctx, s, "SELECT payload FROM phebs.evidence_outcome WHERE repo=$1 AND domain=$2 AND scope=$3", scope.Repository, scope.Domain, scope.PublicationKey())
	if err != nil {
		return nil, err
	}
	if o.Scope != scope || o.Validate() != nil || o.Generation.Digest != store.ComputeExtractionGenerationDigest(o.Generation) {
		return nil, errEvidence
	}
	return o, nil
}

func (s *Store) CandidateControlRepairNeeded(ctx context.Context, p store.CandidateManifestPublication) (bool, error) {
	if err := p.Validate(true); err != nil {
		return false, err
	}
	rows, err := readRows(ctx, s, errEvidence, "SELECT payload FROM phebs.evidence_outcome WHERE repo=$1 AND repair", decodeEvidence[store.ExtractionDomainOutcome], p.Repository)
	if err != nil {
		return false, err
	}
	for _, o := range rows {
		if matchesControl(o, p) && o.Disposition == store.DomainOutcomeTerminalGenerationRefusal {
			return true, nil
		}
	}
	return false, nil
}

// Declaration authority changes in the same transaction as the run pointer.
// An old catalog must never authenticate a new declaration under the same key.
func evidenceChanged(ctx context.Context, tx pgx.Tx, repo, domain string, d store.ResolverCatalogDeclarationPublication, publishedOutcome bool) error {
	if err := advanceEvidence(ctx, tx, repo); err != nil {
		return err
	}
	if err := evidenceExec(ctx, tx, "DELETE FROM phebs.resolver_declaration WHERE repo=$1 AND domain=$2", repo, domain); err != nil {
		return err
	}
	if d.RunID != "" {
		raw, err := json.Marshal(d)
		if err != nil {
			return errEvidence
		}
		if err := evidenceExec(ctx, tx, "INSERT INTO phebs.resolver_declaration(repo,domain,payload) VALUES($1,$2,$3)", repo, domain, raw); err != nil {
			return err
		}
	}
	catalog, err := catalogs.lookup(ctx, tx, repo)
	if err != nil {
		return err
	}
	changed := publishedOutcome && store.IsContractDomain(domain)
	if catalog != nil {
		for _, prev := range catalog.Declarations {
			if prev.Domain == domain {
				changed = true
			}
		}
	}
	if changed {
		if _, err := catalogs.remove(ctx, tx, repo); err != nil {
			return err
		}
		_, err = enqueueTx(ctx, tx, store.JobResolverCatalog, repo, true, true)
	}
	return err
}

// Keep sealed partitions available for incremental replay across a head
// change. Deleting the repo also revokes the historical replay capability.
func retireEvidence(ctx context.Context, tx pgx.Tx, repo string, deleted bool) error {
	if err := evidenceExec(ctx, tx, `UPDATE phebs.evidence_run SET active=false,seal='',seal_hash=NULL,
 status=CASE WHEN status='published' THEN 'superseded' ELSE 'aborted' END
 WHERE repo=$1 AND ((status='staged' AND ((seal='' AND (binding IS NOT NULL OR active)) OR $2)) OR ($2 AND status='published'))`, repo, deleted); err != nil {
		return err
	}
	if err := evidenceExec(ctx, tx, "DELETE FROM phebs.evidence_attempt WHERE repo=$1 AND ($2 OR run_id IN (SELECT id FROM phebs.evidence_run WHERE repo=$1 AND status='aborted'))", repo, deleted); err != nil {
		return err
	}
	return evidenceExec(ctx, tx, "DELETE FROM phebs.evidence_outcome WHERE repo=$1", repo)
}
