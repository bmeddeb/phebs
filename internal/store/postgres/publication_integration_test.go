//go:build postgresintegration

package postgres

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/candidateid"
	"github.com/bmeddeb/phebs/internal/resolvercatalog"
	"github.com/bmeddeb/phebs/internal/resolvercatalogid"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func TestPostgresPublicationCommit(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg := ownerConfig(t, "phebs_pub_commit")
	check(migrate(ctx, cfg, migrations[:10]))
	if db, err := openPool(ctx, cfg); db != nil || !errors.Is(err, errSchema) {
		t.Fatal("accepted schema without publication tables")
	}
	check(migrate(ctx, cfg, migrations[:11]))
	if db, err := openPool(ctx, cfg); db != nil || !errors.Is(err, errSchema) {
		t.Fatal("accepted schema without evidence tables")
	}
	check(migrate(ctx, cfg, migrations[:12]))
	if db, err := openPool(ctx, cfg); db != nil || !errors.Is(err, errSchema) {
		t.Fatal("accepted schema without caller publication tables")
	}
	check(Migrate(ctx, cfg))
	config, err := poolConfig(cfg, migrator)
	check(err)
	admin, err := pgx.ConnectConfig(ctx, config.ConnConfig)
	check(err)
	defer closeSession(admin)
	exec := func(sql string, args ...any) { t.Helper(); _, err := admin.Exec(ctx, sql, args...); check(err) }
	dir := t.TempDir()
	db := openOwner(t, cfg, dir)
	const repo = "example.com/acme/commit"
	head := strings.Repeat("1", 40)
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	p := store.CandidateManifestPublication{Repository: repo, HeadCommit: head, PolicyDigest: digest("a"), ManifestDigest: digest("b"), GenerationDigest: digest("c"), ManifestPath: candidateid.ManifestName(repo)}
	check(db.UpsertRepo(ctx, store.Repo{Name: repo}))
	check(db.SetRepoIndexed(ctx, repo, head, time.Now()))
	armed := interceptCommit(t, db)
	armed.Store(true)
	if err := db.PublishCandidateManifest(ctx, p); err == nil || armed.Load() {
		t.Fatal("did not lose candidate commit response")
	}
	check(db.Close(ctx))
	db = openOwner(t, cfg, dir)
	check(db.PublishCandidateManifest(ctx, p))
	stored, err := db.GetCandidateManifestPublication(ctx, repo)
	check(err)
	p.ControlRevision = 1
	p.PublishedAt = stored.PublishedAt
	if *stored != p {
		t.Fatalf("candidate round trip: %+v", stored)
	}
	assertBytes := func(table string, value any) {
		t.Helper()
		var raw []byte
		check(admin.QueryRow(ctx, "SELECT payload FROM phebs."+table+" WHERE repo=$1", repo).Scan(&raw))
		want, err := json.Marshal(value)
		check(err)
		if !bytes.Equal(raw, want) {
			t.Fatalf("noncanonical %s payload", table)
		}
	}
	assertBytes("candidate_manifest", p)
	// Only a committed extraction can supply declaration authority.
	scope := store.ExtractionScope{Repository: repo, Commit: head, Domain: "proto-contract"}
	run, err := db.BeginPartitionedExtractionRun(ctx, scope, "1", digest("3"), p.ManifestDigest, "", store.PartitionedExtractionRunLimits{Facts: 1, Rows: 2, References: 1})
	check(err)
	d := resolvercatalog.DeclarationPublication{
		Domain: scope.Domain, RunID: run.ID,
		AuthoritySchema: store.PartitionedExtractionDomainSchema,
		PlanDigest:      digest("3"), RootDigest: digest("4"), GenerationDigest: digest("4"),
	}
	packs := []resolvercatalog.ResolverPack{{Name: "neutral", Version: "1.0.0"}}
	id, err := resolvercatalog.NewIdentity(repo, head, "", p.ManifestDigest, []resolvercatalog.DeclarationPublication{d}, packs)
	check(err)
	catalog := store.ResolverCatalogPublication{
		Repository: repo, HeadCommit: head, CandidateManifestDigest: p.ManifestDigest,
		Declarations:         []store.ResolverCatalogDeclarationPublication{store.ResolverCatalogDeclarationPublication(d)},
		ResolverPacks:        []store.ResolverCatalogPack{{Name: packs[0].Name, Version: packs[0].Version}},
		DeclarationSetDigest: id.DeclarationSetDigest, ResolverPackSetDigest: id.ResolverPackSetDigest,
		SourceLanePolicy: id.SourceLanePolicy, CatalogPolicyDigest: id.CatalogPolicyDigest,
		GenerationDigest: id.GenerationDigest, ManifestDigest: digest("5"), AuthorityDigest: digest("6"), ManifestPath: resolvercatalogid.ManifestName(repo),
	}
	if err := db.PublishResolverCatalog(ctx, catalog); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("self-authorized declaration: %v", err)
	}
	root := store.PartitionedExtractionDomain{Schema: d.AuthoritySchema, Repository: repo, Domain: d.Domain, RunID: d.RunID, PlanDigest: d.PlanDigest, RootDigest: d.RootDigest, CandidateDigest: p.ManifestDigest, SourceDigest: digest("7"), ObservationDigest: digest("8"), Plan: "{}", Root: "{}"}
	// The seal, root and resolver input must all roll back together.
	exec("REVOKE INSERT ON phebs.resolver_declaration FROM phebs_runtime")
	if err := db.PublishPartitionedExtractionDomain(ctx, root); err == nil {
		t.Fatal("published without declaration")
	}
	exec("GRANT INSERT ON phebs.resolver_declaration TO phebs_runtime")
	if _, err := db.GetPartitionedExtractionDomain(ctx, repo, d.Domain); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("root after rollback: %v", err)
	}
	if _, _, err := db.GetPartitionedExtractionReplayRoot(ctx, repo, d.Domain, d.RunID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("seal after rollback: %v", err)
	}
	check(db.PublishPartitionedExtractionDomain(ctx, root))
	assertBytes("resolver_declaration", catalog.Declarations[0])
	armed = interceptCommit(t, db)
	armed.Store(true)
	if err := db.PublishResolverCatalog(ctx, catalog); err == nil || armed.Load() {
		t.Fatal("did not lose catalog commit response")
	}
	check(db.Close(ctx))
	db = openOwner(t, cfg, dir)
	check(db.PublishResolverCatalog(ctx, catalog))
	got, err := db.GetResolverCatalogPublication(ctx, repo)
	check(err)
	catalog.PublishedAt = got.PublishedAt
	catalog.WriterSchema = resolvercatalogid.WriterSchema
	catalog.ControlRevision = 1
	assertBytes("resolver_catalog", catalog)
	if ok, err := db.ResolverCatalogPublicationCurrent(ctx, catalog); err != nil || !ok {
		t.Fatalf("authority: %t %v", ok, err)
	}
	for _, kind := range []store.JobKind{store.JobExtract, store.JobResolverCatalog, store.JobCallerLeaf} {
		jobs, err := db.ListJobs(ctx, kind, store.StatusPending)
		if err != nil || len(jobs) != 1 || jobs[0].Force != (kind != store.JobExtract) {
			t.Fatalf("%s replay: %+v %v", kind, jobs, err)
		}
	}
	// A stale repair must not clear even an identical generation that
	// was cleared and republished with the same control revision.
	_, err = db.CancelPendingJobs(ctx, store.JobResolverCatalog, repo)
	check(err)
	check(db.ClearResolverCatalogPublication(ctx, repo))
	check(db.PublishResolverCatalog(ctx, catalog))
	if removed, err := db.RepairResolverCatalogPublication(ctx, catalog); err != nil || removed {
		t.Fatalf("stale repair removed newer catalog: %v", err)
	}
	if pending, err := db.ListJobs(ctx, store.JobResolverCatalog, store.StatusPending); err != nil || len(pending) != 0 {
		t.Fatal("stale repair queued work")
	}
	newer, err := db.GetResolverCatalogPublication(ctx, repo)
	check(err)
	catalog = *newer
	// A failure after retiring old authority rolls the entire transition back.
	repair := p
	repair.ControlRevision = 2
	exec("REVOKE INSERT ON phebs.job FROM phebs_runtime")
	if err := db.PublishCandidateManifest(ctx, repair); err == nil {
		t.Fatal("candidate survived failed fanout")
	}
	if err := db.SetRepoIndexed(ctx, repo, strings.Repeat("2", 40), time.Now()); err == nil {
		t.Fatal("head survived failed fanout")
	}
	exec("GRANT INSERT ON phebs.job TO phebs_runtime")
	assertBytes("candidate_manifest", p)
	assertBytes("resolver_catalog", catalog)
	if ok, err := db.ResolverCatalogPublicationCurrent(ctx, catalog); err != nil || !ok {
		t.Fatal("rollback lost declaration or index")
	}
	// Concurrent retries carrying the same explicit repair revision
	// must converge on one pointer and one forced resolver successor.
	const writers = 8
	results := make(chan error, writers)
	for range writers {
		go func() { results <- db.PublishCandidateManifest(ctx, repair) }()
	}
	for range writers {
		check(<-results)
	}
	repaired, err := db.GetCandidateManifestPublication(ctx, repo)
	check(err)
	if repaired.ControlRevision != 2 {
		t.Fatalf("repair advanced to %d", repaired.ControlRevision)
	}
	jobs, err := db.ListJobs(ctx, store.JobResolverCatalog, store.StatusPending)
	if err != nil || len(jobs) != 1 || !jobs[0].Force {
		t.Fatalf("concurrent repair jobs = %+v, %v", jobs, err)
	}
	if err := db.PublishCandidateManifest(ctx, p); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("obsolete candidate accepted: %v", err)
	}
	if err := db.PublishResolverCatalog(ctx, catalog); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("retired declaration accepted: %v", err)
	}
	// Even equivalent JSON is rejected if someone rewrites its representation.
	exec("UPDATE phebs.candidate_manifest SET payload=payload||$1::bytea WHERE repo=$2", []byte(" "), repo)
	if _, err := db.GetCandidateManifestPublication(ctx, repo); !errors.Is(err, store.ErrInvalidCandidateManifestPublication) {
		t.Fatalf("malformed pointer: %v", err)
	}
	if rows, err := db.ListCandidateManifestPublications(ctx); rows != nil || !errors.Is(err, store.ErrInvalidCandidateManifestPublication) {
		t.Fatal("partial authority returned")
	}
}
