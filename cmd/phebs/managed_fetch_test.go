package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
)

type managedClaimStore struct {
	serveStore
	claims     []string
	duringRead func()
}

func (s *managedClaimStore) GetRepo(_ context.Context, name string) (*store.Repo, error) {
	// The off-origin clone URL makes selection observable without running Git.
	return &store.Repo{Name: name, CloneURL: "https://other.invalid/team/project.git"}, nil
}

func (s *managedClaimStore) GetRepoConnections(context.Context, string) ([]string, error) {
	if s.duringRead != nil {
		s.duringRead()
	}
	return s.claims, nil
}

func TestManagedFetchClaims(t *testing.T) {
	base := &config.Config{
		Connections: []config.Connection{{Name: "inline", Type: "github"}},
		ManagedConnections: &config.ManagedConnectionPolicy{Enabled: true, Sources: []config.Connection{
			{Name: "first", Type: "github", Orgs: []string{"team"}, Token: "first-token"},
			{Name: "second", Type: "github", Orgs: []string{"other"}, Token: "second-token"},
			{Name: "direct", Type: "git", URL: "https://github.com/team/project.git"},
		}},
	}
	resolved := func(alias string) *config.Config {
		t.Helper()
		cfg, err := base.WithManagedConnections([]config.ManagedConnection{
			{Name: "host", Source: alias}, {Name: "exact", Source: "direct"}, {Name: "stable", Source: "first"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	first, second := resolved("first"), resolved("second")
	snaps := config.NewSnapshots(first)
	r := newConnectionRetirement(first)
	all := []string{"host", "inline", "stable", "exact"}
	check := func(duringRead func(), want ...string) {
		t.Helper()
		st := &managedClaimStore{claims: slices.Clone(all), duringRead: duringRead}
		f := &managedFetch{Store: st, snapshots: snaps, retirement: r}
		_, release := f.Acquire()
		defer release()
		got, err := f.GetRepoConnections(t.Context(), "github.com/team/project")
		if err != nil || !slices.Equal(got, want) || !slices.Equal(st.claims, all) {
			t.Fatalf("claims %v, want %v, stored %v: %v", got, want, st.claims, err)
		}
	}

	// No discovery evidence survives a restart. Do not let a listing
	// finishing inside GetRepoConnections authorize its earlier result.
	check(func() { r.listed("host", 1, nil) }, "inline", "exact")
	r.listed("stable", 1, nil)
	check(nil, all...)

	reload := snaps.BeginReload()
	defer reload.End()
	check(func() {
		if _, err := reload.Publish(second); err != nil {
			t.Fatal(err)
		}
	}, "inline", "exact") // an old reader observed a publication
	check(nil, "inline", "exact") // published, but retirement has not accepted the generation
	r.accepted(2, config.Diff(first, second).Connections)
	r.listed("host", 1, nil) // late completion for the first alias
	check(nil, "inline", "stable", "exact")
	r.listed("host", 2, errors.New("discovery failed"))
	check(nil, "inline", "stable", "exact")
	r.listed("host", 2, nil)
	check(nil, all...)
	r.listed("host", 2, errors.New("resync failed"))
	check(nil, "inline", "stable", "exact")
}

func TestManagedFetchHandlerRejectsStaleClaim(t *testing.T) {
	cfg := &config.Config{ManagedConnections: &config.ManagedConnectionPolicy{
		Enabled: true, Sources: []config.Connection{{Name: "source", Type: "github", Orgs: []string{"team"}}},
	}}
	cfg.Server.DataDir = t.TempDir()
	cfg, err := cfg.WithManagedConnections([]config.ManagedConnection{{Name: "host", Source: "source"}})
	if err != nil {
		t.Fatal(err)
	}
	d := &serveDeps{cfg: cfg, snapshots: config.NewSnapshots(cfg), retirement: newConnectionRetirement(cfg),
		st: &managedClaimStore{claims: []string{"host"}}}
	fetch := d.fetchHandler()
	job := store.Job{Target: "github.com/team/project"}
	if err := fetch(t.Context(), job); !store.IsTerminal(err) {
		t.Fatalf("expected no eligible claimant before discovery, got %v", err)
	}
	d.retirement.listed("host", 1, nil)
	if err := fetch(t.Context(), job); err == nil || !strings.Contains(err.Error(), "off-origin") {
		t.Fatalf("expected ordinary clone-origin check after discovery, got %v", err)
	}
	ordinary := &config.Config{Server: cfg.Server, Connections: cfg.Connections}
	unmanaged := &serveDeps{cfg: ordinary, snapshots: config.NewSnapshots(ordinary), st: d.st}
	if err := unmanaged.fetchHandler()(t.Context(), job); err == nil || !strings.Contains(err.Error(), "off-origin") {
		t.Fatalf("inline fetch acquired a discovery dependency: %v", err)
	}
}
