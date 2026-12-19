//go:build postgresintegration

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/typedindex"
	"github.com/jackc/pgx/v5"
)

func retentionOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostgresRetentionTyped(t *testing.T) {
	ctx := t.Context()
	cfg := ownerConfig(t, "phebs_ret_typed")
	retentionOK(t, Migrate(ctx, cfg))
	dir := t.TempDir()
	db := openOwner(t, cfg, dir)
	const repo = "example.invalid/typed"
	retentionOK(t, db.UpsertRepo(ctx, store.Repo{Name: repo}))
	retentionOK(t, db.SetRepoIndexed(ctx, repo, strings.Repeat("a", 40), time.Now()))
	source, err := db.GetTypedSource(ctx, repo)
	retentionOK(t, err)
	digest := "sha256:" + strings.Repeat("b", 64)
	tool := typedindex.Tool{Version: "0.2.7", Digest: digest}
	raw, err := json.Marshal(typedindex.ProfileDefinition{
		Schema: typedindex.ProfileSchema, Name: "reduced", Provider: typedindex.ProviderID,
		Tools:  typedindex.Tools{Bazel: tool, RulesGo: tool, Go: tool, Driver: tool, Indexer: tool, Planner: tool, Launcher: tool},
		Config: typedindex.ReducedConfig(), Policy: typedindex.MeasuredPolicy(), BundleDigest: digest, ImageDigest: digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := typedindex.DecodeProfile(ctx, raw)
	retentionOK(t, err)
	_, err = db.InstallTypedProfile(ctx, repo, profile, digest, 0)
	retentionOK(t, err)
	status, err := db.EnqueueTypedIndex(ctx, repo, typedPlanInput(t, source, profile, 1, digest, "retention"))
	retentionOK(t, err)
	root := status.Desired
	selected, err := db.InspectTypedIndexRetirement(ctx, root)
	retentionOK(t, err)
	if !selected.Protected() {
		t.Fatal("desired root unlocked")
	}
	retentionOK(t, db.CancelTypedIndex(ctx, repo, root))
	if err := db.BeginTypedIndexRetirement(ctx, selected); !errors.Is(err, typedindex.Stale) {
		t.Fatal(err)
	}
	selected, err = db.InspectTypedIndexRetirement(ctx, root)
	retentionOK(t, err)
	retentionOK(t, db.BeginTypedIndexRetirement(ctx, selected))
	retentionOK(t, db.Close(ctx))
	db = openOwner(t, cfg, dir)
	page, err := db.ScanTypedIndexRoots(ctx, "", 1)
	retentionOK(t, err)
	if len(page.Rows) != 1 || page.Rows[0].State != "collecting" {
		t.Fatal("lost retirement")
	}
	c, err := db.InspectTypedIndexCollection(ctx, root)
	retentionOK(t, err)
	batch, err := db.CollectDrainedTypedIndexControlsBatch(ctx, c, nil)
	retentionOK(t, err)
	if batch.Mutations != 1 {
		t.Fatal(batch)
	}
	if _, err = db.CollectDrainedTypedIndexControlsBatch(ctx, c, nil); !errors.Is(err, typedindex.Stale) {
		t.Fatal(err)
	}
	if _, err = db.InspectTypedIndexTombstoneExpiry(ctx, root); !errors.Is(err, typedindex.Stale) {
		t.Fatal("cancellation alone", err)
	}
	retentionOK(t, db.SetRepoIndexed(ctx, repo, strings.Repeat("b", 40), time.Now()))
	expiry, err := db.InspectTypedIndexTombstoneExpiry(ctx, root)
	retentionOK(t, err)
	retentionOK(t, db.ExpireDrainedTypedIndexTombstone(ctx, expiry))
	page, err = db.ScanTypedIndexRoots(ctx, "", 1)
	retentionOK(t, err)
	if len(page.Rows) != 0 {
		t.Fatal("tombstone retained")
	}
	source, err = db.GetTypedSource(ctx, repo)
	retentionOK(t, err)
	status, err = db.EnqueueTypedIndex(ctx, repo, typedPlanInput(t, source, profile, 1, digest, "batch"))
	retentionOK(t, err)
	spec, err := db.TypedIndexSchedule(ctx, repo)
	retentionOK(t, err)
	_, err = db.EnqueueGenerationSchedule(ctx, spec)
	retentionOK(t, err)
	_, err = db.ExpandGenerationSchedule(ctx, repo, spec.Stage, spec.Generation)
	retentionOK(t, err)
	for range 13 {
		chunk, err := db.ClaimGenerationChunk(ctx, store.GenerationResourceTypedIndex, "preflight")
		retentionOK(t, err)
		_, err = db.BeginTypedIndex(ctx, *chunk)
		retentionOK(t, err)
		retentionOK(t, db.ReleaseGenerationChunk(ctx, *chunk, "retry"))
	}
	root = status.Desired
	retentionOK(t, db.CancelTypedIndex(ctx, repo, root))
	selected, err = db.InspectTypedIndexRetirement(ctx, root)
	retentionOK(t, err)
	retentionOK(t, db.BeginTypedIndexRetirement(ctx, selected))
	for turn, want := range []int{13, 1} {
		c, err := db.InspectTypedIndexCollection(ctx, root)
		retentionOK(t, err)
		ids := c.Attempts()
		if len(ids) != want {
			t.Fatalf("retained attempts %d, want %d", len(ids), want)
		}
		if _, err = db.CollectDrainedTypedIndexControlsBatch(ctx, c, ids[1:]); err == nil {
			t.Fatal("accepted partial drain")
		}
		q, _ := IntegrationQueries()
		b, err := db.CollectDrainedTypedIndexControlsBatch(ctx, c, ids)
		retentionOK(t, err)
		end, _ := IntegrationQueries()
		t.Logf("sweep owner=typed-control queries=%d attempts=%d mutations=%d more=%v", end-q, min(12, want), b.Mutations, b.More)
		if b.Mutations > 16 || b.More != (turn == 0) {
			t.Fatal(b)
		}
		if _, err = db.CollectDrainedTypedIndexControlsBatch(ctx, c, ids); !errors.Is(err, typedindex.Stale) {
			t.Fatal("accepted stale observation", err)
		}
		retentionOK(t, db.Close(ctx))
		db = openOwner(t, cfg, dir)
	}
	if _, err = db.InspectTypedIndexTombstoneExpiry(ctx, root); !errors.Is(err, typedindex.Stale) {
		t.Fatal("expired a scheduled root", err)
	}
}

func retentionAdmin(t *testing.T, name string) (*Store, *pgx.Conn) {
	t.Helper()
	cfg := ownerConfig(t, name)
	retentionOK(t, Migrate(t.Context(), cfg))
	c, err := poolConfig(cfg, migrator)
	retentionOK(t, err)
	admin, err := pgx.ConnectConfig(t.Context(), c.ConnConfig)
	retentionOK(t, err)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	return openOwner(t, cfg, t.TempDir()), admin
}

const seedHistory = `INSERT INTO phebs.evidence_run(id,repo,scope,head,unit,domain,started,metadata,status,candidate,plan,active)
 SELECT n::text,'example.invalid/old',n::text,'','','test','2000-01-01'::timestamptz+n*interval '1 second','{}','superseded','','',false
 FROM generate_series(1,10000) n`

func TestPostgresRetentionCost(t *testing.T) {
	ctx := t.Context()
	db, admin := retentionAdmin(t, "phebs_ret_cost")
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := admin.Exec(ctx, sql, args...)
		retentionOK(t, err)
	}
	exec(seedHistory)
	for _, pins := range []int{0, 5000, 9900, 10000} {
		exec(`INSERT INTO phebs.evidence_pin(run_id,owner,owner_key,partitioned)
 SELECT id,'retained','pin',false FROM phebs.evidence_run WHERE id::integer<=$1 ON CONFLICT DO NOTHING`, pins)
		exec("VACUUM ANALYZE phebs.evidence_run")
		now := time.Now()
		for trial := range 3 {
			var raw []byte
			retentionOK(t, db.pool.QueryRow(ctx, "EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) "+evidenceVictim, now).Scan(&raw))
			var plans []struct {
				Plan    planNode
				Elapsed float64 `json:"Execution Time"`
			}
			retentionOK(t, json.Unmarshal(raw, &plans))
			p := plans[0].Plan
			examined := p.examined()
			t.Logf("evidence pins=%d trial=%d examined=%d returned=%d buffers=%d elapsed_ms=%.3f", pins, trial, examined, int(p.Rows), p.Read+p.Hits, plans[0].Elapsed)
			if examined > 4 || !strings.Contains(string(raw), "evidence_unpinned") || strings.Contains(string(raw), "Seq Scan") {
				t.Fatalf("unexpected victim plan %s", raw)
			}
		}
		before, _ := IntegrationQueries()
		progress, err := db.SweepEvidence(ctx, now, time.Hour)
		retentionOK(t, err)
		after, _ := IntegrationQueries()
		if (pins < 10000) != (progress.RunsMarkedDeleting == 1) {
			t.Fatal(pins, progress)
		}
		t.Logf("evidence pins=%d queries=%d marked=%d", pins, after-before, progress.RunsMarkedDeleting)
		exec("UPDATE phebs.evidence_run SET status='superseded' WHERE status='deleting'")
	}
	exec("DELETE FROM phebs.evidence_pin WHERE run_id='1'")
	exec("UPDATE phebs.evidence_run SET status='deleting' WHERE id='1'")
	exec("INSERT INTO phebs.evidence_atom SELECT n::text,'{}' FROM generate_series(1,2048)n")
	exec("INSERT INTO phebs.evidence_occurrence SELECT '1',id,id,'{}' FROM phebs.evidence_atom")
	exec("UPDATE phebs.evidence_run SET repo='example.invalid/unrelated' WHERE id='2'")
	exec("INSERT INTO phebs.evidence_occurrence VALUES('2','shared','1','{}')")
	// A failed atom delete must restore every occurrence in that transaction.
	exec(`CREATE FUNCTION phebs.stop_batch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected'; END $$;
 CREATE TRIGGER stop_batch BEFORE DELETE ON phebs.evidence_atom FOR EACH STATEMENT EXECUTE FUNCTION phebs.stop_batch()`)
	if v, err := db.SweepEvidence(ctx, time.Now(), 0); err == nil || v.DidWork() {
		t.Fatal("unconfirmed progress", v, err)
	}
	exec("DROP TRIGGER stop_batch ON phebs.evidence_atom")
	var left int
	retentionOK(t, admin.QueryRow(ctx, "SELECT count(*) FROM phebs.evidence_occurrence WHERE run_id='1'").Scan(&left))
	if left != 2048 {
		t.Fatal(left)
	}
	for turn := range 8 {
		count, _ := IntegrationQueries()
		before := IntegrationRows()
		v, err := db.SweepEvidence(ctx, time.Now(), 0)
		retentionOK(t, err)
		end, _ := IntegrationQueries()
		n := v.AssociationRowsDeleted + v.AtomRowsDeleted
		if n > store.EvidenceSweepBatch || v.AssociationRowsDeleted != 256 {
			t.Fatal(turn, v)
		}
		t.Logf("sweep owner=orphan-atoms queries=%d returned=%d deleted=%d", end-count, IntegrationRows()-before, n)
	}
	retentionOK(t, admin.QueryRow(ctx, "SELECT count(*) FROM phebs.evidence_atom").Scan(&left))
	if left != 1 {
		t.Fatal("shared atom", left)
	}
}

type planNode struct {
	Rows     float64 `json:"Actual Rows"`
	Loops    int     `json:"Actual Loops"`
	Filtered float64 `json:"Rows Removed by Filter"`
	Read     int     `json:"Shared Read Blocks"`
	Hits     int     `json:"Shared Hit Blocks"`
	Relation string  `json:"Relation Name"`
	Plans    []planNode
}

func (p planNode) examined() int {
	n := 0
	if p.Relation != "" {
		n = int(p.Rows+p.Filtered) * p.Loops
	}
	for _, c := range p.Plans {
		n += c.examined()
	}
	return n
}

// Time the actual atom insert statement including the local round trip.
// Start each competing stage when a full orphan page requests its row
// lock. No sleeps or timing thresholds are needed for correctness.
func TestPostgresRetentionStaging(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db, admin := retentionAdmin(t, "phebs_ret_stage")
	_, err := admin.Exec(ctx, `INSERT INTO phebs.evidence_run(id,repo,scope,head,unit,domain,started,metadata,status,candidate,plan,active)
 VALUES ('old','one','one','','','test',now(),'{}','deleting','','',false),
 ('new','two','two','','','test',now(),'{}','staged','','',false);
 INSERT INTO phebs.evidence_atom SELECT n::text,'{}' FROM generate_series(1,4096)n;
 INSERT INTO phebs.evidence_occurrence SELECT 'old',id,id,'{}' FROM phebs.evidence_atom`)
	retentionOK(t, err)
	for _, overlap := range []bool{false, true} {
		var wall, wait []time.Duration
		for i := range 16 {
			done := make(chan error, 1)
			if overlap {
				gate := &atomLockProbe{exclusive: make(chan struct{})}
				go func() {
					p, e := db.SweepEvidence(context.WithValue(ctx, observeAtomLock{}, gate), time.Now(), time.Hour)
					if e == nil && p.AssociationRowsDeleted != 256 {
						e = errEvidence
					}
					done <- e
				}()
				select {
				case <-gate.exclusive:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case err := <-done:
					t.Fatal("missing orphan lock", err)
				}
			}
			probe := &atomLockProbe{}
			id := fmt.Sprintf("stage-%v-%d", overlap, i)
			atom := id
			if overlap && i == 0 {
				atom = "1"
			}
			c := store.PreparedEvidenceChunk{Atoms: []store.EvidenceAtom{{ID: atom}}, Occurrences: []store.SnapshotEvidence{{ID: id, AtomID: atom, Repo: "two"}}}
			c.Accounting.RunID = "new"
			start := time.Now()
			err := db.write(context.WithValue(ctx, observeAtomLock{}, probe), func(ctx context.Context, tx pgx.Tx) error { return stageOccurrences(ctx, tx, &c) })
			wall = append(wall, time.Since(start))
			retentionOK(t, err)
			if overlap {
				retentionOK(t, <-done)
			}
			if probe.insertElapsed == 0 || c.Accounting.RowDelta != 1 {
				t.Fatal("missing stage measurement")
			}
			wait = append(wait, probe.insertElapsed)
		}
		slices.Sort(wall)
		slices.Sort(wait)
		t.Logf("staging overlap=%v n=16 wall_p50=%s wall_max=%s atom_insert_roundtrip_p50=%s atom_insert_roundtrip_max=%s", overlap, wall[7], wall[15], wait[7], wait[15])
	}
	var n int
	retentionOK(t, admin.QueryRow(ctx, `SELECT count(*) FROM phebs.evidence_occurrence o JOIN phebs.evidence_atom a ON o.atom=a.id WHERE o.run_id='new'`).Scan(&n))
	if n != 32 {
		t.Fatal("lost staged occurrence", n)
	}
}

func TestPostgresRetentionUpgrade(t *testing.T) {
	ctx := t.Context()
	cfg := ownerConfig(t, "phebs_ret_upgrade")
	retentionOK(t, migrate(ctx, cfg, migrations[:18]))
	c, err := poolConfig(cfg, migrator)
	retentionOK(t, err)
	admin, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	retentionOK(t, err)
	defer closeSession(admin)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := admin.Exec(ctx, sql, args...)
		retentionOK(t, err)
	}
	exec(`INSERT INTO phebs.evidence_run(id,repo,scope,head,unit,domain,started,metadata,status,candidate,plan,active)
 VALUES ('old','one','one','','','test',now(),'{}','superseded','','',false);
 INSERT INTO phebs.evidence_pin(run_id,owner,owner_key,partitioned) VALUES('old','held','pin',false);
 INSERT INTO phebs.auth_session SELECT n::text,'{}',ARRAY[n,0] FROM generate_series(1,514)n;
 INSERT INTO phebs.audit_event SELECT n::text,'action','','','','','','',200,ARRAY[n,0] FROM generate_series(1,514)n;
 INSERT INTO phebs.usage_event SELECT n::text,'kind','','','{}',0,0,0,ARRAY[n,0] FROM generate_series(1,514)n`)
	for i := range 19 {
		raw := []byte(fmt.Sprintf("orphan-member-%d", i))
		exec("INSERT INTO phebs.service_object VALUES($1,$2)", callerDigest(raw), raw)
	}
	retentionOK(t, Migrate(ctx, cfg))
	retentionOK(t, Migrate(ctx, cfg))
	dir := t.TempDir()
	db := openOwner(t, cfg, dir)
	v, err := db.SweepEvidence(ctx, time.Now(), 0)
	retentionOK(t, err)
	if v.DidWork() {
		t.Fatal("upgrade lost a pre-existing pin")
	}
	for _, want := range []int{16, 3, 0} {
		q, _ := IntegrationQueries()
		repair, err := db.RepairServiceCatalogV3Startup(ctx)
		retentionOK(t, err)
		end, _ := IntegrationQueries()
		t.Logf("sweep owner=startup-orphans queries=%d scanned=%d deleted=%d", end-q, repair.OrphansScanned, repair.OrphansDeleted)
		if repair.OrphansDeleted != want || repair.More != (want == 16) || repair.OrphansScanned > 64 {
			t.Fatal(repair)
		}
		if want == 16 {
			retentionOK(t, db.Close(ctx))
			db = openOwner(t, cfg, dir)
		}
	}
	for _, owner := range []struct {
		name  string
		prune func(context.Context, time.Time) (int, error)
	}{{"auth", db.DeleteExpiredAuthSessions}, {"audit", db.PruneAuditEvents}, {"usage", db.PruneUsageEvents}} {
		q, _ := IntegrationQueries()
		n, err := owner.prune(ctx, time.Unix(513, 0))
		retentionOK(t, err)
		end, _ := IntegrationQueries()
		t.Logf("sweep owner=%s queries=%d deleted=%d batches=2", owner.name, end-q, n)
		if n != 513 {
			t.Fatal(owner.name, n)
		}
		n, err = owner.prune(ctx, time.Unix(513, 0))
		retentionOK(t, err)
		if n != 0 {
			t.Fatal(owner.name, n)
		}
	}
}

func TestPostgresRetentionPreimagePages(t *testing.T) {
	ctx := t.Context()
	db, admin := retentionAdmin(t, "phebs_ret_preimage")
	const repo = "example.invalid/preimage"
	retentionOK(t, db.UpsertRepo(ctx, store.Repo{Name: repo}))
	_, err := admin.Exec(ctx, `INSERT INTO phebs.service_state(repo,backend,service_key,revision,payload)
 SELECT $1,'v3','a'||n,1,'{}'::bytea FROM generate_series(1,70)n
 UNION ALL SELECT $1,'v3','last',n,'{}'::bytea FROM generate_series(1,5)n`, repo)
	retentionOK(t, err)
	for turn, want := range []int{0, 2, 1} {
		var deleted int
		var more bool
		q, _ := IntegrationQueries()
		err := db.write(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := lockPublicationRepo(ctx, tx, repo); err != nil {
				return err
			}
			var e error
			deleted, more, e = sweepServiceVersions(ctx, tx, repo, 5, 2, 2)
			return e
		})
		retentionOK(t, err)
		end, _ := IntegrationQueries()
		t.Logf("sweep owner=preimages queries=%d deleted=%d more=%v", end-q, deleted, more)
		if want != deleted || more != (turn != 2) {
			t.Fatal(turn, deleted, more)
		}
	}
	var kept []int64
	retentionOK(t, admin.QueryRow(ctx, "SELECT array_agg(revision ORDER BY revision) FROM phebs.service_state WHERE service_key='last'").Scan(&kept))
	if !slices.Equal(kept, []int64{2, 5}) {
		t.Fatal("lost selector or current", kept)
	}
}

func TestPostgresRetentionPartition(t *testing.T) {
	ctx := t.Context()
	db, admin := retentionAdmin(t, "phebs_ret_partition")
	retentionOK(t, db.UpsertRepo(ctx, store.Repo{Name: "example.invalid/partition"}))
	_, err := admin.Exec(ctx, `INSERT INTO phebs.evidence_run(id,repo,scope,head,unit,domain,started,metadata,candidate,plan,active,seal,seal_hash)
 SELECT n::text,'example.invalid/partition',n::text,'','','test',now(),'{}','','plan',false,'seal','hash'
 FROM generate_series(1,4)n;
 INSERT INTO phebs.evidence_root VALUES('example.invalid/partition','test','1','2','{}','{}');
 INSERT INTO phebs.evidence_pin(run_id,owner,owner_key,partitioned) VALUES('3','pin','key',true)`)
	retentionOK(t, err)
	for _, want := range []bool{true, false} {
		q, _ := IntegrationQueries()
		released, err := db.ReleaseOneUnrootedPartitionRun(ctx)
		retentionOK(t, err)
		end, _ := IntegrationQueries()
		t.Logf("sweep owner=partition queries=%d released=%v", end-q, released)
		if released != want {
			t.Fatal("release", released)
		}
	}
	var kept []string
	retentionOK(t, admin.QueryRow(ctx, `SELECT array_agg(id ORDER BY id) FROM phebs.evidence_run WHERE seal<>''`).Scan(&kept))
	if !slices.Equal(kept, []string{"1", "2", "3"}) {
		t.Fatal("lost current, prior or pin", kept)
	}
	_, err = admin.Exec(ctx, `UPDATE phebs.evidence_root SET prior=NULL`)
	retentionOK(t, err)
	if ok, err := db.ReleaseOneUnrootedPartitionRun(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
}
