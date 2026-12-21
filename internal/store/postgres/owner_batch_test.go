package postgres

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/jackc/pgx/v5"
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
		}, nil)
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

type probeEpoch struct {
	scanned bool
	current bool
}

func (e *probeEpoch) QueryRow(context.Context, string, ...any) pgx.Row { return e }

func (e *probeEpoch) Scan(dest ...any) error {
	*dest[0].(*bool) = e.current
	e.scanned = true
	return nil
}

func TestPostgresOwnerProbeOverlap(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"current", nil}, {"lost", ErrOwnerLost}, {"canceled", context.Canceled}, {"replaced", ErrOwnerLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				owner, lose := context.WithCancel(t.Context())
				defer lose()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				db := &Store{owner: &ownership{ctx: owner, cancel: lose, checks: make(chan chan struct{})}}
				row := &probeEpoch{current: tc.name != "replaced"}
				result := make(chan error, 1)
				go func() { result <- db.probeOwnership(ctx, row) }()
				ack := <-db.owner.checks
				synctest.Wait()
				if !row.scanned {
					t.Fatal("epoch query waited for the owner ping")
				}
				if row.current && len(result) != 0 {
					t.Fatal("admitted without a successful ping")
				}
				switch tc.name {
				case "lost":
					lose()
				case "canceled":
					cancel()
				case "replaced":
					if owner.Err() == nil {
						t.Fatal("stale epoch left the owner live")
					}
				default:
					close(ack)
				}
				if err := <-result; !errors.Is(err, tc.want) {
					t.Fatalf("probe returned %v, want %v", err, tc.want)
				}
			})
		})
	}
}

func TestPostgresOwnerDigestUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		o := &ownership{ctx: ctx, cancel: stop, checks: make(chan chan struct{}), updates: make(chan ownerUpdate)}
		db := &Store{owner: o}
		started := make(chan string)
		reply := make(chan error)
		go o.monitor(func(context.Context) error { return nil }, func(ctx context.Context, app string) error {
			started <- app
			select {
			case <-ctx.Done():
				return ctx.Err()
			case err := <-reply:
				return err
			}
		})
		call, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- db.UpdateServerConfigDigest(call, "first") }()
		if <-started != backupApplication("first") {
			t.Fatal("unexpected session identity")
		}
		cancel()
		synctest.Wait()
		select {
		case <-result:
			t.Fatal("abandoned an accepted session update")
		default:
		}
		if err := db.UpdateServerConfigDigest(call, "canceled"); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled request: %v", err)
		}
		reply <- nil
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if err := db.Ready(t.Context()); err != nil {
			t.Fatal(err)
		}

		go func() { result <- db.UpdateServerConfigDigest(t.Context(), "second") }()
		<-started
		pending := make(chan error, 1)
		go func() { pending <- db.Ready(t.Context()) }()
		synctest.Wait()
		reply <- errors.New("unknown session state")
		if !errors.Is(<-result, ErrOwnerLost) || !errors.Is(<-pending, ErrOwnerLost) || !errors.Is(db.Ready(t.Context()), ErrOwnerLost) {
			t.Fatal("failed identity update left the owner available")
		}
	})
}

// Cancellation before delivery must withdraw a queued update. Once the owner
// takes it, only shutdown or its own deadline can interrupt the database call.
func TestPostgresOwnerDigestShutdown(t *testing.T) {
	for _, mode := range []string{"shutdown", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				o := &ownership{ctx: ctx, cancel: stop, updates: make(chan ownerUpdate), checks: make(chan chan struct{})}
				db := &Store{owner: o}
				started := make(chan struct{})
				go o.monitor(func(context.Context) error { return nil }, func(work context.Context, _ string) error {
					close(started)
					<-work.Done()
					return work.Err()
				})
				result := make(chan error, 1)
				go func() { result <- db.UpdateServerConfigDigest(t.Context(), "accepted") }()
				<-started
				pending, cancel := context.WithCancel(t.Context())
				defer cancel()
				queued := make(chan error, 1)
				go func() { queued <- db.UpdateServerConfigDigest(pending, "waiting") }()
				synctest.Wait()
				cancel()
				if !errors.Is(<-queued, context.Canceled) {
					t.Fatal("queued change survived caller cancellation")
				}
				if mode == "shutdown" {
					stop()
				}
				if !errors.Is(<-result, ErrOwnerLost) {
					t.Fatal("interrupted update succeeded")
				}
				if !errors.Is(db.UpdateServerConfigDigest(t.Context(), "later"), ErrOwnerLost) {
					t.Fatal("stopped owner accepted another update")
				}
			})
		})
	}
}
