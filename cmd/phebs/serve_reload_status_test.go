package main

import (
	"errors"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
)

func TestReloadDiscoveryProgressTracksTheRequiredGeneration(t *testing.T) {
	cfg := &config.Config{Connections: []config.Connection{{Name: "source"}}}
	r := newConnectionRetirement(cfg)
	changed := []config.ConnectionChange{{Name: "source", Kind: config.ChangeModified}}
	r.accepted(2, changed)
	r.listed("source", 1, nil)
	if p := r.snapshot(); p.PendingDiscovery != 1 || p.FailedDiscovery != 0 {
		t.Fatalf("stale success: %+v", p)
	}
	r.listed("source", 2, errors.New("private"))
	if p := r.snapshot(); p.PendingDiscovery != 1 || p.FailedDiscovery != 1 {
		t.Fatalf("failed listing: %+v", p)
	}
	r.accepted(3, changed)
	if p := r.snapshot(); p.PendingDiscovery != 1 || p.FailedDiscovery != 0 {
		t.Fatalf("replacement: %+v", p)
	}
	// New workers can list the published snapshot before drain finishes.
	r.listed("source", 4, nil)
	r.accepted(4, changed)
	r.accepted(5, nil)
	if p := r.snapshot(); p.Generation != 5 || p.PendingDiscovery != 0 || p.FailedDiscovery != 0 {
		t.Fatalf("early listing or unrelated reload: %+v", p)
	}
	r.listed("retired", 5, errors.New("late failure"))
	if len(r.failed) != 0 {
		t.Fatal("late failure retained a retired name")
	}
}

func TestReloadStatusWhileDrainingAndAfterRejection(t *testing.T) {
	d, _ := newReloadDeps(t, "{}\n")
	m := &d.reloadMonitor
	m.begin()
	r := d.snapshots.BeginReload()
	snap, err := r.Publish(&config.Config{})
	if err != nil {
		r.End()
		t.Fatal(err)
	}
	// Read the published generation while the transition is still held.
	s := d.reloadStatusSnapshot()
	r.End()
	if !s.InProgress || s.ActiveGeneration != snap.Generation || s.LastAttempt != nil {
		t.Fatalf("draining: %+v", s)
	}
	private := errors.New("private detail")
	m.finish(reloadResult{Generation: snap.Generation, Drain: "incomplete", DigestErr: private, syncs: syncSchedule{remaining: 2}}, nil)
	m.begin()
	previous := d.reloadStatusSnapshot()
	if a := previous.LastAttempt; !previous.InProgress || a == nil || a.Outcome != "accepted" || a.Drain != "incomplete" || !a.BackupDurabilityUncertain {
		t.Fatalf("prior acceptance: %+v", a)
	}
	m.finish(reloadResult{}, private)
	s = d.reloadStatusSnapshot()
	if a := s.LastAttempt; s.ActiveGeneration != snap.Generation || s.InProgress || s.PendingSyncRetries != 2 || a == nil || a.Outcome != "rejected" || a.Reason != "reload_failed" || a.BackupDurabilityUncertain {
		t.Fatalf("rejection: %+v %+v", s, a)
	}
	m.begin()
	m.finish(reloadResult{}, errServeConfigNotFileBacked)
	s = d.reloadStatusSnapshot()
	if a := s.LastAttempt; s.PendingSyncRetries != 2 || a == nil || a.Outcome != "ignored" || a.Reason != "not_file_backed" {
		t.Fatalf("ignored: %+v %+v", s, a)
	}
}
