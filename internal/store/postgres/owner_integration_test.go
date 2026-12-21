//go:build postgresintegration

package postgres

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

func ownerConfig(t *testing.T, database string) config.Storage {
	t.Helper()
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	if err != nil {
		t.Fatal("run make ci-postgres")
	}
	return config.Storage{Backend: "postgresql", Postgres: &config.Postgres{
		Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: database, MaxConns: 2,
	}}
}

func openOwner(t *testing.T, s config.Storage, dir string) *Store {
	t.Helper()
	db, err := Open(t.Context(), s, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := db.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	return db
}

func waitForLoss(t *testing.T, db *Store) {
	t.Helper()
	select {
	case <-db.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("owner loss not detected")
	}
	if !errors.Is(db.Ready(t.Context()), ErrOwnerLost) {
		t.Fatal("lost owner still ready")
	}
	if !errors.Is(db.write(t.Context(), nil), ErrOwnerLost) {
		t.Fatal("lost owner admitted a write")
	}
}

// Crash the process holding both locks, without calling Close.
func TestPostgresOwnerProcess(t *testing.T) {
	s := ownerConfig(t, "phebs_owner")
	if dir := os.Getenv("PHEBS_CHILD_TAKEOVER"); dir != "" {
		t.Setenv("PATH", t.TempDir())
		db := openOwner(t, s, dir)
		if err := db.write(t.Context(), publishCurrent); err != nil {
			t.Fatal(err)
		}
		return
	}
	if dir := os.Getenv("PHEBS_CHILD_OWNER"); dir != "" {
		db := openOwner(t, s, dir)
		ready := os.NewFile(3, "ready")
		if _, err := ready.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		_ = ready.Close()
		<-db.Done()
		t.Fatal("child lost owner before termination")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	other := ownerConfig(t, "phebs_other")
	for _, cfg := range []config.Storage{s, other} {
		if err := Migrate(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPostgresOwnerProcess$")
	child.Env = append(os.Environ(), "PHEBS_CHILD_OWNER="+dir)
	child.ExtraFiles = []*os.File{w}
	child.Stderr = os.Stderr
	child.Stdout = os.Stdout
	if err = child.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	if _, err = io.ReadFull(r, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if release, err := store.ClaimDataDirectory(dir); err == nil {
		release()
		t.Fatal("local lock missing")
	}
	if db, err := Open(ctx, other, dir); err == nil || db != nil {
		t.Fatal("another database acquired same directory")
	}
	second := t.TempDir()
	if db, err := Open(ctx, s, second); !errors.Is(err, ErrOwned) || db != nil {
		t.Fatalf("contender: %v", err)
	}
	if _, err := os.Stat(filepath.Join(second, identityFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("contender bound a directory")
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("child exited normally")
	}
	if db, err := Open(ctx, other, dir); !errors.Is(err, ErrIdentity) || db != nil {
		t.Fatalf("wrong database: %v", err)
	}
	if db, err := Open(ctx, s, second); !errors.Is(err, ErrIdentity) || db != nil {
		t.Fatalf("unbound replacement: %v", err)
	}
	db := openOwner(t, s, dir)
	if db.owner.epoch != 2 {
		t.Fatalf("epoch after crash = %d", db.owner.epoch)
	}
	t.Run("loss during BEGIN", func(t *testing.T) { testBeginLoss(t, db) })
	if _, err := os.Stat(filepath.Join(dir, ".surreal-runtime.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected local child")
	}
	timed, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	err = Migrate(timed, s)
	stop()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("migration bypassed owner: %v", err)
	}
	if err = db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = Migrate(ctx, s); err != nil {
		t.Fatal(err)
	}
	t.Run("disconnect during publication", func(t *testing.T) { testTakeover(t, s, dir) })
	t.Run("database restart", func(t *testing.T) {
		db := openOwner(t, s, dir)
		root := s.Postgres.Host
		if !strings.HasPrefix(root, "/tmp/phebs-pg.") || filepath.Dir(root) != "/tmp" {
			t.Fatal("expected disposable cluster")
		}
		data := filepath.Join(root, "db")
		if _, err := os.Stat(filepath.Join(data, "phebs-test-only")); err != nil {
			t.Fatal("missing fixture marker")
		}
		cmd := exec.CommandContext(ctx, "pg_ctl", "-D", data, "-l", filepath.Join(root, "server.log"), "-m", "fast", "-w", "restart")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restart: %v %s", err, out)
		}
		waitForLoss(t, db)
		if err := db.Close(ctx); err != nil {
			t.Fatal(err)
		}
		next := openOwner(t, s, dir)
		if next.owner.epoch != db.owner.epoch+1 {
			t.Fatal("restart did not advance epoch")
		}
	})
}

func testTakeover(t *testing.T, s config.Storage, dir string) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, err := poolConfig(s, migrator)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ConnectConfig(ctx, c.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession(admin)
	if _, err = admin.Exec(ctx, `CREATE TABLE phebs.publication(value text);
 GRANT SELECT,INSERT ON phebs.publication TO phebs_runtime`); err != nil {
		t.Fatal(err)
	}
	db := openOwner(t, s, dir)
	releaseWorker := make(chan struct{})
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- db.write(ctx, func(work context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(work, "INSERT INTO phebs.publication VALUES ('obsolete')"); err != nil {
				return err
			}
			close(started)
			<-work.Done()
			// Keep the row lock until a different process has tried to take over.
			select {
			case <-releaseWorker:
			case <-ctx.Done():
			}
			return nil
		})
	}()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("write not admitted: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var stopped bool
	err = db.pool.QueryRow(ctx, `SELECT pg_terminate_backend(pid) FROM pg_locks
  WHERE locktype='advisory' AND granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
   AND classid=0 AND objid=$1 AND objsubid=1`, ownershipLock).Scan(&stopped)
	if err != nil || !stopped {
		t.Fatalf("disconnect: %v", err)
	}
	waitForLoss(t, db)
	// Keep the old pool and in-flight transaction alive while the replacement
	// uses a copy of the installation marker in another directory.
	copyDir := t.TempDir()
	if err := bindDirectory(copyDir, db.owner.id, 0); err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPostgresOwnerProcess$")
	child.Env = append(os.Environ(), "PHEBS_CHILD_TAKEOVER="+copyDir)
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	for {
		var waiting bool
		err = admin.QueryRow(ctx, `SELECT EXISTS (
   SELECT FROM pg_locks WHERE locktype='advisory' AND granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
   AND classid=0 AND objid=$1 AND objsubid=1 AND cardinality(pg_blocking_pids(pid))>0)`, ownershipLock).Scan(&waiting)
		if err != nil {
			t.Fatalf("takeover did not wait on the open transaction: %v", err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(releaseWorker)
	if err := <-result; !errors.Is(err, ErrOwnerLost) {
		t.Fatalf("late commit: %v", err)
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("takeover process: %v", err)
	}
	var epoch int64
	if err := admin.QueryRow(ctx, "SELECT epoch FROM phebs.installation").Scan(&epoch); err != nil || epoch != db.owner.epoch+1 {
		t.Fatal("takeover did not advance epoch")
	}
	if err := db.write(ctx, publishCurrent); !errors.Is(err, ErrOwnerLost) {
		t.Fatalf("obsolete owner: %v", err)
	}
	var values string
	if err := admin.QueryRow(ctx, "SELECT string_agg(value,',') FROM phebs.publication").Scan(&values); err != nil || values != "current" {
		t.Fatalf("publication: %q %v", values, err)
	}
}

func publishCurrent(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "INSERT INTO phebs.publication VALUES ('current')")
	return err
}

// Withhold the initial acknowledgment on a real worker connection.
// Losing the owner after BEGIN must never admit the write callback.
func testBeginLoss(t *testing.T, live *Store) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	owner, lose := context.WithCancel(ctx)
	defer lose()
	db := &Store{pool: live.pool, owner: &ownership{
		id: live.owner.id, epoch: live.owner.epoch, ctx: owner, cancel: lose, checks: make(chan chan struct{}),
	}}
	started := make(chan struct{})
	called := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- db.write(context.WithValue(ctx, observeBegin{}, started), func(context.Context, pgx.Tx) error {
			close(called)
			return nil
		})
	}()
	select {
	case <-db.owner.checks:
	case <-ctx.Done():
		t.Fatal("missing owner check")
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("BEGIN waited for the initial acknowledgment")
	}
	lose()
	if err := <-done; !errors.Is(err, ErrOwnerLost) {
		t.Fatalf("write after owner loss: %v", err)
	}
	select {
	case <-called:
		t.Fatal("callback ran without an owner acknowledgment")
	default:
	}
}
