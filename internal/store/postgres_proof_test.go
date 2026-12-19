//go:build postgresintegration

package store_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
)

func TestPostgresProofBundles(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(*testing.T, proofContract)
	}{
		{"immutable", checkProofImmutablePersistencePinsRuns},
		{"invalid", checkProofRejectsInvalidOrUnavailableContent},
		{"expiry", checkProofExpiryReleasesOnlyOwnedPins},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.check(t, postgresFixture(t, "phebs_proof_"+tc.name)()) })
	}
}

func TestPostgresProofRestart(t *testing.T) {
	ctx := t.Context()
	open := postgresFixture(t, "phebs_proof_restart")
	db := open()
	content := `{ "value": "λ", "exact": 1.00 }`
	b := store.ProofBundleRecord{ID: store.ComputeProofBundleID(content), Content: content, Repositories: []string{"a", "b"}, RunIDs: []string{}, RetainedAt: time.Unix(1700000000, 111).UTC()}
	if err := db.PutProofBundle(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	db = open()
	before := b.RetainedAt.Add(-time.Nanosecond)
	got, err := db.GetProofBundle(ctx, b.ID, &before)
	if err != nil || !reflect.DeepEqual(got, &b) {
		t.Fatal("exact read", got, err)
	}
	if n, err := db.SweepProofBundles(ctx, before); n != 0 || err != nil {
		t.Fatal("early expiry", n, err)
	}
	if _, err := db.GetProofBundle(ctx, b.ID, &b.RetainedAt); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("cutoff", err)
	}
	// Corrupt the inventory of the oldest bundle. Maintenance must report
	// the blocked head distinctly and leave it intact until repaired.
	admin := serviceAdmin(t, "phebs_proof_restart")
	_, err = admin.Exec(ctx, "UPDATE phebs.proof_bundle SET run_ids=ARRAY['missing'] WHERE id=$1", b.ID)
	mustService(t, err)
	if n, err := db.SweepProofBundles(ctx, b.RetainedAt); n != 0 || !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), "proof pin count mismatch") {
		t.Fatal("corrupt inventory", n, err)
	}
	_, err = admin.Exec(ctx, "UPDATE phebs.proof_bundle SET run_ids='{}' WHERE id=$1", b.ID)
	mustService(t, err)
	if n, err := db.SweepProofBundles(ctx, b.RetainedAt); n != 1 || err != nil {
		t.Fatal("exact expiry", n, err)
	}
	if _, err := db.GetProofBundle(ctx, b.ID, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("still present", err)
	}
}

func TestPostgresProofRollback(t *testing.T) {
	ctx := t.Context()
	db := postgresFixture(t, "phebs_proof_rollback")()
	const repo, commit = "github.com/proof/rollback", "12345678"
	seedEvidenceRepo(t, db, repo, commit)
	publish := func(version string) string {
		t.Helper()
		run, err := beginExtractionRun(db, ctx, repo, commit, "grpc-consumer", version)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PublishExtractionRun(ctx, run.ID, testCoverage(0, 0)); err != nil {
			t.Fatal(err)
		}
		return run.ID
	}
	id := publish("grpc-consumer@1")
	content := `{"value":"partial"}`
	b := store.ProofBundleRecord{ID: store.ComputeProofBundleID(content), Content: content, Repositories: []string{repo}, RunIDs: []string{id, "zz-missing"}, RetainedAt: time.Now().UTC()}
	if err := db.PutProofBundle(ctx, b); !errors.Is(err, store.ErrConflict) {
		t.Fatal("partial proof", err)
	}
	if _, err := db.GetProofBundle(ctx, b.ID, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("partial bundle committed", err)
	}
	publish("grpc-consumer@2")
	if n, err := sweepEvidenceRun(ctx, db, time.Now().UTC(), 0); err != nil || n != 1 {
		t.Fatal("partial pin committed", n, err)
	}
}

// Whichever writer reaches the bundle first, refresh must leave both the
// immutable record and its superseded evidence protected after commit.
func TestPostgresProofRefreshDuringExpiry(t *testing.T) {
	ctx := t.Context()
	db := postgresFixture(t, "phebs_proof_race")()
	const repo, commit = "github.com/proof/race", "12345678"
	seedEvidenceRepo(t, db, repo, commit)
	var first string
	for _, version := range []string{"grpc-consumer@1", "grpc-consumer@2"} {
		run, err := beginExtractionRun(db, ctx, repo, commit, "grpc-consumer", version)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PublishExtractionRun(ctx, run.ID, testCoverage(0, 0)); err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = run.ID
		}
	}
	content := `{"value":"refresh"}`
	b := store.ProofBundleRecord{ID: store.ComputeProofBundleID(content), Content: content, Repositories: []string{repo}, RunIDs: []string{first}, RetainedAt: time.Now().UTC()}
	if err := db.PutProofBundle(ctx, b); err != nil {
		t.Fatal(err)
	}
	for range 12 {
		cutoff := b.RetainedAt
		b.RetainedAt = cutoff.Add(time.Nanosecond)
		start := make(chan struct{})
		done := make(chan error, 1)
		go func(next store.ProofBundleRecord) { <-start; done <- db.PutProofBundle(ctx, next) }(b)
		close(start)
		n, sweepErr := db.SweepProofBundles(ctx, cutoff)
		if err := <-done; err != nil || sweepErr != nil || n > 1 {
			t.Fatal("refresh/expiry", err, sweepErr, n)
		}
		got, err := db.GetProofBundle(ctx, b.ID, &cutoff)
		if err != nil || !reflect.DeepEqual(got, &b) {
			t.Fatal("lost refresh", got, err)
		}
		if n, err := sweepEvidenceRun(ctx, db, b.RetainedAt, 0); err != nil || n != 0 {
			t.Fatal("lost proof pin", n, err)
		}
	}
	measure := measureRetention(t, "proof")
	if n, err := db.SweepProofBundles(ctx, b.RetainedAt); err != nil || n != 1 {
		t.Fatal("expiry", n, err)
	}
	measure(1)
	if n, err := sweepEvidenceRun(ctx, db, b.RetainedAt, 0); err != nil || n != 1 {
		t.Fatal("orphaned pin", n, err)
	}
}
