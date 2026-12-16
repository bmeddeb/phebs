package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

// Immutable rows. Replacing a candidate deletes its dependent authority,
// even on a control-only repair with an unchanged manifest digest.
const publicationSchema = `
CREATE TABLE phebs.candidate_manifest (
 repo text COLLATE "C" PRIMARY KEY REFERENCES phebs.repo(name) ON DELETE CASCADE,
 payload bytea NOT NULL
);
CREATE TABLE phebs.resolver_catalog (
 repo text COLLATE "C" PRIMARY KEY REFERENCES phebs.candidate_manifest(repo) ON DELETE CASCADE,
 payload bytea NOT NULL
);
CREATE TABLE phebs.resolver_declaration (
 repo text COLLATE "C" REFERENCES phebs.candidate_manifest(repo) ON DELETE CASCADE,
 domain text COLLATE "C" NOT NULL, payload bytea NOT NULL,
 PRIMARY KEY(repo,domain)
);
GRANT SELECT,INSERT,DELETE ON phebs.candidate_manifest,phebs.resolver_catalog,phebs.resolver_declaration TO phebs_runtime`

var errPublication = errors.New("postgresql publication operation failed")

type publicationTable[T interface{ Validate(bool) error }] struct {
	table      string
	invalid    error
	repository func(T) string
}

var candidates = publicationTable[store.CandidateManifestPublication]{
	"phebs.candidate_manifest", store.ErrInvalidCandidateManifestPublication,
	func(p store.CandidateManifestPublication) string { return p.Repository },
}
var catalogs = publicationTable[store.ResolverCatalogPublication]{
	"phebs.resolver_catalog", store.ErrInvalidResolverCatalogPublication,
	func(p store.ResolverCatalogPublication) string { return p.Repository },
}

// Store canonical Go JSON bytes as bytea. A decoder that merely accepts
// equivalent JSON would silently accept unknown or duplicate fields.
func (t publicationTable[T]) decode(repo string, raw []byte) (*T, error) {
	var p T
	if json.Unmarshal(raw, &p) != nil || t.repository(p) != repo || p.Validate(true) != nil {
		return nil, t.invalid
	}
	canonical, err := json.Marshal(p)
	if err != nil || !bytes.Equal(canonical, raw) {
		return nil, t.invalid
	}
	return &p, nil
}

func (t publicationTable[T]) insert(ctx context.Context, tx pgx.Tx, p T) error {
	raw, err := json.Marshal(p)
	if err != nil || p.Validate(true) != nil {
		return t.invalid
	}
	if _, err = tx.Exec(ctx, "INSERT INTO "+t.table+" (repo,payload) VALUES ($1,$2)", t.repository(p), raw); err != nil {
		return failure(ctx, errPublication)
	}
	return nil
}

// All writers hold the parent repo lock before inspecting either pointer.
func (t publicationTable[T]) lookup(ctx context.Context, tx pgx.Tx, repo string) (*T, error) {
	var raw []byte
	err := tx.QueryRow(ctx, "SELECT payload FROM "+t.table+" WHERE repo=$1", repo).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, failure(ctx, errPublication)
	}
	return t.decode(repo, raw)
}

func (t publicationTable[T]) remove(ctx context.Context, tx pgx.Tx, repo string) (bool, error) {
	tag, err := tx.Exec(ctx, "DELETE FROM "+t.table+" WHERE repo=$1", repo)
	if err != nil {
		return false, failure(ctx, errPublication)
	}
	return tag.RowsAffected() != 0, nil
}

type publicationRow struct {
	Repo    string
	Payload []byte
}

func (t publicationTable[T]) list(ctx context.Context, s *Store, repo string) ([]T, error) {
	query := "SELECT repo,payload FROM " + t.table
	var args []any
	if repo != "" {
		query += " WHERE repo=$1"
		args = append(args, repo)
	}
	rows, err := readRows(ctx, s, errPublication, query+" ORDER BY repo", pgx.RowToStructByPos[publicationRow], args...)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(rows))
	for _, r := range rows {
		p, err := t.decode(r.Repo, r.Payload)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, nil
}

func (t publicationTable[T]) get(ctx context.Context, s *Store, repo string) (*T, error) {
	if err := reponame.Validate(repo); err != nil {
		return nil, err
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return nil, err
	}
	rows, err := t.list(ctx, s, repo)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, store.ErrNotFound
	}
	return &rows[0], nil
}

// Offline restore clears derived state in bounded batches without fanout.
func (t publicationTable[T]) clearAll(ctx context.Context, s *Store) error {
	for {
		var count int64
		err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
			query := "DELETE FROM " + t.table + " WHERE repo IN (SELECT repo FROM " + t.table + " ORDER BY repo LIMIT 256)"
			if t.table == candidates.table {
				// A restored pointer must never inherit a pre-restore outcome.
				query = "WITH retired AS (" + query + " RETURNING repo), cleared AS (DELETE FROM phebs.evidence_outcome WHERE repo IN (SELECT repo FROM retired)) SELECT repo FROM retired"
			}
			tag, err := tx.Exec(ctx, query)
			if err != nil {
				return failure(ctx, errPublication)
			}
			count = tag.RowsAffected()
			return nil
		})
		if err != nil || count < 256 {
			return err
		}
	}
}

func lockPublicationRepo(ctx context.Context, tx pgx.Tx, repo string) (store.Repo, error) {
	return scanRepo(tx.QueryRow(ctx, "SELECT "+repoColumns+" FROM phebs.repo r WHERE name=$1 FOR NO KEY UPDATE", repo))
}

func checkPublicationRepo(ctx context.Context, tx pgx.Tx, repo, head, unit string) error {
	r, err := lockPublicationRepo(ctx, tx, repo)
	if errors.Is(err, store.ErrNotFound) {
		return store.ErrConflict
	}
	if err != nil {
		return err
	}
	digest := ""
	if r.IndexedAnalysisUnit != nil {
		digest = r.IndexedAnalysisUnit.Digest
	}
	if r.Deleting || r.IndexedCommitHash != head || digest != unit {
		return store.ErrConflict
	}
	return nil
}

func (s *Store) GetCandidateManifestPublication(ctx context.Context, repo string) (*store.CandidateManifestPublication, error) {
	return candidates.get(ctx, s, repo)
}

func (s *Store) ListCandidateManifestPublications(ctx context.Context) ([]store.CandidateManifestPublication, error) {
	return candidates.list(ctx, s, "")
}

func (s *Store) ClearAllCandidateManifestPublications(ctx context.Context) error {
	return candidates.clearAll(ctx, s)
}

func (s *Store) PublishCandidateManifest(ctx context.Context, p store.CandidateManifestPublication) error {
	if err := p.Validate(false); err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := checkPublicationRepo(ctx, tx, p.Repository, p.HeadCommit, p.UnitDigest); err != nil {
			return err
		}
		old, err := candidates.lookup(ctx, tx, p.Repository)
		if err != nil {
			return err
		}
		same := old != nil && old.HeadCommit == p.HeadCommit && old.UnitDigest == p.UnitDigest && old.PolicyDigest == p.PolicyDigest
		if same && (old.ManifestDigest != p.ManifestDigest || old.GenerationDigest != p.GenerationDigest || old.ManifestPath != p.ManifestPath) {
			return store.ErrConflict
		}
		var revision uint64
		if old != nil {
			revision = old.ControlRevision
		}
		// A retry carries zero or the committed revision. Only an explicit
		// next revision repairs the controls of an otherwise identical pointer.
		replace := !same || (p.ControlRevision != 0 && p.ControlRevision != revision)
		if replace {
			if err := retireEvidence(ctx, tx, p.Repository, false); err != nil {
				return err
			}
			if err := evidenceExec(ctx, tx, `WITH retired AS (
 UPDATE phebs.evidence_run SET status='superseded'
 WHERE repo=$1 AND head=$2 AND unit=$3 AND status='published' AND candidate<>'' AND candidate<>$4
 RETURNING id
 )
 DELETE FROM phebs.evidence_attempt a USING retired r WHERE a.run_id=r.id`, p.Repository, p.HeadCommit, p.UnitDigest, p.ManifestDigest); err != nil {
				return err
			}
			if revision == ^uint64(0) || (p.ControlRevision != 0 && p.ControlRevision != revision+1) {
				return store.ErrConflict
			}
			if old != nil {
				if _, err := candidates.remove(ctx, tx, p.Repository); err != nil {
					return err
				}
			}
			p.ControlRevision = revision + 1
			p.PublishedAt = time.Now().UTC()
			if err := candidates.insert(ctx, tx, p); err != nil {
				return err
			}
			if !same {
				if err := advanceEvidence(ctx, tx, p.Repository); err != nil {
					return err
				}
			}
		}
		if _, err := enqueueTx(ctx, tx, store.JobExtract, p.Repository, false, true); err != nil {
			return err
		}
		_, err = enqueueTx(ctx, tx, store.JobResolverCatalog, p.Repository, replace, true)
		return err
	})
}

func advanceEvidence(ctx context.Context, tx pgx.Tx, repo string) error {
	if _, err := tx.Exec(ctx, "UPDATE phebs.repo SET evidence_revision=evidence_revision+1 WHERE name=$1", repo); err != nil {
		return failure(ctx, errPublication)
	}
	return nil
}

func (s *Store) ClearCandidateManifestPublication(ctx context.Context, repo string) error {
	if err := reponame.Validate(repo); err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockPublicationRepo(ctx, tx, repo); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		return retireCandidate(ctx, tx, repo, true)
	})
}

// An index transition already advances the evidence revision. A standalone
// clear advances it only if a candidate actually existed.
func retireCandidate(ctx context.Context, tx pgx.Tx, repo string, standalone bool) error {
	if err := retireEvidence(ctx, tx, repo, false); err != nil {
		return err
	}
	retired, err := catalogs.remove(ctx, tx, repo)
	if err != nil {
		return err
	}
	removed, err := candidates.remove(ctx, tx, repo)
	if err != nil {
		return err
	}
	if standalone && removed {
		if err := advanceEvidence(ctx, tx, repo); err != nil {
			return err
		}
	}
	if retired {
		_, err = enqueueTx(ctx, tx, store.JobResolverCatalog, repo, true, true)
	}
	return err
}
