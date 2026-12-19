//go:build linux && postgresintegration

package typedexecutor

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/bmeddeb/phebs/internal/typedindex"
)

func TestPostgresTypedExecution(t *testing.T) {
	for _, tc := range []struct{ database, fail string }{{"phebs_typed_exec", ""}, {"phebs_typed_interrupted", "run-execute"}} {
		t.Run(tc.database, func(t *testing.T) {
			ctx := t.Context()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
			check(err)
			cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: tc.database, MaxConns: 4}}
			dir := t.TempDir()
			check(postgres.Migrate(ctx, cfg))
			db, err := postgres.Open(ctx, cfg, dir)
			check(err)
			defer func() {
				if db != nil {
					check(db.Close(context.Background()))
				}
			}()
			f, w := executionWithStore(t, db)
			_, begins := installNeutralNative(t, f, w, tc.fail)
			out, err := f.c.Execute(ctx, f.chunk, f.source, f.raw)
			if tc.fail == "" {
				check(err)
			} else if err == nil {
				t.Fatal("native failure succeeded")
			}
			if *begins != 1 {
				t.Fatal("wrong execution count", *begins)
			}
			check(db.Close(ctx))
			db, err = postgres.Open(ctx, cfg, dir)
			check(err)
			f.c.config.Store = db
			proof, err := db.InspectTypedIndexAttempt(ctx, out.AttemptDigest)
			check(err)
			if proof.PlanDigest == "" || proof.Growth == nil || proof.Growth.State != "held" {
				t.Fatal("lost sealed attempt")
			}
			d, err := db.InspectTypedIndexDisposition(ctx, f.chunk)
			check(err)
			if tc.fail == "" {
				if d.State() != store.TypedIndexAlreadyPublished || proof.Stage != store.TypedComplete || out.Pointer.Epoch != 1 {
					t.Fatal("lost completion", d.State(), proof.Stage)
				}
			} else if d.State() != store.TypedIndexInterrupted || proof.Reason != typedindex.WallLimit {
				t.Fatal("lost failure", d.State(), proof.Reason)
			}
			if _, err = f.c.Execute(ctx, f.chunk, f.source, f.raw); err == nil || *begins != 1 {
				t.Fatal("replayed execution", err)
			}
			if err = f.c.AfterSettlement(ctx, out.AttemptDigest); err == nil {
				t.Fatal("released running lease")
			}
			if tc.fail == "" {
				check(db.CompleteGenerationChunk(ctx, f.chunk))
			} else {
				check(db.FailGenerationChunk(ctx, f.chunk, "fixture"))
			}
			check(f.c.AfterSettlement(ctx, out.AttemptDigest))
			if _, err = db.GetTypedIndexGrowth(ctx); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("growth still held", err)
			}
			check(f.c.Startup(ctx))
			if tc.fail != "" {
				return
			}
			for _, purpose := range []typedindex.Purpose{typedindex.Canary, typedindex.DryRun} {
				f.chunk = claimChecked(t, db, f.chunk.Repository, w.profile, purpose)
				installNeutralNative(t, f, w, "")
				checked, err := f.c.Execute(ctx, f.chunk, f.source, f.raw)
				check(err)
				status, err := db.GetTypedIndexStatus(ctx, f.chunk.Repository)
				check(err)
				if checked.Check == nil || checked.Check.Purpose != purpose || status.Check == nil || *status.Check != *checked.Check || status.Current == nil || *status.Current != out.Pointer {
					t.Fatal("nonpublishing check changed selection", purpose)
				}
				check(db.CompleteGenerationChunk(ctx, f.chunk))
				check(f.c.AfterSettlement(ctx, checked.AttemptDigest))
				check(f.c.Startup(ctx))
			}
			t.Log("canary and dry run retained the published index")
		})
	}
}

func TestPostgresRetentionWorkspace(t *testing.T) {
	port, err := strconv.ParseUint(os.Getenv("PHEBS_TEST_PORT"), 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Storage{Backend: "postgresql", Postgres: &config.Postgres{Host: os.Getenv("PHEBS_TEST_SOCKET"), Port: uint16(port), Database: "phebs_ret_workspace", MaxConns: 4}}
	if err := postgres.Migrate(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	db, err := postgres.Open(t.Context(), cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	f, w := executionWithStore(t, db)
	checkLifecycleDrainRestartAndPins(t, f, w, db)
}
