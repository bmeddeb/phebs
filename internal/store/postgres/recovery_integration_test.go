//go:build postgresintegration

package postgres

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

func TestPostgresHistoryAndReaper(t *testing.T) {
	ctx := t.Context()
	s := ownerConfig(t, "phebs_history")
	if err := Migrate(ctx, s); err != nil {
		t.Fatal(err)
	}
	db := openOwner(t, s, t.TempDir())
	_, err := db.pool.Exec(ctx, `INSERT INTO phebs.job(kind,target,status,created_at)
 SELECT 'indexing_job',n::text,'done',ARRAY[n,0] FROM generate_series(1,10000) n;
 INSERT INTO phebs.job(kind,target,status,created_at,claimed_by,lease,heartbeat_at)
 SELECT 'indexing_job',n::text,'running',ARRAY[n,0],'worker',n::text,ARRAY[n,0] FROM generate_series(1,257) n`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{256, 1, 0} {
		n, err := db.ReapStale(ctx, store.JobIndex, time.Second, 1)
		if err != nil || n != want {
			t.Fatalf("reaped %d want %d: %v", n, want, err)
		}
	}
	if _, err := db.ListJobs(ctx, store.JobIndex, ""); !errors.Is(err, store.ErrResultLimit) {
		t.Fatal("unbounded list")
	}
	q := store.JobPageQuery{Kind: store.JobIndex, Status: store.StatusFailed, Limit: 31}
	prev := ""
	n := 0
	for {
		page, err := db.ListJobsPage(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Jobs) > q.Limit {
			t.Fatal("page overflow")
		}
		for _, j := range page.Jobs {
			if j.ID <= prev || j.LeaseToken != "" || j.Status != store.StatusFailed {
				t.Fatal("invalid history row")
			}
			prev = j.ID
			n++
		}
		if page.Next == nil {
			break
		}
		if q.After != nil && q.After.ID >= page.Next.ID {
			t.Fatal("cursor did not advance")
		}
		q.After = page.Next
	}
	if n != 257 {
		t.Fatalf("failed history count %d", n)
	}
	if _, err := db.CreateJob(ctx, store.JobFetch, strings.Repeat("ø", 1100)); err != nil {
		t.Fatal(err)
	}
	page, err := db.ListJobsPage(ctx, store.JobPageQuery{Kind: store.JobFetch, Limit: 1})
	if err != nil || len(page.Jobs) != 1 || !page.Jobs[0].TargetTruncated || len([]rune(page.Jobs[0].Target)) != store.MaxJobHistoryTargetCharacters {
		t.Fatal("history truncation")
	}
}
