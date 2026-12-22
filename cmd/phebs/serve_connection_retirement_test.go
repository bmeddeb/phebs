package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
)

type retirementStore struct {
	*reloadStore
	pruned [][]string
}

func (s *retirementStore) PruneConnections(_ context.Context, keep []string) error {
	s.pruned = append(s.pruned, slices.Clone(keep))
	if len(s.pruned) == 1 {
		return errors.New("temporary failure")
	}
	return nil
}

func TestConnectionRetirementDrainRetryAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := &config.Config{Connections: []config.Connection{{Name: "one"}, {Name: "two"}}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := &retirementStore{reloadStore: &reloadStore{}}
		d := &serveDeps{ctx: ctx, st: st, snapshots: config.NewSnapshots(cfg), retirement: newConnectionRetirement(cfg)}
		publish := func(next *config.Config) {
			t.Helper()
			r := d.snapshots.BeginReload()
			defer r.End()
			changes := config.Diff(r.Current().Config, next)
			snap, err := r.Publish(next)
			if err != nil {
				t.Fatal(err)
			}
			d.retirement.accepted(snap.Generation, changes.Connections)
		}
		done := make(chan struct{})
		go func() { defer close(done); d.runConnectionRetirement() }()
		_, release := d.snapshots.Acquire()
		publish(&config.Config{})
		synctest.Wait()
		// Re-add one before the old reader leaves. The late cancellation
		// must apply to two only, even after a failed prune.
		publish(&config.Config{Connections: []config.Connection{{Name: "one"}}})
		synctest.Wait()
		if len(st.pruned)+len(st.removals) != 0 {
			t.Fatal("retirement overtook a reader")
		}
		release()
		synctest.Wait()
		time.Sleep(syncRetryInterval)
		synctest.Wait()
		if !slices.Equal(st.removals, []string{"two"}) || len(st.pruned) != 2 || !slices.Equal(st.pruned[1], []string{"one"}) {
			t.Fatalf("canceled %v, pruned %v", st.removals, st.pruned)
		}
		_, release = d.snapshots.Acquire()
		publish(&config.Config{})
		synctest.Wait()
		cancel()
		<-done
		release()
		if len(st.pruned) != 2 {
			t.Fatal("shutdown authorized a prune")
		}
	})
}
