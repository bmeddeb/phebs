package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func (s *Store) PublishPartitionedExtractionDomain(ctx context.Context, p store.PartitionedExtractionDomain) error {
	return s.publishRoot(ctx, p, false)
}

func (s *Store) PublishPartitionedExtractionDomainRefusal(ctx context.Context, p store.PartitionedExtractionDomain) error {
	return s.publishRoot(ctx, p, true)
}

func (s *Store) publishRoot(ctx context.Context, p store.PartitionedExtractionDomain, refusal bool) error {
	if err := p.Validate(); err != nil {
		return err
	}
	disposition := p.Disposition()
	if disposition == "retryable" || (disposition != "" && (disposition == "terminal_refusal") != refusal) {
		return store.ErrConflict
	}
	// The rollback floor belongs to the pointer, never to the immutable seal.
	p.PriorRunID, p.PriorPlanDigest, p.PriorRootDigest = "", "", ""
	content, err := json.Marshal(p)
	if err != nil {
		return errEvidence
	}
	digest := sha256.Sum256(content)
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		r, err := publicationRun(ctx, tx, p.RunID)
		if err != nil {
			return err
		}
		if r.Repo != p.Repository || r.Domain != p.Domain || r.PartitionPlanDigest != p.PlanDigest || r.PartitionCandidateDigest != p.CandidateDigest || (!r.PartitionActive && !r.PartitionSealed) {
			return store.ErrConflict
		}
		candidate, err := candidates.lookup(ctx, tx, r.Repo)
		if err != nil {
			return err
		}
		if candidate == nil || candidate.HeadCommit != r.Commit || candidate.UnitDigest != r.UnitDigest || candidate.ManifestDigest != p.CandidateDigest {
			return store.ErrConflict
		}
		if p.Facts > r.totals.facts || p.Rows > r.totals.rows || p.References > r.totals.refs || (!refusal && (p.Facts != r.totals.facts || p.Rows != r.totals.rows || p.References != r.totals.refs)) {
			return store.ErrConflict
		}
		if err := verifyEvidence(ctx, tx, r, nil); err != nil {
			return err
		}
		if r.PartitionSealed {
			// The retained seal still admits read-only replay after candidate
			// repair. It cannot publish again under a different control revision.
			current, err := json.Marshal(candidate)
			if err != nil || !bytes.Equal(current, r.binding) {
				return store.ErrConflict
			}
			if r.seal != p.RootDigest || !bytes.Equal(r.sealHash, digest[:]) || r.refused != refusal {
				return store.ErrConflict
			}
		} else if err := evidenceExec(ctx, tx, "UPDATE phebs.evidence_run SET active=false,seal=$2,seal_hash=$3,refused=$4 WHERE id=$1", p.RunID, p.RootDigest, digest[:], refusal); err != nil {
			return err
		}
		var raw []byte
		err = tx.QueryRow(ctx, "SELECT projection FROM phebs.evidence_root WHERE repo=$1 AND domain=$2", r.Repo, r.Domain).Scan(&raw)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return evidenceError(ctx, err)
		}
		if err == nil {
			var old store.PartitionedExtractionDomainReference
			if json.Unmarshal(raw, &old) != nil {
				return errEvidence
			}
			if old.RunID == p.RunID {
				return nil
			}
			p.PriorRunID, p.PriorPlanDigest, p.PriorRootDigest = old.RunID, old.PlanDigest, old.RootDigest
		}
		payload, err := json.Marshal(p)
		if err != nil {
			return errEvidence
		}
		projection, err := json.Marshal(store.PartitionedExtractionDomainReference{
			Schema: p.Schema, Repository: p.Repository, Domain: p.Domain, RunID: p.RunID, PlanDigest: p.PlanDigest, RootDigest: p.RootDigest,
			CandidateDigest: p.CandidateDigest, SourceDigest: p.SourceDigest, ObservationDigest: p.ObservationDigest, Disposition: disposition})
		if err != nil {
			return errEvidence
		}
		if err := evidenceExec(ctx, tx, `INSERT INTO phebs.evidence_root(repo,domain,run_id,prior,projection,payload)
 VALUES($1,$2,$3,nullif($4,''),$5,$6) ON CONFLICT(repo,domain) DO UPDATE SET run_id=excluded.run_id,
 prior=excluded.prior,projection=excluded.projection,payload=excluded.payload`, r.Repo, r.Domain, r.ID, p.PriorRunID, projection, payload); err != nil {
			return err
		}
		if err := evidenceExec(ctx, tx, "DELETE FROM phebs.evidence_outcome WHERE repo=$1 AND domain=$2", r.Repo, r.Domain); err != nil {
			return err
		}
		var d store.ResolverCatalogDeclarationPublication
		if !refusal {
			d = store.ResolverCatalogDeclarationPublication{Domain: r.Domain, RunID: r.ID, GenerationDigest: p.RootDigest, AuthoritySchema: p.Schema, PlanDigest: p.PlanDigest, RootDigest: p.RootDigest}
		}
		return evidenceChanged(ctx, tx, r.Repo, r.Domain, d)
	})
}

func (s *Store) GetPartitionedExtractionDomain(ctx context.Context, repo, domain string) (*store.PartitionedExtractionDomain, error) {
	p, err := evidenceOne[store.PartitionedExtractionDomain](ctx, s, "SELECT payload FROM phebs.evidence_root WHERE repo=$1 AND domain=$2", repo, domain)
	if err != nil {
		return nil, err
	}
	if p.Repository != repo || p.Domain != domain || p.Validate() != nil {
		return nil, errEvidence
	}
	return p, nil
}

func (s *Store) GetPartitionedExtractionDomainReference(ctx context.Context, repo, domain string) (store.PartitionedExtractionDomainReference, error) {
	p, err := evidenceOne[store.PartitionedExtractionDomainReference](ctx, s, "SELECT projection FROM phebs.evidence_root WHERE repo=$1 AND domain=$2", repo, domain)
	if err != nil {
		return store.PartitionedExtractionDomainReference{}, err
	}
	if !p.Valid(repo, domain) {
		return store.PartitionedExtractionDomainReference{}, errEvidence
	}
	return *p, nil
}

func (s *Store) GetPartitionedExtractionReplayRoot(ctx context.Context, repo, domain, id string) (string, string, error) {
	type pair struct{ Plan, Root string }
	rows, err := readRows(ctx, s, errEvidence, `SELECT plan,seal FROM phebs.evidence_run WHERE repo=$1 AND domain=$2 AND id=$3 AND status='staged' AND seal<>''`, pgx.RowToStructByPos[pair], repo, domain, id)
	if err != nil {
		return "", "", err
	}
	if len(rows) != 1 {
		return "", "", store.ErrNotFound
	}
	return rows[0].Plan, rows[0].Root, nil
}

func (s *Store) ReleaseOneUnrootedPartitionRun(ctx context.Context) (bool, error) {
	var released bool
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `
 SELECT id FROM phebs.evidence_run r WHERE seal<>''
 AND NOT EXISTS(SELECT FROM phebs.evidence_pin WHERE run_id=r.id)
 AND NOT EXISTS(SELECT FROM phebs.evidence_root WHERE run_id=r.id OR prior=r.id)
 ORDER BY started,id LIMIT 1 FOR UPDATE`).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return evidenceError(ctx, err)
		}
		if keep, err := protectedEvidence(ctx, tx, id); keep || err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "UPDATE phebs.evidence_run SET seal='',seal_hash=NULL,status='aborted' WHERE id=$1", id)
		released = tag.RowsAffected() == 1
		return evidenceError(ctx, err)
	})
	return released && err == nil, err
}
