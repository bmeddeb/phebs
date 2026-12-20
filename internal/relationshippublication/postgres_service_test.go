//go:build postgresintegration

package relationshippublication

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/pipelinerefusal"
	"github.com/bmeddeb/phebs/internal/rpccallerposting"
	"github.com/bmeddeb/phebs/internal/servicecatalogv3"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

type servicePublicationDB interface {
	store.Store
	store.GenerationSchedulerStore
	store.ServiceCatalogV3CandidateStore
	store.ServiceStateV3ReadSource
	store.ServiceRuntimeSelectorReader
	store.ServiceRuntimeSelectorWriter
	PublishPinStoreV3
	BeginServiceStateV3Reconcile(context.Context, string) (store.ServiceStateV3Begin, error)
	BeginServiceStateV3Activation(context.Context, string, string) (store.ServiceStateV3Begin, error)
	ProcessServiceStateV3Chunk(context.Context, store.GenerationChunk) (store.ServiceStateV3ChunkResult, error)
}

// Only the synthetic upstream extraction run uses the fixture pin. Catalog
// pins, state, selector and the relationship publication are all real.
type catalogPins struct {
	servicePublicationDB
	evidence testPublishPinsV3
}

func (p *catalogPins) PinPartitionedExtractionRun(ctx context.Context, id, owner string) error {
	return p.evidence.PinPartitionedExtractionRun(ctx, id, owner)
}
func (p *catalogPins) UnpinPartitionedExtractionRun(ctx context.Context, id, owner string) error {
	return p.evidence.UnpinPartitionedExtractionRun(ctx, id, owner)
}

func openRelationshipStores(t *testing.T, database string) (*store.Surreal, *postgres.Store) {
	t.Helper()
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	check(err)
	cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: database, MaxConns: 6}}
	check(postgres.Migrate(ctx, cfg))
	pg, err := postgres.Open(ctx, cfg, t.TempDir())
	check(err)
	t.Cleanup(func() { check(pg.Close(context.Background())) })
	sur, err := store.OpenLocal(ctx, t.TempDir())
	check(err)
	t.Cleanup(func() { check(sur.Close(context.Background())) })
	return sur, pg
}

func TestPostgresServiceRelationships(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sur, pg := openRelationshipStores(t, "phebs_service_view")
	const repo = "example.com/acme/v3-relationships"
	_, g := relationshipCatalogV3Test(t, repo, 2)
	upstream := relationshipUpstreamV3Test(t, repo)
	resolver := relationshipResolverV3Test(t, repo, upstream)
	postings := []rpccallerposting.Posting{rpcPosting("a", "resolved", "grpc", "first.v1/Get", "services/00000/call.go", "")}
	rpc := fakeRPC{root: relationshipRPCV3Test(t, repo, resolver.root, upstream, postings), values: postings}
	kafka := fakeKafka{root: relationshipKafkaV3Test(t, repo, rpc.root.Authority, upstream, nil)}
	var want []ServiceRecordV3
	for i, db := range []servicePublicationDB{sur, pg} {
		check(db.UpsertRepo(ctx, store.Repo{Name: repo, CloneURL: "https://" + repo + ".git"}))
		check(db.SetRepoIndexed(ctx, repo, strings.Repeat("a", 40), time.Now()))
		check(db.PublishServiceCatalogV3Candidate(ctx, g))
		run := func(b store.ServiceStateV3Begin, err error) {
			t.Helper()
			check(err)
			_, err = db.ExpandGenerationSchedule(ctx, repo, b.Schedule.Stage, b.Plan.Digest)
			check(err)
			for range b.Plan.TotalChunks {
				c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceCPU, "relationships")
				check(err)
				_, err = db.ProcessServiceStateV3Chunk(ctx, *c)
				check(err)
				check(db.CompleteGenerationChunk(ctx, *c))
			}
		}
		run(db.BeginServiceStateV3Reconcile(ctx, repo))
		run(db.BeginServiceStateV3Activation(ctx, repo, fixedDigest("1")))
		reader, err := store.NewServiceStateV3Reader(db, servicecatalogv3.NewDefaultReadCache())
		check(err)
		snapshot, err := reader.AcceptedSnapshot(ctx, repo)
		check(err)
		path := t.TempDir()
		prepared, err := BuildV3(ctx, BuildRequestV3{Root: path, Catalog: g, States: snapshot.States, ServiceSummary: snapshot.Summary, Resolver: resolver, RPC: rpc, Kafka: kafka, Upstream: upstream})
		check(err)
		published, err := PublishV3(ctx, prepared, &catalogPins{servicePublicationDB: db})
		check(err)
		root := published.Root()
		sel, err := db.SelectServiceRuntimeV3(ctx, store.ServiceRuntimeSelectionRequest{Repository: repo, Target: store.ServiceRuntimeTarget{
			CatalogRootDigest: g.Root.Digest, CatalogControlRevision: snapshot.Pointer.ControlRevision, StateControlRevision: snapshot.Summary.ControlRevision,
			StateSummaryDigest: snapshot.Summary.SummaryDigest, SearchGenerationDigest: snapshot.Summary.ActiveSearchGeneration,
			RelationshipGenerationDigest: root.GenerationDigest, RelationshipRootDigest: root.Digest}})
		check(err)
		current, err := db.GetServiceRuntimeSelector(ctx, repo)
		check(err)
		pub, err := OpenGenerationV3(ctx, path, repo, current.RelationshipGenerationDigest, current.RelationshipRootDigest)
		check(err)
		var got []ServiceRecordV3
		for _, key := range []string{"service-00000", "service-00001"} {
			record, err := pub.ReadService(ctx, key)
			check(err)
			got = append(got, record)
		}
		if _, err := pub.ReadService(ctx, "missing"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing: %v", err)
		}
		check(db.ConfirmServiceRuntimeSelector(ctx, sel))
		if len(got[0].References) != 1 || len(got[1].References) != 0 {
			t.Fatal("wrong references")
		}
		if i == 0 {
			want = got
		} else if !reflect.DeepEqual(want, got) {
			t.Fatalf("relationship query mismatch: %+v vs %+v", got, want)
		}
		t.Logf("%T generation=%s references=1,0 missing=not-found", db, root.GenerationDigest)
	}
}

// A relationship build has one offset. Even a higher attempt at that
// offset in an older schedule must not mask a current build refusal.
func TestPostgresRelationshipTerminalFailure(t *testing.T) {
	sur, pg := openRelationshipStores(t, "phebs_relationship_failure")
	for name, db := range map[string]RuntimeStore{"surrealkv": sur, "postgresql": pg} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			f := newRuntimeHandleCleanupFixture(t)
			f.runtime.Store = db
			repo := f.chunk.Repository
			binding, err := f.runtime.readBinding(repo, f.chunk.Generation)
			check(err)
			claim := func() store.GenerationChunk {
				t.Helper()
				c, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceMemory, "relationship-worker")
				check(err)
				return *c
			}
			start := func(generation string) store.GenerationChunk {
				t.Helper()
				_, err := db.EnqueueGenerationSchedule(ctx, store.GenerationScheduleSpec{
					Repository: repo, Stage: ScheduleStage, Generation: generation,
					ResourceClass: store.GenerationResourceMemory, TotalItems: 1, ChunkItems: 1,
					MaxAttempts: ScheduleMaxAttempts, RepositoryTokens: ScheduleRepositoryTokens,
				})
				check(err)
				_, err = db.ExpandGenerationSchedule(ctx, repo, ScheduleStage, generation)
				check(err)
				return claim()
			}
			old := start(fixedDigest("a"))
			_, err = db.RetryGenerationChunk(ctx, old, "private retry", time.Now().Add(-time.Second))
			check(err)
			check(db.CompleteGenerationChunk(ctx, claim()))
			current := start(binding.ScheduleGeneration)
			closed := pipelinerefusal.Limit(errors.New("private build detail"),
				pipelinerefusal.StageRelationshipKafkaProjection, pipelinerefusal.GenerationRelationship,
				pipelinerefusal.DimensionResidentBytes, KafkaResidentLimit+1, KafkaResidentLimit)
			check(db.FailGenerationChunk(ctx, current, store.DurableErrorText(closed)))
			got, err := db.GetGenerationScheduleFailure(ctx, repo, ScheduleStage, current.ScheduleDigest)
			check(err)
			want, ok := pipelinerefusal.From(closed)
			if !ok || got == nil || got.Attempt != 0 || got.Refusal == nil || *got.Refusal != want {
				t.Fatalf("wrong relationship refusal: %+v", got)
			}
			generation, _, terminal, err := f.runtime.scheduleIdentity(ctx, repo, binding.TargetGeneration, "")
			check(err)
			if !terminal || generation != binding.ScheduleGeneration {
				t.Fatal("unchanged relationship target would replace the refused schedule")
			}
		})
	}
}
