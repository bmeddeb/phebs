package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/store"
)

// reloadStore records digest publications, queue submissions and the
// repository rows a reload can reach; embedding a nil serveStore makes any
// other store call fail the test.
type reloadStore struct {
	serveStore
	mu        sync.Mutex
	digests   []string
	syncs     []string
	indexes   []string
	fetches   []string
	removals  []string
	claims    map[string][]string // repository -> claiming connection names
	deleting  bool
	repoErr   error
	removeErr error
	submit    func(context.Context, string) error
	err       error
}

func (*reloadStore) Probe(context.Context) error { return nil }

// GetRepo reports ErrNotFound for an unknown name, which is what discovery
// leaves behind before it creates the row.
func (s *reloadStore) GetRepo(_ context.Context, name string) (*store.Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.repoErr != nil {
		return nil, s.repoErr
	}
	if _, known := s.claims[name]; !known {
		return nil, store.ErrNotFound
	}
	// Match the plain local paths and HTTPS clone URLs in the fixtures.
	cloneURL := "https://" + name
	if strings.HasPrefix(name, "local/") {
		cloneURL = strings.TrimPrefix(name, "local")
	}
	return &store.Repo{Name: name, CloneURL: cloneURL, Deleting: s.deleting}, nil
}

func (s *reloadStore) GetRepoConnections(_ context.Context, repo string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.repoErr != nil {
		return nil, s.repoErr
	}
	return append([]string(nil), s.claims[repo]...), nil
}

func (s *reloadStore) EnqueuePending(ctx context.Context, kind store.JobKind, target string, force bool) (*store.Job, error) {
	if force {
		panic("expected a freshness event")
	}
	s.mu.Lock()
	switch kind {
	case store.JobSync:
		s.syncs = append(s.syncs, target)
	case store.JobIndex:
		s.indexes = append(s.indexes, target)
	case store.JobFetch:
		s.fetches = append(s.fetches, target)
	default:
		s.mu.Unlock()
		panic("unexpected job kind " + string(kind))
	}
	s.mu.Unlock()
	if s.submit != nil {
		return nil, s.submit(ctx, target)
	}
	return &store.Job{Kind: kind, Target: target}, nil
}

func (s *reloadStore) CancelPendingJobs(_ context.Context, kind store.JobKind, target string) (int, error) {
	if kind != store.JobSync {
		panic("expected connection sync cancellation")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removals = append(s.removals, target)
	return 0, s.removeErr
}

func (s *reloadStore) UpdateLocalConfigDigest(configSHA256 string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil || errors.Is(s.err, store.ErrRuntimeDurability) {
		s.digests = append(s.digests, configSHA256)
	}
	return s.err
}

func (s *reloadStore) published() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.digests...)
}

const reloadOrgConnection = `
connections:
  - name: org
    type: github
    token: ghp_example
    orgs: [acme, beta]
`

// newReloadDeps serves contents from a private file and returns the deps a
// running instance would hold after loading it, plus the file path.
func newReloadDeps(t *testing.T, contents string) (*serveDeps, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "phebs.yaml")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	st := &reloadStore{}
	d := &serveDeps{ctx: context.Background(), flags: &serveFlags{configPath: path}, st: st}
	cfg, raw, err := newServeConfigSource(d.flags).load()
	if err != nil {
		t.Fatal(err)
	}
	d.cfg, d.rawConfig = cfg, raw
	d.snapshots = config.NewSnapshots(cfg)
	return d, path
}

func rewriteReloadConfig(t *testing.T, path, contents string) []byte {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return []byte(contents)
}

func reloadStoreOf(d *serveDeps) *reloadStore { return d.st.(*reloadStore) }

// lockedBuffer is a log sink the reload loop writes from its own goroutine.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Len()
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestReloadServeConfigIgnoresNonFileBackedInstances(t *testing.T) {
	d, path := newReloadDeps(t, "{}\n")
	d.flags.configPath = ""
	if _, err := reloadServeConfig(context.Background(), d); !errors.Is(err, errServeConfigNotFileBacked) {
		t.Fatalf("without -config error = %v, want errServeConfigNotFileBacked", err)
	}
	d.flags.configPath = path
	d.semanticLaunch = &t422SemanticLaunch{}
	if _, err := reloadServeConfig(context.Background(), d); !errors.Is(err, errServeConfigNotFileBacked) {
		t.Fatalf("exact-mode semantic launch error = %v, want errServeConfigNotFileBacked", err)
	}
	if got := d.snapshots.Current().Generation; got != 1 {
		t.Fatalf("generation = %d, want 1", got)
	}
	if n := len(reloadStoreOf(d).published()); n != 0 {
		t.Fatalf("digest publications = %d, want none", n)
	}
}

func TestReloadServeConfigRequiresDescriptor(t *testing.T) {
	d, path := newReloadDeps(t, reloadOrgConnection)
	d.st = &struct{ serveStore }{}
	before := d.snapshots.Current()
	rewriteReloadConfig(t, path, "connections: []\n")
	if _, err := reloadServeConfig(t.Context(), d); err == nil || d.snapshots.Current() != before {
		t.Fatal("reload without a descriptor must require restart")
	}
}

func TestReloadServeConfigCompleteDocument(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"null", "null\n"},
		{"empty_document", "---\n"},
		{"truncated_list", "connections:\n"},
		{"null_list", "connections: null\n"},
		{"missing_list", "{}\n"},
		{"extra_restart_section", "connections: []\n---\nauth: {api_key: fake}\n"},
		{"malformed_second_doc", "connections: []\n---\n[\n"},
		{"empty_second_doc", "connections: []\n---\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, path := newReloadDeps(t, reloadOrgConnection)
			before := d.snapshots.Current()
			rewriteReloadConfig(t, path, tc.raw)
			_, err := reloadServeConfig(t.Context(), d)
			if err == nil || d.snapshots.Current() != before || len(reloadStoreOf(d).published()) != 0 {
				t.Fatal("incomplete edit must preserve the active snapshot and backup digest")
			}
		})
	}
	d, path := newReloadDeps(t, reloadOrgConnection)
	raw := rewriteReloadConfig(t, path, "---\nconnections: []\n...\n# cleared\n")
	result, err := reloadServeConfig(t.Context(), d)
	digests := reloadStoreOf(d).published()
	if err != nil || result.Generation != 2 || len(d.snapshots.Current().Config.Connections) != 0 || len(digests) != 1 || digests[0] != recovery.ConfigDigest(raw) {
		t.Fatalf("explicit clear failed: generation %d, error %v", result.Generation, err)
	}
	rewriteReloadConfig(t, path, "{}\n")
	if _, err := reloadServeConfig(t.Context(), d); err != nil {
		t.Fatalf("already empty list may be omitted: %v", err)
	}
}

func TestReloadServeConfigDoesNotEchoDecoderDetails(t *testing.T) {
	d, path := newReloadDeps(t, reloadOrgConnection)
	rewriteReloadConfig(t, path, "connections: private-example-value\n")
	_, err := reloadServeConfig(t.Context(), d)
	if err == nil || err.Error() != "load: could not read or validate configuration" {
		t.Fatal("loader errors must have a fixed public message")
	}
}

func TestReloadServeConfigRejectsUnloadableCandidates(t *testing.T) {
	cases := []struct {
		name  string
		write func(t *testing.T, path string)
		want  string
	}{
		{"deleted file", func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, "load:"},
		{"invalid yaml", func(t *testing.T, path string) {
			rewriteReloadConfig(t, path, "connections: [\n")
		}, "load:"},
		{"truncated file", func(t *testing.T, path string) {
			rewriteReloadConfig(t, path, reloadOrgConnection[:len(reloadOrgConnection)/2])
		}, "load:"},
		{"permissions loosened", func(t *testing.T, path string) {
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "load:"},
		{"unknown section", func(t *testing.T, path string) {
			rewriteReloadConfig(t, path, "connections: []\nbogus_section: true\n")
		}, "load:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, path := newReloadDeps(t, reloadOrgConnection)
			tc.write(t, path)
			_, err := reloadServeConfig(context.Background(), d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
			if got := d.snapshots.Current().Generation; got != 1 {
				t.Fatalf("generation = %d, want the rejected candidate to leave 1", got)
			}
			if n := len(reloadStoreOf(d).published()); n != 0 {
				t.Fatalf("digest publications = %d, want none for a rejected candidate", n)
			}
			if names := d.snapshots.Current().Config.Connections[0].Name; names != "org" {
				t.Fatalf("running configuration changed to %q", names)
			}
		})
	}
}

func TestReloadServeConfigRejectsRestartBoundSections(t *testing.T) {
	cases := []struct {
		name, edit, section string
	}{
		{"sync interval", "sync:\n  poll_interval: 2m\n", "sync"},
		{"listen address", "server:\n  addr: 127.0.0.1:9999\n", "server"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, path := newReloadDeps(t, reloadOrgConnection)
			rewriteReloadConfig(t, path, reloadOrgConnection+tc.edit)
			_, err := reloadServeConfig(context.Background(), d)
			if err == nil || !strings.Contains(err.Error(), "restart-bound sections changed: "+tc.section) {
				t.Fatalf("error = %v, want the %q section named", err, tc.section)
			}
			if got := d.snapshots.Current().Generation; got != 1 {
				t.Fatalf("generation = %d, want 1", got)
			}
			if n := len(reloadStoreOf(d).published()); n != 0 {
				t.Fatalf("digest publications = %d, want none", n)
			}
		})
	}
}

func TestReloadServeConfigAcceptsCommentOnlyEditAndRepublishesDigest(t *testing.T) {
	d, path := newReloadDeps(t, reloadOrgConnection)
	raw := rewriteReloadConfig(t, path, "# the connection list is rotated quarterly\n"+reloadOrgConnection+"\n")
	startup := recovery.ConfigDigest(d.rawConfig)
	if recovery.ConfigDigest(raw) == startup {
		t.Fatal("the edited file must have a different digest")
	}
	result, err := reloadServeConfig(context.Background(), d)
	if err != nil {
		t.Fatalf("reloadServeConfig() error = %v", err)
	}
	if result.Generation != 2 || result.Drain != "complete" || result.Changes.String() != "no changes" {
		t.Fatalf("result = gen %d drain %q changes %q", result.Generation, result.Drain, result.Changes)
	}
	if result.DigestErr != nil {
		t.Fatalf("DigestErr = %v", result.DigestErr)
	}
	if digests := reloadStoreOf(d).published(); len(digests) != 1 || digests[0] != recovery.ConfigDigest(raw) {
		t.Fatalf("digest publications = %v, want exactly the edited file's digest", digests)
	}
}

func TestReloadServeConfigByteIdenticalCandidateKeepsTheDigest(t *testing.T) {
	d, _ := newReloadDeps(t, reloadOrgConnection)
	startup := recovery.ConfigDigest(d.rawConfig)
	if _, err := reloadServeConfig(context.Background(), d); err != nil {
		t.Fatalf("reloadServeConfig() error = %v", err)
	}
	if digests := reloadStoreOf(d).published(); len(digests) != 1 || digests[0] != startup {
		t.Fatalf("digest publications = %v, want the unchanged startup digest", digests)
	}
	if got := d.snapshots.Current().Generation; got != 2 {
		t.Fatalf("generation = %d, want 2", got)
	}
}

func TestReloadServeConfigAcceptsReloadableChanges(t *testing.T) {
	cases := []struct {
		name, edit, want string
	}{
		{"connection added", "  - name: infra\n    type: git\n    url: /srv/git/infra.git\n    watch: true\n", "connections: added infra"},
		{"revisions added", "revisions:\n  git.example.com/team/api:\n    release-1: refs/heads/release/1\n", "revisions: added git.example.com/team/api"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, path := newReloadDeps(t, reloadOrgConnection)
			rewriteReloadConfig(t, path, reloadOrgConnection+tc.edit)
			result, err := reloadServeConfig(context.Background(), d)
			if err != nil {
				t.Fatalf("reloadServeConfig() error = %v", err)
			}
			if result.Generation != 2 || !strings.Contains(result.Changes.String(), tc.want) {
				t.Fatalf("result = gen %d changes %q, want %q", result.Generation, result.Changes, tc.want)
			}
			current := d.snapshots.Current().Config
			if len(current.Connections) < 1 || current.Connections[0].Name != "org" {
				t.Fatalf("running connections = %+v", current.Connections)
			}
			if tc.name == "connection added" && (len(current.Connections) != 2 || current.Connections[1].Name != "infra") {
				t.Fatalf("running connections = %+v, want infra added", current.Connections)
			}
			if tc.name == "revisions added" && len(current.Revisions) != 1 {
				t.Fatalf("running revisions = %+v, want one mapping", current.Revisions)
			}
		})
	}
}

// TestReloadServeConfigHoldsTheReloadLockThroughTheBoundedWait pins the
// bounded-wait contract: the descriptor and generation go live
// together, a second reload cannot overtake the wait, a timeout is reported rather
// than undone, and End releases the lock so the next reload proceeds while
// the old reader is still running on its own snapshot.
func TestReloadServeConfigHoldsTheReloadLockThroughTheBoundedWait(t *testing.T) {
	restore := serveReloadDrainTimeout
	serveReloadDrainTimeout = 150 * time.Millisecond
	t.Cleanup(func() { serveReloadDrainTimeout = restore })
	d, path := newReloadDeps(t, reloadOrgConnection)
	old, release := d.snapshots.Acquire()
	defer release()
	rewriteReloadConfig(t, path, reloadOrgConnection+"revisions:\n  git.example.com/team/api:\n    release-1: refs/heads/release/1\n")

	type outcome struct {
		result reloadResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := reloadServeConfig(context.Background(), d)
		done <- outcome{result, err}
	}()

	// The digest is republished before the wait starts.
	deadline := time.Now().Add(5 * time.Second)
	for len(reloadStoreOf(d).published()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(reloadStoreOf(d).published()) != 1 {
		t.Fatal("the digest was not republished before the wait")
	}
	if got := d.snapshots.Current().Generation; got != 2 {
		t.Fatalf("generation during the wait = %d, want the new one live", got)
	}
	if d.snapshots.IsCurrent(old) {
		t.Fatal("the old reader's snapshot still reports current")
	}
	overtaken := make(chan *config.Reload, 1)
	go func() { overtaken <- d.snapshots.BeginReload() }()
	select {
	case r := <-overtaken:
		r.End()
		t.Fatal("a second reload began while the first was still waiting")
	case <-time.After(100 * time.Millisecond):
	}

	got := <-done
	if got.err != nil {
		t.Fatalf("reloadServeConfig() error = %v, want a timeout to be reported, not returned", got.err)
	}
	// The probe reload acquires the lock the moment End releases it; hand
	// the lock back before the next reload below.
	select {
	case probe := <-overtaken:
		probe.End()
	case <-time.After(5 * time.Second):
		t.Fatal("the probe reload never acquired the lock after End")
	}
	if got.result.Generation != 2 || got.result.Drain != "incomplete" || got.result.Wait < 150*time.Millisecond {
		t.Fatalf("result = gen %d drain %q wait %s", got.result.Generation, got.result.Drain, got.result.Wait)
	}
	// End released the lock: the next reload proceeds while the old reader
	// is still registered.
	rewriteReloadConfig(t, path, reloadOrgConnection)
	result, err := reloadServeConfig(context.Background(), d)
	if err != nil {
		t.Fatalf("second reload error = %v", err)
	}
	if result.Generation != 3 || result.Drain != "incomplete" {
		t.Fatalf("second result = gen %d drain %q", result.Generation, result.Drain)
	}
	release()
	if err := d.snapshots.WaitIdle(context.Background(), 3); err != nil {
		t.Fatalf("WaitIdle after release error = %v", err)
	}
}

// TestReloadServeConfigShutdownInterruptsTheWaitWithoutUndoingTheReload
// covers a SIGHUP racing graceful shutdown.
func TestReloadServeConfigShutdownInterruptsTheWaitWithoutUndoingTheReload(t *testing.T) {
	restore := serveReloadDrainTimeout
	serveReloadDrainTimeout = 10 * time.Second
	t.Cleanup(func() { serveReloadDrainTimeout = restore })
	d, path := newReloadDeps(t, reloadOrgConnection)
	_, release := d.snapshots.Acquire()
	defer release()
	rewriteReloadConfig(t, path, reloadOrgConnection+"revisions:\n  git.example.com/team/api:\n    release-1: refs/heads/release/1\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan reloadResult, 1)
	errs := make(chan error, 1)
	go func() {
		result, err := reloadServeConfig(ctx, d)
		done <- result
		errs <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(reloadStoreOf(d).published()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case result := <-done:
		if err := <-errs; err != nil {
			t.Fatalf("interrupted reload error = %v, want none", err)
		}
		if result.Generation != 2 || result.Drain != "interrupted" {
			t.Fatalf("result = gen %d drain %q", result.Generation, result.Drain)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reload did not return after shutdown started")
	}
	next := d.snapshots.BeginReload()
	next.End()
	if got := d.snapshots.Current().Generation; got != 2 {
		t.Fatalf("generation = %d, want the published reload to survive shutdown", got)
	}
}

func TestReloadServeConfigDescriptorFailures(t *testing.T) {
	d, path := newReloadDeps(t, reloadOrgConnection)
	before := d.snapshots.Current()
	raw := rewriteReloadConfig(t, path, "connections: []\n")
	st := reloadStoreOf(d)
	st.err = errors.New("disk full")
	if _, err := reloadServeConfig(t.Context(), d); err == nil || d.snapshots.Current() != before || len(st.published()) != 0 {
		t.Fatal("pre-rename failure changed active state")
	}
	st.err = store.ErrRuntimeDurability
	result, err := reloadServeConfig(t.Context(), d)
	digests := st.published()
	if err != nil || result.Generation != 2 || !errors.Is(result.DigestErr, store.ErrRuntimeDurability) || len(digests) != 1 || digests[0] != recovery.ConfigDigest(raw) || len(d.snapshots.Current().Config.Connections) != 0 {
		t.Fatalf("post-rename failure split active state: %+v, %v", result, err)
	}
}

// TestReloadLoopCoalescesSignalsAndStopsWithTheProcess drives the loop with a
// blocking reload: three signals during one reload lead to exactly one
// follow-up, and cancelling the context ends the loop.
func TestReloadLoopCoalescesSignalsAndStopsWithTheProcess(t *testing.T) {
	signals := make(chan os.Signal, 1)
	d, _ := newReloadDeps(t, "{}\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	calls := 0
	loopy := func(context.Context, *serveDeps) (reloadResult, error) {
		calls++
		entered <- struct{}{}
		if calls == 1 {
			<-release
		}
		return reloadResult{Generation: uint64(calls + 1), Drain: "complete"}, nil
	}
	done := make(chan struct{})
	go func() { defer close(done); reloadLoop(ctx, d, signals, loopy) }()
	hup := func() {
		select {
		case signals <- syscall.SIGHUP:
		default:
		}
	}

	hup()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not react to SIGHUP")
	}
	if s := d.reloadStatusSnapshot(); !s.InProgress || s.LastAttempt != nil {
		close(release)
		t.Fatalf("blocked reload: %+v", s)
	}
	// The first reload is blocked inside the loop: the next signal fills the
	// channel's single slot and the one after it is dropped.
	hup()
	hup()
	close(release)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the pending signal did not lead to a follow-up reload")
	}
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not stop with the context")
	}
	if calls != 2 {
		t.Fatalf("reload calls = %d, want the first plus one coalesced follow-up", calls)
	}
}

func TestReloadLoopReportsOutcomes(t *testing.T) {
	cases := []struct {
		name   string
		result reloadResult
		err    error
		want   []string
		banned []string
	}{
		{"ignored", reloadResult{}, errServeConfigNotFileBacked, []string{"config reload ignored: configuration is not file-backed"}, []string{"rejected", "accepted"}},
		{"rejected", reloadResult{}, errors.New("load: boom"), []string{"config reload rejected: load: boom"}, []string{"accepted"}},
		{"accepted", reloadResult{Generation: 4, Changes: config.Changes{}, Drain: "complete", Wait: 2 * time.Millisecond}, nil, []string{"config reload accepted gen=4 no changes drain=complete wait=2ms"}, []string{"WARNING"}},
		{"digest failure", reloadResult{Generation: 5, Changes: config.Changes{}, Drain: "incomplete", DigestErr: errors.New("disk full")}, nil, []string{"accepted gen=5", "drain=incomplete", "WARNING: config reload gen=5 is live but backup descriptor durability is uncertain"}, []string{"disk full"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := &lockedBuffer{}
			previous := log.Writer()
			log.SetOutput(logs)
			defer log.SetOutput(previous)
			d, _ := newReloadDeps(t, "{}\n")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			loopy := func(context.Context, *serveDeps) (reloadResult, error) { return tc.result, tc.err }
			signals := make(chan os.Signal, 1)
			done := make(chan struct{})
			go func() { defer close(done); reloadLoop(ctx, d, signals, loopy) }()
			signals <- syscall.SIGHUP
			deadline := time.Now().Add(5 * time.Second)
			for logs.Len() == 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			cancel()
			<-done
			out := logs.String()
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Fatalf("log %q does not contain %q", out, want)
				}
			}
			for _, banned := range tc.banned {
				if strings.Contains(out, banned) {
					t.Fatalf("log %q must not contain %q", out, banned)
				}
			}
		})
	}
}
