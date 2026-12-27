package p6a

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type processConfig struct {
	Worker               rpcCredentials
	Root, Binary, Listen string
	Origins              map[string]string
}

// TestP6AWorkerProcess is the child entry point. Only the test executable
// runs this mode. Loopback inherits a listener. Remote workers bind only the
// configured private interface. Both receive
// the worker's private configuration down stdin, never in argv or a log.
func TestP6AWorkerProcess(t *testing.T) {
	if os.Getenv("PHEBS_P6A_TEST_WORKER") != "1" {
		t.Skip("parent starts an isolated worker")
	}
	var cfg processConfig
	if err := json.NewDecoder(os.Stdin).Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	var l net.Listener
	var err error
	if cfg.Listen == "" {
		fd := os.NewFile(3, "listener")
		l, err = net.FileListener(fd)
		_ = fd.Close()
	} else {
		host, port, parseErr := net.SplitHostPort(cfg.Listen)
		if parseErr != nil || port != "0" || !net.ParseIP(host).IsPrivate() {
			t.Fatal("expected a private worker IP and dynamic port")
		}
		l, err = net.Listen("tcp4", cfg.Listen)
	}
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWorker(cfg.Worker.ID, cfg.Root, cfg.Binary, cfg.Origins)
	if err != nil {
		t.Fatal(err)
	}
	w.profile = logWholeBuild
	s := cfg.Worker.server(t, holdStreamPeer{w})
	if cfg.Listen != "" {
		must(t, json.NewEncoder(os.Stdout).Encode(map[string]string{"addr": l.Addr().String(), "service": rpcService}))
	}
	go func() {
		// If the parent disappears, do not leave a listening process behind.
		_, _ = io.Copy(io.Discard, os.Stdin)
		s.Stop()
	}()
	if err := s.Serve(l); err != nil {
		t.Fatal(err)
	}
}

type processPeer struct {
	*RPCClient
	stop   func()
	usage  *os.ProcessState
	wire   atomic.Uint64
	root   string
	remote *remoteControl
}

func (p *processPeer) Stop() { p.stop() }

// Usage after Stop reports wait4 CPU and peak RSS in bytes. On Linux the
// CPU time includes children the worker reaped (Git, indexer). The high
// water mark is the largest individual peak, not concurrent tree RSS.
func (p *processPeer) Usage() (cpu time.Duration, peakRSS int64) {
	if p.remote != nil {
		return time.Duration(p.remote.stats.CPU), p.remote.stats.RSS
	}
	state := p.usage
	if state == nil {
		return 0, 0
	}
	rss := int64(state.SysUsage().(*syscall.Rusage).Maxrss)
	if runtime.GOOS == "linux" {
		rss *= 1024
	}
	return state.UserTime() + state.SystemTime(), rss
}

func startProcess(t testing.TB, id, root, binary string, origins map[string]string) *processPeer {
	t.Helper()
	if path := os.Getenv("PHEBS_P6_HOSTS"); path != "" {
		return startRemote(t, path, id, root, binary, origins)
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	fd, err := l.File()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fd.Close() }()
	coordinator, worker := newRPCCredentials(t, id)
	cmd := exec.Command(exe, "-test.run=^TestP6AWorkerProcess$", "-test.timeout=5m")
	cmd.ExtraFiles = []*os.File{fd}
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	// In particular, do not pass through the coordinator's database
	// environment, home directory or Git credentials.
	cmd.Env = []string{"PHEBS_P6A_TEST_WORKER=1", "PATH=" + os.Getenv("PATH"), "HOME=" + root,
		"TMPDIR=" + root, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GORACE=halt_on_error=1", "GOMAXPROCS=4", "GOMEMLIMIT=1GiB"}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &processPeer{root: root}
	p.stop = sync.OnceFunc(func() {
		// Include any active Git or index subprocess in the ungraceful loss.
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			t.Errorf("worker group kill: %v", err)
			_ = cmd.Process.Kill()
		}
		err := cmd.Wait()
		p.usage = cmd.ProcessState
		if p.usage == nil || p.usage.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Errorf("worker exited unexpectedly: %v", err)
		}
	})
	t.Cleanup(p.Stop)
	if err := json.NewEncoder(stdin).Encode(processConfig{Worker: worker, Root: root, Binary: binary, Origins: origins}); err != nil {
		t.Fatal(err)
	}
	p.connect(t, coordinator, l.Addr().String())
	if err := p.Ping(t.Context()); err != nil {
		t.Fatalf("start worker %s: %v", id, err)
	}
	return p
}

func TestWorkerProcessLifetime(t *testing.T) {
	p := startProcess(t, "alpha", t.TempDir(), "/unused", nil)
	p.Stop()
	p.Stop()
	if err := p.Ping(t.Context()); err == nil {
		t.Fatal("stopped worker replied")
	}
	if cpu, rss := p.Usage(); cpu <= 0 || rss <= 0 {
		t.Fatalf("missing usage: %s CPU, %d bytes RSS", cpu, rss)
	}
}
