//go:build postgresintegration

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/callerexecute"
	"github.com/bmeddeb/phebs/internal/callerleaf"
	"github.com/bmeddeb/phebs/internal/callerpublication"
	"github.com/bmeddeb/phebs/internal/candidateid"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/extract/sdk"
	"github.com/bmeddeb/phebs/internal/resolvercatalog"
	"github.com/bmeddeb/phebs/internal/resolvercatalogid"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

type callerMapDB interface {
	store.Store
	store.EvidenceStore
	store.CandidateManifestPublicationStore
	store.ResolverCatalogPublicationStore
	store.CallerLeafStore
	callerexecute.PublicationReadStore
	callerexecute.PublicationReconcileStore
}

// The fixture exercises the base caller generation with a published
// declaration run. It has no partition inventory or observation files.
type baseCallerReader struct {
	callerexecute.PublicationReadStore
}

func TestPostgresCallerMap(t *testing.T) {
	for _, lane := range []exactCallerProtocol{protobufExactCaller, thriftExactCaller} {
		t.Run(lane.protocol, func(t *testing.T) {
			ctx := t.Context()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
			check(err)
			cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: "phebs_call_" + lane.protocol, MaxConns: 6}}
			check(postgres.Migrate(ctx, cfg))
			pgDir, surDir := t.TempDir(), t.TempDir()
			open := []func() (callerMapDB, error){
				func() (callerMapDB, error) { return postgres.Open(ctx, cfg, pgDir) },
				func() (callerMapDB, error) { return store.OpenLocal(ctx, surDir) },
			}
			dbs := make([]callerMapDB, len(open))
			for i, connect := range open {
				dbs[i], err = connect()
				check(err)
				t.Cleanup(func() {
					if err := dbs[i].Close(context.Background()); err != nil {
						t.Error(err)
					}
				})
			}
			// Use one Git commit, one sealed leaf and one manifest for both engines.
			// Physical declaration run IDs are deliberately excluded from the semantic digest.
			bind := func(c *store.CandidateManifestPublication, r *store.ResolverCatalogPublication) {
				c.ManifestPath = candidateid.ManifestName(c.Repository)
				for _, db := range dbs {
					seedCallerDeclaration(t, db, lane, *c, r)
				}
			}
			abstain := func(record *callerleaf.Record) {
				if record.Fact.StartLine != 2 {
					return
				}
				record.Kind, record.Reason = callerleaf.RecordAbstention, "unresolved_caller"
				a := &record.Fact.Assertion
				a.Predicate, a.Lineage, a.Tier = "UNRESOLVED_CALLER", "", store.TierUnresolved
				var detail map[string]any
				check(json.Unmarshal([]byte(a.Detail), &detail))
				detail["unresolved_reason"] = "unsupported_receiver_flow"
				encoded, err := json.Marshal(detail)
				check(err)
				a.Detail = string(encoded)
			}
			f := exactCallerFixtureWithAuthority(t, 2, exactCallerRepository, t.TempDir(), nil, abstain, lane, bind)
			adapters, err := callerexecute.NewRegistry([]sdk.Extractor{lane.adapter})
			check(err)
			p := *f.store.publication
			entry := p.Pairs[0]
			for i, db := range dbs {
				job, err := db.ClaimJob(ctx, store.JobCallerLeaf, "caller-map")
				check(err)
				check(db.SetJobStatus(ctx, *job, store.StatusRunning, ""))
				job.Status = store.StatusRunning
				check(db.RecordCallerLeafOutcome(ctx, *job, store.CallerLeafOutcome{Generation: p.Generation, Pair: entry.Pair, Disposition: store.CallerLeafSucceeded, Receipt: &entry.Receipt}))
				check(db.RecordCallerGenerationAdmission(ctx, *job, store.CallerGenerationAdmission{Generation: p.Generation, Disposition: store.CallerGenerationAdmitted, PeakOpenFiles: p.PeakOpenFiles}, []store.CallerLeafPair{entry.Pair}))
				check(db.PublishCallerGeneration(ctx, *job, p))
				check(db.PublishCallerGeneration(ctx, *job, p))
				check(db.SetJobStatus(ctx, *job, store.StatusDone, ""))
				check(db.Close(ctx))
				reopened, err := open[i]()
				check(err)
				dbs[i] = reopened
				db = reopened
				stored, err := db.GetCallerGenerationPublication(ctx, f.repository)
				check(err)
				if stored.PublicationRevision != 1 || stored.PairSetDigest != p.PairSetDigest || stored.ManifestDigest != p.ManifestDigest ||
					stored.Generation != p.Generation || len(stored.Pairs) != 1 || stored.Pairs[0] != entry {
					t.Fatal("changed publication after restart")
				}
				registry := callerpublication.NewRegistry(callerexecute.Root(f.dataDir))
				report, err := callerexecute.ReconcilePublications(ctx, f.dataDir, db, adapters, registry)
				check(err)
				if report.PublicationsCurrent != 1 || report.PointersCleared != 0 || report.ReplacementsQueued != 0 {
					t.Fatalf("%T complete restore: %+v", db, report)
				}
				reader, err := callerexecute.NewPublicationReader(f.dataDir, baseCallerReader{db}, adapters, registry)
				check(err)
				options := f.serviceOptions()
				options.Store, options.Evidence, options.CallerReader = db, db, reader
				service := api.NewCallerMapService(options)
				f.query.Resolution = "any"
				page, err := service.List(ctx, f.query, 10, "")
				check(err)
				if page.Generation == nil || page.Generation.PublicationRevision != 1 || page.Generation.ResultCount != 1 || page.Generation.AbstentionCount != 1 || len(page.Rows) != 2 {
					t.Fatalf("%T wrong generation %+v, rows=%d", db, page.Generation, len(page.Rows))
				}
				for n, row := range page.Rows {
					if row.Protocol != lane.protocol || row.Operation != lane.operation || row.Classification != []string{"resolved_caller", "extractor_abstention"}[n] || row.Source.Commit != f.commit || row.Source.Path != "src/calls.go" || row.Source.StartLine != n+1 {
						t.Fatalf("%T wrong row %+v", db, row)
					}
					citation, err := service.ReadCitation(ctx, row.Source.Citation)
					check(err)
					if !strings.HasPrefix(citation.Content, fmt.Sprintf("call%05d()", n)) {
						t.Fatalf("%T wrong citation %q", db, citation.Content)
					}
				}
				check(registry.Close())
				t.Logf("%T generation=%s pairs=1 resolved=1 abstained=1 citations=2 revision=1", db, p.Generation.Digest)
				// Restore only the committed manifest. Cold reconciliation must retire
				// the pointer and force recovery rather than serving an empty result.
				incomplete := t.TempDir()
				missingRoot := callerexecute.Root(incomplete)
				copied := false
				for _, ref := range f.publication.ArtifactRefs() {
					if ref.Name != p.ManifestPath {
						continue
					}
					manifest, err := os.ReadFile(filepath.Join(callerexecute.Root(f.dataDir), ref.RelativePath()))
					check(err)
					path := filepath.Join(missingRoot, ref.RelativePath())
					check(os.MkdirAll(filepath.Dir(path), 0700))
					check(os.WriteFile(path, manifest, 0600))
					copied = true
				}
				if !copied {
					t.Fatal("fixture omitted the committed manifest")
				}
				cold := callerpublication.NewRegistry(missingRoot)
				report, err = callerexecute.ReconcilePublications(ctx, incomplete, db, adapters, cold)
				check(err)
				check(cold.Close())
				if report.PublicationsCurrent != 0 || report.PointersCleared != 1 || report.ReplacementsQueued != 1 {
					t.Fatalf("%T missing leaf: %+v", db, report)
				}
				if _, err := db.GetCallerGenerationPublication(ctx, f.repository); !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("%T retained incomplete pointer: %v", db, err)
				}
				repo, err := db.GetRepo(ctx, f.repository)
				check(err)
				if repo.CallerPublicationRevision != 2 {
					t.Fatalf("incomplete restore revision %d", repo.CallerPublicationRevision)
				}
			}
		})
	}
}

func seedCallerDeclaration(t *testing.T, db callerMapDB, lane exactCallerProtocol, c store.CandidateManifestPublication, r *store.ResolverCatalogPublication) {
	t.Helper()
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(db.UpsertRepo(ctx, store.Repo{Name: c.Repository, CloneURL: "https://" + c.Repository + ".git"}))
	check(db.SetRepoIndexed(ctx, c.Repository, c.HeadCommit, time.Now()))
	check(db.PublishCandidateManifest(ctx, c))
	scope := store.ExtractionScope{Repository: c.Repository, Commit: c.HeadCommit, Domain: lane.declarationDomain}
	run, err := db.BeginExtractionRun(ctx, scope, "1.0.0")
	check(err)
	claim, resolution := catalogAssertion(c.Repository, run.ID, "fixture", "DECLARES_OPERATION", lane.idlPath, strings.TrimPrefix(lane.operation, "/"), exactCallerLineage, `{"schema":"`+lane.operationSchema+`"}`)
	atom := resolution.Atom
	atom.ExtractorVersion, atom.RuleID, atom.AdapterConfigDigest, atom.FactFingerprint = "1.0.0", "declaration", "none", lane.operation
	atom.ID = store.ComputeAtomID(atom)
	claim.ID, claim.Supporting = "", []string{atom.ID}
	placed := resolution.Occurrences[0]
	placed.ID, placed.AtomID, placed.Commit = "", atom.ID, c.HeadCommit
	check(db.AddEvidence(ctx, run.ID, []store.EvidenceAtom{atom}, []store.SnapshotEvidence{placed}, []store.Assertion{claim}))
	generation := store.ExtractionGenerationIdentity{Extractor: run.Extractor, CandidateManifestDigest: c.ManifestDigest, CandidatePolicyDigest: c.PolicyDigest, CandidateControlRevision: 1,
		InventoryPolicy: "candidate-manifest-v4-" + strings.Repeat("b", 64), DependencyDigest: "sha256:" + strings.Repeat("9", 64)}
	generation.Digest = store.ComputeExtractionGenerationDigest(generation)
	coverage := store.CoverageManifest{AssertionCount: 1, AtomCount: 1, SourceScopeDigest: atom.BlobDigest, ScopeCorpusDigest: atom.BlobDigest, PlannedScopeDigest: atom.BlobDigest,
		CandidateManifestDigest: c.ManifestDigest, ScopePosture: "whole-repository", CandidatePlane: "local"}
	check(db.PublishExtractionRunWithOutcome(ctx, run.ID, coverage, store.ExtractionDomainOutcome{Scope: scope, RunID: run.ID, Disposition: store.DomainOutcomePublished, Generation: generation,
		ReceiptSchema: store.ExtractionOutcomeReceiptSchema, Receipt: `{"schema":"` + store.ExtractionOutcomeReceiptSchema + `"}`}))
	d := resolvercatalog.DeclarationPublication{Domain: scope.Domain, RunID: run.ID, GenerationDigest: generation.Digest}
	packs := make([]resolvercatalog.ResolverPack, len(r.ResolverPacks))
	for i, p := range r.ResolverPacks {
		packs[i] = resolvercatalog.ResolverPack(p)
	}
	id, err := resolvercatalog.NewIdentity(c.Repository, c.HeadCommit, "", c.ManifestDigest, []resolvercatalog.DeclarationPublication{d}, packs)
	check(err)
	r.Declarations = []store.ResolverCatalogDeclarationPublication{store.ResolverCatalogDeclarationPublication(d)}
	r.DeclarationSetDigest, r.ResolverPackSetDigest, r.CatalogPolicyDigest, r.GenerationDigest = id.DeclarationSetDigest, id.ResolverPackSetDigest, id.CatalogPolicyDigest, id.GenerationDigest
	r.ManifestPath = resolvercatalogid.ManifestName(c.Repository)
	check(db.PublishResolverCatalog(ctx, *r))
}
