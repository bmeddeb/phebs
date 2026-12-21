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
