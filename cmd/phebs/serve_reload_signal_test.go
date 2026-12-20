package main

import (
	"bytes"
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
)

type reloadSignalLog struct{ ready bool }

func (l *reloadSignalLog) Write(b []byte) (int, error) {
	_, _ = os.Stderr.Write(b)
	if bytes.Contains(b, []byte("listening on")) {
		if l.ready {
			_ = syscall.Kill(os.Getpid(), syscall.SIGHUP)
		} else {
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		}
	}
	return len(b), nil
}

func TestReloadSignalLifetime(t *testing.T) {
	const modeKey = "PHEBS_TEST_RELOAD_SIGNAL_MODE"
	const pathKey = "PHEBS_TEST_RELOAD_CONFIG"
	if mode := os.Getenv(modeKey); mode != "" {
		runtime.GOMAXPROCS(1)
		ctx, cancel, stop := commandSignalContext(context.Background())
		defer stop()
		defer cancel()
		d := &serveDeps{ctx: ctx, cancel: cancel, flags: &serveFlags{configPath: os.Getenv(pathKey)}, exact: &serveExact{}, st: &reloadStore{}}
		var err error
		d.cfg, d.rawConfig, err = newServeConfigSource(d.flags).load()
		if err != nil {
			t.Fatal(err)
		}
		d.snapshots = config.NewSnapshots(d.cfg)
		d.deferFunc(func(_ *error) {
			if mode == "draining" {
				log.Print("inside deferred cleanup")
				if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
					t.Fatal(err)
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
		defer d.runDeferred(&err)
		newServeBackground(d)
		log.SetOutput(&reloadSignalLog{ready: mode == "ready"})
		time.AfterFunc(500*time.Millisecond, cancel)
		startServeReload(d)
		if err := runServeListener(d, nil); err != nil {
			t.Fatal(err)
		}
		if mode == "ready" && d.snapshots.Current().Generation != 2 {
			t.Fatal("ready HUP was lost")
		}
		return
	}
	for _, mode := range []string{"ready", "draining"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			path := filepath.Join(t.TempDir(), "phebs.yaml")
			if err := os.WriteFile(path, []byte("server: {addr: '127.0.0.1:0'}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReloadSignalLifetime$")
			cmd.Env = append(os.Environ(), modeKey+"="+mode, pathKey+"="+path)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("HUP interrupted %s: %v\n%s", mode, err, out)
			}
		})
	}
}
