package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/bmeddeb/phebs/internal/callerpublicationid"
	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.CallerGenerationPublicationStore = (*Store)(nil)

func callerDigest(raw []byte) string {
	hash := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(hash[:])
}

// A retry must describe the same immutable manifest and the same controls.
// The timestamp is informational. The incarnation distinguishes recreation.
func sameCaller(a, b store.CallerGenerationPublicationSummary) bool {
	a.PublishedAt, b.PublishedAt = time.Time{}, time.Time{}
	return a == b
}

func (s *Store) PublishCallerGeneration(ctx context.Context, j store.Job, input store.CallerGenerationPublication) error {
	g, err := input.Generation.Prepare()
	if err != nil {
		return err
	}
	return s.callerWrite(ctx, j, g, func(ctx context.Context, tx pgx.Tx, owned *store.Job) error {
		admission, err := callerAdmission(ctx, tx, g)
		if err != nil {
			return err
		}
		outcomes, err := callerOutcomes(ctx, tx, g)
		if err != nil {
			return err
		}
		p, err := input.Prepare(admission, outcomes)
		if err != nil {
			return store.ErrInvalidCallerGenerationPublication
		}
		pairs, err := json.Marshal(p.Pairs)
		if err != nil {
			return store.ErrInvalidCallerGenerationPublication
		}
		p.PairPayloadDigest = callerDigest(pairs)
		var previous, stored []byte
		var revision int64
		err = tx.QueryRow(ctx, `SELECT r.caller_revision,p.summary,p.pairs FROM phebs.repo r
 LEFT JOIN phebs.caller_publication p ON p.repo=r.name WHERE r.name=$1`, g.Repository).Scan(&revision, &previous, &stored)
		if err != nil {
			return callerError(ctx, err)
		}
		if previous != nil {
			var old store.CallerGenerationPublicationSummary
			if !decodeCaller(previous, &old) || old.ValidateStored() != nil || old.Generation.Repository != g.Repository || old.PublicationRevision != uint64(revision) {
				return store.ErrInvalidCallerGenerationPublication
			}
			if old.Generation.Digest == g.Digest {
				proposed := p.Summary()
				proposed.PublicationRevision, proposed.PublicationIncarnation = old.PublicationRevision, old.PublicationIncarnation
				if !sameCaller(proposed, old) || !bytes.Equal(pairs, stored) {
					return store.ErrConflict
				}
				return nil
			}
		}
		if err := reserveCallerCapacity(ctx, tx, p); err != nil {
			return err
		}
		var nonce [32]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return errCaller
		}
		p.PublicationIncarnation = callerDigest(append(nonce[:], owned.ID+"\x00"+owned.LeaseToken...))
		p.PublishedAt = time.Now().UTC()
		if err := tx.QueryRow(ctx, "UPDATE phebs.repo SET caller_revision=caller_revision+1 WHERE name=$1 RETURNING caller_revision", g.Repository).Scan(&p.PublicationRevision); err != nil {
			return callerError(ctx, err)
		}
		summary, err := json.Marshal(p.Summary())
		if err != nil {
			return errCaller
		}
		_, err = tx.Exec(ctx, `INSERT INTO phebs.caller_publication(repo,generation,pair_count,canonical_bytes,summary,pairs)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(repo) DO UPDATE SET generation=excluded.generation,
 pair_count=excluded.pair_count,canonical_bytes=excluded.canonical_bytes,summary=excluded.summary,pairs=excluded.pairs`,
			g.Repository, g.Digest, p.PairCount, p.CanonicalBytes, summary, pairs)
		return callerError(ctx, err)
	})
}

// Only writers growing or replacing the installation set need this lock.
// Count in a fresh statement after waiting, excluding the replaced pointer.
func reserveCallerCapacity(ctx context.Context, tx pgx.Tx, p store.CallerGenerationPublication) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(72844081)"); err != nil {
		return callerError(ctx, err)
	}
	var ok bool
	err := tx.QueryRow(ctx, `SELECT count(*)<$2 AND count(*)+coalesce(sum(pair_count),0)+$3::bigint+1<=$4
 AND coalesce(sum(canonical_bytes),0)+$5::bigint<=$6::bigint
 FROM phebs.caller_publication WHERE repo<>$1`, p.Generation.Repository, store.MaxCallerPublicationRepositories,
		p.PairCount, callerpublicationid.InstallationPublicationRefs, p.CanonicalBytes, callerpublicationid.InstallationCanonicalBytes).Scan(&ok)
	if err != nil {
		return callerError(ctx, err)
	}
	if !ok {
		return store.ErrConflict
	}
	return nil
}

const callerColumns = "p.repo,p.generation,p.pair_count,p.canonical_bytes,p.summary"

type callerPointer struct {
	Repo, Generation string
	PairCount        int
	CanonicalBytes   int64
	Summary          []byte
}

func (ptr callerPointer) parse() (store.CallerGenerationPublicationSummary, error) {
	var summary store.CallerGenerationPublicationSummary
	if !decodeCaller(ptr.Summary, &summary) || summary.ValidateStored() != nil ||
		summary.Generation.Repository != ptr.Repo || summary.Generation.Digest != ptr.Generation ||
		summary.PairCount != ptr.PairCount || summary.CanonicalBytes != ptr.CanonicalBytes {
		return store.CallerGenerationPublicationSummary{}, store.ErrInvalidCallerGenerationPublication
	}
	return summary, nil
}

func (s *Store) GetCallerGenerationPublication(ctx context.Context, repo string) (*store.CallerGenerationPublication, error) {
	if err := reponame.Validate(repo); err != nil {
		return nil, err
	}
	type full struct {
		callerPointer
		Pairs []byte
	}
	rows, err := readRows(ctx, s, errCaller, "SELECT "+callerColumns+",p.pairs FROM phebs.caller_publication p WHERE p.repo=$1", pgx.RowToStructByPos[full], repo)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, store.ErrNotFound
	}
	r := rows[0]
	summary, err := r.parse()
	if err != nil {
		return nil, err
	}
	var p store.CallerGenerationPublication
	if callerDigest(r.Pairs) != summary.PairPayloadDigest || json.Unmarshal(r.Summary, &p) != nil ||
		!decodeCaller(r.Pairs, &p.Pairs) || p.ValidateStored() != nil || p.Summary() != summary {
		return nil, store.ErrInvalidCallerGenerationPublication
	}
	return &p, nil
}

func (s *Store) callerSummaries(ctx context.Context, repo string) ([]store.CallerGenerationPublicationSummary, error) {
	rows, err := readRows(ctx, s, errCaller, "SELECT "+callerColumns+` FROM phebs.caller_publication p
 WHERE ($1='' OR p.repo=$1) ORDER BY p.repo LIMIT $2`, pgx.RowToStructByPos[callerPointer], repo, store.MaxCallerPublicationRepositories+1)
	if err != nil {
		return nil, err
	}
	if len(rows) > store.MaxCallerPublicationRepositories {
		return nil, store.ErrResultLimit
	}
	out := make([]store.CallerGenerationPublicationSummary, len(rows))
	for i, r := range rows {
		out[i], err = r.parse()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) GetCallerGenerationPublicationSummary(ctx context.Context, repo string) (*store.CallerGenerationPublicationSummary, error) {
	if err := reponame.Validate(repo); err != nil {
		return nil, err
	}
	rows, err := s.callerSummaries(ctx, repo)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, store.ErrNotFound
	}
	return &rows[0], nil
}

func (s *Store) ListCallerGenerationPublicationSummaries(ctx context.Context) ([]store.CallerGenerationPublicationSummary, error) {
	return s.callerSummaries(ctx, "")
}

func (s *Store) CallerGenerationPublicationCurrent(ctx context.Context, p store.CallerGenerationPublication) (bool, error) {
	if err := p.ValidateStored(); err != nil {
		return false, err
	}
	pairs, err := json.Marshal(p.Pairs)
	if err != nil || callerDigest(pairs) != p.PairPayloadDigest {
		return false, nil
	}
	return s.callerCurrent(ctx, []store.CallerGenerationPublicationSummary{p.Summary()}, true)
}

func (s *Store) CallerGenerationPublicationSummaryCurrent(ctx context.Context, p store.CallerGenerationPublicationSummary) (bool, error) {
	return s.callerCurrent(ctx, []store.CallerGenerationPublicationSummary{p}, true)
}

func (s *Store) CallerGenerationPublicationSummaryAuthorityCurrent(ctx context.Context, p store.CallerGenerationPublicationSummary) (bool, error) {
	return s.callerCurrent(ctx, []store.CallerGenerationPublicationSummary{p}, false)
}

func (s *Store) CallerGenerationPublicationSummariesAuthorityCurrent(ctx context.Context, ps []store.CallerGenerationPublicationSummary) (bool, error) {
	return s.callerCurrent(ctx, ps, false)
}

// Check both sides of a comparison in one snapshot. Cold reads authenticate
// the pair bytes server-side. Warm reads use the previously verified digest.
func (s *Store) callerCurrent(ctx context.Context, ps []store.CallerGenerationPublicationSummary, exact bool) (bool, error) {
	if len(ps) < 1 || len(ps) > 2 {
		return false, store.ErrInvalidCallerGenerationPublication
	}
	repos := make([]string, len(ps))
	for i, p := range ps {
		if err := p.ValidateStored(); err != nil {
			return false, err
		}
		repos[i] = p.Generation.Repository
	}
	type authority struct {
		callerPointer
		Revision           uint64
		Candidate, Catalog []byte
		Digest             string
	}
	rows, err := readRows(ctx, s, errCaller, "SELECT "+callerColumns+`,r.caller_revision,c.payload,d.payload,
 CASE WHEN $2 THEN 'sha256:'||encode(sha256(p.pairs),'hex') ELSE '' END
 FROM phebs.caller_publication p JOIN phebs.repo r ON p.repo=r.name
 JOIN phebs.candidate_manifest c ON c.repo=p.repo JOIN phebs.resolver_catalog d ON d.repo=p.repo
 WHERE p.repo=ANY($1) AND NOT r.deleting AND r.head=convert_from(p.summary,'UTF8')::json->'generation'->>'head_commit'
 AND coalesce(convert_from(r.analysis_unit,'UTF8')::json->>'digest','')=convert_from(p.summary,'UTF8')::json->'generation'->>'unit_digest'`,
		pgx.RowToStructByPos[authority], repos, exact)
	if err != nil {
		return false, err
	}
	for _, p := range ps {
		found := false
		for _, r := range rows {
			if r.Repo != p.Generation.Repository {
				continue
			}
			q, err := r.parse()
			if err != nil {
				return false, err
			}
			c, err := candidates.decode(r.Repo, r.Candidate)
			if err != nil {
				return false, err
			}
			d, err := catalogs.decode(r.Repo, r.Catalog)
			if err != nil {
				return false, err
			}
			found = sameCaller(q, p) && r.Revision == p.PublicationRevision && callerMatches(p.Generation, c, d) && (!exact || r.Digest == p.PairPayloadDigest)
		}
		if !found {
			return false, nil
		}
	}
	return true, nil
}

func (s *Store) ListCallerPublicationRepositoriesPage(ctx context.Context, after string, limit int) ([]string, error) {
	if (after != "" && reponame.Validate(after) != nil) || limit < 1 || limit > store.MaxCallerPublicationRepositoryPage {
		return nil, errCaller
	}
	return readRows(ctx, s, errCaller, "SELECT name FROM phebs.repo WHERE name>$1 AND head<>'' AND NOT deleting ORDER BY name LIMIT $2", pgx.RowTo[string], after, limit)
}

func (s *Store) CallerPublicationRepositoryEligible(ctx context.Context, repo string) (bool, error) {
	if err := reponame.Validate(repo); err != nil {
		return false, err
	}
	rows, err := readRows(ctx, s, errCaller, "SELECT EXISTS(SELECT FROM phebs.repo WHERE name=$1 AND head<>'' AND NOT deleting)", pgx.RowTo[bool], repo)
	if err != nil {
		return false, err
	}
	return rows[0], nil
}
