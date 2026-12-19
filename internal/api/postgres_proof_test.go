//go:build postgresintegration

package api_test

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

// Retain a real two-repository proof, then remove each repository grant
// separately. An already materialized proof must not bypass current visibility.
func TestPostgresProofReadAuthorization(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	check(err)
	cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: "phebs_proof_read", MaxConns: 4}}
	check(postgres.Migrate(ctx, cfg))
	db, err := postgres.Open(ctx, cfg, t.TempDir())
	check(err)
	defer func() { check(db.Close(context.Background())) }()
	repos := []string{"example.org/private/one", "example.org/private/two"}
	const domain = "grpc-consumer"
	subject := []string{"host:reader"}
	for _, repo := range repos {
		head := strings.Repeat("a", 40)
		check(db.UpsertRepo(ctx, store.Repo{Name: repo}))
		check(db.SetRepoIndexed(ctx, repo, head, time.Now()))
		check(db.SetRepoPermissions(ctx, repo, subject))
		run, err := db.BeginExtractionRun(ctx, store.ExtractionScope{Repository: repo, Commit: head, Domain: domain}, domain+"@1")
		check(err)
		check(db.PublishExtractionRun(ctx, run.ID, store.CoverageManifest{SourceScopeDigest: "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}))
	}
	handler := api.New(api.Options{Version: "test", Store: db, Evidence: db, ProofBundles: db,
		Principal: func(context.Context) string { return "user:reader" }, AuthorizationProvider: "test-permissions-v1",
		Visible: func(ctx context.Context) func(store.Repo) bool {
			names, err := db.ListPermittedRepos(ctx, subject)
			check(err)
			return func(r store.Repo) bool {
				for _, name := range names {
					if name == r.Name {
						return true
					}
				}
				return false
			}
		}})
	code, body, proof := getProof(t, handler, "/api/get_extraction_coverage?domains="+domain)
	if code != http.StatusOK || proof.Bundle.Coverage.RepositoryCount != 2 {
		t.Fatalf("coverage %d %.240s", code, body)
	}
	b, err := db.GetProofBundle(ctx, proof.ID, nil)
	check(err)
	if len(b.Repositories) != 2 || len(b.RunIDs) != 2 {
		t.Fatal("incomplete proof scope", b.Repositories, b.RunIDs)
	}
	path := "/api/proof_bundles/" + proof.ID
	_, missing, _ := getProof(t, handler, "/api/proof_bundles/pb_"+strings.Repeat("0", 64))
	for _, repo := range repos {
		code, _, got := getProof(t, handler, path)
		if code != http.StatusOK || got.ID != proof.ID {
			t.Fatal("visible proof", code)
		}
		check(db.SetRepoPermissions(ctx, repo, nil))
		code, denied, _ := getProof(t, handler, path)
		if code != http.StatusNotFound || denied != missing {
			t.Fatal("revocation disclosed proof", repo, code)
		}
		check(db.SetRepoPermissions(ctx, repo, subject))
	}
}
