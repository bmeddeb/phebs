// Package postgres implements the experimental PostgreSQL store bootstrap.
package postgres

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	migrator         = "phebs_migrator"
	runtimeRole      = "phebs_runtime"
	connectTimeout   = 5 * time.Second
	startupTimeout   = 15 * time.Second
	operationTimeout = 15 * time.Second
)

var (
	errConnection = errors.New("postgresql connection or role verification failed")
	errSchema     = errors.New("postgresql schema missing or incompatible")
	errMigration  = errors.New("postgresql migration failed")
)

// Errors returned by the driver may include credentials, hosts or server
// diagnostics. Only expose a stable stage and the caller's cancellation.
func failure(ctx context.Context, stage error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return stage
}

func poolConfig(s config.Storage, role string) (*pgxpool.Config, error) {
	backend, err := s.Selected()
	if err != nil {
		return nil, err
	}
	if backend != "postgresql" {
		return nil, errors.New("postgresql backend not selected")
	}
	p := s.Postgres
	// Parse only constants to initialize pgx defaults. Refuse service-file
	// indirection and suppress passfile, environment and connection fallbacks.
	if os.Getenv("PGSERVICE") != "" {
		return nil, errors.New("postgresql service overrides are unsupported")
	}
	c, err := pgxpool.ParseConfig("host=localhost port=5432 user=unused dbname=unused password=unused sslmode=disable sslcertmode=disable target_session_attrs=any connect_timeout=5 sslnegotiation=postgres channel_binding=prefer require_auth=none")
	if err != nil {
		return nil, errConnection
	}
	c.MaxConns = p.MaxConns
	cc := c.ConnConfig
	cc.Tracer = integrationTracer()
	cc.Host, cc.Port, cc.Database, cc.User, cc.Password = p.Host, p.Port, p.Database, role, p.Password
	cc.ConnectTimeout = connectTimeout
	cc.Fallbacks = nil
	// Setup and queue transactions re-read state after waiting for a lock.
	// Each statement must see changes committed by the previous lock holder.
	cc.RuntimeParams = map[string]string{
		"search_path":                         "pg_catalog",
		"statement_timeout":                   "10000",
		"idle_in_transaction_session_timeout": "15000",
		"timezone":                            "UTC",
		"default_transaction_isolation":       "read committed",
	}
	if filepath.IsAbs(p.Host) {
		info, err := os.Lstat(p.Host)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("postgresql needs a private socket directory")
		}
	} else {
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(p.RootCA) {
			return nil, errors.New("invalid postgresql trust root")
		}
		cc.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: p.Host, RootCAs: roots}
		cc.RequireAuth = "scram-sha-256"
	}
	c.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		return checkSession(ctx, conn, role)
	}
	return c, nil
}

func checkSession(ctx context.Context, conn *pgx.Conn, role string) error {
	var ok bool
	err := conn.QueryRow(ctx, `SELECT current_setting('server_version_num')::integer / 10000 = 18
  AND current_user = $1 AND session_user = current_user
  AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)
  AND NOT has_database_privilege(current_database(),'CREATE')
  AND NOT has_schema_privilege('public','CREATE')
  AND NOT pg_has_role('pg_read_server_files','MEMBER')
  AND NOT pg_has_role('pg_write_server_files','MEMBER')
  AND NOT pg_has_role('pg_execute_server_program','MEMBER')
  AND has_schema_privilege('phebs','USAGE')
  AND has_schema_privilege('phebs','CREATE') = $2
  FROM pg_roles WHERE rolname=current_user`, role, role == migrator).Scan(&ok)
	if err != nil || !ok {
		return errConnection
	}
	return nil
}

// Store owns only runtime connections. Migration credentials are never needed
// to open or reconnect a runtime pool.
type Store struct {
	pool               *pgxpool.Pool
	failedTransactions atomic.Uint64
	owner              *ownership
	once               sync.Once
	closed             chan struct{}
}

func openPool(ctx context.Context, s config.Storage) (*Store, error) {
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	c, err := poolConfig(s, runtimeRole)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, c)
	if err != nil {
		return nil, failure(ctx, errConnection)
	}
	st := &Store{pool: pool, closed: make(chan struct{})}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		_ = st.Close(context.Background())
		return nil, failure(ctx, errConnection)
	}
	err = checkSchema(ctx, conn)
	conn.Release()
	if err != nil || ctx.Err() != nil {
		_ = st.Close(context.Background())
		return nil, failure(ctx, errSchema)
	}
	return st, nil
}

func (s *Store) Close(ctx context.Context) error {
	s.once.Do(func() {
		if s.owner != nil {
			s.owner.cancel()
		}
		go func() {
			s.pool.Close()
			if s.owner != nil {
				<-s.owner.stopped
				s.owner.release()
			}
			close(s.closed)
		}()
	})
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	select {
	case <-s.closed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
