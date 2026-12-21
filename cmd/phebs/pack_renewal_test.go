package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/packrelease"
)

// Use the real templates and artifact census with an ephemeral key. Keep the
// verifier clock explicit so rerunning the test never extends a validation.
func TestPackRenewalSelection(t *testing.T) {
	const root = "../../release/packs"
	const keyID = "renewal-test"
	tmp := t.TempDir()
	selection := filepath.Join(tmp, "selection")
	if err := os.Mkdir(selection, 0700); err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	facts := releaseFacts{
		executable: writeReleaseExecutable(t, tmp, "fixture-phebs", "renewal-test", 0700),
		goVersion:  "go1.26.5", sourceCommit: strings.Repeat("a", 40),
	}
	artifacts := filepath.Join(root, "artifacts")
	bindings, err := releaseLoadBindingsFor(artifacts, facts)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, "templates", "*.json"))
	if err != nil || len(files) != 16 {
		t.Fatalf("templates: %d, %v", len(files), err)
	}
	type evidence struct {
		PackID     string            `json:"pack_id"`
		Version    string            `json:"pack_claim_version"`
		Expiry     string            `json:"expiry"`
		ExpiresAt  string            `json:"expires_at"`
		Validation string            `json:"validation_artifact_id"`
		Composed   map[string]string `json:"composed_claims"`
	}
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	records := map[string]packrelease.PackRelease{}
	dependencies := map[string]map[string]string{}
	for _, path := range files {
		var r packrelease.PackRelease
		if err := json.Unmarshal(read(path), &r); err != nil {
			t.Fatal(err)
		}
		if _, ok := records[r.PackID]; ok {
			t.Fatalf("duplicate %s", r.PackID)
		}
		if r.ReleaseID != "rel-"+r.PackID+"-"+r.ReleaseVersion {
			t.Fatalf("release identity mismatch: %s", path)
		}
		card := read(filepath.Join(artifacts, r.Card.ArtifactID))
		if !bytes.Contains(card, []byte(r.Validation.ExpiresAt)) || !bytes.Contains(card, []byte(r.Validation.ArtifactID)) {
			t.Fatalf("stale card: %s", path)
		}
		for _, id := range []string{r.Manifest.ArtifactID, r.Validation.ArtifactID} {
			var doc evidence
			if err := json.Unmarshal(read(filepath.Join(artifacts, id)), &doc); err != nil {
				t.Fatal(err)
			}
			if doc.PackID != r.PackID || doc.Version != r.PackClaimVersion {
				t.Fatalf("claim mismatch: %s", id)
			}
			if id == r.Manifest.ArtifactID {
				if doc.Expiry != r.Validation.ExpiresAt || doc.Validation != r.Validation.ArtifactID {
					t.Fatalf("stale manifest: %s", id)
				}
			} else {
				if doc.ExpiresAt != r.Validation.ExpiresAt {
					t.Fatalf("stale evidence: %s", id)
				}
				dependencies[r.PackID] = doc.Composed
			}
		}
		r.Implementation = *bindings.Implementation
		r.ReferencedArtifactsRootDigest = bindings.ReferencedArtifactsRootDigest
		for id, dst := range map[string]*string{r.Card.ArtifactID: &r.Card.Digest, r.Manifest.ArtifactID: &r.Manifest.Digest, r.Validation.ArtifactID: &r.Validation.Digest} {
			value, ok, err := bindings.Resolver.Resolve(t.Context(), id)
			if err != nil || !ok {
				t.Fatalf("%s: %v", id, err)
			}
			*dst = value
		}
		if err := packrelease.Sign(&r, keyID, private); err != nil {
			t.Fatal(err)
		}
		payload, err := packrelease.CanonicalPayload(&r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(selection, filepath.Base(path)), payload, 0600); err != nil {
			t.Fatal(err)
		}
		records[r.PackID] = r
	}
	for id, inputs := range dependencies {
		for dep, ref := range inputs {
			input, ok := records[dep]
			if !ok || input.Validation.ArtifactID != ref || records[id].Validation.ExpiresAt > input.Validation.ExpiresAt {
				t.Fatalf("%s has stale input %s", id, dep)
			}
		}
	}
	for _, dep := range []string{"phebs.protobuf.wire.buf", "phebs.protobuf.field.go"} {
		if dependencies["phebs.protobuf.change-impact"][dep] == "" {
			t.Fatalf("missing Change Impact input %s", dep)
		}
	}
	check := func(now time.Time, want int) {
		t.Helper()
		sel, err := packrelease.LoadSelectionWithBindings(t.Context(), selection,
			packrelease.Options{Keys: packrelease.KeyRing{keyID: public}, Now: now},
			func(context.Context) (packrelease.Options, error) { return bindings, nil })
		if err != nil {
			t.Fatal(err)
		}
		if sel.Count() != want || len(sel.Withdrawn()) != len(records)-want {
			t.Fatalf("%v: admitted %d withdrawn %v", now, sel.Count(), sel.Withdrawn())
		}
		for _, w := range sel.Withdrawn() {
			if w.Cause != "expired" {
				t.Fatalf("%v: %v", now, w)
			}
		}
	}
	for _, day := range []int{10, 12, 15, 16} {
		check(time.Date(2027, time.January, day, 23, 59, 59, 0, time.UTC), 16)
	}
	expiry := time.Date(2027, time.March, 20, 23, 59, 59, 0, time.UTC)
	check(expiry.Add(-time.Nanosecond), 16)
	check(expiry, 0)
	check(expiry.Add(time.Nanosecond), 0)
}
