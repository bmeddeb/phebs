package indexer_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
)

// The fixture has no prior index. A selector removed while the first build
// is in progress must not become searchable after the reload finishes.
func TestIndexDefersChangedSelectors(t *testing.T) {
	ctx := t.Context()
	ix, st, dir := newIndexer(t, ctx)
	name, _ := fixture(t, ctx, st, dir)
	source := config.NewSnapshots(&config.Config{
		Revisions: config.RevisionAllowlist{name: {"old": "refs/heads/main"}},
	})
	ix.Snapshots = source

	// Pause after revision resolution, before any publication. Exercise
	// the same Publish → bounded WaitIdle → End sequence as reloadServeConfig.
	var reloaded bool
	ix.AdmitDerived = func(ctx context.Context, reservation int64) error {
		// Let the initial reuse check finish. Pause after source census, so
		// the child builds and only the final publication guard can stop it.
		if reservation == 0 || reloaded {
			return nil
		}
		reload := source.BeginReload()
		defer reload.End()
		if _, err := reload.Publish(&config.Config{}); err != nil {
			return err
		}
		wait, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
		defer cancel()
		if err := reload.WaitIdle(wait); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WaitIdle returned %v, want deadline exceeded with old index job paused", err)
		}
		reloaded = true
		return nil
	}
	if err := ix.Index(ctx, store.Repo{Name: name}, false); !store.IsDeferral(err) {
		t.Fatal(err)
	}
	if !reloaded || source.Current().Generation != 2 {
		t.Fatal("reload did not finish while the old build was in progress")
	}
	repo, err := st.GetRepo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.IndexedRevisions) != 0 || repo.IndexedCommitHash != "" {
		t.Fatal("obsolete first build became visible")
	}
	if err := ix.Index(ctx, store.Repo{Name: name}, false); err != nil {
		t.Fatal(err)
	}
	repo, err = st.GetRepo(ctx, name)
	if err != nil || repo.IndexedCommitHash == "" {
		t.Fatalf("fresh retry failed: %v", err)
	}
	for _, rev := range repo.IndexedRevisions {
		if rev.Selector == "old" {
			t.Fatal("retry published obsolete selector")
		}
	}
}
