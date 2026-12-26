package main

import (
	"context"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
)

// TestServeAPIOptionsResyncConnectionsFollowSnapshot proves the webhook
// membership accessor reads the current configuration generation and that the
// returned release keeps that generation registered until the caller has
// issued its enqueues: a reload's WaitIdle stays blocked while the event is
// still applying the names it resolved.
func TestServeAPIOptionsResyncConnectionsFollowSnapshot(t *testing.T) {
	t.Setenv("PHEBS_CONTRACT_ATLAS_FIXTURE", "")
	cfg := &config.Config{Connections: []config.Connection{
		{Name: "gh", Type: "github", Users: []string{"u"}},
		{Name: "local", Type: "git", URL: "/srv/git/local.git"},
	}}
	d := &serveDeps{ctx: context.Background(), cfg: cfg, snapshots: config.NewSnapshots(cfg)}
	d.st = discoveryStore{}
	if err := bindServeCallerReader(d); err != nil {
		t.Fatalf("bindServeCallerReader: %v", err)
	}
	opts, err := newServeAPIOptions(d)
	if err != nil {
		t.Fatalf("newServeAPIOptions: %v", err)
	}

	names, release := opts.ResyncConnections()
	if len(names) != 1 || names[0] != "gh" {
		release()
		t.Fatalf("ResyncConnections() = %v, want only the remote connection", names)
	}

	reloaded := &config.Config{Connections: []config.Connection{
		{Name: "gl", Type: "gitlab", Groups: []string{"g"}},
	}}
	reload := d.snapshots.BeginReload()
	published, err := reload.Publish(reloaded)
	if err != nil {
		reload.End()
		release()
		t.Fatalf("Publish() error = %v", err)
	}
	reload.End()

	// The event still holds the previous generation: a reload cannot certify
	// the old generation idle until the handler releases it.
	waited := make(chan error, 1)
	go func() { waited <- d.snapshots.WaitIdle(context.Background(), published.Generation) }()
	select {
	case err := <-waited:
		release()
		t.Fatalf("WaitIdle() returned %v while the membership event still held the generation", err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("WaitIdle() error = %v, want nil after release", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitIdle() did not return after the membership event released")
	}

	names, release = opts.ResyncConnections()
	defer release()
	if len(names) != 1 || names[0] != "gl" {
		t.Fatalf("ResyncConnections() after reload = %v, want the reloaded connection", names)
	}
}

func TestServeRepoRevisionsFollowSnapshot(t *testing.T) {
	t.Setenv("PHEBS_CONTRACT_ATLAS_FIXTURE", "")
	cfg := &config.Config{}
	d := &serveDeps{ctx: t.Context(), cfg: cfg, snapshots: config.NewSnapshots(cfg), st: discoveryStore{}}
	if err := bindServeCallerReader(d); err != nil {
		t.Fatal(err)
	}
	opts, err := newServeAPIOptions(d)
	if err != nil {
		t.Fatal(err)
	}
	const repo = "example.org/team/project"
	if generation, refs := opts.RepoRevisionsSource(repo); generation != 1 || len(refs) != 0 {
		t.Fatalf("initial generation=%d refs=%v", generation, refs)
	}
	reload := d.snapshots.BeginReload()
	defer reload.End()
	snap, err := reload.Publish(&config.Config{Revisions: config.RevisionAllowlist{
		repo:           {"stable": "refs/tags/v1"},
		"another/repo": {"private": "refs/heads/secret"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	generation, refs := opts.RepoRevisionsSource(repo)
	if generation != snap.Generation || len(refs) != 1 || refs["stable"] != "refs/tags/v1" {
		t.Fatalf("reloaded generation=%d refs=%v", generation, refs)
	}
	delete(refs, "stable")
	if snap.Config.Revisions[repo]["stable"] != "refs/tags/v1" {
		t.Fatal("API received a mutable alias of the running configuration")
	}
}
