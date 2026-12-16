//go:build postgresintegration

package postgres

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Discard the server's successful COMMIT response on a fixture Unix socket.
// The caller sees a real transport failure while the row is already durable.
type lostCommitConn struct {
	net.Conn
	armed *atomic.Bool
}

func (c *lostCommitConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if bytes.Contains(p[:n], []byte("COMMIT\x00")) && c.armed.CompareAndSwap(true, false) {
		_ = c.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func TestPostgresLostCommit(t *testing.T) {
	ctx := t.Context()
	s := ownerConfig(t, "phebs_commit")
	if err := Migrate(ctx, s); err != nil {
		t.Fatal(err)
	}
	db := openOwner(t, s, t.TempDir())
	armed := interceptCommit(t, db)
	var err error
	if _, err = db.EnqueuePending(ctx, store.JobIndex, "target", false); err != nil {
		t.Fatal(err)
	}
	job, err := db.ClaimJob(ctx, store.JobIndex, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetJobStatus(ctx, *job, store.StatusRunning, ""); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	if _, err = db.EnsureJobSuccessor(ctx, *job, true); !store.IsSuccessorRetry(err) || armed.Load() {
		t.Fatalf("unclassified lost commit: %v", err)
	}
	pending, err := db.ListJobs(ctx, job.Kind, store.StatusPending)
	if err != nil || len(pending) != 1 || !pending[0].Force {
		t.Fatal("committed recovery row missing")
	}
	fresh, err := db.EnqueuePending(ctx, job.Kind, job.Target, false)
	if err != nil || fresh.ID != pending[0].ID {
		t.Fatal("fresh event duplicated recovery work")
	}
	replay, err := db.EnsureJobSuccessor(ctx, *job, false)
	if err != nil || replay.ID != fresh.ID {
		t.Fatal("reconciliation duplicated work")
	}
	if err = db.FailJobWithSuccessor(ctx, *job, "exhausted"); err != nil {
		t.Fatal(err)
	}
	next, err := db.ClaimJob(ctx, job.Kind, "replacement")
	if err != nil || next.ID != fresh.ID || !next.Force {
		t.Fatal("fresh event lost after ambiguous commit")
	}
}

func interceptCommit(t *testing.T, db *Store) *atomic.Bool {
	t.Helper()
	ctx := t.Context()
	cfg := db.pool.Config()
	dial := cfg.ConnConfig.DialFunc
	var armed atomic.Bool
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &lostCommitConn{Conn: conn, armed: &armed}, nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	db.pool.Close()
	db.pool = pool
	return &armed
}
