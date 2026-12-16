//go:build postgresintegration

package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

func TestPostgresEventRetention(t *testing.T) {
	ctx := t.Context()
	cfg := ownerConfig(t, "phebs_event_prune")
	if err := migrate(ctx, cfg, migrations[:8]); err != nil {
		t.Fatal(err)
	}
	if db, err := openPool(ctx, cfg); db != nil || !errors.Is(err, errSchema) {
		t.Fatal("accepted schema without events")
	}
	if err := Migrate(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db := openOwner(t, cfg, dir)
	cutoff := time.Now().UTC().Add(-time.Hour)
	// Leave one full batch and one row for the next process.
	for _, sql := range []string{
		`INSERT INTO phebs.audit_event SELECT n::text,'test','','','','','','',200,$1 FROM generate_series(1,$2::int) n`,
		`INSERT INTO phebs.usage_event SELECT n::text,'search','','','{}',0,0,0,$1 FROM generate_series(1,$2::int) n`,
	} {
		if _, err := db.pool.Exec(ctx, sql, instant(&cutoff), 2*eventBatchSize+1); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{pruneAudit, pruneUsage} {
		if n, err := db.pruneEventBatch(ctx, statement, cutoff); err != nil || n != eventBatchSize {
			t.Fatalf("first batch=%d: %v", n, err)
		}
	}
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	db = openOwner(t, cfg, dir)
	start := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		<-start
		for range 12 {
			if err := db.AppendAuditEvent(ctx, store.AuditEvent{Action: "auth.login", Status: 200}); err != nil {
				done <- err
				return
			}
			if err := db.RecordUsageEvent(ctx, store.UsageEvent{Kind: "search"}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	close(start)
	a, errA := db.PruneAuditEvents(ctx, cutoff)
	u, errU := db.PruneUsageEvents(ctx, cutoff)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if a != eventBatchSize+1 || u != a || errA != nil || errU != nil {
		t.Fatalf("after reopen: audit=%d (%v) usage=%d (%v)", a, errA, u, errU)
	}
	audits, err := db.ListAuditEvents(ctx, 0, 100)
	if err != nil || len(audits) != 12 {
		t.Fatalf("audit survivors=%d: %v", len(audits), err)
	}
	usage, err := db.ListUsageEvents(ctx, time.Time{})
	if err != nil || len(usage) != 12 {
		t.Fatalf("usage survivors=%d: %v", len(usage), err)
	}
	for i, a := range audits {
		if a.ID == "" || !a.CreatedAt.After(cutoff) || usage[i].ID == "" || !usage[i].CreatedAt.After(cutoff) || len(usage[i].Repos) != 0 {
			t.Fatal("missing generated identity, timestamp or wrong survivor")
		}
	}
	if err := db.AppendAuditEvent(ctx, audits[0]); !errors.Is(err, errEvent) {
		t.Fatal("duplicate audit ID accepted")
	}
	if err := db.RecordUsageEvent(ctx, usage[0]); !errors.Is(err, errEvent) {
		t.Fatal("duplicate usage ID accepted")
	}
}
