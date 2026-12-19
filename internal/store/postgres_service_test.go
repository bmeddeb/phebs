//go:build postgresintegration

package store_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	v3 "github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
)

const serviceRepo = "example.com/acme/services"
const serviceHead = "1111111111111111111111111111111111111111"

type serviceDB interface {
	store.Store
	store.GenerationSchedulerStore
	store.ServiceCatalogV3CandidateStore
	store.ServiceStateV3ReadSource
	store.ServiceCatalogPublicationStore
	BeginServiceStateV3Reconcile(context.Context, string) (store.ServiceStateV3Begin, error)
	BeginServiceStateV3Activation(context.Context, string, string) (store.ServiceStateV3Begin, error)
	ProcessServiceStateV3Chunk(context.Context, store.GenerationChunk) (store.ServiceStateV3ChunkResult, error)
}

func mustService(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func seedServices(t *testing.T, db serviceDB) {
	t.Helper()
	mustService(t, db.UpsertRepo(t.Context(), store.Repo{Name: serviceRepo, CloneURL: "https://" + serviceRepo + ".git"}))
	mustService(t, db.SetRepoIndexed(t.Context(), serviceRepo, serviceHead, time.Now()))
}

func servicesFixture(t *testing.T, n int, version, name string) v3.Generation {
	t.Helper()
	return servicesAtCommit(t, n, version, name, serviceHead)
}
func servicesAtCommit(t *testing.T, n int, version, name, commit string) v3.Generation {
	t.Helper()
	return servicesAtPath(t, n, version, name, commit, "/catalog.json")
}
func servicesAtPath(t *testing.T, n int, version, name, commit, path string) v3.Generation {
	t.Helper()
	a := sc.Authority{Kind: sc.AuthorityOperator, ID: "catalog", Version: version}
	catalog := sc.Catalog{Schema: sc.Schema, Authority: a}
	for i := range n {
		key := fmt.Sprintf("svc-%04d", i)
		display := key
		if i == 0 {
			display = name
		}
		catalog.Services = append(catalog.Services, sc.Service{Key: key, DisplayName: display, Disposition: sc.DispositionAccepted, Origin: sc.OriginBase})
		catalog.Memberships = append(catalog.Memberships, sc.Membership{ServiceKey: key, Path: fmt.Sprintf("svc/%05d", i), Role: sc.RolePrimary, Origin: sc.OriginBase})
	}
	g, err := v3.Build(v3.Binding{Repository: serviceRepo, Authority: a, Source: v3.Source{Kind: sc.SourceOperator, Path: path, Commit: commit, CensusDigest: "sha256:" + strings.Repeat("c", 64), FileCount: 1, AcceptedFileCount: 1}}, catalog)
	mustService(t, err)
	return g
}

func startServices(t *testing.T, db serviceDB, search string) store.ServiceStateV3Begin {
	t.Helper()
	ctx := t.Context()
	var b store.ServiceStateV3Begin
	var err error
	if search == "" {
		b, err = db.BeginServiceStateV3Reconcile(ctx, serviceRepo)
	} else {
		b, err = db.BeginServiceStateV3Activation(ctx, serviceRepo, search)
	}
	mustService(t, err)
	if !b.Noop {
		p := b.Schedule
		for p.NextOffset < p.TotalItems {
			p, err = db.ExpandGenerationSchedule(ctx, p.Repository, p.Stage, p.Generation)
			mustService(t, err)
		}
	}
	return b
}
func runServices(t *testing.T, db serviceDB, search string) int {
	t.Helper()
	b := startServices(t, db, search)
	if b.Noop {
		return 0
	}
	n := 0
	for i := b.Plan.NextChunk; i < b.Plan.TotalChunks; i++ {
		c, err := db.ClaimGenerationChunk(t.Context(), store.GenerationResourceCPU, "fixture")
		mustService(t, err)
		r, err := db.ProcessServiceStateV3Chunk(t.Context(), *c)
		if err != nil {
			t.Fatalf("%T %s chunk %d: %v", db, c.Stage, i, err)
		}
		if r.Read > store.MaxServiceStateV3ChunkRows || r.Applied > r.Read || r.Settled != (i == b.Plan.TotalChunks-1) {
			t.Fatalf("chunk %d: %+v", i, r)
		}
		n += r.Applied
		mustService(t, db.CompleteGenerationChunk(t.Context(), *c))
	}
	return n
}

func TestPostgresServiceCatalog(t *testing.T) {
	ctx := t.Context()
	open := postgresFixture(t, "phebs_service")
	first := servicesFixture(t, 3, "one", "Billing")
	second := servicesFixture(t, 3, "two", "Orders")
	var want []api.ServiceDetail
	for i, db := range []serviceDB{newTestStore(t), open()} {
		seedServices(t, db)
		old := testCatalogPublication(t, serviceRepo, serviceHead, "legacy", "orders")
		mustService(t, db.PublishServiceCatalog(ctx, old))
		got, err := db.GetServiceCatalog(ctx, serviceRepo)
		mustService(t, err)
		if got.ControlRevision != 1 || got.SourceCensusDigest != old.SourceCensusDigest || !reflect.DeepEqual(got.Canonical, old.Canonical) {
			t.Fatal("legacy publication changed")
		}
		for step, g := range []v3.Generation{first, second} {
			mustService(t, db.PublishServiceCatalogV3Candidate(ctx, g))
			mustService(t, db.PublishServiceCatalogV3Candidate(ctx, g))
			observed, err := db.GetServiceCatalogV3Candidate(ctx, serviceRepo)
			mustService(t, err)
			if !reflect.DeepEqual(observed.Generation, g) || observed.ControlRevision != uint64(step+1) {
				t.Fatalf("%T catalog round trip", db)
			}
			search := candidateDigest(byte('a' + step))
			reconciled := runServices(t, db, "")
			activated := runServices(t, db, search)
			if reconciled != []int{3, 1}[step] || activated != reconciled {
				t.Fatalf("%T writes %d/%d", db, reconciled, activated)
			}
			if !startServices(t, db, "").Noop || !startServices(t, db, search).Noop {
				t.Fatal("unchanged sync scheduled work")
			}
			if i == 1 {
				mustService(t, db.Close(ctx))
				db = open()
			}
			reader, err := store.NewServiceStateV3Reader(db, v3.NewDefaultReadCache())
			mustService(t, err)
			snapshot, err := reader.AcceptedSnapshot(ctx, serviceRepo)
			mustService(t, err)
			if len(snapshot.States) != 3 || snapshot.Summary.CurrentCount != 3 {
				t.Fatal("wrong accepted set")
			}
			svc := api.NewServiceDirectoryServiceV3(api.Options{Store: db, Principal: func(context.Context) string { return "user:reader" }, AuthorizationProvider: "test"}, reader)
			page, err := svc.List(ctx, api.ServiceInventoryQuery{Repository: serviceRepo}, 10, "")
			mustService(t, err)
			if len(page.Services) != 3 {
				t.Fatal("incomplete list")
			}
			for _, item := range page.Services {
				d, err := svc.Detail(ctx, serviceRepo, item.Key)
				mustService(t, err)
				if d.Service != item || len(d.Memberships) != 1 || d.Service.Status != sc.StatusCurrent {
					t.Fatal("list/detail mismatch")
				}
				d.Service.ChangedAt = time.Time{}
				d.Repository.PublishedAt = time.Time{}
				d.Repository.StateUpdatedAt = time.Time{}
				if i == 0 {
					want = append(want, *d)
				} else {
					if !reflect.DeepEqual(*d, want[0]) {
						t.Fatalf("different service: %+v vs %+v", *d, want[0])
					}
					want = want[1:]
				}
			}
			t.Logf("%T step=%d reconcile=%d activate=%d unchanged=0 summary=%d accepted=%d", db, step, reconciled, activated, snapshot.Summary.ControlRevision, len(snapshot.States))
		}
	}
}

func TestPostgresServiceLegacy(t *testing.T) {
	db := postgresFixture(t, "phebs_service_legacy")()
	checkServiceStateIndependentTransitionsAndABA(t, db)
	checkServiceStateConcurrentReconcileAndStaleActivationFailClosed(t, db)
	checkServiceStateGenerationActivationIsAtomicAndIgnoresProposals(t, db)
}
