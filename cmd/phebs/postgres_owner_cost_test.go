//go:build postgresintegration

package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

// The integration counters are process-wide. Keep this fixture serial and
// separate idle owner probes from checks requested by the operation.
func measureOwnerWork(t *testing.T, db *postgres.Store) {
	t.Helper()
	ctx := t.Context()
	const samples = 15
	type sample struct {
		sql, owner, idle uint64
		elapsed          time.Duration
	}
	results := make(map[string][]sample)
	measure := func(name string, run func()) {
		t.Helper()
		q, p, i := postgres.IntegrationChecks()
		start := time.Now()
		run()
		elapsed := time.Since(start)
		a, b, c := postgres.IntegrationChecks()
		results[name] = append(results[name], sample{a - q, b - p, c - i, elapsed})
	}

	// Model just the store operations for an existing non-admin session.
	// Keep reauthentication and the endpoint's repository list out of this
	// estimate. The full HTTP measurements exercise real cookies and keys.
	user, err := db.GetUserByEmail(ctx, "alice@example.com")
	requireACL(t, err)
	const token = "owner-measurement"
	requireACL(t, db.CommitAuthSession(ctx, token, []byte(user.ID), time.Now().Add(time.Hour)))
	session := func(renew bool) {
		t.Helper()
		admitted, err := db.Admit(ctx)
		requireACL(t, err)
		data, found, err := db.FindAuthSession(admitted, token, time.Now())
		requireACL(t, err)
		if !found || string(data) != user.ID {
			t.Fatal("missing fixture session")
		}
		principal, err := db.GetUserByID(admitted, string(data))
		requireACL(t, err)
		if principal.IsAdmin || principal.Disabled {
			t.Fatal("expected enabled non-admin")
		}
		repos, err := db.ListPermittedRepos(admitted, []string{"host:alice"})
		requireACL(t, err)
		if !slices.Equal(repos, []string{"example.com/alpha"}) {
			t.Fatal("unexpected grants")
		}
		if renew {
			requireACL(t, db.CommitAuthSession(admitted, token, data, time.Now().Add(time.Hour)))
		}
	}
	for n := range samples {
		measure("session-read", func() { session(false) })
		measure("session-renew", func() { session(true) })
		measure("empty-claim", func() {
			if _, err := db.ClaimJob(ctx, store.JobSync, "measure"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("empty claim: %v", err)
			}
		})
		created, err := db.CreateJob(ctx, store.JobSync, fmt.Sprintf("measure-%d", n))
		requireACL(t, err)
		var job *store.Job
		measure("claim", func() {
			job, err = db.ClaimJob(ctx, store.JobSync, "measure")
			requireACL(t, err)
		})
		if job.ID != created.ID {
			t.Fatal("wrong job claimed")
		}
		requireACL(t, db.SetJobStatus(ctx, *job, store.StatusRunning, ""))
		measure("heartbeat", func() { requireACL(t, db.HeartbeatJob(ctx, *job)) })
		measure("settle", func() { requireACL(t, db.SetJobStatus(ctx, *job, store.StatusDone, "")) })
	}
	requireACL(t, db.DeleteAuthSession(ctx, token))
	for _, name := range []string{"session-read", "session-renew", "empty-claim", "claim", "heartbeat", "settle"} {
		var queries, checks, ticks uint64
		var times []time.Duration
		for _, s := range results[name] {
			queries += s.sql
			checks += s.owner
			ticks += s.idle
			times = append(times, s.elapsed)
		}
		slices.Sort(times)
		t.Logf("owner workload=%s samples=%d sql_total=%d owner_total=%d idle_total=%d median=%s", name, len(times), queries, checks, ticks, times[len(times)/2])
	}
}
