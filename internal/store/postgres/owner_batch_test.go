package postgres

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

// Block the owner connection itself so the boundary between waiting
// callers and a check already on the wire is deterministic.
func TestPostgresOwnerBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		o := &ownership{ctx: ctx, cancel: cancel, checks: make(chan chan struct{})}
		db := &Store{owner: o}
		replies := make(chan error)
		started := make(chan struct{})
		go o.monitor(func(ctx context.Context) error {
			select {
			case started <- struct{}{}:
			case <-ctx.Done():
				return ctx.Err()
			}
			select {
			case err := <-replies:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		check := func(c context.Context) <-chan error {
			done := make(chan error, 1)
			go func() { done <- db.Ready(c) }()
			return done
		}
		first := check(t.Context())
		<-started
		canceled, stop := context.WithCancel(t.Context())
		defer stop()
		early := check(canceled)
		var waiting []<-chan error
		for range ownerBatchLimit - 1 {
			waiting = append(waiting, check(t.Context()))
		}
		synctest.Wait()
		replies <- nil
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		<-started
		stop()
		if err := <-early; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter: %v", err)
		}
		late := check(t.Context())
		synctest.Wait()
		replies <- nil
		synctest.Wait()
		for _, done := range waiting {
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("pending callers did not share the next ping")
			}
		}
		<-started
		select {
		case <-late:
			t.Fatal("caller joined a ping already in flight")
		default:
		}
		another := check(t.Context())
		synctest.Wait()
		replies <- errors.New("owner disconnected")
		for _, done := range []<-chan error{late, another} {
			if err := <-done; !errors.Is(err, ErrOwnerLost) {
				t.Fatalf("owner loss: %v", err)
			}
		}
	})
}
