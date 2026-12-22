package main

import (
	"time"

	"github.com/bmeddeb/phebs/internal/api"
)

// The worker and reload loop already serialize changes to their respective
// maps. Also take mu for writes, so an admin read never has to acquire
// discovery, the transition lock or a store connection. No I/O under mu.
func (r *connectionRetirement) snapshot() *api.ReconciliationStatus {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.progress
	for name, need := range r.required {
		if need != 0 && r.complete[name] < need {
			s.PendingDiscovery++
			if r.failed[name] >= need {
				s.FailedDiscovery++
			}
		}
	}
	if s.Cleanup != "disabled" && s.PendingDiscovery > 0 {
		s.Cleanup = "waiting_discovery"
	}
	return &s
}

func (r *connectionRetirement) listed(name string, generation uint64, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress.DiscoveryRunning = false
	if err != nil {
		delete(r.complete, name)
		// A late claim for a removed name can fail after pruning. Retain
		// only a current name or one published before the reload handoff.
		if r.required[name] != 0 || generation > r.progress.Generation {
			r.failed[name] = generation
		}
		return
	}
	delete(r.failed, name)
	r.complete[name] = generation
	if r.progress.Cleanup != "disabled" {
		r.progress.Cleanup = "pending"
	}
}

// A stale pass can still report its last deletion after a rollback. Only
// the worker owns failures, and only the new pass may claim to be idle.
func (r *connectionRetirement) cleanupProgress(remaining int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress.CleanupRetries = len(r.failures)
	if r.progress.Cleanup == "running" {
		r.progress.CleanupRemaining = remaining
	}
}

func (r *connectionRetirement) cleanupFinished() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress.CleanupRetries = len(r.failures)
	r.progress.CleanupRemaining = 0
	if r.progress.Cleanup != "running" {
		return
	}
	r.progress.Cleanup = "idle"
	if !r.nextRetry.IsZero() {
		r.progress.Cleanup = "retrying"
		when := r.nextRetry.UTC()
		r.progress.RetryAt = &when
	}
}

func (r *connectionRetirement) retryPass(delay time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.progress.Retirement == "pending" {
		// A newer wake already superseded this failed pass.
		return
	}
	if r.progress.Cleanup == "running" {
		r.progress.Cleanup = "retrying"
	} else {
		r.progress.Retirement = "retrying"
	}
	when := time.Now().UTC().Add(delay)
	r.progress.RetryAt = &when
}
