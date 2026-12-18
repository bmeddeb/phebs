package postgres

import (
	"context"
	"errors"

	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var (
	_             store.GenerationSchedulerStore             = (*Store)(nil)
	_             store.GenerationStaleLeaseTransitionReaper = (*Store)(nil)
	errGeneration                                            = errors.New("postgresql generation operation failed")
)

// The partial unique index is the current pointer. Retain previous digests
// so enqueue cannot bring A back after A -> B, even if A already settled.
const generationSchema = `
CREATE TABLE phebs.generation_repo (
 repository text COLLATE "C" PRIMARY KEY,
 running integer NOT NULL DEFAULT 0 CHECK (running BETWEEN 0 AND 8)
);
CREATE TABLE phebs.generation_schedule (
 digest text PRIMARY KEY, repository text COLLATE "C" NOT NULL REFERENCES phebs.generation_repo,
 stage text COLLATE "C" NOT NULL, generation text NOT NULL, class text NOT NULL,
 total_items bigint NOT NULL, chunk_items integer NOT NULL, total_chunks integer NOT NULL,
 max_attempts integer NOT NULL, tokens integer NOT NULL,
 next_offset bigint NOT NULL DEFAULT 0 CHECK(next_offset BETWEEN 0 AND total_items),
 materialized integer NOT NULL DEFAULT 0, pending integer NOT NULL DEFAULT 0 CHECK(pending>=0),
 running integer NOT NULL DEFAULT 0 CHECK(running BETWEEN 0 AND tokens),
 succeeded integer NOT NULL DEFAULT 0, failed integer NOT NULL DEFAULT 0,
 status text NOT NULL DEFAULT 'active' CHECK(status IN ('active','settled','superseded')),
 is_current boolean NOT NULL DEFAULT true CHECK(is_current OR status <> 'active'),
 created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT statement_timestamp(), last_claimed_at timestamptz,
 CHECK (succeeded+failed+pending+running <= total_chunks),
 CHECK (status <> 'settled' OR (next_offset=total_items AND succeeded+failed=total_chunks))
);
CREATE UNIQUE INDEX generation_current ON phebs.generation_schedule(repository,stage) WHERE is_current;
CREATE INDEX generation_active ON phebs.generation_schedule(repository,stage) WHERE status='active';
CREATE INDEX generation_expand ON phebs.generation_schedule(class,updated_at,repository,stage)
 WHERE status='active' AND next_offset<total_items;
CREATE INDEX generation_claim ON phebs.generation_schedule(class,last_claimed_at NULLS FIRST,created_at,repository,stage)
 WHERE status='active' AND pending>0;
CREATE TABLE phebs.generation_chunk (
 id text PRIMARY KEY, digest text NOT NULL REFERENCES phebs.generation_schedule, class text NOT NULL,
 item_offset bigint NOT NULL, length integer NOT NULL, attempt integer NOT NULL DEFAULT 0,
 priority integer NOT NULL DEFAULT 0, status text NOT NULL DEFAULT 'pending'
 CHECK(status IN ('pending','running','failed','canceled','done')),
 not_before timestamptz, claimed_by text NOT NULL DEFAULT '', claimed_at timestamptz,
 heartbeat_at timestamptz, finished_at timestamptz, error text NOT NULL DEFAULT '',
 lease text NOT NULL DEFAULT '', receipt text NOT NULL DEFAULT '',
 UNIQUE(digest,item_offset,attempt),
 CHECK ((status='running')=(lease<>'') AND (status='running')=(heartbeat_at IS NOT NULL))
);
CREATE INDEX generation_pending ON phebs.generation_chunk(digest,priority,item_offset,attempt) WHERE status='pending';
CREATE INDEX generation_stale ON phebs.generation_chunk(class,heartbeat_at,id) WHERE status='running';
CREATE INDEX generation_failure ON phebs.generation_chunk(digest,attempt DESC) WHERE status='failed';
GRANT SELECT,INSERT,UPDATE ON phebs.generation_repo,phebs.generation_schedule,phebs.generation_chunk TO phebs_runtime`

const scheduleFields = `digest,repository,stage,generation,class,total_items,chunk_items,total_chunks,
 max_attempts,tokens,next_offset,materialized,pending,running,succeeded,failed,status,created_at,updated_at,last_claimed_at`
const currentSchedule = `SELECT ` + scheduleFields + ` FROM phebs.generation_schedule
 WHERE repository=$1 AND stage=$2 AND is_current`

func scanSchedule(row pgx.Row) (*store.GenerationSchedule, error) {
	g := &store.GenerationSchedule{Schema: store.GenerationScheduleSchema}
	err := row.Scan(&g.Digest, &g.Repository, &g.Stage, &g.Generation, &g.ResourceClass, &g.TotalItems, &g.ChunkItems,
		&g.TotalChunks, &g.MaxAttempts, &g.RepositoryTokens, &g.NextOffset, &g.Materialized, &g.Pending, &g.Running,
		&g.Succeeded, &g.Failed, &g.Status, &g.CreatedAt, &g.UpdatedAt, &g.LastClaimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil || store.ValidateGenerationSchedule(*g) != nil {
		return nil, errGeneration
	}
	return g, nil
}

func (s *Store) GetGenerationSchedule(ctx context.Context, repo, stage string) (*store.GenerationSchedule, error) {
	if !store.ValidGenerationScope(repo, stage) {
		return nil, errGeneration
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := s.Ready(ctx); err != nil {
		return nil, err
	}
	return scanSchedule(s.pool.QueryRow(ctx, currentSchedule, repo, stage))
}

// The pointer and schedule are one row, so a dangling pointer is impossible.
func (s *Store) GetGenerationScheduleForArchiveTail(ctx context.Context, repo, stage string) (*store.GenerationSchedule, error) {
	return s.GetGenerationSchedule(ctx, repo, stage)
}

func (s *Store) ReadGenerationScheduleSettlement(ctx context.Context, r store.GenerationScheduleSettlementRequest) (store.GenerationScheduleSettlement, error) {
	return store.ObserveGenerationSettlement(ctx, s, r)
}

func lockGenerationRepo(ctx context.Context, tx pgx.Tx, repo string) error {
	var running int
	if err := tx.QueryRow(ctx, "SELECT running FROM phebs.generation_repo WHERE repository=$1 FOR UPDATE", repo).Scan(&running); err != nil {
		return failure(ctx, errGeneration)
	}
	return nil
}

const retireGeneration = `UPDATE phebs.generation_schedule SET is_current=false,
 status=CASE WHEN status='active' THEN 'superseded' ELSE status END, updated_at=statement_timestamp()
 WHERE is_current AND `

// Match SurrealDB's repository-owned stages. Lock the token row before
// schedules, as in claim and settlement. Running leases retain their tokens
// until stale settlement or reaping, even if the repository name is reused.
func retireRepoGenerations(ctx context.Context, tx pgx.Tx, repo string) error {
	tag, err := tx.Exec(ctx, "SELECT 1 FROM phebs.generation_repo WHERE repository=$1 FOR UPDATE", repo)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, retireGeneration+`repository=$1 AND stage IN ($2,$3,$4,$5)`,
		repo, store.ServiceStateV3ReconcileStage, store.ServiceStateV3ActivateStage,
		store.ServiceRelationshipV3ScheduleStage, store.TypedIndexScheduleStage)
	return err
}

// Serialize admission and replacement against all stages of this repository.
// Already running old leases keep their tokens until cancellation or reaping.
func (s *Store) EnqueueGenerationSchedule(ctx context.Context, spec store.GenerationScheduleSpec) (*store.GenerationSchedule, error) {
	digest, err := store.GenerationScheduleDigest(spec)
	if err != nil {
		return nil, err
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreWriteAttempt, 1); err != nil {
		return nil, err
	}
	if err := readaccounting.Charge(ctx, readaccounting.StoreReadAttempt, 1); err != nil {
		return nil, err
	}
	var result *store.GenerationSchedule
	err = s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		// The serial plan owns creation. A generic dispatch may only replay
		// the active schedule. Never hide missing admission as replacement.
		switch spec.Stage {
		case store.ServiceStateV3ReconcileStage:
			result, err = replayServiceSchedule(ctx, tx, spec, digest, reconcilePhase)
		case store.ServiceStateV3ActivateStage:
			result, err = replayServiceSchedule(ctx, tx, spec, digest, activatePhase)
		default:
			result, err = enqueueScheduleTx(ctx, tx, spec, digest)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) RetireCurrentGenerationSchedule(ctx context.Context, expected store.GenerationSchedule) error {
	if err := store.ValidateGenerationSchedule(expected); err != nil {
		return err
	}
	return s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockGenerationRepo(ctx, tx, expected.Repository); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, retireGeneration+"digest=$1", expected.Digest)
		if err != nil {
			return failure(ctx, errGeneration)
		}
		if tag.RowsAffected() != 1 {
			return store.ErrGenerationStale
		}
		return nil
	})
}

const nextExpansion = `SELECT ` + scheduleFields + ` FROM phebs.generation_schedule
 WHERE class=$1 AND status='active' AND next_offset<total_items
 ORDER BY updated_at,repository,stage LIMIT 1 FOR UPDATE SKIP LOCKED`

func (s *Store) ExpandNextGenerationSchedule(ctx context.Context, class store.GenerationResourceClass) (*store.GenerationSchedule, error) {
	if !class.Valid() {
		return nil, errGeneration
	}
	return s.expandPage(ctx, nextExpansion, "", class)
}

func (s *Store) ExpandGenerationSchedule(ctx context.Context, repo, stage, generation string) (*store.GenerationSchedule, error) {
	if !store.ValidGenerationScope(repo, stage) || generation == "" {
		return nil, errGeneration
	}
	return s.expandPage(ctx, currentSchedule+" FOR UPDATE", generation, repo, stage)
}

// The schedule lock protects the page cursor. A failed insert or cursor
// advance rolls back the entire page, including the short final chunk.
func (s *Store) expandPage(ctx context.Context, query, generation string, args ...any) (*store.GenerationSchedule, error) {
	var result *store.GenerationSchedule
	err := s.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
		g, err := scanSchedule(tx.QueryRow(ctx, query, args...))
		if err != nil {
			return err
		}
		if g.Status != store.GenerationScheduleActive || generation != "" && g.Generation != generation {
			return store.ErrGenerationStale
		}
		if g.NextOffset == g.TotalItems {
			result = g
			return nil
		}
		offset := g.NextOffset
		var ids []string
		for len(ids) < store.MaxGenerationFanoutPage && offset < g.TotalItems {
			id, err := store.GenerationChunkIdentity(g.Digest, offset, 0)
			if err != nil {
				return err
			}
			ids = append(ids, id)
			offset = min(offset+int64(g.ChunkItems), g.TotalItems)
		}
		tag, err := tx.Exec(ctx, `INSERT INTO phebs.generation_chunk(id,digest,class,item_offset,length)
 SELECT id,$2,$3,pos,least($5::bigint,$6::bigint-pos) FROM (
 SELECT id,$4::bigint+(n-1)*$5::bigint AS pos FROM unnest($1::text[]) WITH ORDINALITY AS u(id,n)) page`,
			ids, g.Digest, g.ResourceClass, g.NextOffset, g.ChunkItems, g.TotalItems)
		if err != nil || tag.RowsAffected() != int64(len(ids)) {
			return failure(ctx, errGeneration)
		}
		result, err = scanSchedule(tx.QueryRow(ctx, `UPDATE phebs.generation_schedule SET next_offset=$2,materialized=materialized+$3,
 pending=pending+$3,updated_at=statement_timestamp() WHERE digest=$1 RETURNING `+scheduleFields, g.Digest, offset, len(ids)))
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func enqueueScheduleTx(ctx context.Context, tx pgx.Tx, spec store.GenerationScheduleSpec, digest string) (*store.GenerationSchedule, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO phebs.generation_repo(repository) VALUES($1) ON CONFLICT DO NOTHING`, spec.Repository); err != nil {
		return nil, failure(ctx, errGeneration)
	}
	if err := lockGenerationRepo(ctx, tx, spec.Repository); err != nil {
		return nil, err
	}
	if spec.ResourceClass == store.GenerationResourceTypedIndex {
		root, err := lockedTypedRoot(ctx, tx, spec.Repository)
		if errors.Is(err, store.ErrNotFound) {
			return nil, store.ErrGenerationStale
		}
		if err != nil {
			return nil, err
		}
		if spec != store.TypedIndexScheduleSpec(spec.Repository, root.RootDigest) {
			return nil, store.ErrGenerationStale
		}
		// Only an exact current terminal schedule can acknowledge a replay.
		current, err := scanSchedule(tx.QueryRow(ctx, currentSchedule, spec.Repository, spec.Stage))
		if err == nil && current.Digest == digest && current.Status == store.GenerationScheduleSettled {
			return current, nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	existing, err := scanSchedule(tx.QueryRow(ctx, "SELECT "+scheduleFields+" FROM phebs.generation_schedule WHERE digest=$1", digest))
	if err == nil {
		if existing.Status != store.GenerationScheduleActive {
			return nil, store.ErrGenerationStale
		}
		return existing, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	var active int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM phebs.generation_schedule WHERE repository=$1 AND stage<>$2 AND status='active'`, spec.Repository, spec.Stage).Scan(&active); err != nil {
		return nil, failure(ctx, errGeneration)
	}
	if active >= store.MaxGenerationActiveStagesPerRepository {
		return nil, errors.New("generation repository active-stage limit exceeded")
	}
	if _, err := tx.Exec(ctx, retireGeneration+"repository=$1 AND stage=$2", spec.Repository, spec.Stage); err != nil {
		return nil, failure(ctx, errGeneration)
	}
	chunks := (spec.TotalItems + int64(spec.ChunkItems) - 1) / int64(spec.ChunkItems)
	return scanSchedule(tx.QueryRow(ctx, `INSERT INTO phebs.generation_schedule
 (digest,repository,stage,generation,class,total_items,chunk_items,total_chunks,max_attempts,tokens)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+scheduleFields, digest, spec.Repository, spec.Stage,
		spec.Generation, spec.ResourceClass, spec.TotalItems, spec.ChunkItems, chunks, spec.MaxAttempts, spec.RepositoryTokens))
}
