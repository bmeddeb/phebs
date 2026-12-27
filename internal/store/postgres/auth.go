package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var _ store.AuthStore = (*Store)(nil)

const authSchema = `
CREATE TABLE phebs.auth_setup (
 singleton boolean PRIMARY KEY CHECK (singleton), completed_at bigint[]
);
INSERT INTO phebs.auth_setup VALUES (true,NULL);
CREATE TABLE phebs.auth_user (
 id text COLLATE "C" PRIMARY KEY, email text NOT NULL,
 normalized_email text COLLATE "C" NOT NULL UNIQUE, display_name text NOT NULL,
 password_hash text NOT NULL, oidc_issuer text COLLATE "C", oidc_subject text COLLATE "C",
 is_admin boolean NOT NULL, disabled boolean NOT NULL DEFAULT false,
 created_at bigint[] NOT NULL, updated_at bigint[] NOT NULL, last_login_at bigint[],
 CHECK ((oidc_issuer IS NULL) = (oidc_subject IS NULL)),
 UNIQUE(oidc_issuer,oidc_subject)
);
CREATE UNIQUE INDEX auth_admin ON phebs.auth_user(is_admin) WHERE is_admin;
CREATE TABLE phebs.api_key (
 id text COLLATE "C" PRIMARY KEY, user_id text COLLATE "C" NOT NULL,
 name text NOT NULL, prefix text NOT NULL, hash text COLLATE "C" NOT NULL UNIQUE,
 capabilities text[] NOT NULL DEFAULT '{}' CHECK (cardinality(capabilities)=0),
 created_at bigint[] NOT NULL, last_used_at bigint[], expires_at bigint[], revoked_at bigint[]
);
CREATE INDEX active_user_keys ON phebs.api_key(user_id,created_at DESC,id) WHERE revoked_at IS NULL;
CREATE TABLE phebs.auth_session (
 token_hash text COLLATE "C" PRIMARY KEY, data bytea NOT NULL, expiry bigint[] NOT NULL,
 CHECK (array_dims(expiry) IS NOT DISTINCT FROM '[1:2]' AND expiry[1] IS NOT NULL
        AND expiry[2] IS NOT NULL AND expiry[2] BETWEEN 0 AND 999999999)
);
CREATE INDEX session_expiry ON phebs.auth_session(expiry);
GRANT SELECT,UPDATE(completed_at) ON phebs.auth_setup TO phebs_runtime;
GRANT SELECT,INSERT,UPDATE(display_name,updated_at,last_login_at) ON phebs.auth_user TO phebs_runtime;
GRANT SELECT,INSERT,DELETE,UPDATE(user_id,name,prefix,hash,capabilities,last_used_at,revoked_at)
 ON phebs.api_key TO phebs_runtime;
GRANT SELECT,INSERT,DELETE,UPDATE(data,expiry) ON phebs.auth_session TO phebs_runtime`

var errAuth = errors.New("postgresql authentication operation failed")

// Never expose driver details (including unique constraint values) to callers.
func authError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var dbErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return failure(ctx, store.ErrNotFound)
	case errors.As(err, &dbErr) && dbErr.Code == "23505":
		return failure(ctx, store.ErrConflict)
	default:
		return failure(ctx, errAuth)
	}
}

func (s *Store) authRead(ctx context.Context, read func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if s.owner.ctx.Err() != nil {
		return ErrOwnerLost
	}
	// Admission can precede the query by an arbitrary amount. A live pool
	// may still return a session or administrator after the owner is gone.
	err := read(ctx)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return authError(ctx, err)
	}
	if check := s.Ready(ctx); check != nil {
		return check
	}
	return authError(ctx, err)
}

func (s *Store) AuthStats(ctx context.Context) (store.AuthStats, error) {
	var stats store.AuthStats
	err := s.authRead(ctx, func(ctx context.Context) error {
		return s.pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE password_hash<>''),
 (SELECT completed_at IS NOT NULL FROM phebs.auth_setup WHERE singleton)
 FROM phebs.auth_user`).Scan(&stats.Users, &stats.PasswordUsers, &stats.SetupComplete)
	})
	if err != nil {
		return store.AuthStats{}, err
	}
	return stats, nil
}

const userColumns = `id,email,normalized_email,display_name,password_hash,
 COALESCE(oidc_issuer,''),COALESCE(oidc_subject,''),is_admin,disabled,created_at,updated_at,last_login_at`

func scanUser(row pgx.Row) (*store.User, error) {
	var u store.User
	var created, updated, login []int64
	if err := row.Scan(&u.ID, &u.Email, &u.NormalizedEmail, &u.DisplayName, &u.PasswordHash,
		&u.OIDCIssuer, &u.OIDCSubject, &u.IsAdmin, &u.Disabled, &created, &updated, &login); err != nil {
		return nil, err
	}
	c, err := fromInstant(created)
	if err != nil || c == nil {
		return nil, errAuth
	}
	at, err := fromInstant(updated)
	if err != nil || at == nil {
		return nil, errAuth
	}
	u.CreatedAt, u.UpdatedAt = *c, *at
	if u.LastLoginAt, err = fromInstant(login); err != nil {
		return nil, errAuth
	}
	return &u, nil
}

func (s *Store) userBy(ctx context.Context, predicate string, args ...any) (*store.User, error) {
	var u *store.User
	err := s.authRead(ctx, func(ctx context.Context) error {
		var err error
		u, err = scanUser(s.pool.QueryRow(ctx, "SELECT "+userColumns+" FROM phebs.auth_user WHERE "+predicate, args...))
		return err
	})
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (s *Store) GetUserByID(ctx context.Context, id string) (*store.User, error) {
	return s.userBy(ctx, "id=$1", id)
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (*store.User, error) {
	return s.userBy(ctx, "normalized_email=$1", email)
}

func (s *Store) GetUserByOIDCIdentity(ctx context.Context, issuer, subject string) (*store.User, error) {
	return s.userBy(ctx, "oidc_issuer=$1 AND oidc_subject=$2", issuer, subject)
}

type userCreation int

const (
	ordinaryUser userCreation = iota
	firstUser
	oidcLogin
)

func (s *Store) CreateFirstUser(ctx context.Context, u store.User) (*store.User, error) {
	return s.createUser(ctx, u, firstUser)
}

func (s *Store) CreateUser(ctx context.Context, u store.User) (*store.User, error) {
	return s.createUser(ctx, u, ordinaryUser)
}

func (s *Store) UpsertOIDCUser(ctx context.Context, issuer, subject, email, normalizedEmail, displayName string, verified bool) (*store.User, error) {
	if !verified || issuer == "" || subject == "" {
		return nil, errAuth
	}
	return s.createUser(ctx, store.User{Email: email, NormalizedEmail: normalizedEmail, DisplayName: displayName, OIDCIssuer: issuer, OIDCSubject: subject}, oidcLogin)
}

// All account creation takes the same lock before checking the user table.
// Use a separate statement after the lock wait for a fresh READ COMMITTED snapshot.
func (s *Store) createUser(ctx context.Context, u store.User, mode userCreation) (*store.User, error) {
	// Reject partial identities before PostgreSQL can include a failing row
	// (and its password hash) in CHECK constraint diagnostics.
	if (u.OIDCIssuer == "") != (u.OIDCSubject == "") {
		return nil, errAuth
	}
	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now().UTC()
	}
	now := instant(&u.CreatedAt)
	var result *store.User
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var complete bool
		if err := tx.QueryRow(ctx, "SELECT completed_at IS NOT NULL FROM phebs.auth_setup WHERE singleton FOR UPDATE").Scan(&complete); err != nil {
			return failure(ctx, errAuth)
		}
		if mode == firstUser && complete {
			return store.ErrConflict
		}
		if mode != ordinaryUser {
			var exists bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM phebs.auth_user)").Scan(&exists); err != nil {
				return failure(ctx, errAuth)
			}
			if mode == firstUser && exists {
				return store.ErrConflict
			}
			u.IsAdmin = !exists
			if !complete {
				if _, err := tx.Exec(ctx, "UPDATE phebs.auth_setup SET completed_at=$1 WHERE singleton", now); err != nil {
					return authError(ctx, err)
				}
			}
		}
		// Only an exact issuer/subject match may refresh an existing identity.
		var err error
		if mode == oidcLogin {
			result, err = scanUser(tx.QueryRow(ctx, `UPDATE phebs.auth_user SET
 display_name=COALESCE(NULLIF($3,''),display_name), updated_at=$4
 WHERE oidc_issuer=$1 AND oidc_subject=$2 RETURNING `+userColumns, u.OIDCIssuer, u.OIDCSubject, u.DisplayName, now))
			if !errors.Is(err, pgx.ErrNoRows) {
				return authError(ctx, err)
			}
		}
		// Keep expected collisions out of server error DETAIL, including
		// normalized emails, OIDC bindings and the unique admin slot.
		result, err = scanUser(tx.QueryRow(ctx, `INSERT INTO phebs.auth_user
 (id,email,normalized_email,display_name,password_hash,oidc_issuer,oidc_subject,is_admin,created_at,updated_at)
 VALUES (CASE WHEN $10 THEN replace(gen_random_uuid()::text,'-','') ELSE $1 END,
 $2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,$9,$9)
 ON CONFLICT DO NOTHING RETURNING `+userColumns,
			u.ID, u.Email, u.NormalizedEmail, u.DisplayName, u.PasswordHash, u.OIDCIssuer, u.OIDCSubject, u.IsAdmin, now, mode == oidcLogin))
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrConflict
		}
		return authError(ctx, err)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) authExec(ctx context.Context, requireRow bool, query string, args ...any) error {
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, query, args...)
		if err != nil {
			return authError(ctx, err)
		}
		if requireRow && tag.RowsAffected() != 1 {
			return store.ErrNotFound
		}
		return nil
	})
}

func (s *Store) MarkUserLogin(ctx context.Context, id string, at time.Time) error {
	return s.authExec(ctx, true, "UPDATE phebs.auth_user SET last_login_at=$2,updated_at=$2 WHERE id=$1", id, instant(&at))
}

const keyColumns = `id,user_id,name,prefix,hash,capabilities,created_at,last_used_at,expires_at,revoked_at`

func scanKey(row pgx.Row) (*store.APIKey, error) {
	var k store.APIKey
	var created, used, expires, revoked []int64
	if err := row.Scan(&k.ID, &k.UserID, &k.Name, &k.Prefix, &k.Hash, &k.Capabilities, &created, &used, &expires, &revoked); err != nil {
		return nil, err
	}
	at, err := fromInstant(created)
	if err != nil || at == nil {
		return nil, errAuth
	}
	k.CreatedAt = *at
	if k.Capabilities, err = store.CanonicalAPIKeyCapabilities(k.Capabilities); err != nil {
		return nil, errAuth
	}
	if k.LastUsedAt, err = fromInstant(used); err != nil {
		return nil, errAuth
	}
	if k.ExpiresAt, err = fromInstant(expires); err != nil {
		return nil, errAuth
	}
	if k.RevokedAt, err = fromInstant(revoked); err != nil {
		return nil, errAuth
	}
	return &k, nil
}

func (s *Store) CreateAPIKey(ctx context.Context, k store.APIKey) (*store.APIKey, error) {
	if _, err := store.CanonicalAPIKeyCapabilities(k.Capabilities); err != nil {
		return nil, err
	}
	if k.ID == store.LegacyAPIKeyUserID {
		return nil, store.ErrConflict
	}
	var result *store.APIKey
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = scanKey(tx.QueryRow(ctx, `INSERT INTO phebs.api_key
 (id,user_id,name,prefix,hash,created_at,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING `+keyColumns,
			k.ID, k.UserID, k.Name, k.Prefix, k.Hash, instant(&k.CreatedAt), instant(k.ExpiresAt)))
		return authError(ctx, err)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) GetAPIKey(ctx context.Context, id string) (*store.APIKey, error) {
	var k *store.APIKey
	err := s.authRead(ctx, func(ctx context.Context) error {
		var err error
		k, err = scanKey(s.pool.QueryRow(ctx, "SELECT "+keyColumns+" FROM phebs.api_key WHERE id=$1", id))
		return err
	})
	if err != nil {
		return nil, err
	}
	return k, nil
}

func (s *Store) ListAPIKeys(ctx context.Context, userID string) ([]store.APIKey, error) {
	var keys []store.APIKey
	err := s.authRead(ctx, func(ctx context.Context) error {
		rows, err := s.pool.Query(ctx, "SELECT "+keyColumns+` FROM phebs.api_key
 WHERE user_id=$1 AND revoked_at IS NULL ORDER BY created_at DESC,id`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			k, err := scanKey(rows)
			if err != nil {
				return err
			}
			keys = append(keys, *k)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

func (s *Store) RevokeAPIKey(ctx context.Context, id, userID string, at time.Time) error {
	return s.authExec(ctx, true, `UPDATE phebs.api_key SET revoked_at=$3
 WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL`, id, userID, instant(&at))
}

func (s *Store) TouchAPIKey(ctx context.Context, id string, at time.Time) error {
	return s.authExec(ctx, false, "UPDATE phebs.api_key SET last_used_at=$2 WHERE id=$1", id, instant(&at))
}

func (s *Store) SetLegacyAPIKey(ctx context.Context, hash string, at time.Time) error {
	const legacy = store.LegacyAPIKeyUserID
	if hash == "" {
		return s.authExec(ctx, false, "DELETE FROM phebs.api_key WHERE id=$1", legacy)
	}
	return s.authExec(ctx, false, `INSERT INTO phebs.api_key AS k (id,user_id,name,prefix,hash,created_at)
 VALUES ($1,$1,'Legacy config key','legacy',$2,$3)
 ON CONFLICT(id) DO UPDATE SET user_id=excluded.user_id, name=excluded.name, prefix=excluded.prefix,
 capabilities=excluded.capabilities,hash=excluded.hash,
 revoked_at=CASE WHEN k.hash=excluded.hash THEN k.revoked_at END`, legacy, hash, instant(&at))
}

func (s *Store) CommitAuthSession(ctx context.Context, tokenHash string, data []byte, expiry time.Time) error {
	return s.authExec(ctx, false, `INSERT INTO phebs.auth_session(token_hash,data,expiry)
 VALUES ($1,COALESCE($2::bytea,''::bytea),$3)
 ON CONFLICT(token_hash) DO UPDATE SET data=excluded.data,expiry=excluded.expiry`, tokenHash, data, instant(&expiry))
}

func (s *Store) RefreshAuthSession(ctx context.Context, tokenHash string, now, expiry time.Time) error {
	return s.authExec(ctx, false, `UPDATE phebs.auth_session SET expiry=$3
 WHERE token_hash=$1 AND expiry>$2 AND expiry<$3`, tokenHash, instant(&now), instant(&expiry))
}

func (s *Store) FindAuthSession(ctx context.Context, tokenHash string, now time.Time) ([]byte, bool, error) {
	var data []byte
	err := s.authRead(ctx, func(ctx context.Context) error {
		return s.pool.QueryRow(ctx, "SELECT data FROM phebs.auth_session WHERE token_hash=$1 AND expiry>$2", tokenHash, instant(&now)).Scan(&data)
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func (s *Store) DeleteAuthSession(ctx context.Context, tokenHash string) error {
	return s.authExec(ctx, false, "DELETE FROM phebs.auth_session WHERE token_hash=$1", tokenHash)
}

func (s *Store) DeleteExpiredAuthSessions(ctx context.Context, now time.Time) (int, error) {
	var expired bool
	cutoff := instant(&now)
	err := s.authRead(ctx, func(ctx context.Context) error {
		return s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM phebs.auth_session WHERE expiry<=$1)", cutoff).Scan(&expired)
	})
	if err != nil || !expired {
		return 0, err
	}
	const batch = 512
	total := 0
	for {
		var n int
		err = s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `WITH victims AS MATERIALIZED (
 SELECT token_hash FROM phebs.auth_session WHERE expiry<=$1 ORDER BY expiry,token_hash LIMIT $2 FOR UPDATE)
 DELETE FROM phebs.auth_session s USING victims v WHERE s.token_hash=v.token_hash AND s.expiry<=$1`, cutoff, batch)
			if err != nil {
				return authError(ctx, err)
			}
			n = int(tag.RowsAffected())
			return nil
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < batch {
			return total, nil
		}
	}
}
