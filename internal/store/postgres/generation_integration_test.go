//go:build postgresintegration

package postgres

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func TestPostgresGenerationRecovery(t *testing.T) {
	ctx := t.Context()
	cfg := ownerConfig(t, "phebs_gen_recovery")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(migrate(ctx, cfg, migrations[:9]))
	if db, err := openPool(ctx, cfg); db != nil || !errors.Is(err, errSchema) {
		t.Fatal("scheduler opened before migration")
	}
	check(Migrate(ctx, cfg))
	config, err := poolConfig(cfg, migrator)
	check(err)
	admin, err := pgx.ConnectConfig(ctx, config.ConnConfig)
	check(err)
	defer closeSession(admin)
	exec := func(sql string) {
		t.Helper()
		_, err := admin.Exec(ctx, sql)
		check(err)
	}
	// Prior schedules from the same repository include both terminal chunks
	// and abandoned pending chunks. Neither may enter the active window.
	exec(`INSERT INTO phebs.generation_repo(repository) VALUES('fixture');
 INSERT INTO phebs.generation_repo(repository) SELECT n::text FROM generate_series(1,10000) n;
 ANALYZE phebs.generation_repo;
 INSERT INTO phebs.generation_schedule(digest,repository,stage,generation,class,total_items,chunk_items,total_chunks,
 max_attempts,tokens,next_offset,materialized,pending,succeeded,status,is_current)
 SELECT n::text,'fixture','test',n::text,'cpu',1,1,1,1,1,1,1,n%2,1-n%2,
 CASE WHEN n%2=0 THEN 'settled' ELSE 'superseded' END,false FROM generate_series(1,10000) n;
 INSERT INTO phebs.generation_chunk(id,digest,class,item_offset,length,status)
 SELECT digest,digest,class,0,1,CASE WHEN status='settled' THEN 'done' ELSE 'pending' END FROM phebs.generation_schedule;
 ANALYZE phebs.generation_schedule; ANALYZE phebs.generation_chunk;
 CREATE FUNCTION phebs.interrupt() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'fixture interruption'; END $$;`)
	dir := t.TempDir()
	db := openOwner(t, cfg, dir)
	reopen := func() { check(db.Close(ctx)); db = openOwner(t, cfg, dir) }
	spec := store.GenerationScheduleSpec{Repository: "fixture", Stage: "test", Generation: "sha256:" + strings.Repeat("a", 64),
		ResourceClass: store.GenerationResourceCPU, TotalItems: 2, ChunkItems: 1, MaxAttempts: 2, RepositoryTokens: 1}
	cpu := spec.ResourceClass
	g, err := db.EnqueueGenerationSchedule(ctx, spec)
	check(err)
	generationPlan(t, db, "current", currentSchedule, spec.Repository, spec.Stage)
	generationPlan(t, db, "expand", nextExpansion, cpu)
	fail := func(table string) {
		exec("CREATE TRIGGER interrupt BEFORE UPDATE ON phebs." + table + " FOR EACH ROW EXECUTE FUNCTION phebs.interrupt()")
	}
	restore := func(table string) { exec("DROP TRIGGER interrupt ON phebs." + table); reopen() }
	fail("generation_schedule")
	if _, err := db.ExpandNextGenerationSchedule(ctx, cpu); err == nil {
		t.Fatal("cursor trigger ignored")
	}
	restore("generation_schedule")
	progress := func(pending, running, done, attempts int) {
		t.Helper()
		cur, err := db.GetGenerationSchedule(ctx, spec.Repository, spec.Stage)
		check(err)
		var rows, tokens int
		check(db.pool.QueryRow(ctx, `SELECT count(*),(SELECT running FROM phebs.generation_repo WHERE repository='fixture')
 FROM phebs.generation_chunk WHERE digest=$1`, g.Digest).Scan(&rows, &tokens))
		if cur.Digest != g.Digest || cur.Pending != pending || cur.Running != running || cur.Succeeded != done || cur.Materialized != attempts || rows != attempts || tokens != running {
			t.Fatalf("partial transition: %+v rows=%d tokens=%d", cur, rows, tokens)
		}
	}
	progress(0, 0, 0, 0)
	armed := interceptCommit(t, db)
	armed.Store(true)
	if _, err := db.ExpandNextGenerationSchedule(ctx, cpu); err == nil || armed.Load() {
		t.Fatal("expected lost expansion response")
	}
	reopen()
	_, err = db.ExpandGenerationSchedule(ctx, spec.Repository, spec.Stage, spec.Generation)
	check(err)
	progress(2, 0, 0, 2)
	generationPlan(t, db, "candidate", generationCandidate, cpu, store.GenerationPriorityRetry, time.Now())
	generationPlan(t, db, "claim", claimGeneration, g.Digest, store.GenerationPriorityRetry, time.Now(), "worker")
	c, err := db.ClaimGenerationChunk(ctx, cpu, "worker")
	check(err)
	generationPlan(t, db, "settle", lockedChunk, c.ID, spec.Repository)
	generationPlan(t, db, "reap", staleChunks, cpu, 1, store.MaxGenerationClaimCandidates)
	fail("generation_repo")
	if _, err := db.RetryGenerationChunk(ctx, *c, "transient", time.Now()); err == nil {
		t.Fatal("counter trigger ignored")
	}
	restore("generation_repo")
	progress(1, 1, 0, 2)
	check(db.HeartbeatGenerationChunk(ctx, *c))
	armed = interceptCommit(t, db)
	armed.Store(true)
	if err := db.CompleteGenerationChunk(ctx, *c); err != nil || armed.Load() {
		t.Fatalf("lost settlement response not reconciled: %v", err)
	}
	reopen()
	check(db.CompleteGenerationChunk(ctx, *c))
	progress(1, 0, 1, 2)
	// One counter statement per transition, with the lease checks and
	// transaction boundaries still present. Idle pings are independent.
	q0, p0, _ := IntegrationChecks()
	next, err := db.ClaimGenerationChunk(ctx, cpu, "worker")
	check(err)
	q1, p1, _ := IntegrationChecks()
	check(db.ReleaseGenerationChunk(ctx, *next, "restart"))
	q2, p2, _ := IntegrationChecks()
	if q1-q0 != 6 || q2-q1 != 7 || p1-p0 != 2 || p2-p1 != 2 {
		t.Fatalf("claim and release SQL/pings = %d/%d and %d/%d", q1-q0, p1-p0, q2-q1, p2-p1)
	}
	replacement, err := db.ClaimGenerationChunk(ctx, cpu, "worker")
	check(err)
	check(db.CompleteGenerationChunk(ctx, *replacement))
	if err := db.CompleteGenerationChunk(ctx, *next); !errors.Is(err, store.ErrGenerationLeaseLost) {
		t.Fatalf("reused worker adopted a different lease: %v", err)
	}
	progress(0, 0, 2, 2)
	generationPlan(t, db, "idle", generationCandidate, cpu, store.GenerationPriorityRetry, time.Now())
	exhaust := spec
	exhaust.Stage = "exhaust"
	exhaust.MaxAttempts = 1
	exhaust.TotalItems = 1
	_, err = db.EnqueueGenerationSchedule(ctx, exhaust)
	check(err)
	_, err = db.ExpandNextGenerationSchedule(ctx, cpu)
	check(err)
	last, err := db.ClaimGenerationChunk(ctx, cpu, "worker")
	check(err)
	armed = interceptCommit(t, db)
	armed.Store(true)
	if _, err := db.RetryGenerationChunk(ctx, *last, "terminal", time.Now()); !errors.Is(err, store.ErrGenerationExhausted) || armed.Load() {
		t.Fatalf("lost exhaustion response: %v", err)
	}
	// Abort the repository delete after retiring its schedules. Neither
	// the current pointer nor the outstanding lease may change on rollback.
	shadow := spec
	shadow.Repository = "example.invalid/delete-rollback"
	shadow.Stage = store.ServiceRelationshipV3ScheduleStage
	shadow.ResourceClass = store.GenerationResourceMemory
	check(db.UpsertRepo(ctx, store.Repo{Name: shadow.Repository}))
	schedule, err := db.EnqueueGenerationSchedule(ctx, shadow)
	check(err)
	_, err = db.ExpandGenerationSchedule(ctx, shadow.Repository, shadow.Stage, shadow.Generation)
	check(err)
	lease, err := db.ClaimGenerationChunk(ctx, shadow.ResourceClass, "deleting")
	check(err)
	exec("CREATE TRIGGER interrupt BEFORE DELETE ON phebs.repo FOR EACH ROW EXECUTE FUNCTION phebs.interrupt()")
	if err := db.DeleteRepo(ctx, shadow.Repository); err == nil {
		t.Fatal("repository deletion ignored trigger")
	}
	restore("repo")
	if _, err := db.GetRepo(ctx, shadow.Repository); err != nil {
		t.Fatal(err)
	}
	currentShadow, err := db.GetGenerationSchedule(ctx, shadow.Repository, shadow.Stage)
	check(err)
	if currentShadow.Digest != schedule.Digest || currentShadow.Status != store.GenerationScheduleActive || currentShadow.Running != 1 || currentShadow.Pending != 1 {
		t.Fatalf("partial retirement: %+v", currentShadow)
	}
	check(db.HeartbeatGenerationChunk(ctx, *lease))
	check(db.DeleteRepo(ctx, shadow.Repository))
	if err := db.CompleteGenerationChunk(ctx, *lease); !errors.Is(err, store.ErrGenerationStale) {
		t.Fatalf("deleted lease: %v", err)
	}
	var status, chunk string
	var currentPointer bool
	var running, tokens int
	check(db.pool.QueryRow(ctx, `SELECT g.status,g.is_current,g.running,c.status,r.running
 FROM phebs.generation_schedule g JOIN phebs.generation_chunk c USING(digest)
 JOIN phebs.generation_repo r USING(repository) WHERE c.id=$1`, lease.ID).Scan(&status, &currentPointer, &running, &chunk, &tokens))
	if status != "superseded" || currentPointer || running != 0 || chunk != "canceled" || tokens != 0 {
		t.Fatalf("deleted schedule=%s current=%t running=%d chunk=%s tokens=%d", status, currentPointer, running, chunk, tokens)
	}
	checkGenerationAdmission(t, db, spec)
	for i := range store.MaxGenerationActiveStagesPerRepository {
		spec.Stage = fmt.Sprintf("stage-%d", i)
		_, err := db.EnqueueGenerationSchedule(ctx, spec)
		check(err)
	}
	spec.Stage = "overflow"
	if _, err := db.EnqueueGenerationSchedule(ctx, spec); err == nil {
		t.Fatal("accepted ninth active stage")
	}
	spec.Stage = "stage-0"
	spec.Generation = "sha256:" + strings.Repeat("b", 64)
	current, err := db.EnqueueGenerationSchedule(ctx, spec)
	check(err)
	check(db.RetireCurrentGenerationSchedule(ctx, *current))
	if _, err := db.GetGenerationSchedule(ctx, spec.Repository, spec.Stage); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("retired schedule still current")
	}
}

type generationNode struct {
	Type     string  `json:"Node Type"`
	Relation string  `json:"Relation Name"`
	Rows     float64 `json:"Actual Rows"`
	Loops    float64 `json:"Actual Loops"`
	Filtered float64 `json:"Rows Removed by Filter"`
	Plans    []generationNode
}

// EXPLAIN ANALYZE executes DML. Roll the transaction back before the
// contract uses the same lease. Count relation rows, not parent nodes.
func generationPlan(t *testing.T, db *Store, name, sql string, args ...any) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var raw []byte
	err = tx.QueryRow(ctx, "EXPLAIN (ANALYZE,COSTS OFF,FORMAT JSON) "+sql, args...).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	var plans []struct{ Plan generationNode }
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("missing plan for %s: %v", name, err)
	}
	total := 0.0
	var visit func(generationNode)
	visit = func(node generationNode) {
		if node.Relation != "" && strings.Contains(node.Type, "Scan") {
			if node.Type == "Seq Scan" {
				t.Fatalf("%s archive scan on %s", name, node.Relation)
			}
			total += (node.Rows + node.Filtered) * node.Loops
		}
		for _, child := range node.Plans {
			visit(child)
		}
	}
	visit(plans[0].Plan)
	t.Logf("%s archive=10000 relation_rows=%.2f", name, total)
	if total > 12 {
		t.Fatal("archive-dependent transition")
	}
}

// Multiple planners race to enqueue and expand one exact specification.
// Two classes share the same two tokens, even while an unrelated repo runs.
func checkGenerationAdmission(t *testing.T, db *Store, spec store.GenerationScheduleSpec) {
	t.Helper()
	ctx := t.Context()
	spec.Repository = "parallel"
	spec.TotalItems = 65
	spec.RepositoryTokens = 2
	spec.ResourceClass = store.GenerationResourceMemory
	begin := make(chan struct{})
	results := make(chan error, 6)
	for range cap(results) {
		go func() {
			<-begin
			_, err := db.EnqueueGenerationSchedule(ctx, spec)
			if err == nil {
				_, err = db.ExpandGenerationSchedule(ctx, spec.Repository, spec.Stage, spec.Generation)
			}
			results <- err
		}()
	}
	close(begin)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	g, err := db.GetGenerationSchedule(ctx, spec.Repository, spec.Stage)
	if err != nil || g.Materialized != 65 || g.Pending != 65 || g.NextOffset != 65 {
		t.Fatal("concurrent expansion duplicated or skipped work")
	}
	enqueue := func(in store.GenerationScheduleSpec) {
		t.Helper()
		if _, err := db.EnqueueGenerationSchedule(ctx, in); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExpandGenerationSchedule(ctx, in.Repository, in.Stage, in.Generation); err != nil {
			t.Fatal(err)
		}
	}
	other := spec
	other.Stage = "io"
	other.ResourceClass = store.GenerationResourceIO
	other.TotalItems = 1
	enqueue(other)
	a, err := db.ClaimGenerationChunk(ctx, spec.ResourceClass, "first")
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.ClaimGenerationChunk(ctx, other.ResourceClass, "second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimGenerationChunk(ctx, spec.ResourceClass, "blocked"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("class borrowed a third token")
	}
	other.Repository = "free"
	enqueue(other)
	independent, err := db.ClaimGenerationChunk(ctx, other.ResourceClass, "independent")
	if err != nil || independent.Repository != other.Repository {
		t.Fatal("blocked independent repo")
	}
	if err := db.DeferGenerationChunk(ctx, *b, "waiting", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteGenerationChunk(ctx, *independent); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimGenerationChunk(ctx, other.ResourceClass, "too-early"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("deferred work ran early")
	}
	if err := db.CompleteGenerationChunk(ctx, *a); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{store.TypedIndexScheduleStage, store.ServiceStateV3ActivateStage, store.ServiceStateV3ReconcileStage} {
		gated := other
		gated.Stage = stage
		gated.RepositoryTokens = 1
		want := store.ErrGenerationUnsupportedStage
		if stage == store.TypedIndexScheduleStage {
			want = store.ErrGenerationStale
			gated.ResourceClass = store.GenerationResourceTypedIndex
		}
		if _, err := db.EnqueueGenerationSchedule(ctx, gated); !errors.Is(err, want) {
			t.Fatalf("unfenced stage %s: %v", stage, err)
		}
		if _, err := db.GetGenerationSchedule(ctx, gated.Repository, stage); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refusal left work for %s: %v", stage, err)
		}
	}
}
