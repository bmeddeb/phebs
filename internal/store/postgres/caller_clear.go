package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func retireCaller(ctx context.Context, tx pgx.Tx, repo, generation string) (bool, error) {
	tag, err := tx.Exec(ctx, "DELETE FROM phebs.caller_publication WHERE repo=$1 AND ($2='' OR generation=$2)", repo, generation)
	return tag.RowsAffected() == 1, callerError(ctx, err)
}

func (s *Store) ClearCallerGenerationPublication(ctx context.Context, repo string) error {
	_, err := s.clearCaller(ctx, repo, "", nil, false)
	return err
}

func (s *Store) ClearCallerGenerationPublicationForGeneration(ctx context.Context, repo, digest string) (bool, error) {
	if !store.ValidCallerGenerationDigest(digest) {
		return false, store.ErrInvalidCallerGenerationPublication
	}
	return s.clearCaller(ctx, repo, digest, nil, false)
}

func (s *Store) ClearCallerLeafOutcome(ctx context.Context, input store.CallerGenerationIdentity, pair store.CallerLeafPair) error {
	g, err := input.Prepare()
	if err != nil {
		return err
	}
	p, err := pair.Prepare(g)
	if err != nil {
		return err
	}
	_, err = s.clearCaller(ctx, g.Repository, g.Digest, &p, true)
	return err
}

func (s *Store) ClearCallerLeafGeneration(ctx context.Context, input store.CallerGenerationIdentity) error {
	g, err := input.Prepare()
	if err != nil {
		return err
	}
	_, err = s.clearCaller(ctx, g.Repository, g.Digest, nil, true)
	return err
}

func (s *Store) ClearAllCallerLeafState(ctx context.Context, repo string) error {
	_, err := s.clearCaller(ctx, repo, "", nil, true)
	return err
}

func (s *Store) clearCaller(ctx context.Context, repo, generation string, pair *store.CallerLeafPair, leaves bool) (bool, error) {
	if err := reponame.Validate(repo); err != nil {
		return false, err
	}
	var removed bool
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := lockPublicationRepo(ctx, tx, repo); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		var err error
		removed, err = retireCaller(ctx, tx, repo, generation)
		if err != nil || !leaves {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM phebs.caller_admission WHERE repo=$1 AND ($2='' OR generation=$2)", repo, generation); err != nil {
			return callerError(ctx, err)
		}
		if pair == nil {
			_, err = tx.Exec(ctx, "DELETE FROM phebs.caller_outcome WHERE repo=$1 AND ($2='' OR generation=$2)", repo, generation)
		} else {
			_, err = tx.Exec(ctx, `DELETE FROM phebs.caller_outcome WHERE repo=$1 AND generation=$2 AND domain=$3 AND prefix=$4
 AND convert_from(payload,'UTF8')::json->'pair'->>'digest'=$5`, repo, generation, pair.Domain, pair.LeafPrefix, pair.PairDigest)
		}
		return callerError(ctx, err)
	})
	return removed && err == nil, err
}

func (s *Store) ClearAllCallerLeafStateForRestore(ctx context.Context) error {
	return s.ClearAllCallerPublicationStateForRestore(ctx)
}

// Offline recovery retires all visibility before discarding execution rows.
// Batching by physical tuple is safe within one DELETE statement.
func (s *Store) ClearAllCallerPublicationStateForRestore(ctx context.Context) error {
	for _, table := range []string{"phebs.caller_publication", "phebs.caller_admission", "phebs.caller_outcome"} {
		for {
			var n int64
			err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, "DELETE FROM "+table+" WHERE ctid IN (SELECT ctid FROM "+table+" LIMIT 256)")
				n = tag.RowsAffected()
				return callerError(ctx, err)
			})
			if err != nil {
				return err
			}
			if n < 256 {
				break
			}
		}
	}
	return nil
}
