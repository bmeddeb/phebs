//go:build postgresintegration

package store_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/analysisunit"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

func postgresFixture(t *testing.T, database string) func() *postgres.Store {
	t.Helper()
	dir := t.TempDir()
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	if err != nil {
		t.Fatal("run make ci-postgres")
	}
	s := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{
		Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: database, MaxConns: 6,
	}}
	if err := postgres.Migrate(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	return func() *postgres.Store {
		db, err := postgres.Open(t.Context(), s, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		return db
	}
}

func TestPostgresRepositoryContract(t *testing.T) {
	t.Run("postgresql", func(t *testing.T) {
		open := postgresFixture(t, "phebs_repos")
		db := open()
		checkRepoCRUD(t, db)
		checkSetRepoConnectionsRollsBackFailedReplacement(t, db)
		if err := db.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		checkRepositoryPersistence(t, true, func() repoContract { return open() })
	})
	forEachStore(t, func(t *testing.T, open contractOpen) {
		checkRepositoryPersistence(t, false, func() repoContract {
			db, err := open(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close(context.Background()) })
			return db
		})
	})
}

func checkRepositoryPersistence(t *testing.T, exactTime bool, open func() repoContract) {
	ctx := t.Context()
	db := open()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const name = "example.org/a/repo"
	stamp := time.Date(2026, 12, 13, 1, 2, 3, 123456789, time.UTC)
	unit, err := (analysisunit.Scope{Repository: name, Name: "payments", Primary: []string{"services/payments/src"}}).State()
	must(err)
	repo := store.Repo{Name: name, CloneURL: "https://example.org/a/repo", DefaultBranch: "main", PushedAt: &stamp}
	must(db.UpsertRepo(ctx, repo))
	must(db.SetRepoConnections(ctx, "A", []string{name}))
	must(db.SetRepoConnections(ctx, "B", []string{name}))
	must(db.PruneConnections(ctx, []string{"B"}))
	revisions := []store.IndexedRevision{{Selector: "HEAD", Branch: "HEAD", Commit: "a"}, {Selector: "stable", Branch: "refs/heads/stable", Commit: "b"}}
	must(db.SetRepoIndexedState(ctx, name, "a", revisions, unit, stamp))
	before, err := db.GetRepo(ctx, name)
	must(err)
	if before.IndexedAt == nil || before.PushedAt == nil {
		t.Fatal("timestamps missing")
	}
	if exactTime {
		if !before.IndexedAt.Equal(stamp) || !before.PushedAt.Equal(stamp) {
			t.Fatal("lost nanoseconds")
		}
	} else if !before.IndexedAt.Equal(stamp.Truncate(time.Second)) || !before.PushedAt.Equal(stamp.Truncate(time.Second)) {
		if !before.IndexedAt.Equal(stamp) || !before.PushedAt.Equal(stamp) {
			t.Fatal("unexpected timestamp conversion")
		}
	}
	t.Logf("input=%s indexed=%s pushed=%s", stamp, *before.IndexedAt, *before.PushedAt)
	must(db.Close(ctx))
	db = open()
	got, err := db.GetRepo(ctx, name)
	must(err)
	if got.TypedIncarnation == "" || got.TypedIncarnation != before.TypedIncarnation ||
		got.IndexedCommitHash != "a" || !reflect.DeepEqual(got.IndexedRevisions, revisions) ||
		!analysisunit.EqualState(got.IndexedAnalysisUnit, unit) || got.IndexedAt == nil || !got.IndexedAt.Equal(*before.IndexedAt) ||
		got.PushedAt == nil || !got.PushedAt.Equal(*before.PushedAt) {
		t.Fatalf("unexpected reopened repository: %+v", got)
	}
	checkMembership := func(orphaned bool) {
		t.Helper()
		rows, err := db.RepoStatuses(ctx)
		must(err)
		for _, st := range rows {
			if st.Name == name {
				if st.Orphaned != orphaned || (!orphaned && !reflect.DeepEqual(st.Connections, []string{"B"})) {
					t.Fatal("incorrect orphan or membership")
				}
				return
			}
		}
		t.Fatal("missing status")
	}
	conns, err := db.GetRepoConnections(ctx, name)
	must(err)
	if !reflect.DeepEqual(conns, []string{"B"}) {
		t.Fatalf("stale credential source: %v", conns)
	}
	checkMembership(false)
	must(db.PruneConnections(ctx, []string{}))
	checkMembership(true)
	must(db.SetRepoIndexedState(ctx, name, "a", revisions, unit, stamp))
	same, err := db.GetRepo(ctx, name)
	must(err)
	if same.EvidenceRevision != before.EvidenceRevision || same.TypedSourceEpoch != before.TypedSourceEpoch {
		t.Fatal("noop invalidated state")
	}
	repo.DefaultBranch = "trunk"
	result := make(chan error, 2)
	go func() { result <- db.UpsertRepo(ctx, repo) }()
	go func() { result <- db.SetRepoIndexed(ctx, name, "c", stamp) }()
	must(<-result)
	must(<-result)
	after, err := db.GetRepo(ctx, name)
	must(err)
	if after.DefaultBranch != "trunk" || after.IndexedCommitHash != "c" || after.IndexedAnalysisUnit != nil ||
		after.TypedSourceEpoch != before.TypedSourceEpoch+1 || after.EvidenceRevision != before.EvidenceRevision+1 {
		t.Fatalf("lost update or stale source: %+v", after)
	}
	must(db.SetRepoDeleting(ctx, name, true))
	must(db.DeleteRepo(ctx, name))
	if err := db.SetRepoIndexed(ctx, name, "late", stamp); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("late update: %v", err)
	}
	if _, err := db.GetRepo(ctx, name); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("deleted repository reappeared")
	}
}
