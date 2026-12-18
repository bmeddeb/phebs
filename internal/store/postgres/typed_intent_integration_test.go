//go:build postgresintegration

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
)

type typedInstallation interface {
	typedCoordinator
	UpsertRepo(context.Context, store.Repo) error
	SetRepoIndexed(context.Context, string, string, time.Time) error
	SetRepoDeleting(context.Context, string, bool) error
	DeleteRepo(context.Context, string) error
	GetTypedSource(context.Context, string) (typedindex.Source, error)
	GetTypedIndexIntent(context.Context, string) (store.TypedIndexIntent, error)
	InstallTypedProfile(context.Context, string, typedindex.Profile, string, int64) (store.TypedIndexIntent, error)
	InstallTypedProfileExpectedSource(context.Context, typedindex.Source, typedindex.Profile, string, int64) (store.TypedIndexIntent, error)
	Close(context.Context) error
}

func TestPostgresTypedIntent(t *testing.T) {
	ctx := t.Context()
	digest := "sha256:" + strings.Repeat("b", 64)
	tool := typedindex.Tool{Version: "0.2.7", Digest: digest}
	raw, err := json.Marshal(typedindex.ProfileDefinition{
		Schema: typedindex.ProfileSchema, Name: "reduced", Provider: typedindex.ProviderID,
		Tools:  typedindex.Tools{Bazel: tool, RulesGo: tool, Go: tool, Driver: tool, Indexer: tool, Planner: tool, Launcher: tool},
		Config: typedindex.ReducedConfig(), Policy: typedindex.MeasuredPolicy(), BundleDigest: digest, ImageDigest: digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := typedindex.DecodeProfile(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("surrealkv", func(t *testing.T) {
		dir := t.TempDir()
		checkTypedInstallation(t, profile, digest, func() typedInstallation {
			db, err := store.OpenLocal(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			return db
		})
	})
	t.Run("postgresql", func(t *testing.T) {
		cfg := ownerConfig(t, "phebs_typed")
		if err := migrate(t.Context(), cfg, migrations[:15]); err != nil {
			t.Fatal(err)
		}
		if db, err := openPool(t.Context(), cfg); db != nil || !errors.Is(err, errSchema) {
			t.Fatal("opened before typed request migration")
		}
		if err := migrate(t.Context(), cfg, migrations[:16]); err != nil {
			t.Fatal(err)
		}
		if db, err := openPool(t.Context(), cfg); db != nil || !errors.Is(err, errSchema) {
			t.Fatal("opened before typed execution migration")
		}
		if err := Migrate(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		open := func() *Store { return openOwner(t, cfg, dir) }
		checkTypedInstallation(t, profile, digest, func() typedInstallation { return open() })
		checkStoredIntent(t, profile, digest, open)
	})
}

func checkTypedInstallation(t *testing.T, p typedindex.Profile, universe string, open func() typedInstallation) {
	t.Helper()
	ctx := t.Context()
	const repo = "example.invalid/typed"
	head := strings.Repeat("a", 40)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := open()
	defer func() { must(db.Close(context.Background())) }()
	must(db.UpsertRepo(ctx, store.Repo{Name: repo}))
	if _, err := db.GetTypedSource(ctx, repo); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unindexed: %v", err)
	}
	must(db.SetRepoIndexed(ctx, repo, head, time.Now()))
	source, err := db.GetTypedSource(ctx, repo)
	must(err)
	if _, err := db.GetTypedIndexIntent(ctx, repo); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no intent: %v", err)
	}
	for _, epoch := range []int64{-1, math.MaxInt64} {
		if _, err := db.InstallTypedProfile(ctx, repo, p, universe, epoch); !errors.Is(err, typedindex.Invalid) {
			t.Fatalf("invalid epoch %d: %v", epoch, err)
		}
	}
	first, err := db.InstallTypedProfileExpectedSource(ctx, source, p, universe, 0)
	must(err)
	if first.ProfileEpoch != 1 || first.ProfileDigest != p.Digest() || first.UniverseDigest != universe {
		t.Fatal("wrong initial intent")
	}
	must(db.Close(ctx))
	db = open()
	after, err := db.GetTypedIndexIntent(ctx, repo)
	must(err)
	reopened, err := db.GetTypedSource(ctx, repo)
	must(err)
	if after != first || reopened != source {
		t.Fatal("restart changed profile or source")
	}
	db = checkTypedRequests(t, db, open, p, source, universe)
	must(db.SetRepoIndexed(ctx, repo, strings.Repeat("c", 40), time.Now()))
	must(db.SetRepoIndexed(ctx, repo, head, time.Now()))
	if _, err := db.InstallTypedProfileExpectedSource(ctx, source, p, universe, 1); !errors.Is(err, typedindex.Stale) {
		t.Fatalf("ABA source: %v", err)
	}
	current, err := db.GetTypedSource(ctx, repo)
	must(err)
	if current.Generation == source.Generation || current.Commit != source.Commit {
		t.Fatal("lost source epoch")
	}
	next, err := db.InstallTypedProfileExpectedSource(ctx, current, p, universe, 1)
	must(err)
	if next.ProfileEpoch != 2 {
		t.Fatal("equal profile did not advance epoch")
	}
	if _, err := db.InstallTypedProfile(ctx, repo, p, universe, 1); !errors.Is(err, typedindex.Stale) {
		t.Fatalf("old epoch: %v", err)
	}
	must(db.SetRepoDeleting(ctx, repo, true))
	if _, err := db.GetTypedIndexIntent(ctx, repo); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleting: %v", err)
	}
	must(db.DeleteRepo(ctx, repo))
	must(db.UpsertRepo(ctx, store.Repo{Name: repo}))
	must(db.SetRepoIndexed(ctx, repo, head, time.Now()))
	if _, err := db.GetTypedIndexIntent(ctx, repo); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("recreated repo inherited intent: %v", err)
	}
	if _, err := db.InstallTypedProfileExpectedSource(ctx, current, p, universe, 0); !errors.Is(err, typedindex.Stale) {
		t.Fatalf("old incarnation: %v", err)
	}
}

func checkStoredIntent(t *testing.T, p typedindex.Profile, universe string, open func() *Store) {
	ctx := t.Context()
	const repo = "example.invalid/typed"
	db := open()
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := db.InstallTypedProfile(ctx, repo, p, universe, 0); results <- err }()
	}
	a, b := <-results, <-results
	if !(a == nil && errors.Is(b, typedindex.Stale) || b == nil && errors.Is(a, typedindex.Stale)) {
		t.Fatalf("competing first installs: %v, %v", a, b)
	}
	intent, err := db.GetTypedIndexIntent(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	source, err := db.GetTypedSource(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	raw := typedPlanInput(t, source, p, 1, universe, "restart")
	checkTypedAdmissionRollback(t, db, repo, raw)
	status, err := db.EnqueueTypedIndex(ctx, repo, raw)
	if err != nil {
		t.Fatal(err)
	}
	intent.Desired = status.Desired
	setBody := func(v store.TypedIndexIntent) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, "UPDATE phebs.typed_index_intent SET body=$2 WHERE repo=$1", repo, raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.CancelTypedIndex(ctx, repo, universe); !errors.Is(err, typedindex.Stale) {
		t.Fatalf("canceled a different request: %v", err)
	}
	for range 2 {
		if err := db.CancelTypedIndex(ctx, repo, intent.Desired); err != nil {
			t.Fatal(err)
		}
	}
	reopen := func(want store.TypedIndexIntent) {
		t.Helper()
		if err := db.Close(ctx); err != nil {
			t.Fatal(err)
		}
		db = open()
		got, err := db.GetTypedIndexIntent(ctx, repo)
		if err != nil || got != want {
			t.Fatalf("restart lost intent: %v", err)
		}
	}
	intent.Canceled = true
	reopen(intent)
	// Model the imported administrator record after offline restore.
	intent.Desired = ""
	intent.Canceled = false
	intent.RestoreRequired = true
	setBody(intent)
	reopen(intent)
	if _, err := db.EnqueueTypedIndex(ctx, repo, raw); !errors.Is(err, typedindex.Disabled) {
		t.Fatalf("restored intent admitted: %v", err)
	}
	corrupt := intent
	corrupt.ProfileDigest = "sha256:" + strings.Repeat("d", 64)
	setBody(corrupt)
	if _, err := db.GetTypedIndexIntent(ctx, repo); !errors.Is(err, typedindex.Invalid) {
		t.Fatalf("profile digest mismatch: %v", err)
	}
	if _, err := db.InstallTypedProfile(ctx, repo, p, universe, 1); !errors.Is(err, typedindex.Invalid) {
		t.Fatalf("overwrote corrupt intent: %v", err)
	}
	setBody(intent)
	next, err := db.InstallTypedProfile(ctx, repo, p, universe, 1)
	if err != nil || next.ProfileEpoch != 2 || next.Desired != "" || next.Canceled || next.RestoreRequired {
		t.Fatalf("reinstallation: %v", err)
	}
	checkTypedRootCapacity(t, db, p, source, universe)
	checkTypedAttemptCapacity(t, db, p, source, universe)
}
