package postgres

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/jackc/pgx/v5"
)

var (
	ErrOwned     = errors.New("postgresql installation already in use")
	ErrIdentity  = errors.New("postgresql installation does not match the data directory")
	ErrOwnerLost = errors.New("postgresql owner session lost")
)

const identityFile = ".phebs-postgres-id"

type ownership struct {
	dir     string
	ctx     context.Context
	cancel  context.CancelFunc
	release func()
	stopped chan struct{}
	checks  chan chan struct{}
	updates chan ownerUpdate
	id      string
	epoch   int64
}

// Open holds the same kernel lock as the local engine, plus a dedicated
// session lock outside the runtime pool. Reopening is the only recovery path.
func Open(ctx context.Context, s config.Storage, dir string) (*Store, error) {
	return openWithIdentity(ctx, s, dir, "")
}

// OpenServer binds the live ownership session to the exact startup configuration.
func OpenServer(ctx context.Context, s config.Storage, dir, digest string) (*Store, error) {
	return openWithIdentity(ctx, s, dir, backupApplication(digest))
}

func openWithIdentity(ctx context.Context, s config.Storage, dir, application string) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, ErrIdentity
	}
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	db, err := openPool(ctx, s)
	if err != nil {
		return nil, err
	}
	owner, err := claim(ctx, db.pool.Config().ConnConfig, dir, application)
	if err != nil {
		_ = db.Close(context.Background())
		return nil, err
	}
	db.owner = owner
	if err := db.validateSelectedServices(ctx); err != nil {
		_ = db.Close(context.Background())
		return nil, err
	}
	return db, nil
}

func claim(ctx context.Context, c *pgx.ConnConfig, dir, application string) (_ *ownership, err error) {
	if application != "" {
		c.RuntimeParams["application_name"] = application
	}
	conn, err := pgx.ConnectConfig(ctx, c)
	if err != nil {
		return nil, failure(ctx, errConnection)
	}
	defer func() {
		if err != nil {
			closeSession(conn)
		}
	}()
	if err = checkSession(ctx, conn, runtimeRole); err != nil {
		return nil, failure(ctx, errConnection)
	}
	var held bool
	if err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", ownershipLock).Scan(&held); err != nil {
		return nil, failure(ctx, errConnection)
	}
	if !held {
		return nil, ErrOwned
	}
	if err := refusePendingRestore(ctx, conn); err != nil {
		return nil, err
	}
	// A migration could have completed between pool construction and lock.
	if err = checkSchema(ctx, conn); err != nil {
		return nil, err
	}
	// Refusing a quarantined installation must leave its empty destination intact.
	release, err := store.ClaimDataDirectory(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	// Never open a new database over the artifacts of a local installation.
	if _, err := os.Lstat(filepath.Join(dir, "db")); !errors.Is(err, os.ErrNotExist) {
		return nil, ErrIdentity
	}
	o := &ownership{dir: dir, release: release, checks: make(chan chan struct{}), stopped: make(chan struct{})}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, failure(ctx, errConnection)
	}
	if err = tx.QueryRow(ctx, "SELECT identity::text,epoch FROM phebs.installation WHERE singleton FOR UPDATE").Scan(&o.id, &o.epoch); err != nil {
		return nil, failure(ctx, errSchema)
	}
	if err = bindDirectory(dir, o.id, o.epoch); err != nil {
		return nil, err
	}
	if err = tx.QueryRow(ctx, "UPDATE phebs.installation SET epoch=epoch+1 WHERE singleton RETURNING epoch").Scan(&o.epoch); err != nil {
		return nil, failure(ctx, errConnection)
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, failure(ctx, errConnection)
	}
	if application != "" {
		o.updates = make(chan ownerUpdate)
	}
	o.ctx, o.cancel = context.WithCancel(context.Background())
	go o.watch(conn)
	return o, nil
}

// Publish the database-generated UUID durably before committing the first
// epoch. If commit was interrupted the same directory can retry safely.
func bindDirectory(dir, id string, epoch int64) error {
	return bindMarker(dir, identityFile, id, epoch == 0)
}

func bindMarker(dir, name, value string, create bool) error {
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && create {
		f, err := os.CreateTemp(dir, ".pg-identity-*")
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(f.Name()) }()
		_, err = f.WriteString(value)
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if err = os.Link(f.Name(), path); err != nil {
			return err
		}
	} else {
		if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(value)) {
			return ErrIdentity
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != value {
			return ErrIdentity
		}
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

func closeSession(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	_ = conn.Close(ctx)
}

// One goroutine owns the pgx connection. Idle loss also ends admission.
// A caller timing out while waiting for a check cannot poison the session.
func (o *ownership) watch(conn *pgx.Conn) {
	defer close(o.stopped)
	defer closeSession(conn)
	o.monitor(conn.Ping, func(ctx context.Context, application string) error {
		var installed string
		if err := conn.QueryRow(ctx, "SELECT set_config('application_name', $1, false)", application).Scan(&installed); err != nil || installed != application {
			return ErrOwnerLost
		}
		return nil
	})
}

type ownerUpdate struct {
	application string
	result      chan error
}

// UpdateServerConfigDigest changes the identity checked by online backup.
// The caller must hold backup exclusion through snapshot publication. Once
// the owner accepts the request, wait for its bounded result even on caller
// cancellation: abandoning an applied change would split the two identities.
func (s *Store) UpdateServerConfigDigest(ctx context.Context, digest string) error {
	if s.owner == nil || s.owner.updates == nil {
		return ErrIdentity
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	update := ownerUpdate{application: backupApplication(digest), result: make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.Done():
		return ErrOwnerLost
	case s.owner.updates <- update:
		return <-update.result
	}
}

// Only callers already waiting before the ping starts may share its result.
// Bound the drain so a continuous queue cannot postpone the ping.
const ownerBatchLimit = 64

func (o *ownership) monitor(ping func(context.Context) error, setApplication func(context.Context, string) error) {
	defer o.cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		var batch [ownerBatchLimit]chan struct{}
		n := 0
		select {
		case <-o.ctx.Done():
			return
		case update := <-o.updates:
			ctx, cancel := context.WithTimeout(o.ctx, 2*time.Second)
			err := setApplication(ctx, update.application)
			cancel()
			if err != nil {
				// An ambiguous result cannot safely leave this session live.
				o.cancel()
				update.result <- ErrOwnerLost
				return
			}
			update.result <- nil
			continue
		case batch[0] = <-o.checks:
			n = 1
		drain:
			for n < len(batch) {
				select {
				case batch[n] = <-o.checks:
					n++
				default:
					break drain
				}
			}
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(o.ctx, 2*time.Second)
		started := observePing(n == 0)
		err := ping(ctx)
		finishPing(started)
		cancel()
		if err != nil {
			return
		}
		for _, ack := range batch[:n] {
			close(ack)
		}
	}
}

// Done closes on shutdown or owner loss. Workers must drain before Close.
func (s *Store) Done() <-chan struct{} { return s.owner.ctx.Done() }

func (s *Store) Ready(ctx context.Context) error {
	ack, err := s.startOwnerCheck(ctx)
	if err != nil {
		return err
	}
	return s.awaitOwnerCheck(ctx, ack)
}

// Only independent pool work may overlap the dedicated session ping.
// The owner closes ack on success even if the caller has already left.
func (s *Store) startOwnerCheck(ctx context.Context) (<-chan struct{}, error) {
	if s.owner.ctx.Err() != nil {
		return nil, ErrOwnerLost
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ack := make(chan struct{})
	select {
	case <-s.Done():
		return nil, ErrOwnerLost
	case <-ctx.Done():
		return nil, ctx.Err()
	case s.owner.checks <- ack:
		return ack, nil
	}
}

func (s *Store) awaitOwnerCheck(ctx context.Context, ack <-chan struct{}) error {
	select {
	case <-s.Done():
		return ErrOwnerLost
	case <-ctx.Done():
		return ctx.Err()
	case <-ack:
		// Cancellation can race the acknowledgment of a shared ping.
		if s.owner.ctx.Err() != nil {
			return ErrOwnerLost
		}
		return ctx.Err()
	}
}

// write holds a shared lock on the epoch through commit. A successor must
// take the exclusive lock to advance the epoch. Old transactions therefore
// either finish before takeover or fail, even on a reconnected pool.
func (s *Store) write(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	work, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	ack, err := s.startOwnerCheck(work)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(s.owner.ctx, cancel)
	defer stop()
	var callbackErr error
	err = pgx.BeginFunc(work, s.pool, func(tx pgx.Tx) error {
		// BEGIN grants no authority. Wait before taking the epoch lock,
		// and still require a new ping after the callback succeeds.
		if err := s.awaitOwnerCheck(work, ack); err != nil {
			return err
		}
		var current bool
		if err := tx.QueryRow(work, `SELECT identity::text=$1 AND epoch=$2
     FROM phebs.installation WHERE singleton FOR SHARE`, s.owner.id, s.owner.epoch).Scan(&current); err != nil {
			return failure(work, errConnection)
		}
		if !current {
			s.owner.cancel()
			return ErrOwnerLost
		}
		callbackErr = fn(work, tx)
		if callbackErr != nil {
			return callbackErr
		}
		return s.Ready(work)
	})
	if err == nil {
		return nil
	}
	// Empty queue polls intentionally roll back without changing anything.
	if !errors.Is(callbackErr, store.ErrNotFound) {
		s.failedTransactions.Add(1)
	}
	if s.owner.ctx.Err() != nil {
		return ErrOwnerLost
	}
	if callbackErr != nil {
		return callbackErr
	}
	return failure(work, errConnection)
}
