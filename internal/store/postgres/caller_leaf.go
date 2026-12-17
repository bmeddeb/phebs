package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.CallerLeafStore = (*Store)(nil)
var errCaller = errors.New("postgresql caller operation failed")

func callerError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	return failure(ctx, errCaller)
}

func callerMatches(g store.CallerGenerationIdentity, c *store.CandidateManifestPublication, r *store.ResolverCatalogPublication) bool {
	return c != nil && r != nil && c.Repository == g.Repository && r.Repository == g.Repository &&
		c.HeadCommit == g.HeadCommit && r.HeadCommit == g.HeadCommit && c.UnitDigest == g.UnitDigest && r.UnitDigest == g.UnitDigest &&
		c.ManifestDigest == g.CandidateManifestDigest && c.PolicyDigest == g.CandidatePolicyDigest && c.ControlRevision == g.CandidateControlRevision &&
		r.CandidateManifestDigest == g.CandidateManifestDigest && r.DeclarationSetDigest == g.DeclarationSetDigest &&
		r.GenerationDigest == g.ResolverGenerationDigest && r.AuthorityDigest == g.ResolverManifestDigest &&
		r.ControlRevision == g.ResolverControlRevision && r.WriterSchema == g.ResolverWriterSchema
}

// All execution writers and clears lock the parent repository before
// touching a generation. Re-read the lease after any wait on that lock.
// This also prevents an extra pair appearing during admission or publication.
func (s *Store) callerWrite(ctx context.Context, j store.Job, g store.CallerGenerationIdentity, fn func(context.Context, pgx.Tx, *store.Job) error) error {
	if j.Kind != store.JobCallerLeaf || j.Target != g.Repository || (j.Status != store.StatusClaimed && j.Status != store.StatusRunning) {
		return store.ErrLeaseLost
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := checkPublicationRepo(ctx, tx, g.Repository, g.HeadCommit, g.UnitDigest); err != nil {
			return err
		}
		if err := lockTarget(ctx, tx, j.Kind, j.Target); err != nil {
			return err
		}
		owned, err := lockLease(ctx, tx, j, false)
		if errors.Is(err, store.ErrLeaseLost) {
			return store.ErrConflict
		}
		if err != nil {
			return err
		}
		c, err := candidates.lookup(ctx, tx, g.Repository)
		if err != nil {
			return err
		}
		r, err := catalogs.lookup(ctx, tx, g.Repository)
		if err != nil {
			return err
		}
		if !callerMatches(g, c, r) {
			return store.ErrConflict
		}
		return fn(ctx, tx, owned)
	})
}

// Canonical bytes detect duplicate fields and any lossy decoding, including
// an unrecognized writer adding fields to the receipt.
func decodeCaller[T any](raw []byte, value *T) bool {
	if json.Unmarshal(raw, value) != nil {
		return false
	}
	encoded, err := json.Marshal(value)
	return err == nil && bytes.Equal(encoded, raw)
}

// Compare the canonical payloads after rebinding the generation controls
// and the store-owned timestamp. Neither stored receipt is rewritten.
func sameCallerReplay[T store.CallerLeafOutcome | store.CallerGenerationAdmission](stored, retry T) bool {
	left, err := json.Marshal(stored)
	if err != nil {
		return false
	}
	right, err := json.Marshal(retry)
	return err == nil && bytes.Equal(left, right)
}

const outcomeSelect = `SELECT domain,prefix,succeeded,payload FROM phebs.caller_outcome WHERE repo=$1 AND generation=$2`
const orderedOutcomes = outcomeSelect + " ORDER BY domain,prefix LIMIT $3"

func scanOutcome(g store.CallerGenerationIdentity) pgx.RowToFunc[store.CallerLeafOutcome] {
	return func(row pgx.CollectableRow) (store.CallerLeafOutcome, error) {
		var v store.CallerLeafOutcome
		var domain, prefix string
		var succeeded bool
		var raw []byte
		if err := row.Scan(&domain, &prefix, &succeeded, &raw); err != nil {
			return v, err
		}
		if !decodeCaller(raw, &v) || v.ValidateStored() != nil || v.Generation.Digest != g.Digest || v.Generation.Repository != g.Repository ||
			v.Pair.Domain != domain || v.Pair.LeafPrefix != prefix || succeeded != (v.Disposition == store.CallerLeafSucceeded) {
			return v, store.ErrInvalidCallerLeafState
		}
		// The immutable result can be reused after a control-only repair.
		v.Generation = g
		return v, nil
	}
}

func (s *Store) RecordCallerLeafOutcome(ctx context.Context, j store.Job, input store.CallerLeafOutcome) error {
	o, err := input.Prepare()
	if err != nil {
		return store.ErrInvalidCallerLeafState
	}
	g := o.Generation
	return s.callerWrite(ctx, j, g, func(ctx context.Context, tx pgx.Tx, owned *store.Job) error {
		o.RecordedAt = time.Now().UTC()
		raw, err := json.Marshal(o)
		if err != nil {
			return store.ErrInvalidCallerLeafState
		}
		tag, err := tx.Exec(ctx, `INSERT INTO phebs.caller_outcome(repo,generation,domain,prefix,succeeded,payload)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, g.Repository, g.Digest, o.Pair.Domain, o.Pair.LeafPrefix, o.Disposition == store.CallerLeafSucceeded, raw)
		if err != nil {
			return callerError(ctx, err)
		}
		if tag.RowsAffected() == 0 {
			rows, err := tx.Query(ctx, outcomeSelect+" AND domain=$3 AND prefix=$4", g.Repository, g.Digest, o.Pair.Domain, o.Pair.LeafPrefix)
			if err != nil {
				return callerError(ctx, err)
			}
			prev, err := pgx.CollectExactlyOneRow(rows, scanOutcome(g))
			if err != nil {
				return store.ErrInvalidCallerLeafState
			}
			o.RecordedAt = prev.RecordedAt
			if !sameCallerReplay(prev, o) {
				return store.ErrConflict
			}
		}
		_, err = successorTx(ctx, tx, owned, false)
		return err
	})
}

func (s *Store) GetCallerLeafOutcome(ctx context.Context, input store.CallerGenerationIdentity, pair store.CallerLeafPair) (*store.CallerLeafOutcome, error) {
	g, err := input.Prepare()
	if err != nil {
		return nil, err
	}
	p, err := pair.Prepare(g)
	if err != nil {
		return nil, err
	}
	rows, err := readRows(ctx, s, errCaller, outcomeSelect+" AND domain=$3 AND prefix=$4", scanOutcome(g), g.Repository, g.Digest, p.Domain, p.LeafPrefix)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || rows[0].Pair != p {
		return nil, store.ErrNotFound
	}
	return &rows[0], nil
}

func (s *Store) ListCallerLeafOutcomes(ctx context.Context, input store.CallerGenerationIdentity) ([]store.CallerLeafOutcome, error) {
	g, err := input.Prepare()
	if err != nil {
		return nil, err
	}
	rows, err := readRows(ctx, s, errCaller, orderedOutcomes, scanOutcome(g), g.Repository, g.Digest, store.MaxCallerGenerationPairs+1)
	if len(rows) > store.MaxCallerGenerationPairs {
		return nil, store.ErrInvalidCallerLeafState
	}
	return rows, err
}

func callerOutcomes(ctx context.Context, tx pgx.Tx, g store.CallerGenerationIdentity) ([]store.CallerLeafOutcome, error) {
	rows, err := tx.Query(ctx, orderedOutcomes, g.Repository, g.Digest, store.MaxCallerGenerationPairs+1)
	if err != nil {
		return nil, callerError(ctx, err)
	}
	out, err := pgx.CollectRows(rows, scanOutcome(g))
	if err != nil || len(out) > store.MaxCallerGenerationPairs {
		return nil, store.ErrInvalidCallerLeafState
	}
	return out, nil
}

func (s *Store) GetCallerLeafOutcomeProgress(ctx context.Context, input store.CallerGenerationIdentity) (store.CallerLeafOutcomeProgress, error) {
	g, err := input.Prepare()
	if err != nil {
		return store.CallerLeafOutcomeProgress{}, err
	}
	rows, err := readRows(ctx, s, errCaller, `SELECT count(*),count(*) FILTER(WHERE succeeded),count(*) FILTER(WHERE NOT succeeded)
 FROM phebs.caller_outcome WHERE repo=$1 AND generation=$2`, pgx.RowToStructByPos[store.CallerLeafOutcomeProgress], g.Repository, g.Digest)
	if err != nil {
		return store.CallerLeafOutcomeProgress{}, err
	}
	if rows[0].SettledCount > store.MaxCallerGenerationPairs {
		return store.CallerLeafOutcomeProgress{}, store.ErrInvalidCallerLeafState
	}
	return rows[0], nil
}

const admissionSelect = "SELECT generation,payload FROM phebs.caller_admission WHERE repo=$1"

func scanAdmission(repo string) pgx.RowToFunc[store.CallerGenerationAdmission] {
	return func(row pgx.CollectableRow) (store.CallerGenerationAdmission, error) {
		var v store.CallerGenerationAdmission
		var digest string
		var raw []byte
		if err := row.Scan(&digest, &raw); err != nil {
			return v, err
		}
		if !decodeCaller(raw, &v) || v.ValidateStored() != nil || v.Generation.Digest != digest || v.Generation.Repository != repo {
			return v, store.ErrInvalidCallerLeafState
		}
		return v, nil
	}
}

func callerAdmission(ctx context.Context, tx pgx.Tx, g store.CallerGenerationIdentity) (store.CallerGenerationAdmission, error) {
	rows, err := tx.Query(ctx, admissionSelect+" AND generation=$2", g.Repository, g.Digest)
	if err != nil {
		return store.CallerGenerationAdmission{}, callerError(ctx, err)
	}
	a, err := pgx.CollectExactlyOneRow(rows, scanAdmission(g.Repository))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, store.ErrNotFound
	}
	if err != nil {
		return a, store.ErrInvalidCallerLeafState
	}
	a.Generation = g
	return a, nil
}

func (s *Store) RecordCallerGenerationAdmission(ctx context.Context, j store.Job, input store.CallerGenerationAdmission, pairs []store.CallerLeafPair) error {
	g, err := input.Generation.Prepare()
	if err != nil {
		return err
	}
	return s.callerWrite(ctx, j, g, func(ctx context.Context, tx pgx.Tx, _ *store.Job) error {
		outcomes, err := callerOutcomes(ctx, tx, g)
		if err != nil {
			return err
		}
		a, err := input.Prepare(pairs, outcomes)
		if err != nil {
			return store.ErrInvalidCallerLeafState
		}
		prev, err := callerAdmission(ctx, tx, g)
		if err == nil {
			a.RecordedAt = prev.RecordedAt
			// The admission contract treats null and [] as zero refusals.
			if len(a.Refusals) == 0 && len(prev.Refusals) == 0 {
				a.Refusals = prev.Refusals
			}
			if !sameCallerReplay(prev, a) {
				return store.ErrConflict
			}
			return nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		a.RecordedAt = time.Now().UTC()
		raw, err := json.Marshal(a)
		if err != nil {
			return store.ErrInvalidCallerLeafState
		}
		_, err = tx.Exec(ctx, "INSERT INTO phebs.caller_admission(repo,generation,payload) VALUES($1,$2,$3)", g.Repository, g.Digest, raw)
		return callerError(ctx, err)
	})
}

func (s *Store) GetCallerGenerationAdmission(ctx context.Context, input store.CallerGenerationIdentity) (*store.CallerGenerationAdmission, error) {
	g, err := input.Prepare()
	if err != nil {
		return nil, err
	}
	rows, err := readRows(ctx, s, errCaller, admissionSelect+" AND generation=$2", scanAdmission(g.Repository), g.Repository, g.Digest)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, store.ErrNotFound
	}
	rows[0].Generation = g
	return &rows[0], nil
}

func (s *Store) ListCallerGenerationAdmissions(ctx context.Context, repo string) ([]store.CallerGenerationAdmission, error) {
	if err := reponame.Validate(repo); err != nil {
		return nil, err
	}
	rows, err := readRows(ctx, s, errCaller, admissionSelect, scanAdmission(repo), repo)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(a, b store.CallerGenerationAdmission) int {
		if d := a.RecordedAt.Compare(b.RecordedAt); d != 0 {
			return d
		}
		return strings.Compare(a.Generation.Digest, b.Generation.Digest)
	})
	return rows, nil
}
