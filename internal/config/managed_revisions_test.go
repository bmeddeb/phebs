package config

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestManagedRevisionOwnership(t *testing.T) {
	base := mustParse(t, "revisions: {}\n")
	cfg := mustParse(t, "managed_revisions: [example.com/acme/repo]\nrevisions: {other: {stable: refs/tags/v1}}\n")
	if got := Diff(base, cfg); !slices.Equal(got.Restart, []string{"managed_revisions"}) {
		t.Fatal(got)
	}
	for _, raw := range []string{
		"managed_revisions: [repo, repo]",
		"managed_revisions: [../repo]",
		"managed_revisions: ['org/repo ']",
		"managed_revisions: [repo]\nrevisions: {repo: {stable: refs/heads/main}}",
	} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestManagedRevisionFile(t *testing.T) {
	dir := t.TempDir()
	if raw, err := ReadManagedRevisionBytes(dir); err != nil || raw != nil {
		t.Fatalf("absent document = %q, %v", raw, err)
	}
	path := filepath.Join(dir, ManagedRevisionsFile)
	good := RevisionAllowlist{"example.org/repo": {"stable": "refs/heads/release/1"}}
	raw, err := EncodeManagedRevisions(good)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, refs, err := ReadManagedRevisions(dir)
	if err != nil || !bytes.Equal(raw, got) || refs["example.org/repo"]["stable"] != "refs/heads/release/1" {
		t.Fatal(err, refs)
	}
	for _, invalid := range []string{
		"", "{}", `{"version":1,"revisions":null}`, `{"version":2,"revisions":{}}`,
		`{"version":1,"version":1,"revisions":{}}`,
		`{"version":1,"revisions":{"repo":{"HEAD":"refs/heads/a"}}}`,
		`{"version":1,"revisions":{"repo":{"a":"refs/tags/v1","a":"refs/tags/v2"}}}`,
		`{"version":1,"revisions":{"repo":{}}}`,
		`{"version":1,"revisions":{"org/repo ":{"stable":"refs/tags/v1"}}}`,
	} {
		if _, err := DecodeManagedRevisions([]byte(invalid)); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManagedRevisionBytes(dir); err == nil {
		t.Fatal("insecure file accepted")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.Symlink(path, filepath.Join(other, ManagedRevisionsFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManagedRevisionBytes(other); err == nil {
		t.Fatal("followed a symlink")
	}
	if err := os.Truncate(path, MaxManagedRevisionsBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManagedRevisionBytes(dir); err == nil {
		t.Fatal("oversized document accepted")
	}
}
