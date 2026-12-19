//go:build postgresintegration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/recovery"
	sc "github.com/bmeddeb/phebs/internal/servicecatalog"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"
)

func TestPostgresTransferCutover(t *testing.T) {
	ctx := t.Context()
	must := func(err error) { t.Helper(); requireACL(t, err) }
	source, repo := profileFixture(t)
	source.Server.DataDir = t.TempDir()
	source.Connections[0].Watch = true
	srv := startProfile(t, source)
	proof := checkProfile(t, srv, repo, "surrealdb")
	browser, key, _ := loginWithKey(t, srv.base, profileEmail)
	srv.stop(t, false)
	raw, err := os.ReadFile(srv.configPath)
	must(err)
	open := func() *store.Surreal {
		t.Helper()
		s, err := store.OpenLocalWithConfig(ctx, source.Server.DataDir, recovery.ConfigDigest(raw))
		must(err)
		return s
	}
	local := open()
	profile := typedNavigationTestProfile(t, typedNavigationHash("bundle"))
	intent, err := local.InstallTypedProfile(ctx, repo, profile, typedNavigationHash("universe"), 0)
	must(err)
	src, err := local.GetTypedSource(ctx, repo)
	must(err)
	request := typedindex.NewRequest(src, profile, uint64(intent.ProfileEpoch), intent.UniverseDigest, "before-transfer")
	_, err = local.EnqueueTypedIndex(ctx, repo, typedNavigationJSON(t, request))
	must(err)
	intent, err = local.GetTypedIndexIntent(ctx, repo)
	must(err)
	if intent.Desired == "" {
		t.Fatal("missing fixture request")
	}
	selector, err := local.GetServiceRuntimeSelector(ctx, repo)
	must(err)
	original, err := local.GetProofBundle(ctx, proof.ID, nil)
	must(err)
	if len(original.RunIDs) == 0 {
		t.Fatal("proof fixture has no pins")
	}
	must(local.PinPartitionedExtractionRun(ctx, original.RunIDs[0], "operator-hold"))
	tombstone := transferTombstone(t, local, repo)
	archive := filepath.Join(t.TempDir(), "backup")
	m, err := recovery.Create(ctx, recovery.BackupOptions{Options: recovery.Options{DataDir: source.Server.DataDir, Config: raw, PhebsVersion: version}, Output: archive})
	must(err)
	must(local.Close(ctx))
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	must(err)
	fenced := func() {
		t.Helper()
		if db, err := store.OpenLocal(ctx, source.Server.DataDir); err == nil {
			_ = db.Close(ctx)
			t.Fatal("transferred source reopened")
		}
	}
	checkSource := func() {
		t.Helper()
		s := open()
		sel, err := s.GetServiceRuntimeSelector(ctx, repo)
		must(err)
		p, err := s.GetProofBundle(ctx, proof.ID, nil)
		must(err)
		i, err := s.GetTypedIndexIntent(ctx, repo)
		must(err)
		must(s.Close(ctx))
		if !reflect.DeepEqual(sel, selector) || !reflect.DeepEqual(p, original) || i != intent {
			t.Fatal("rollback changed source")
		}
	}
	var output bytes.Buffer
	target := func(name string) (config.Config, *pgx.Conn, func(...string) error) {
		t.Helper()
		cfg := source
		cfg.Server.DataDir = t.TempDir()
		must(os.Chmod(cfg.Server.DataDir, 0700))
		cfg.Storage = config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Database: name, Port: uint16(port), MaxConns: 6}}
		must(postgres.Migrate(ctx, cfg.Storage))
		id, err := postgres.InspectTransferTarget(ctx, cfg.Storage)
		must(err)
		b, err := yaml.Marshal(cfg)
		must(err)
		path := filepath.Join(t.TempDir(), "target.yaml")
		must(os.WriteFile(path, b, 0600))
		c, err := pgx.Connect(ctx, fmt.Sprintf("host=%s port=%d dbname=%s user=phebs_migrator sslmode=disable", cfg.Storage.Postgres.Host, port, name))
		must(err)
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		common := []string{"-config", srv.configPath, "-target-config", path, "-backup", archive}
		args := append(common, "-manifest", m.ManifestSHA256, "-installation", id.Installation)
		return cfg, c, func(extra ...string) error {
			output.Reset()
			if len(extra) == 1 && extra[0] == "-rehearse" {
				return preflightPostgresTransfer(ctx, append(common, extra...), &output)
			}
			return runPostgresTransfer(ctx, append(args, extra...), &output, true)
		}
	}
	quarantined := func(cfg config.Config) {
		t.Helper()
		if db, err := postgres.Open(ctx, cfg.Storage, cfg.Server.DataDir); err == nil {
			_ = db.Close(ctx)
			t.Fatal("quarantined target opened")
		}
		if !errors.Is(postgres.Migrate(ctx, cfg.Storage), postgres.ErrRestorePending) {
			t.Fatal("quarantined target migrated")
		}
	}
	mid, c, run := target("phebs_midtransfer")
	_, err = c.Exec(ctx, `CREATE FUNCTION phebs.reject_pin() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'interrupt transfer'; END $$;
 CREATE TRIGGER reject_pin BEFORE INSERT ON phebs.evidence_pin FOR EACH ROW EXECUTE FUNCTION phebs.reject_pin()`)
	must(err)
	if err := run(); err == nil || output.Len() != 0 {
		t.Fatal("mid-transfer failure reported success")
	}
	quarantined(mid)
	var rolledBack bool
	must(c.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM phebs.auth_user) AND NOT EXISTS(SELECT FROM phebs.proof_bundle) AND EXISTS(SELECT FROM phebs.restore_pending)`).Scan(&rolledBack))
	if !rolledBack {
		t.Fatal("mid-transfer committed rows")
	}
	if run() == nil {
		t.Fatal("reused partial target")
	}
	checkSource()
	t.Log("pin failure rolled back all rows and left source usable, refused partial target")
	partial, c, run := target("phebs_partial")
	_, err = c.Exec(ctx, `CREATE FUNCTION phebs.interrupt_transfer() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'interrupt transfer'; END $$;
 CREATE TRIGGER interrupt_transfer BEFORE UPDATE OF epoch ON phebs.installation FOR EACH ROW EXECUTE FUNCTION phebs.interrupt_transfer()`)
	must(err)
	if err := run(); err == nil || output.Len() != 0 {
		t.Fatal("interrupted transfer reported success")
	} else {
		t.Log("transfer interruption", err)
	}
	var empty bool
	must(c.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM phebs.repo) AND EXISTS(SELECT FROM phebs.restore_pending)`).Scan(&empty))
	if !empty {
		t.Fatal("partial transfer committed rows")
	}
	fenced()
	quarantined(partial)
	must(run("-rollback"))
	checkSource()
	t.Log("interruption after installation kept source fenced and target empty and quarantined until rollback")
	before, _, run := target("phebs_rollback")
	must(run())
	fenced()
	if run("-rollback", "-manifest", "wrong") == nil {
		t.Fatal("wrong rollback accepted")
	}
	fenced()
	must(run("-rollback"))
	must(run("-rollback"))
	quarantined(before)
	checkSource()
	t.Log("committed rollback preserved proof, selector and typed profile and quarantined target")
	cfg, c, run := target("phebs_cutover")
	if run("-installation", "wrong") == nil || run("-manifest", "wrong") == nil {
		t.Fatal("accepted mismatched transfer")
	}
	must(run("-rehearse"))
	var rehearsal transferPreflight
	must(json.Unmarshal(output.Bytes(), &rehearsal))
	must(run())
	fenced()
	var report transferPreflight
	must(json.Unmarshal(output.Bytes(), &report))
	if report.TransferReport == nil || !reflect.DeepEqual(report.TransferReport, rehearsal.TransferReport) {
		t.Fatal("rehearsal and durable transfer reports differ")
	}
	for _, name := range []string{"typed_index_job", "typed_index_request", "candidate_manifest_publication"} {
		if report.ExcludedRows[name] == 0 {
			t.Fatalf("missing excluded %s", name)
		}
	}
	if report.Rewrites.SealedWithoutWitness == 0 {
		t.Fatal("missing sealed runs without replay witnesses")
	}
	t.Log("cutover report", output.String())
	if report.Operation != "transferred" || len(report.Owners) != 29 {
		t.Fatal("incomplete cutover report")
	}
	for _, name := range []string{"evidence_run", "proof_bundle", "evidence_pin", "service_reference", "typed_index_intent"} {
		if report.Owners[name].Rows == 0 {
			t.Fatal("missing", name)
		}
	}
	db, err := postgres.Open(ctx, cfg.Storage, cfg.Server.DataDir)
	must(err)
	retired, err := db.GetServiceState(ctx, repo, "retired")
	must(err)
	if !reflect.DeepEqual(retired, tombstone) {
		t.Fatal("service tombstone changed")
	}
	catalog, err := db.GetServiceCatalog(ctx, repo)
	must(err)
	if catalog.ControlRevision != 2 || catalog.Authority.ID != "replacement" {
		t.Fatal("lost legacy catalog revision")
	}
	bundle, err := db.GetProofBundle(ctx, proof.ID, nil)
	must(err)
	if bundle.Content != original.Content || !bundle.RetainedAt.Equal(original.RetainedAt) || !reflect.DeepEqual(bundle.RunIDs, original.RunIDs) || !reflect.DeepEqual(bundle.Repositories, original.Repositories) {
		t.Fatal("retained proof changed")
	}
	must(db.PinPartitionedExtractionRun(ctx, original.RunIDs[0], "operator-hold"))
	var held bool
	must(c.QueryRow(ctx, "SELECT EXISTS(SELECT FROM phebs.evidence_pin WHERE run_id=$1 AND owner='operator-hold' AND partitioned AND proof_id IS NULL)", original.RunIDs[0]).Scan(&held))
	if !held {
		t.Fatal("lost operator pin")
	}
	got, err := db.GetTypedIndexIntent(ctx, repo)
	must(err)
	intent.RestoreRequired = true
	intent.Desired = ""
	if got != intent {
		t.Fatal("typed intent mismatch")
	}
	sel, err := db.GetServiceRuntimeSelector(ctx, repo)
	must(err)
	if !reflect.DeepEqual(sel, selector) {
		t.Fatal("selector mismatch")
	}
	if _, err := db.GetCandidateManifestPublication(ctx, repo); err == nil {
		t.Fatal("stale candidate available")
	}
	must(db.Close(ctx))
	t.Log("legacy revision and tombstone, V3 selection, retained proof, operator pin, retired typed request and all rehearsal totals checked")
	restored := startProfile(t, cfg)
	path := "/api/proof_bundles/" + url.PathEscape(proof.ID)
	for _, client := range []*http.Client{browser, key} {
		var p api.ProofBundleEnvelope
		must(json.Unmarshal(restored.wait(t, client, path, proof.ID), &p))
		a, err := json.Marshal(proof)
		must(err)
		b, err := json.Marshal(p)
		must(err)
		if !bytes.Equal(a, b) {
			t.Fatal("transferred proof differs")
		}
	}
	restored.until(t, key, "/api/repo-status", func([]byte) bool {
		var done bool
		must(c.QueryRow(ctx, `SELECT EXISTS (SELECT FROM phebs.candidate_manifest WHERE repo=$1)
 AND NOT EXISTS (SELECT FROM phebs.job WHERE status IN ('pending','claimed','running'))`, repo).Scan(&done))
		return done
	})
	reader := connectPermissionClient(t, restored.base, browser, key)
	reader.search(t, repo, "ProfileMarker")
	reader.navigate(t, repo, "ProfileMarker", true)
	checkProfile(t, restored, repo, "postgresql")
	assertStatus(t, http.DefaultClient, "GET", restored.base+path, "", nil, 401, "")
	origin := strings.TrimPrefix(source.Connections[0].URL, "file://")
	must(os.WriteFile(filepath.Join(origin, "shared.txt"), []byte("SharedNeedle AfterCutover\n"), 0600))
	cmd := exec.CommandContext(ctx, "git", "-C", origin, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-am", "after cutover")
	must(cmd.Run())
	head, err := exec.CommandContext(ctx, "git", "-C", origin, "rev-parse", "HEAD").Output()
	must(err)
	restored.wait(t, key, "/api/search?q=SharedNeedle", "AfterCutover")
	reader.search(t, repo, "AfterCutover")
	restored.wait(t, key, path, proof.ID)
	must(reader.mcp.Close())
	restored.stop(t, false)
	var actual string
	must(c.QueryRow(ctx, "SELECT head FROM phebs.repo WHERE name=$1", repo).Scan(&actual))
	if actual != strings.TrimSpace(string(head)) {
		t.Fatal("new commit not selected")
	}
	if err := run("-rollback"); err == nil || !strings.Contains(err.Error(), "after PostgreSQL runtime admission") {
		t.Fatal("rollback after admission accepted or wrong refusal")
	}
	fenced()
	t.Log("old session and key, HTTP/MCP, proof, navigation, rebuild and indexing verified at", actual)
}

// Carry two legacy generations and a removed service alongside a selected
// V3 catalog. The history must remain readable before any rebuild runs.
func transferTombstone(t *testing.T, db *store.Surreal, repo string) *sc.ServiceState {
	t.Helper()
	ctx := t.Context()
	r, err := db.GetRepo(ctx, repo)
	requireACL(t, err)
	for _, key := range []string{"retired", "replacement"} {
		cat := sc.Catalog{Schema: sc.Schema, Authority: sc.Authority{Kind: sc.AuthorityCommitted, ID: key, Version: r.IndexedCommitHash},
			Services:    []sc.Service{{Key: key, DisplayName: key, Disposition: sc.DispositionAccepted, Origin: sc.OriginBase}},
			Memberships: []sc.Membership{{ServiceKey: key, Path: "svc", Role: sc.RolePrimary, Origin: sc.OriginBase}}, Unowned: []sc.UnownedPlacement{}}
		raw, err := sc.Canonical(cat)
		requireACL(t, err)
		digest, err := sc.Digest(cat)
		requireACL(t, err)
		p := sc.Publication{Schema: sc.PublicationSchema, Repository: repo, SourceKind: sc.SourceCommitted, SourcePath: "/catalog.json", SourceCommit: r.IndexedCommitHash, SourceCensusDigest: typedNavigationHash("files"), SourceFileCount: 1, AcceptedFileCount: 1, Authority: cat.Authority, CatalogDigest: digest, Canonical: raw}
		p.GenerationDigest, err = sc.PublicationGenerationDigest(p)
		requireACL(t, err)
		requireACL(t, db.PublishServiceCatalog(ctx, p))
		current, err := db.GetServiceCatalog(ctx, repo)
		requireACL(t, err)
		requireACL(t, db.ReconcileServiceStates(ctx, *current))
	}
	old, err := db.GetServiceState(ctx, repo, "retired")
	requireACL(t, err)
	if !old.Removed {
		t.Fatal("missing fixture tombstone")
	}
	return old
}
