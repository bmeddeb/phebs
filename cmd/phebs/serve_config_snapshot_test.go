package main

import (
	"context"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
)

// TestServeAPIOptionsResyncConnectionsFollowSnapshot proves the webhook
// membership accessor reads the current configuration generation: a reload
// that changes the remote connection set is honored without rebuilding the
// API.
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
	if got := opts.ResyncConnections(); len(got) != 1 || got[0] != "gh" {
		t.Fatalf("ResyncConnections() = %v, want only the remote connection", got)
	}
	reloaded := &config.Config{Connections: []config.Connection{
		{Name: "gl", Type: "gitlab", Groups: []string{"g"}},
	}}
	if _, err := d.snapshots.Transition(func(*config.Snapshot) (*config.Config, error) {
		return reloaded, nil
	}); err != nil {
		t.Fatalf("Transition() error = %v", err)
	}
	if got := opts.ResyncConnections(); len(got) != 1 || got[0] != "gl" {
		t.Fatalf("ResyncConnections() after reload = %v, want the reloaded connection", got)
	}
}
