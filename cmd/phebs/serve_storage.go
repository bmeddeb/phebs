package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func (d *serveDeps) watchStore() {
	if pg, ok := d.st.(*postgres.Store); ok {
		d.runBackground(func() {
			select {
			case <-pg.Done():
				d.cancel()
			case <-d.ctx.Done():
			}
		})
	}
}

func (d *serveDeps) probeStore(ctx context.Context) error {
	// The frozen accounting profiles have their own startup and read budgets.
	if d.exactReads || d.exactReports {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return d.st.Probe(ctx)
}

func (d *serveDeps) admitStoreRequests(next http.Handler) http.Handler {
	pg, _ := d.st.(*postgres.Store)
	secure := securityHeadersMiddleware(d.cfg.Server.SecurityHeadersEnabled())
	unavailable := secure(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "storage unavailable", http.StatusServiceUnavailable)
	}))
	ready := secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		err := d.ctx.Err()
		if err == nil {
			if pg != nil {
				ctx, err = pg.Admit(ctx)
			} else if r.URL.Path == "/readyz" {
				err = d.probeStore(ctx)
			}
		}
		if err != nil || d.ctx.Err() != nil {
			unavailable.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/readyz" {
			ready.ServeHTTP(w, r)
			return
		}
		if pg != nil {
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

func (d *serveDeps) storageMetrics() http.Handler {
	reg := prometheus.NewRegistry()
	backend := "surrealdb"
	if pg, ok := d.st.(*postgres.Store); ok {
		backend = "postgresql"
		pg.RegisterMetrics(reg)
	}
	reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "phebs_storage_info", Help: "Active storage backend.", ConstLabels: prometheus.Labels{"backend": backend}}, func() float64 { return 1 }))
	return promhttp.HandlerFor(prometheus.Gatherers{prometheus.DefaultGatherer, reg}, promhttp.HandlerOpts{})
}

// migratePostgres uses a separate configuration with migrator credentials.
// Serving never upgrades the database or borrows the migrator role.
func migratePostgres(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("migrate-postgres", flag.ContinueOnError)
	path := flags.String("config", "", "PostgreSQL migration configuration")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *path == "" || flags.NArg() != 0 {
		return errors.New("migrate-postgres requires -config and no positional arguments")
	}
	if err := enforceConfigFilePermissions(*path, false); err != nil {
		return err
	}
	cfg, _, err := config.LoadForRecovery(*path)
	if err != nil {
		return err
	}
	if cfg.Storage.Backend != "postgresql" {
		return errors.New("migration requires explicit postgresql selection")
	}
	storage, err := cfg.Storage.ResolveServer()
	if err != nil {
		return err
	}
	if err := postgres.Migrate(ctx, storage); err != nil {
		return err
	}
	fmt.Printf("PostgreSQL schema version %d\n", postgres.SchemaVersion())
	return nil
}
