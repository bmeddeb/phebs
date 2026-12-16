package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var (
	_        store.AuditStore     = (*Store)(nil)
	_        store.AnalyticsStore = (*Store)(nil)
	errEvent                      = errors.New("postgresql event operation failed")
)

// Use the adapter's UTC second/nanosecond pairs. The dashboard includes
// midnight by passing one nanosecond before it as the exclusive lower bound.
const eventSchema = `
CREATE TABLE phebs.audit_event (
 id text COLLATE "C" PRIMARY KEY,
 action text NOT NULL CHECK (action <> ''), target text NOT NULL,
 actor_id text NOT NULL, actor_email text NOT NULL, api_key_id text NOT NULL,
 auth_method text NOT NULL, source_ip text NOT NULL, status bigint NOT NULL,
 created_at bigint[] NOT NULL
);
CREATE INDEX audit_order ON phebs.audit_event(created_at,id);
CREATE TABLE phebs.usage_event (
 id text COLLATE "C" PRIMARY KEY,
 kind text NOT NULL CHECK (kind <> ''), actor_id text NOT NULL, api_key_id text NOT NULL,
 repos text[] NOT NULL CHECK (cardinality(repos) <= 20),
 match_count bigint NOT NULL, file_count bigint NOT NULL, duration_ms bigint NOT NULL,
 created_at bigint[] NOT NULL
);
CREATE INDEX usage_order ON phebs.usage_event(created_at,id);
GRANT SELECT,INSERT,DELETE ON phebs.audit_event,phebs.usage_event TO phebs_runtime`

func (s *Store) appendEvent(ctx context.Context, statement string, created time.Time, args ...any) error {
	if created.IsZero() {
		created = time.Now().UTC()
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, statement, append(args, instant(&created))...)
		if err != nil || tag.RowsAffected() != 1 {
			return failure(ctx, errEvent)
		}
		return nil
	})
}

func (s *Store) AppendAuditEvent(ctx context.Context, event store.AuditEvent) error {
	if event.Action == "" {
		return errors.New("audit event needs an action")
	}
	return s.appendEvent(ctx, `INSERT INTO phebs.audit_event
 (id,action,target,actor_id,actor_email,api_key_id,auth_method,source_ip,status,created_at)
 VALUES (COALESCE(NULLIF($1,''),replace(gen_random_uuid()::text,'-','')),$2,$3,$4,$5,$6,$7,$8,$9,$10)
 ON CONFLICT (id) DO NOTHING`, event.CreatedAt, event.ID, event.Action, event.Target, event.ActorID,
		event.ActorEmail, event.APIKeyID, event.AuthMethod, event.SourceIP, event.Status)
}

func (s *Store) RecordUsageEvent(ctx context.Context, event store.UsageEvent) error {
	if event.Kind == "" {
		return errors.New("usage event needs a kind")
	}
	return s.appendEvent(ctx, `INSERT INTO phebs.usage_event
 (id,kind,actor_id,api_key_id,repos,match_count,file_count,duration_ms,created_at)
 VALUES (COALESCE(NULLIF($1,''),replace(gen_random_uuid()::text,'-','')),$2,$3,$4,$5,$6,$7,$8,$9)
 ON CONFLICT (id) DO NOTHING`, event.CreatedAt, event.ID, event.Kind, event.ActorID,
		event.APIKeyID, event.BoundedRepos(), event.MatchCount, event.FileCount, event.DurationMS)
}

func scanEvent(row pgx.Row, created *time.Time, fields ...any) error {
	var pair []int64
	if err := row.Scan(append(fields, &pair)...); err != nil {
		return errEvent
	}
	at, err := fromInstant(pair)
	if err != nil || at == nil {
		return errEvent
	}
	*created = *at
	return nil
}

func (s *Store) ListAuditEvents(ctx context.Context, offset, limit int) ([]store.AuditEvent, error) {
	if offset < 0 || limit <= 0 {
		return nil, errors.New("audit listing needs offset >= 0 and limit > 0")
	}
	return readRows(ctx, s, errEvent, `SELECT id,action,target,actor_id,actor_email,api_key_id,auth_method,source_ip,status,created_at
 FROM phebs.audit_event ORDER BY created_at DESC,id DESC LIMIT $1 OFFSET $2`, func(row pgx.CollectableRow) (store.AuditEvent, error) {
		var e store.AuditEvent
		err := scanEvent(row, &e.CreatedAt, &e.ID, &e.Action, &e.Target, &e.ActorID, &e.ActorEmail, &e.APIKeyID, &e.AuthMethod, &e.SourceIP, &e.Status)
		return e, err
	}, limit, offset)
}

func (s *Store) ListUsageEvents(ctx context.Context, since time.Time) ([]store.UsageEvent, error) {
	return readRows(ctx, s, errEvent, `SELECT id,kind,actor_id,api_key_id,repos,match_count,file_count,duration_ms,created_at
 FROM phebs.usage_event WHERE created_at > $1 ORDER BY created_at,id`, func(row pgx.CollectableRow) (store.UsageEvent, error) {
		var e store.UsageEvent
		err := scanEvent(row, &e.CreatedAt, &e.ID, &e.Kind, &e.ActorID, &e.APIKeyID, &e.Repos, &e.MatchCount, &e.FileCount, &e.DurationMS)
		return e, err
	}, instant(&since))
}

const (
	eventBatchSize = 512
	pruneAudit     = `DELETE FROM phebs.audit_event WHERE id IN
 (SELECT id FROM phebs.audit_event WHERE created_at <= $1 ORDER BY created_at,id LIMIT $2)`
	pruneUsage = `DELETE FROM phebs.usage_event WHERE id IN
 (SELECT id FROM phebs.usage_event WHERE created_at <= $1 ORDER BY created_at,id LIMIT $2)`
)

func (s *Store) PruneAuditEvents(ctx context.Context, cutoff time.Time) (int, error) {
	return s.pruneEvents(ctx, pruneAudit, cutoff)
}

func (s *Store) PruneUsageEvents(ctx context.Context, cutoff time.Time) (int, error) {
	return s.pruneEvents(ctx, pruneUsage, cutoff)
}

// Commit each batch under its own owner fence. A retry starts with the
// oldest remaining eligible row. A failed commit never adds to the count.
func (s *Store) pruneEvents(ctx context.Context, statement string, cutoff time.Time) (int, error) {
	total := 0
	for {
		n, err := s.pruneEventBatch(ctx, statement, cutoff)
		if err != nil {
			return total, err
		}
		total += n
		if n < eventBatchSize {
			return total, nil
		}
	}
}

func (s *Store) pruneEventBatch(ctx context.Context, statement string, cutoff time.Time) (int, error) {
	var count int
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, statement, instant(&cutoff), eventBatchSize)
		if err != nil {
			return failure(ctx, errEvent)
		}
		count = int(tag.RowsAffected())
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
