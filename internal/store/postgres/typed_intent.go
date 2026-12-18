package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
)

// Only administrator intent belongs here. Derived execution state must be
// independently disposable. Preserve the canonical bytes for exact CAS.
const typedIntentSchema = `
CREATE TABLE phebs.typed_index_intent (
 repo text COLLATE "C" PRIMARY KEY REFERENCES phebs.repo(name) ON DELETE CASCADE,
 body bytea NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 24576)
);
GRANT SELECT,INSERT,UPDATE ON phebs.typed_index_intent TO phebs_runtime;
`

type typedRepo struct {
	Incarnation string
	Head        string
	Epoch       int64
	Body        []byte
}

func (r typedRepo) source(repo string) (typedindex.Source, error) {
	return store.TypedSourceForRepo(repo, r.Incarnation, r.Head, r.Epoch)
}

func (s *Store) readTypedRepo(ctx context.Context, repo string, withIntent bool) (typedRepo, error) {
	if reponame.Validate(repo) != nil || len(repo) > 512 {
		return typedRepo{}, typedindex.Invalid
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return typedRepo{}, err
	}
	query := `SELECT incarnation,head,source_epoch,NULL::bytea FROM phebs.repo WHERE name=$1 AND NOT deleting`
	if withIntent {
		query = `SELECT r.incarnation,r.head,r.source_epoch,i.body FROM phebs.repo r
 LEFT JOIN phebs.typed_index_intent i ON i.repo=r.name WHERE r.name=$1 AND NOT r.deleting`
	}
	rows, err := readRows(ctx, s, errRepository, query, pgx.RowToStructByPos[typedRepo], repo)
	if err != nil {
		return typedRepo{}, err
	}
	if len(rows) == 0 {
		return typedRepo{}, store.ErrNotFound
	}
	return rows[0], nil
}

func (s *Store) GetTypedSource(ctx context.Context, repo string) (typedindex.Source, error) {
	r, err := s.readTypedRepo(ctx, repo, false)
	if err != nil {
		return typedindex.Source{}, err
	}
	return r.source(repo)
}

func (s *Store) GetTypedIndexIntent(ctx context.Context, repo string) (store.TypedIndexIntent, error) {
	r, err := s.readTypedRepo(ctx, repo, true)
	if err != nil {
		return store.TypedIndexIntent{}, err
	}
	if _, err := r.source(repo); err != nil {
		return store.TypedIndexIntent{}, err
	}
	if r.Body == nil {
		return store.TypedIndexIntent{}, store.ErrNotFound
	}
	intent, _, err := store.DecodeTypedIndexIntent(ctx, repo, string(r.Body))
	return intent, err
}

func (s *Store) InstallTypedProfile(ctx context.Context, repo string, profile typedindex.Profile, universe string, epoch int64) (store.TypedIndexIntent, error) {
	return s.installTypedProfile(ctx, repo, profile, universe, epoch, nil)
}

func (s *Store) InstallTypedProfileExpectedSource(ctx context.Context, source typedindex.Source, profile typedindex.Profile, universe string, epoch int64) (store.TypedIndexIntent, error) {
	if source.Validate() != nil {
		return store.TypedIndexIntent{}, typedindex.Invalid
	}
	return s.installTypedProfile(ctx, source.Repository, profile, universe, epoch, &source)
}

func (s *Store) installTypedProfile(ctx context.Context, repo string, profile typedindex.Profile, universe string, epoch int64, expected *typedindex.Source) (store.TypedIndexIntent, error) {
	next, body, err := store.EncodeTypedProfileInstall(repo, profile, universe, epoch)
	if err != nil {
		return store.TypedIndexIntent{}, err
	}
	err = s.changeTypedIntent(ctx, repo, func(source typedindex.Source, current store.TypedIndexIntent) (string, error) {
		if (expected != nil && source != *expected) || current.ProfileEpoch != epoch {
			return "", typedindex.Stale
		}
		return body, nil
	})
	if err != nil {
		return store.TypedIndexIntent{}, err
	}
	return next, nil
}

// CancelTypedIndex only changes the matching desire. A replaced request cannot
// cancel its successor and repeating a successful cancellation does no write.
func (s *Store) CancelTypedIndex(ctx context.Context, repo, expected string) error {
	if reponame.Validate(repo) != nil || len(repo) > 512 {
		return typedindex.Invalid
	}
	return s.changeTypedIntent(ctx, repo, func(_ typedindex.Source, current store.TypedIndexIntent) (string, error) {
		return current.CancelDesired(expected)
	})
}

type typedAuthority struct {
	source  typedindex.Source
	epoch   int64
	intent  store.TypedIndexIntent
	profile typedindex.Profile
}

func lockTypedAuthority(ctx context.Context, tx pgx.Tx, repo string) (typedAuthority, error) {
	if reponame.Validate(repo) != nil || len(repo) > 512 {
		return typedAuthority{}, typedindex.Invalid
	}
	// Serialize with HEAD changes, deletion and competing first installs.
	// Read intent in a fresh statement after acquiring the repository lock.
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return typedAuthority{}, err
	}
	var r typedRepo
	err := tx.QueryRow(ctx, `SELECT incarnation,head,source_epoch FROM phebs.repo
 WHERE name=$1 AND NOT deleting FOR NO KEY UPDATE`, repo).Scan(&r.Incarnation, &r.Head, &r.Epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return typedAuthority{}, store.ErrNotFound
	}
	if err != nil {
		return typedAuthority{}, failure(ctx, errRepository)
	}
	source, err := r.source(repo)
	if err != nil {
		return typedAuthority{}, err
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return typedAuthority{}, err
	}
	err = tx.QueryRow(ctx, "SELECT body FROM phebs.typed_index_intent WHERE repo=$1 FOR UPDATE", repo).Scan(&r.Body)
	a := typedAuthority{source: source, epoch: r.Epoch}
	if err == nil {
		a.intent, a.profile, err = store.DecodeTypedIndexIntent(ctx, repo, string(r.Body))
		if err != nil {
			return typedAuthority{}, err
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return typedAuthority{}, failure(ctx, errRepository)
	}
	return a, nil
}

func saveTypedIntent(ctx context.Context, tx pgx.Tx, repo, body string) error {
	if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO phebs.typed_index_intent(repo,body) VALUES($1,$2)
 ON CONFLICT(repo) DO UPDATE SET body=excluded.body`, repo, []byte(body))
	if err != nil {
		return failure(ctx, errRepository)
	}
	return nil
}

func (s *Store) changeTypedIntent(ctx context.Context, repo string, change func(typedindex.Source, store.TypedIndexIntent) (string, error)) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		a, err := lockTypedAuthority(ctx, tx, repo)
		if err != nil {
			return err
		}
		body, err := change(a.source, a.intent)
		if err != nil || body == "" {
			return err
		}
		return saveTypedIntent(ctx, tx, repo, body)
	})
}
