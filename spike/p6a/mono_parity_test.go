package p6a

import (
	"math"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/search"
	"github.com/bmeddeb/phebs/internal/servicequery"
)

func monoServiceResponses(t *testing.T, p parityClient, src Source, key string, partitioned bool) search.Result {
	t.Helper()
	p.serviceKey = key
	q := parityCase{"sharedNeedle", 10, 2, src.Repo}
	scope := search.ScopeSelector{Kind: search.ScopeService, Repository: src.Repo, ServiceKey: key}
	r := p.compareResponses(t, q, func(r *search.Result) {
		t.Helper()
		r.Stats.DurationMS = 0
		if !search.ValidServiceReceipt(scope, q.expr, r) || r.Scope.ServiceStatus != "current" ||
			len(r.Files) != q.count || r.Stats.FileCount != q.count || r.Stats.MatchCount != q.count {
			t.Fatalf("invalid %s service result %+v", key, r)
		}
		a := *r.Scope.Authority
		if partitioned {
			must(t, servicequery.ValidatePartitionAuthority(a))
		} else {
			must(t, servicequery.ValidateAuthority(a))
		}
		if a.ServiceKey != key || a.Repository != src.Repo || a.RevisionCommit != src.Head || a.PathCount != 2 ||
			a.CurrentCatalogGeneration != a.ActiveCatalogGeneration {
			t.Fatalf("incorrect binding for service %s: %+v", key, a)
		}
		want := map[string]bool{"shared/common.txt": true, map[string]string{"orders": "orders/orders.txt", "billing": "billing/client.txt"}[key]: true}
		for _, f := range r.Files {
			if f.Repo != src.Repo || f.Ref != src.Head || !want[f.Path] || len(f.Chunks) != 1 ||
				!strings.Contains(f.Chunks[0].Content, q.expr) {
				t.Fatalf("wrong or duplicate service result %+v", f)
			}
			delete(want, f.Path)
		}
	})
	// Each transport has already validated its own physical topology.
	// Keep source generation, membership paths and citations comparable.
	r.Scope.Authority.TopologyPolicy = ""
	return r
}

// Verify an actual tie on relevance across buckets at the display cutoff.
// The direct runner supplies the final within-shard positional tiebreaker.
func checkMonoTies(t *testing.T, d *directServer) {
	t.Helper()
	r, scores, err := d.SearchRanked(t.Context(), "tieNeedle", search.Options{MaxMatches: 4})
	must(t, err)
	if len(r.Files) != 4 || len(scores) != 4 {
		t.Fatal("missing candidates around top-three cutoff")
	}
	buckets := map[int]bool{}
	for i, f := range r.Files {
		buckets[monoBucket(f.Path, 4)] = true
		if math.Floor(scores[i]/100) != math.Floor(scores[0]/100) {
			t.Fatalf("fixture no longer exercises relevance ties: %v", scores)
		}
	}
	if len(buckets) < 2 {
		t.Fatal("cutoff does not exercise cross-bucket ties")
	}
}

func checkMonoParity(t *testing.T, f *corpus, d *directServer, m *monoCoordinator) {
	t.Helper()
	checkMonoTies(t, d)
	repo, err := d.st.GetRepo(t.Context(), f.sources[0].Repo)
	must(t, err)
	service := directService(t, d.root, *repo, f.sources[0].Catalog)
	limited := newDirect(t, d.root, d.binary, d.origins, d.st, []string{restrictedID})
	defer limited.Close()
	baseline := newParityClient(t, d, d)
	distributed := newParityClient(t, m.View(readerID, false), m.View(readerID, true))
	scoped := newParityClient(t, service, service)
	narrow := newParityClient(t, limited, limited)
	restricted := newParityClient(t, m.View(restrictedID, false), m.View(restrictedID, true))
	symbols := 0
	if _, err := exec.LookPath("universal-ctags"); err == nil || os.Getenv("PHEBS_P6B_CTAGS") != "" {
		symbols = 1
	}
	for _, tc := range []struct {
		name    string
		q       parityCase
		limited bool
	}{
		{"mixed", parityCase{"sharedNeedle", 500, 255, ""}, false},
		{"ties", parityCase{"tieNeedle", 3, 3, ""}, false},
		{"current", parityCase{"updatedToken", 10, 1, ""}, false},
		{"stable", parityCase{"initialToken rev:stable", 10, 2, ""}, false},
		{"ignored", parityCase{"blockedMarker", 10, 0, ""}, false},
		{"oversized", parityCase{"oversizedMarker", 10, 0, ""}, false},
		{"symbol", parityCase{"sym:PartitionExample", 10, symbols, ""}, false},
		{"restricted", parityCase{"sharedNeedle", 500, 252, ""}, true},
		{"hidden", parityCase{"sharedNeedle repo:p6/r1", 10, 0, ""}, true},
		{"revoked", parityCase{"sharedNeedle", 500, 0, ""}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			left, right := baseline, distributed
			if tc.limited {
				left, right = narrow, restricted
			}
			if tc.name == "revoked" {
				for _, st := range []Catalog{d.st, m.c.st} {
					must(t, st.SetRepoPermissions(t.Context(), repo.Name, []string{readerID}))
					defer func() { must(t, st.SetRepoPermissions(t.Context(), repo.Name, []string{readerID, restrictedID})) }()
				}
			}
			want := left.compareTransports(t, f, tc.q, tc.limited)
			got := right.compareTransports(t, f, tc.q, tc.limited)
			for i, file := range want.Files {
				if !reflect.DeepEqual(file, got.Files[i]) {
					t.Fatalf("rank %d: direct %+v distributed %+v", i, file, got.Files[i])
				}
			}
			if !reflect.DeepEqual(want.Scope, got.Scope) {
				t.Fatalf("different receipts: direct %+v distributed %+v", want.Scope, got.Scope)
			}
		})
	}
	for _, key := range []string{"orders", "billing"} {
		t.Run(key, func(t *testing.T) {
			want := monoServiceResponses(t, scoped, f.sources[0], key, false)
			got := monoServiceResponses(t, distributed, f.sources[0], key, true)
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("service parity for %s: direct %+v %+v distributed %+v %+v", key, want, want.Scope.Authority, got, got.Scope.Authority)
			}
		})
	}
}
