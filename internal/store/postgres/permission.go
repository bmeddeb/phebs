package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var _ store.PermissionStore = (*Store)(nil)

const permissionSchema = `
CREATE TABLE phebs.repo_permission (
 repo text COLLATE "C" NOT NULL REFERENCES phebs.repo(name) ON DELETE CASCADE,
 identity text COLLATE "C" NOT NULL,
 PRIMARY KEY (repo, identity)
);
CREATE INDEX permission_identity ON phebs.repo_permission(identity, repo);
GRANT SELECT, INSERT, DELETE ON phebs.repo_permission TO phebs_runtime`

func (s *Store) SetRepoPermissions(ctx context.Context, repo string, identities []string) error {
	if repo == "" {
		return errRepository
	}
	grants := store.NormalizePermissionIdentities(identities)
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// Serialize replacements and deletion, including empty sets, without
		// blocking the key-share lock taken by a new job's foreign key.
		var name string
		err := tx.QueryRow(ctx, "SELECT name FROM phebs.repo WHERE name=$1 FOR NO KEY UPDATE", repo).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			if len(grants) == 0 {
				return nil
			}
			return store.ErrNotFound
		}
		if err != nil {
			return failure(ctx, errRepository)
		}
		// Use a new statement after the lock wait to see the previous
		// writer's commit. The C collation matches Go's byte ordering.
		var current []string
		if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT identity FROM phebs.repo_permission
            WHERE repo=$1 ORDER BY identity)`, repo).Scan(&current); err != nil {
			return failure(ctx, errRepository)
		}
		if slices.Equal(current, grants) {
			return nil
		}
		if _, err := tx.Exec(ctx, "DELETE FROM phebs.repo_permission WHERE repo=$1", repo); err != nil {
			return failure(ctx, errRepository)
		}
		if len(grants) > 0 {
			if _, err := tx.Exec(ctx, "INSERT INTO phebs.repo_permission(repo,identity) SELECT $1,unnest($2::text[])", repo, grants); err != nil {
				return failure(ctx, errRepository)
			}
		}
		return nil
	})
}

func (s *Store) DeleteRepoPermissions(ctx context.Context, repo string) error {
	return s.SetRepoPermissions(ctx, repo, nil)
}

func (s *Store) ListPermittedRepos(ctx context.Context, identities []string) ([]string, error) {
	if len(identities) == 0 {
		return nil, nil
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return nil, err
	}
	// Match the reference store: only writes trim whitespace.
	keys := make([]string, len(identities))
	for i, id := range identities {
		keys[i] = strings.ToLower(id)
	}
	// Check the session after the statement. A ping before reading cannot
	// detect takeover during collection, even if the old pool is healthy.
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if s.owner.ctx.Err() != nil {
		return nil, ErrOwnerLost
	}
	names, err := collectRows(ctx, s, errRepository, `SELECT DISTINCT repo FROM phebs.repo_permission
		WHERE identity = ANY($1::text[]) ORDER BY repo`, pgx.RowTo[string], keys)
	if err != nil {
		return nil, err
	}
	if err := s.Ready(ctx); err != nil {
		return nil, err
	}
	return names, nil
}
