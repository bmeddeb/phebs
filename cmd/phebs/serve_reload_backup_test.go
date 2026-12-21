package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/store"
	phebssync "github.com/bmeddeb/phebs/internal/sync"
)

// Neither an overlapping backup nor one started after a descriptor-write
// failure may bind a new connection's sync job to the previous configuration.
func TestReloadAndWaitingBackup(t *testing.T) {
	if _, err := exec.LookPath("surreal"); err != nil {
		t.Skip("surreal binary not installed")
	}
	for _, tc := range []struct {
		name      string
		failStage bool
	}{
		{"waiting_backup", false},
		{"descriptor_staging_failure", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.failStage && os.Geteuid() == 0 {
				t.Skip("directory permissions do not bind root")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			dataDir := t.TempDir()
			configA := fmt.Sprintf("server:\n  data_dir: %s\n", dataDir)
			const target = "new-after-reload"
			configB := configA + strings.Replace(reloadOrgConnection, "name: org", "name: "+target, 1)
			d, path := newReloadDeps(t, configA)
			digestA := recovery.ConfigDigest([]byte(configA))
			st, err := store.OpenLocalWithConfig(ctx, dataDir, digestA)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close(context.Background()) }()
			d.st = st
			parent := t.TempDir()
			output := filepath.Join(parent, "backup")
			type result struct {
				m   recovery.Manifest
				err error
			}
			done := make(chan result, 1)
			backup := func() {
				m, err := recovery.Create(ctx, recovery.BackupOptions{
					Options: recovery.Options{DataDir: dataDir, Config: []byte(configA), PhebsVersion: "test"},
					Output:  output,
				})
				done <- result{m, err}
			}
			var release func()
			if tc.failStage {
				if err := os.Chmod(dataDir, 0o500); err != nil {
					t.Fatal(err)
				}
			} else {
				// Admit ongoing publication and queue a backup. Staging
				// begins after its initial check of the descriptor for A.
				release, err = focusedindex.AcquireMutationLock(ctx, filepath.Join(dataDir, "index"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if release != nil {
						cancel()
						release()
						<-done
					}
				}()
				go backup()
				for {
					matches, err := filepath.Glob(filepath.Join(parent, ".phebs-backup-*"))
					if err != nil {
						t.Fatal(err)
					}
					if len(matches) > 0 {
						break
					}
					select {
					case r := <-done:
						release()
						release = nil
						t.Fatalf("backup did not block: %v", r.err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
			rewriteReloadConfig(t, path, configB)
			r, err := reloadServeConfig(ctx, d)
			if tc.failStage {
				if e := os.Chmod(dataDir, 0o700); e != nil {
					t.Fatal(e)
				}
				// Rejecting an unpublishable candidate while retaining A is safe.
				if err == nil || d.snapshots.Current().Generation != 1 {
					t.Fatal("staging failure activated candidate")
				}
				current, readErr := store.ReadLocalRuntime(dataDir)
				if readErr != nil || current.ConfigSHA256 != digestA {
					t.Fatalf("rejected reload lost the previous descriptor: %v", readErr)
				}
				return
			}
			if err != nil || r.Generation != 2 || r.DigestErr != nil {
				t.Fatalf("reload result %+v: %v", r, err)
			}
			waitForActivatedSync(t, ctx, d, st, target)
			release()
			release = nil
			rr := <-done
			if rr.err != nil {
				if !strings.Contains(rr.err.Error(), "config digest differs") && !strings.Contains(rr.err.Error(), "discover live phebs store") {
					t.Fatalf("unexpected backup failure: %v", rr.err)
				}
				if _, err := os.Stat(output); !os.IsNotExist(err) {
					t.Fatalf("failed backup left output: %v", err)
				}
				return
			}
			dump, err := os.ReadFile(filepath.Join(output, recovery.DatabaseName))
			if err != nil {
				t.Fatal(err)
			}
			if rr.m.ConfigSHA256 == digestA && bytes.Contains(dump, []byte(target)) {
				t.Fatal("backup manifest binds A, but database.surql contains a sync job from B")
			}
			t.Fatal("backup with stale config should have been refused")
		})
	}
}

// Run just the producer, with no worker and no network discovery.
func waitForActivatedSync(t *testing.T, ctx context.Context, d *serveDeps, st interface {
	ListJobs(context.Context, store.JobKind, store.JobStatus) ([]store.Job, error)
}, target string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		phebssync.Resync(ctx, d.st, d.snapshots, 20*time.Millisecond)
	}()
	defer func() { cancel(); <-done }()
	for {
		jobs, err := st.ListJobs(ctx, store.JobSync, store.StatusPending)
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range jobs {
			if j.Target == target {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("did not observe pending sync job for %q", target)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// A backup that already holds the exclusive lock owns the old snapshot.
// Timing out while waiting to activate must leave the edit retryable.
func TestReloadWaitsForActiveBackup(t *testing.T) {
	d, path := newReloadDeps(t, reloadOrgConnection)
	old := d.snapshots.Current()
	raw := rewriteReloadConfig(t, path, "connections: []\n")
	release, err := focusedindex.AcquireBackupLock(t.Context(), filepath.Join(old.Config.Server.DataDir, "index"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = reloadServeConfig(ctx, d)
	release()
	if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) || d.snapshots.Current() != old || len(reloadStoreOf(d).published()) != 0 {
		t.Fatalf("reload crossed active backup: %v", err)
	}
	result, err := reloadServeConfig(t.Context(), d)
	digests := reloadStoreOf(d).published()
	if err != nil || result.Generation != 2 || len(digests) != 1 || digests[0] != recovery.ConfigDigest(raw) {
		t.Fatalf("retry after backup: %+v, %v", result, err)
	}
}
