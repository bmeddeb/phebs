//go:build postgresintegration

package store_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/candidate"
	"github.com/bmeddeb/phebs/internal/candidatejob"
	"github.com/bmeddeb/phebs/internal/extract"
	"github.com/bmeddeb/phebs/internal/extract/sdk"
	"github.com/bmeddeb/phebs/internal/resolvercatalog"
	"github.com/bmeddeb/phebs/internal/store"
	reposync "github.com/bmeddeb/phebs/internal/sync"
)

func TestPostgresPublicationContract(t *testing.T) {
	db := postgresFixture(t, "phebs_publication")()
	checkInvalidCandidate(t, db)
	checkCandidateClearDeleteAndList(t, db)
	checkCandidateInvalidation(t, db)
	testResolverCatalogGuardedPublicationLifecycle(t, db)
	testResolverCatalogCandidateFirstPublicationFanout(t, db)
	testResolverCatalogRetiredByCandidateAndRepoTransitions(t, db)
	testResolverCatalogRestoreClearAndQueueKind(t, db)
	if err := db.ClearAllCandidateManifestPublications(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows, err := db.ListCandidateManifestPublications(t.Context()); err != nil || len(rows) != 0 {
		t.Fatalf("restore left %d pointers: %v", len(rows), err)
	}
}

type publicationExtractor struct{}

func (publicationExtractor) Domain() string { return "proto-contract" }

func (publicationExtractor) Version() string { return "proto-v1" }

func (publicationExtractor) Candidate(path string) bool { return strings.HasSuffix(path, ".proto") }

func (publicationExtractor) Extract(context.Context, sdk.Corpus, sdk.Emit) (sdk.Coverage, error) {
	return sdk.Coverage{}, nil
}

type interruptPublication struct {
	publicationStore
	stop      error
	committed bool
}

func (s interruptPublication) PublishCandidateManifest(ctx context.Context, p store.CandidateManifestPublication) error {
	if s.committed {
		if err := s.publicationStore.PublishCandidateManifest(ctx, p); err != nil {
			return err
		}
	}
	return s.stop
}

func (s interruptPublication) PublishResolverCatalog(ctx context.Context, p store.ResolverCatalogPublication) error {
	if err := s.publicationStore.PublishResolverCatalog(ctx, p); err != nil {
		return err
	}
	return s.stop
}

func TestPostgresPublicationRecovery(t *testing.T) {
	t.Run("postgresql", func(t *testing.T) {
		open := postgresFixture(t, "phebs_pub_recovery")
		checkPublicationRecovery(t, func() publicationStore { return open() })
	})
	t.Run("surrealdb", func(t *testing.T) {
		dir := t.TempDir()
		checkPublicationRecovery(t, func() publicationStore {
			db, err := store.OpenLocal(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			return db
		})
	})
}

func checkPublicationRecovery(t *testing.T, open func() publicationStore) {
	t.Helper()
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db := open()
	defer func() { check(db.Close(context.Background())) }()
	restart := func() { check(db.Close(ctx)); db = open() }
	const repo = "example.com/acme/publication"
	data, work, root := t.TempDir(), t.TempDir(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", work, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	check(os.WriteFile(filepath.Join(work, "api.proto"), []byte("syntax = \"proto3\";\n"), 0600))
	git("add", "api.proto")
	git("commit", "-m", "fixture")
	head := git("rev-parse", "HEAD")
	mirror := reposync.RepoDir(data, repo)
	check(os.MkdirAll(filepath.Dir(mirror), 0755))
	git("clone", "--bare", work, mirror)
	check(db.UpsertRepo(ctx, store.Repo{Name: repo, CloneURL: "https://" + repo + ".git"}))
	setCandidateIndexedState(t, ctx, db, repo, head, nil, nil)

	// The candidate worker has installed files but cannot commit its pointer.
	stop := errors.New("publication interrupted")
	job := store.Job{Kind: store.JobCandidate, Target: repo}
	registry := []extract.Extractor{publicationExtractor{}}
	worker, _, err := candidatejob.New(data, interruptPublication{publicationStore: db, stop: stop}, registry)
	check(err)
	if err := worker.Handle(ctx, job); !errors.Is(err, stop) || !candidate.IsPublishing(candidatejob.CandidateRoot(data), repo) {
		t.Fatalf("candidate interruption: %v", err)
	}
	restart()
	if _, err := db.GetCandidateManifestPublication(ctx, repo); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("pointer before recovery: %v", err)
	}
	// Repeat the crash on the other side of the commit. A strict marker
	// replay must preserve the already durable revision and timestamp.
	worker, _, err = candidatejob.New(data, interruptPublication{publicationStore: db, stop: stop, committed: true}, registry)
	check(err)
	if err := worker.Handle(ctx, job); !errors.Is(err, stop) {
		t.Fatalf("candidate commit interruption: %v", err)
	}
	committed, err := db.GetCandidateManifestPublication(ctx, repo)
	check(err)
	restart()
	worker, provider, err := candidatejob.New(data, db, registry)
	check(err)
	if _, err := provider.OpenCurrentPublication(ctx, repo, nil); err == nil {
		t.Fatal("marked candidate was readable")
	}
	check(worker.Handle(ctx, job))
	check(worker.Handle(ctx, job))
	ptr, err := db.GetCandidateManifestPublication(ctx, repo)
	check(err)
	if ptr.ControlRevision != 1 || !ptr.PublishedAt.Equal(committed.PublishedAt) {
		t.Fatalf("candidate replay advanced to %d", ptr.ControlRevision)
	}
	_, err = provider.OpenCurrentPublication(ctx, repo, nil)
	check(err)
	_, err = db.CancelPendingJobs(ctx, store.JobResolverCatalog, repo)
	check(err)
	identity, err := resolvercatalog.NewIdentity(repo, head, "", ptr.ManifestDigest, nil, nil)
	check(err)
	prepare := func() *resolvercatalog.Prepared {
		stage, err := resolvercatalog.NewStage(root, identity)
		check(err)
		prepared, err := stage.Seal(ctx)
		check(err)
		return prepared
	}
	// Block the final rename after marker installation to simulate a partial install.
	partial := prepare()
	path := filepath.Join(root, partial.State().Manifest)
	check(os.Mkdir(path, 0700))
	if _, err := partial.Install(ctx); err == nil || !resolvercatalog.IsPublishing(root, repo) {
		t.Fatalf("partial install: %v", err)
	}
	check(os.Remove(path))
	restart()
	report, err := resolvercatalog.Reconcile(ctx, root, db, nil)
	check(err)
	if report.PublicationsCurrent != 0 || report.ReplacementsQueued != 1 || report.StagesRemoved != 1 {
		t.Fatalf("partial recovery: %+v", report)
	}
	assertPendingResolverSuccessor(t, ctx, db, repo, true)
	_, err = db.CancelPendingJobs(ctx, store.JobResolverCatalog, repo)
	check(err)
	install := func() resolvercatalog.State {
		state, err := prepare().Install(ctx)
		check(err)
		return state
	}
	// Interrupt the resolver after the store commit, before marker cleanup.
	state := install()
	if _, err := resolvercatalog.Open(ctx, root, state); err == nil {
		t.Fatal("marked resolver was readable")
	}
	if _, err := resolvercatalog.Reconcile(ctx, root, interruptPublication{publicationStore: db, stop: stop}, nil); !errors.Is(err, stop) {
		t.Fatalf("resolver interruption: %v", err)
	}
	before, err := db.GetResolverCatalogPublication(ctx, repo)
	check(err)
	restart()
	report, err = resolvercatalog.Reconcile(ctx, root, db, nil)
	check(err)
	after, err := db.GetResolverCatalogPublication(ctx, repo)
	check(err)
	if report.MarkersRecovered != 1 || report.ReplacementsQueued != 0 || after.ControlRevision != 1 || !before.PublishedAt.Equal(after.PublishedAt) {
		t.Fatalf("lost commit replay: %+v", report)
	}
	_, err = resolvercatalog.Open(ctx, root, state)
	check(err)
	assertPendingResolverSuccessor(t, ctx, db, repo, false)

	// Remove a committed manifest, then interrupt a replacement before its
	// pointer exists. Neither a corrupt nor a stale marker may be promoted.
	check(os.Remove(path))
	restart()
	report, err = resolvercatalog.Reconcile(ctx, root, db, nil)
	check(err)
	if report.ReplacementsQueued != 1 || report.PointersCleared != 1 {
		t.Fatalf("missing: %+v", report)
	}
	assertPendingResolverSuccessor(t, ctx, db, repo, true)
	for _, damage := range []string{"corrupt", "stale"} {
		install()
		if damage == "corrupt" {
			check(os.WriteFile(path, []byte("broken"), 0600))
		} else {
			setCandidateIndexedState(t, ctx, db, repo, candidateCommit('7'), nil, nil)
		}
		report, err = resolvercatalog.Reconcile(ctx, root, db, nil)
		check(err)
		if report.PublicationsCurrent != 0 || report.ReplacementsQueued != 1 {
			t.Fatalf("%s: %+v", damage, report)
		}
		if _, err := db.GetResolverCatalogPublication(ctx, repo); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("%s pointer: %v", damage, err)
		}
		assertPendingResolverSuccessor(t, ctx, db, repo, true)
	}
	if err := db.PublishCandidateManifest(ctx, *ptr); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("obsolete candidate: %v", err)
	}
}
