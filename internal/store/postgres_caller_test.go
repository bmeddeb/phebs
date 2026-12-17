//go:build postgresintegration

package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/downstreamauthority/authorityvalidate"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func TestPostgresCallerContract(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(*testing.T, callerContract)
	}{
		{"leaf", checkCallerLeafStoreLifecycle},
		{"coverage", checkCompactCallerCoverageStoreAndPublicationLifecycle},
		{"fanout", checkResolverCatalogPublicationCallerLeafFanout},
		{"revision", checkCallerGenerationPublicationRevisionLifecycle},
		{"conditional", checkClearCallerGenerationPublicationForGenerationIsConditional},
		{"summaries", checkCallerGenerationPublicationSummaryReadAndCurrent},
		{"eligible", checkCallerPublicationRepositoryEligibleProjectsOnlyExactLiveRepo},
		{"page", checkCallerPublicationRepositoryPageIsKeysetBoundedAndFiltered},
		{"repair", checkCallerGenerationPublicationRepublishesAfterControlOnlyRepair},
		{"unit", checkCallerGenerationPublicationInvalidatedBySameHeadUnitTransition},
		{"stale", checkCallerGenerationPublicationRejectsStaleAuthority},
		{"partial", checkCallerGenerationPublicationRejectsPartialSettledSet},
		{"reactivate", checkCallerGenerationPublicationReactivationForcesSuccessor},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.check(t, postgresFixture(t, "phebs_call_"+tc.name)()) })
	}
	for _, tc := range []struct {
		name, schema string
		maximum      bool
	}{
		{"v1", authorityvalidate.SchemaV1, false}, {"v2", authorityvalidate.Schema, false}, {"max", authorityvalidate.Schema, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testCallerGenerationPublicationAcceptsUpstreamAuthority(t, postgresFixture(t, "phebs_call_"+tc.name)(), tc.schema, tc.maximum)
		})
	}

	next := 0
	open := func(t *testing.T) callerContract {
		next++
		return postgresFixture(t, fmt.Sprintf("phebs_call_invalidation_%d", next))()
	}
	checkCallerGenerationPublicationUpstreamInvalidationsAdvanceRevision(t, open)
	checkCallerGenerationPublicationEvidenceInvalidationsAdvanceRevision(t, open)
}

// Use PostgreSQL's actual wait graph as a barrier. The publisher cannot
// inspect authority until the earlier index writer or lease handoff wins.
func TestPostgresCallerPublicationWaits(t *testing.T) {
	for _, kind := range []string{"race", "lease"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			database := "phebs_call_" + kind
			open := postgresFixture(t, database)
			db := open()
			f := newCallerPublicationFixture(t, db, "github.com/acme/caller-wait")
			blocker, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%s user=phebs_migrator dbname=%s sslmode=disable", os.Getenv("PHEBS_TEST_SOCKET"), os.Getenv("PHEBS_TEST_PORT"), database))
			check(err)
			defer func() { _ = blocker.Close(context.Background()) }()
			tx, err := blocker.Begin(ctx)
			check(err)
			defer func() { _ = tx.Rollback(context.Background()) }()
			_, err = tx.Exec(ctx, "SELECT name FROM phebs.repo WHERE name=$1 FOR NO KEY UPDATE", f.repository)
			check(err)
			wait := func(want int) {
				t.Helper()
				for {
					// A waiter may have opened a new pool connection since the
					// previous observation in this transaction.
					_, err := tx.Exec(ctx, "SELECT pg_stat_clear_snapshot()")
					check(err)
					var n int
					check(tx.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
 WHERE datname=current_database() AND cardinality(pg_blocking_pids(pid))>0`).Scan(&n))
					if n >= want {
						return
					}
					if ctx.Err() != nil {
						t.Fatal("publisher did not block")
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			indexed := make(chan error, 1)
			published := make(chan error, 1)
			if kind == "race" {
				go func() { indexed <- db.SetRepoIndexed(ctx, f.repository, candidateCommit('2'), time.Now()) }()
				wait(1)
			}
			go func() { published <- db.PublishCallerGeneration(ctx, *f.job, f.publication) }()
			var replacement *store.Job
			if kind == "race" {
				wait(2)
			} else {
				wait(1)
				check(db.SetJobStatus(ctx, *f.job, store.StatusDone, ""))
				replacement, err = db.ClaimJob(ctx, store.JobCallerLeaf, "replacement")
				check(err)
				if replacement.LeaseToken == f.job.LeaseToken {
					t.Fatal("lease was not replaced")
				}
			}
			check(tx.Commit(ctx))
			if kind == "race" {
				check(<-indexed)
			}
			if err := <-published; !errors.Is(err, store.ErrConflict) {
				t.Fatalf("delayed publication: %v", err)
			}
			assertCallerPublicationUnavailableAtRevision(t, ctx, db, f.repository, 0)
			repo, err := db.GetRepo(ctx, f.repository)
			check(err)
			if kind == "race" && repo.IndexedCommitHash != candidateCommit('2') {
				t.Fatal("reindex did not commit")
			}
			t.Logf("delayed publisher refused, revision=%d visible=none", repo.CallerPublicationRevision)
			if replacement != nil {
				check(db.PublishCallerGeneration(ctx, *replacement, f.publication))
				check(db.Close(ctx))
				db = open()
				got, err := db.GetCallerGenerationPublication(ctx, f.repository)
				check(err)
				if got.PublicationRevision != 1 || got.Generation.Digest != f.generation.Digest {
					t.Fatal("wrong replacement after reopen")
				}
				t.Logf("replacement revision=%d visible=%s", got.PublicationRevision, got.Generation.Digest)
				check(db.ClearAllCallerPublicationStateForRestore(ctx))
				assertCallerPublicationUnavailableAtRevision(t, ctx, db, f.repository, 2)
				rows, err := db.ListCallerLeafOutcomes(ctx, f.generation)
				check(err)
				if len(rows) != 0 {
					t.Fatal("restore retained outcomes")
				}
			}
		})
	}
}

func TestPostgresCallerReplay(t *testing.T) {
	ctx := t.Context()
	const database = "phebs_call_replay"
	db := postgresFixture(t, database)()
	f := newCallerPublicationFixture(t, db, "github.com/acme/caller-replay")
	admin, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%s user=phebs_migrator dbname=%s sslmode=disable", os.Getenv("PHEBS_TEST_SOCKET"), os.Getenv("PHEBS_TEST_PORT"), database))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(context.Background()) }()

	// Both null and [] pass the stored admission validator. Simulate the
	// former without changing the canonical encoding of any other field.
	a, err := db.GetCallerGenerationAdmission(ctx, f.generation)
	if err != nil {
		t.Fatal(err)
	}
	a.Refusals = nil
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "UPDATE phebs.caller_admission SET payload=$1", raw); err != nil {
		t.Fatal(err)
	}

	pairs := []store.CallerLeafPair{f.publication.Pairs[0].Pair, f.publication.Pairs[1].Pair}
	a.RecordedAt = time.Now()
	if err := db.RecordCallerGenerationAdmission(ctx, *f.job, *a, pairs); err != nil {
		t.Fatalf("equivalent retry: %v", err)
	}
	a.PeakOpenFiles = 4 // Different from the fixture's five, still within the admission limit.
	if err := db.RecordCallerGenerationAdmission(ctx, *f.job, *a, pairs); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("changed peak: %v", err)
	}
	var after []byte
	if err := admin.QueryRow(ctx, "SELECT payload FROM phebs.caller_admission").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, after) {
		t.Fatal("replay changed the immutable admission")
	}
}

func TestPostgresCallerPublicationRollback(t *testing.T) {
	ctx := t.Context()
	const database = "phebs_call_fault"
	db := postgresFixture(t, database)()
	f := newCallerPublicationFixture(t, db, "github.com/acme/caller-fault")
	admin, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%s user=phebs_migrator dbname=%s sslmode=disable", os.Getenv("PHEBS_TEST_SOCKET"), os.Getenv("PHEBS_TEST_PORT"), database))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(context.Background()) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	// Fail the last statement after the revision has been incremented.
	exec("REVOKE INSERT ON phebs.caller_publication FROM phebs_runtime")
	if err := db.PublishCallerGeneration(ctx, *f.job, f.publication); err == nil {
		t.Fatal("published without INSERT")
	}
	assertCallerPublicationUnavailableAtRevision(t, ctx, db, f.repository, 0)
	exec("GRANT INSERT ON phebs.caller_publication TO phebs_runtime")
	if err := db.PublishCallerGeneration(ctx, *f.job, f.publication); err != nil {
		t.Fatal(err)
	}
	p, err := db.GetCallerGenerationPublication(ctx, f.repository)
	if err != nil {
		t.Fatal(err)
	}
	if p.PublicationRevision != 1 {
		t.Fatalf("retry revision %d", p.PublicationRevision)
	}
	// Equivalent JSON is not the exact sealed byte string.
	exec("UPDATE phebs.caller_publication SET pairs=pairs||convert_to(' ','UTF8')")
	if ok, err := db.CallerGenerationPublicationSummaryCurrent(ctx, p.Summary()); err != nil || ok {
		t.Fatalf("altered pairs still current: %v, %v", ok, err)
	}
	if _, err := db.GetCallerGenerationPublication(ctx, f.repository); !errors.Is(err, store.ErrInvalidCallerGenerationPublication) {
		t.Fatalf("altered pairs: %v", err)
	}
}
