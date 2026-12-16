//go:build postgresintegration

package store_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

type eventStore interface {
	store.AuditStore
	store.AnalyticsStore
	Close(context.Context) error
}

func TestPostgresEventContract(t *testing.T) {
	for _, backend := range []string{"surrealkv", "postgresql"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			open := func() eventStore {
				s, err := store.OpenLocal(ctx, dir)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			if backend == "postgresql" {
				pg := postgresFixture(t, "phebs_events")
				open = func() eventStore { return pg() }
			}
			db := open()
			t.Cleanup(func() {
				if err := db.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
			if db.AppendAuditEvent(ctx, store.AuditEvent{}) == nil || db.RecordUsageEvent(ctx, store.UsageEvent{}) == nil {
				t.Fatal("accepted empty event")
			}
			for _, args := range [][2]int{{-1, 1}, {0, 0}} {
				if _, err := db.ListAuditEvents(ctx, args[0], args[1]); err == nil {
					t.Fatal("accepted invalid page")
				}
			}
			cutoff := time.Date(2026, 12, 10, 8, 0, 0, 123456789, time.UTC)
			var repos []string
			for i := 0; i < store.UsageRepoLimit+2; i++ {
				repos = append(repos, fmt.Sprintf("example.com/r%02d", i))
			}
			input := append([]string{repos[0]}, repos...)
			original := slices.Clone(input)
			// Scramble insertion order. Four tied events span three two-row pages.
			audits := make([]store.AuditEvent, 6)
			usage := make([]store.UsageEvent, 6)
			for _, n := range []int{2, 5, 1, 3, 0, 4} {
				stamp := cutoff
				if n == 0 {
					stamp = cutoff.Add(-time.Nanosecond)
				}
				if n == 5 {
					stamp = cutoff.Add(time.Nanosecond)
				}
				id := []string{"event04", "event00", "event01", "event03", "event05", "event02"}[n]
				a := store.AuditEvent{ID: id, Action: "post-api-reindex", Target: "example.com/a", ActorID: "actor",
					ActorEmail: "actor@example.invalid", SourceIP: "127.0.0.1", AuthMethod: "api_key", APIKeyID: "key-id", Status: 403, CreatedAt: stamp}
				if err := db.AppendAuditEvent(ctx, a); err != nil {
					t.Fatal(err)
				}
				audits[5-n] = a
				u := store.UsageEvent{ID: id, Kind: "search", ActorID: "actor", APIKeyID: "key-id", Repos: input, MatchCount: 42, FileCount: 31, DurationMS: 17, CreatedAt: stamp}
				if err := db.RecordUsageEvent(ctx, u); err != nil {
					t.Fatal(err)
				}
				u.Repos = repos[:store.UsageRepoLimit]
				usage[n] = u
			}
			if !slices.Equal(input, original) {
				t.Fatal("usage input changed")
			}
			if err := db.Close(ctx); err != nil {
				t.Fatal(err)
			}
			db = open()
			for _, limit := range []int{1, 2, 3, 4} {
				var all []store.AuditEvent
				for offset := 0; offset <= len(audits); offset += limit {
					page, err := db.ListAuditEvents(ctx, offset, limit)
					if err != nil || len(page) > limit {
						t.Fatalf("page %d: %v", offset, err)
					}
					all = append(all, page...)
				}
				if !slices.Equal(all, audits) {
					t.Fatalf("audit ordering or fields differ at page size %d", limit)
				}
			}
			for _, window := range []struct {
				since time.Time
				want  []store.UsageEvent
			}{
				{cutoff.Add(-2 * time.Nanosecond), usage}, {cutoff.Add(-time.Nanosecond), usage[1:]}, {cutoff, usage[5:]},
			} {
				got, err := db.ListUsageEvents(ctx, window.since)
				if err != nil || !reflect.DeepEqual(got, window.want) {
					t.Fatalf("usage after %v: count=%d, want=%d, error=%v", window.since, len(got), len(window.want), err)
				}
			}
			for _, prune := range []func(context.Context, time.Time) (int, error){db.PruneAuditEvents, db.PruneUsageEvents} {
				if n, err := prune(ctx, cutoff); err != nil || n != 5 {
					t.Fatalf("pruned %d, want 5: %v", n, err)
				}
				if n, err := prune(ctx, cutoff); err != nil || n != 0 {
					t.Fatalf("repeat pruned %d: %v", n, err)
				}
			}
			if a, err := db.ListAuditEvents(ctx, 0, 10); err != nil || !slices.Equal(a, audits[:1]) {
				t.Fatal("unexpected audit survivor")
			}
			if u, err := db.ListUsageEvents(ctx, cutoff.Add(-time.Hour)); err != nil || !reflect.DeepEqual(u, usage[5:]) {
				t.Fatal("unexpected usage survivor")
			}
		})
	}
}
