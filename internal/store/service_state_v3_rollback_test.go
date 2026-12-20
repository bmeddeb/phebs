package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/servicecatalog"
)

// A first catalog has neither a selected preimage nor a committed summary.
// Reject corruption on the second page without committing the first page.
func TestServiceStateV3FailedPrefixRollbackAtomic(t *testing.T) {
	s := newServiceCatalogV3InternalStore(t)
	ctx := t.Context()
	repo := "example.com/acme/rollback"
	commit := strings.Repeat("a", 40)
	seedServiceCatalogV3Repo(t, s, repo, commit)
	services := make([]servicecatalog.Service, 300)
	for i := range services {
		key := fmt.Sprintf("svc-%04d", i)
		services[i] = servicecatalog.Service{Key: key, DisplayName: key, Disposition: servicecatalog.DispositionAccepted, Origin: servicecatalog.OriginBase}
	}
	original := serviceStateV3Generation(t, repo, commit, "original", services)
	replacement := serviceStateV3Generation(t, repo, commit, "next", services[:1])
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(s.PublishServiceCatalogV3Candidate(ctx, original))
	begin, err := s.BeginServiceStateV3Reconcile(ctx, repo)
	check(err)
	expandServiceStateV3Plan(t, s, begin)
	for i := 0; i < begin.Plan.TotalChunks; i++ {
		c, err := s.ClaimGenerationChunk(ctx, GenerationResourceCPU, "rollback")
		check(err)
		if i == begin.Plan.TotalChunks-1 {
			check(s.FailGenerationChunk(ctx, *c, "summary failed"))
			break
		}
		_, err = s.ProcessServiceStateV3Chunk(ctx, *c)
		check(err)
		check(s.CompleteGenerationChunk(ctx, *c))
	}
	setRevision := func(rev int) {
		requireJobHistoryQuery(t, ctx, s, "UPDATE $rid SET visible_from=$rev RETURN NONE;", map[string]any{"rid": serviceStateV3ID(repo, services[len(services)-1].Key), "rev": rev})
	}
	setRevision(2)
	if err := s.PublishServiceCatalogV3Candidate(ctx, replacement); !errors.Is(err, ErrInvalidServiceStateV3) {
		t.Fatalf("invalid final page: %v", err)
	}
	pointer, err := s.GetServiceCatalogV3CandidatePointer(ctx, repo)
	check(err)
	if pointer.RootDigest != original.Root.Digest {
		t.Fatal("candidate moved on failed rollback")
	}
	if _, err := s.GetServiceStateV3Point(ctx, repo, services[0].Key); err != nil {
		t.Fatalf("first page lost on abort: %v", err)
	}
	setRevision(1)
	check(s.PublishServiceCatalogV3Candidate(ctx, replacement))
	rows, err := s.ListServiceStateV3Rows(ctx, repo, "", 1)
	check(err)
	if len(rows) != 0 {
		t.Fatal("unpublished rows survived replacement")
	}
	next, err := s.BeginServiceStateV3Reconcile(ctx, repo)
	check(err)
	runServiceStateV3Plan(t, s, next)
	summary, err := s.GetServiceStateV3Summary(ctx, repo)
	check(err)
	if summary.LiveServiceCount != 1 || summary.TombstoneCount != 0 {
		t.Fatal("failed prefix included in replacement")
	}
}
