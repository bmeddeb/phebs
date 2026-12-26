//go:build darwin || linux

package dispatchadmission

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func productionTestRecord() ProductionBootstrap {
	environment := []string{"HOME=/private/tmp", "TMPDIR=/private/tmp", "TMP=/private/tmp", "TEMP=/private/tmp", "PATH=/private/tmp", "LANG=C", "LC_ALL=C", "TZ=UTC"}
	gitEnvironment := append(slices.Clone(environment), "GIT_EXEC_PATH=/private/tmp", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_ALLOW_PROTOCOL=file", "GIT_TEMPLATE_DIR=/dev/null", "GIT_CONFIG_COUNT=3",
		"GIT_CONFIG_KEY_0=core.fsmonitor", "GIT_CONFIG_KEY_1=core.untrackedCache", "GIT_CONFIG_KEY_2=core.hooksPath", "GIT_CONFIG_VALUE_0=false", "GIT_CONFIG_VALUE_1=false", "GIT_CONFIG_VALUE_2=/dev/null")
	return ProductionBootstrap{
		Program:  ProgramPhebs,
		Producer: Producer{ID: 1, Binding: [32]byte{5}, Sites: ProductionSites()}, Phase: 1,
		Limits:  Limits{Producers: 1, Sites: 16, Roles: 4, Phases: 2, ActivePerProducer: 8, Attempts: 30, WireBytes: 64 << 10, AckTimeout: time.Second},
		Control: PhaseControlConfig{Phases: []uint32{1, 2}, InitialPhase: 1, MaximumPhases: 2, MaximumWireBytes: 64 << 10, Timeout: 2 * time.Second},
		// These deliberately are generic protocol fixtures, not admitted tools.
		Tools: []ProductionToolBinding{{Role: "git", Path: "/bin/sh", Environment: slices.Clone(gitEnvironment)},
			{Role: "surreal", Path: "/bin/sh", Environment: slices.Clone(environment)},
			{Role: "zoekt-git-index", Path: "/bin/sh", Environment: slices.Clone(gitEnvironment)}},
	}
}

func productionTestConfig(record ProductionBootstrap) Config {
	config := Config{Limits: record.Limits, Producers: []Producer{record.Producer}, Phases: []Phase{
		{ID: 1, Roles: []RoleBudget{{Role: RoleGit, Attempts: 10}, {Role: RoleSurreal, Attempts: 10}, {Role: RoleZoekt, Attempts: 10}, {Role: RoleCompatibility}}},
		{ID: 2, Roles: []RoleBudget{{Role: RoleGit, Attempts: 0}, {Role: RoleSurreal, Attempts: 0}, {Role: RoleZoekt, Attempts: 0}, {Role: RoleCompatibility}}},
	}}
	if record.Program == ProgramCorpusAuthor {
		config.Phases[0].Roles = config.Phases[0].Roles[:1]
		config.Phases[1].Roles = config.Phases[1].Roles[:1]
	}
	return config
}

func TestProductionBootstrapHelper(t *testing.T) {
	if os.Getenv("DISPATCH_PRODUCTION_TEST_HELPER") != "1" {
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	mode := os.Args[len(os.Args)-1]
	var lifetime *ProductionLifetime
	var err error
	if mode == "author" || mode == "terminal-author" {
		lifetime, err = BootstrapAuthor(ctx)
	} else {
		lifetime, err = BootstrapProduction(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	if lifetime == nil || ProcessContext() != lifetime.client.Context() || ProductionTool("unknown") != "" || ProductionTool("phebs-focused-index") != "" {
		t.Fatal("bootstrap did not bind the exact lifetime")
	}
	if mode == "semantic" {
		state, err := ProductionSemanticState()
		if err != nil || !ProductionSemanticSelected() || state.Mode != ProductionSemanticV3 ||
			state.InputSHA256 != ([32]byte{7}) || state.ProducerID != 1 || state.Phase != 1 || state.RequestSequence != 0 || state.OrdinaryOwnersDrained {
			t.Fatal("semantic input/phase did not bind inherited parent", err)
		}
		owners, err := NewProductionOwners(ctx, OwnerLimits{Owners: 1, Requests: 1})
		if err != nil || BindProductionOwners(owners) != nil {
			t.Fatal("semantic helper could not bind owned control")
		}
		productionHelperFinish(t, ctx, lifetime)
		if _, err := ProductionSemanticState(); err == nil || !ProductionSemanticSelected() {
			t.Fatal("closed semantic lifetime fell back or retained live state")
		}
		return
	}
	if mode == "author" || mode == "terminal-author" {
		if err := RequireAuthorBootstrap(); err != nil {
			t.Fatal(err)
		}
		if digest, err := AuthorInputSHA256(); err != nil || digest != ([32]byte{7}) {
			t.Fatal("author input digest was not bound")
		}
		handle, err := StartAuthor(ctx, exec.CommandContext(ctx, ProductionTool("git"), "-c", "exit 0"))
		if err != nil {
			t.Fatal(err)
		}
		if err := handle.Wait(); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
			t.Fatal(err)
		}
		if err := WaitAuthorCompletion(ctx); err != nil {
			t.Fatal(err)
		}
		if err := lifetime.Close(ctx); err != nil {
			t.Fatal(err)
		}
		if RequireAuthorBootstrap() == nil {
			t.Fatal("closed author lifetime retained construction permission")
		}
		return
	}
	if mode == "stdout" {
		for _, test := range []struct{ script, output string }{
			{`printf 'warning\n' >&2; printf 'native-version\n'`, "native-version\n"},
			{`i=0; while [ "$i" -lt 2048 ]; do printf x; printf y >&2; i=$((i+1)); done`, strings.Repeat("x", 2048)},
		} {
			command := exec.CommandContext(ctx, ProductionTool("surreal"), "-c", test.script)
			output, err := OutputProduction(ctx, SiteSurrealVersion, command)
			if err != nil || string(output) != test.output || command.ProcessState == nil {
				t.Fatalf("stdout not isolated/joined: %q, %v, %v", output, err, command.ProcessState)
			}
		}
		productionHelperFinish(t, ctx, lifetime)
		return
	}
	if mode == "output-overflow" || mode == "stdout-overflow" || mode == "stderr-overflow" {
		script := `i=0; while [ "$i" -lt 4097 ]; do printf x; i=$((i+1)); done; while :; do :; done`
		switch mode {
		case "stdout-overflow":
			script = `i=0; while [ "$i" -lt 2048 ]; do printf x; printf y >&2; i=$((i+1)); done; printf z >&2; while :; do :; done`
		case "stderr-overflow":
			script = `i=0; while [ "$i" -lt 4097 ]; do printf x >&2; i=$((i+1)); done; while :; do :; done`
		}
		command := exec.CommandContext(ctx, ProductionTool("surreal"), "-c", script)
		var output []byte
		if mode == "output-overflow" {
			output, err = CombinedOutputProduction(ctx, SiteSurrealVersion, command)
		} else {
			output, err = OutputProduction(ctx, SiteSurrealVersion, command)
		}
		if err == nil || !errors.Is(err, ErrLimit) || len(output) > 4096 || command.ProcessState == nil ||
			mode == "output-overflow" && len(output) != 4096 || mode == "stderr-overflow" && len(output) != 0 {
			t.Fatalf("overflow not refused/joined: bytes=%d, err=%v, state=%v", len(output), err, command.ProcessState)
		}
		if lifetime.Close(ctx) == nil {
			t.Fatal("overflow closed successfully")
		}
		return
	}
	command := exec.CommandContext(ctx, ProductionTool("git"), "-c", "exit 0")
	site := SiteGitOutput
	switch mode {
	case "wrong-path":
		command = exec.CommandContext(ctx, "/usr/bin/true")
	case "wrong-argv0":
		command.Args[0] = "git"
	case "extra-files":
		command.ExtraFiles = []*os.File{os.Stdin}
	case "unknown-site":
		site = 999
	case "compatibility":
		site = SiteCompatibilitySandbox
	case "surreal-no-credential":
		command = exec.CommandContext(ctx, ProductionTool("surreal"), "-c", "exit 47")
		site = SiteSurrealEngine
		if owner, err := ProcessStoreOwner(); err != nil || owner != nil {
			t.Fatal("fixture must have an installed runtime without an SDK owner")
		}
	case "healthy", "check-refused", "zero-budget":
	default:
		t.Fatal("unknown helper mode")
	}
	if mode != "healthy" {
		var err error
		if mode == "surreal-no-credential" {
			_, err = StartProductionWithEnv(ctx, site, command, nil)
		} else {
			_, err = StartProduction(ctx, site, command)
		}
		if err == nil {
			t.Fatal("invalid command started")
		}
		if mode == "surreal-no-credential" && command.Process != nil {
			t.Fatal("credential-free engine launched in an admitted lifetime")
		}
		if err := lifetime.Close(ctx); err == nil {
			t.Fatal("failed producer closed successfully")
		}
		return
	}
	var descriptor uintptr
	raw, err := lifetime.client.conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Control(func(fd uintptr) { descriptor = fd }); err != nil {
		t.Fatal(err)
	}
	// Check all socket descriptors currently owned by this process, including
	// the separately adopted phase endpoint; a native exec must inherit none.
	directory, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	entries, readErr := directory.Readdirnames(-1)
	closeErr := directory.Close()
	if readErr != nil || closeErr != nil {
		t.Fatal(errors.Join(readErr, closeErr))
	}
	var descriptors []string
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry)
		if err != nil || fd < 3 {
			continue
		}
		info, err := os.Stat("/dev/fd/" + entry)
		if err == nil && info.Mode()&os.ModeSocket != 0 {
			descriptors = append(descriptors, entry)
		}
	}
	if len(descriptors) != 2 || !slices.Contains(descriptors, strconv.FormatUint(uint64(descriptor), 10)) {
		t.Fatalf("expected two owned socket descriptors: %v", descriptors)
	}
	script := `test -z "$PHEBS_T422_DISPATCH" && test -z "$DISPATCH_PRODUCTION_TEST_HELPER" && test -z "$DYLD_INSERT_LIBRARIES" || exit 41; for fd do test ! -e "/dev/fd/$fd" || exit 42; done`
	command = exec.CommandContext(ctx, ProductionTool("git"), append([]string{"-c", script, "fd-isolation"}, descriptors...)...)
	command.Env = []string{"DYLD_INSERT_LIBRARIES=untrusted", "PHEBS_T422_DISPATCH=untrusted"}
	if err := RunProduction(ctx, SiteSyncGit, command); err != nil {
		t.Fatal(err)
	}
	version := exec.CommandContext(ctx, ProductionTool("surreal"), "-c",
		`test "$SURREAL_ONLINE_VERSION_CHECK" = false && printf 'native-version\n'`)
	version.Env = []string{"SURREAL_ONLINE_VERSION_CHECK=true"}
	output, err := CombinedOutputProduction(ctx, SiteSurrealVersion, version)
	if err != nil || string(output) != "native-version\n" {
		t.Fatalf("combined output: %q, %v", output, err)
	}
	recovery := exec.CommandContext(ctx, ProductionTool("surreal"), "-c",
		`test -z "${SURREAL_ONLINE_VERSION_CHECK+x}" && test "$SURREAL_USER" = root && test "$SURREAL_PASS" = caller-supplied-test-pass`)
	if err := RunProductionWithEnv(ctx, SiteRecoverySurreal, recovery, []string{SurrealPassEnvKey + "=caller-supplied-test-pass"}); err != nil {
		t.Fatal(err)
	}
	productionHelperFinish(t, ctx, lifetime)
}

// TestAdmitSurrealPassEnv exercises the closed extra-environment channel for
// the SurrealDB child sites without poisoning a live production lifetime: no
// hardcoded credential may reach a child, and only the exact single
// "SURREAL_PASS=<value>" entry is admitted.
func TestAdmitSurrealPassEnv(t *testing.T) {
	t.Parallel()
	for _, site := range []uint32{SiteSurrealEngine, SiteRecoverySurreal} {
		entry, err := admitSurrealPassEnv(site, []string{SurrealPassEnvKey + "=caller-supplied-test-pass"})
		if err != nil || entry != SurrealPassEnvKey+"=caller-supplied-test-pass" {
			t.Fatalf("site %d admit valid entry: %q, %v", site, entry, err)
		}
		for name, extra := range map[string][]string{
			"missing":     nil,
			"empty":       {},
			"two entries": {SurrealPassEnvKey + "=a", SurrealPassEnvKey + "=b"},
			"wrong key":   {"SURREAL_USER=root"},
			"no value":    {SurrealPassEnvKey + "="},
			"no equals":   {SurrealPassEnvKey},
			"newline":     {SurrealPassEnvKey + "=a\nb"},
			"nul":         {SurrealPassEnvKey + "=a\x00b"},
		} {
			if admitted, err := admitSurrealPassEnv(site, extra); err == nil {
				t.Fatalf("site %d admitted %s entry: %q", site, name, admitted)
			}
		}
	}
	// Non-SurrealDB sites refuse any extra environment entry.
	if _, err := admitSurrealPassEnv(SiteSyncGit, []string{SurrealPassEnvKey + "=caller-supplied-test-pass"}); err == nil {
		t.Fatal("non-surreal site admitted SURREAL_PASS entry")
	}
	if admitted, err := admitSurrealPassEnv(SiteSyncGit, nil); err != nil || admitted != "" {
		t.Fatalf("non-surreal site empty entry: %q, %v", admitted, err)
	}
}

func productionHelperFinish(t *testing.T, ctx context.Context, lifetime *ProductionLifetime) {
	t.Helper()
	if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
		t.Fatal(err)
	}
	var signal [1]byte
	if _, err := io.ReadFull(os.Stdin, signal[:]); err != nil {
		t.Fatal(err)
	}
	if err := lifetime.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lifetime.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if ProcessContext().Err() == nil || ProductionTool("git") == "git" {
		t.Fatal("closed exact runtime fell back to ordinary execution")
	}
}

func TestProductionBootstrapInheritedBoundary(t *testing.T) {
	for _, mode := range []string{"healthy", "author", "semantic", "stdout", "wrong-path", "wrong-argv0", "extra-files", "unknown-site", "compatibility", "surreal-no-credential", "check-refused", "zero-budget", "output-overflow", "stdout-overflow", "stderr-overflow"} {
		t.Run(mode, func(t *testing.T) {
			successful := mode == "healthy" || mode == "author" || mode == "semantic" || mode == "stdout"
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			record := productionTestRecord()
			if mode == "author" {
				record.Program, record.Producer.Sites, record.Tools = ProgramCorpusAuthor, AuthorSites(), record.Tools[:1]
				record.InputSHA256 = [32]byte{7}
			}
			if mode == "semantic" {
				record.SemanticMode, record.InputSHA256, record.Control.OwnerControl = ProductionSemanticV3, [32]byte{7}, true
			}
			config := productionTestConfig(record)
			if mode == "zero-budget" {
				config.Phases[0].Roles[0].Attempts = 0
			}
			controller, err := New(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			parent, child, err := NewPipe()
			if err != nil {
				t.Fatal(err)
			}
			controlParent, controlChild, err := NewPipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = parent.Close(); _ = child.Close(); _ = controlParent.Close(); _ = controlChild.Close() })
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProductionBootstrapHelper$", "--", mode)
			command.Env = []string{"DISPATCH_PRODUCTION_TEST_HELPER=1", ProductionEnvironment + "=" + ProductionSelector, "GORACE=atexit_sleep_ms=0"}
			command.ExtraFiles = []*os.File{child, controlChild}
			command.WaitDelay = time.Second
			command.Stderr = os.Stderr
			input, err := command.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			output, err := command.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			_ = child.Close()
			_ = controlChild.Close()
			defer func() {
				_ = input.Close()
				if command.ProcessState == nil {
					_ = command.Process.Kill()
					_ = command.Wait()
				}
			}()
			if err := SendProductionBootstrap(ctx, parent, controlParent, record); err != nil {
				t.Fatal(err)
			}
			if _, err := parent.Stat(); err != nil {
				t.Fatal("bootstrap closed borrowed parent")
			}
			control, err := NewPhaseControl(ctx, controlParent, record.Producer.Binding, record.Control)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = control.Close() }()
			var checks atomic.Int32
			server := make(chan error, 1)
			go func() {
				server <- controller.ServeChecked(ctx, 1, command.Process.Pid, parent, func(ctx context.Context, site Site) error {
					// Snapshot acquires c.mu: this would deadlock if the resource
					// check were called under the controller's accounting lock.
					if _, err := controller.Snapshot(); err != nil || ctx.Err() != nil || site.ID == 0 {
						return ErrConfig
					}
					checks.Add(1)
					if mode == "check-refused" {
						return errors.New("private diagnostic must not escape")
					}
					return nil
				})
			}()
			if successful {
				reader := bufio.NewReader(output)
				ready, err := reader.ReadString('\n')
				if err != nil || ready != "ready\n" {
					rest, _ := io.ReadAll(reader)
					t.Fatalf("helper ready: %q %q, %v", ready, rest, err)
				}
				if mode == "semantic" && control.DrainOwners(ctx) != nil {
					t.Fatal("semantic helper owner drainage failed")
				}
				if err := control.Pause(ctx); err != nil {
					t.Fatal(err)
				}
				if err := controller.Fence(); err != nil {
					t.Fatal(err)
				}
				if err := control.Checkpoint(ctx); err != nil {
					t.Fatal(err)
				}
				if mode != "author" {
					if _, err := input.Write([]byte{1}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := command.Wait(); err != nil {
				t.Fatal(err)
			}
			serveErr := <-server
			snapshot, snapshotErr := controller.Snapshot()
			if successful {
				expected := uint64(3)
				if mode == "author" {
					expected = 1
				}
				if mode == "semantic" {
					expected = 0
				}
				if mode == "stdout" {
					expected = 2
				}
				if serveErr != nil || snapshotErr != nil || !snapshot.Complete || snapshot.Attempts != expected || uint64(checks.Load()) != expected {
					t.Fatalf("healthy prefix: %+v, %v/%v, checks=%d", snapshot, serveErr, snapshotErr, checks.Load())
				}
			} else {
				expected := uint64(0)
				if mode == "output-overflow" || mode == "stdout-overflow" || mode == "stderr-overflow" {
					expected = 1
				}
				if serveErr == nil || snapshotErr == nil || snapshot.Complete || snapshot.Attempts != expected ||
					strings.Contains(serveErr.Error(), "private diagnostic") || mode == "zero-budget" && checks.Load() != 0 {
					t.Fatalf("refused prefix: %+v, %v/%v, checks=%d", snapshot, serveErr, snapshotErr, checks.Load())
				}
			}
		})
	}
}

func TestProductionBootstrapRecordRefusals(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*ProductionBootstrap)
	}{
		{"unknown-program", func(r *ProductionBootstrap) { r.Program = "unknown" }},
		{"other-program", func(r *ProductionBootstrap) { r.Program = ProgramCorpusAuthor }},
		{"app-author-input", func(r *ProductionBootstrap) { r.InputSHA256 = [32]byte{7} }},
		{"unknown-semantic-mode", func(r *ProductionBootstrap) { r.SemanticMode = "unknown" }},
		{"semantic-no-digest", func(r *ProductionBootstrap) { r.SemanticMode, r.Control.OwnerControl = ProductionSemanticV3, true }},
		{"semantic-no-owner-control", func(r *ProductionBootstrap) { r.SemanticMode, r.InputSHA256 = ProductionSemanticV3, [32]byte{7} }},
		{"author-semantic-mode", func(r *ProductionBootstrap) {
			r.Program, r.Producer.Sites, r.Tools = ProgramCorpusAuthor, AuthorSites(), r.Tools[:1]
			r.InputSHA256, r.SemanticMode = [32]byte{7}, ProductionSemanticV3
		}},
		{"author-missing-input", func(r *ProductionBootstrap) {
			r.Program, r.Producer.Sites, r.Tools = ProgramCorpusAuthor, AuthorSites(), r.Tools[:1]
		}},
		{"binding", func(r *ProductionBootstrap) { r.Producer.Binding = [32]byte{} }},
		{"site-alias", func(r *ProductionBootstrap) { r.Producer.Sites[0].Role = RoleSurreal }},
		{"missing-site", func(r *ProductionBootstrap) { r.Producer.Sites = r.Producer.Sites[1:] }},
		{"persistent-alias", func(r *ProductionBootstrap) { r.Producer.Sites[0].Persistent = true }},
		{"unbounded-active", func(r *ProductionBootstrap) { r.Limits.ActivePerProducer = 129 }},
		{"unbounded-phases", func(r *ProductionBootstrap) { r.Limits.Phases = 33 }},
		{"unknown-role", func(r *ProductionBootstrap) { r.Tools[0].Role = "sh" }},
		{"missing-tool", func(r *ProductionBootstrap) { r.Tools = r.Tools[1:] }},
		{"relative-path", func(r *ProductionBootstrap) { r.Tools[0].Path = "git" }},
		{"unclean-path", func(r *ProductionBootstrap) { r.Tools[0].Path = "/bin/../bin/git" }},
		{"unknown-environment", func(r *ProductionBootstrap) {
			r.Tools[0].Environment = append(r.Tools[0].Environment, "DYLD_INSERT_LIBRARIES=/private/library")
		}},
		{"duplicate-environment", func(r *ProductionBootstrap) { r.Tools[0].Environment = append(r.Tools[0].Environment, "LANG=C") }},
		{"socket-selector", func(r *ProductionBootstrap) {
			r.Tools[0].Environment = append(r.Tools[0].Environment, ProductionEnvironment+"="+ProductionSelector)
		}},
		{"network-path", func(r *ProductionBootstrap) {
			r.Tools[0].Environment = append(r.Tools[0].Environment, "GIT_ALLOW_PROTOCOL=https")
		}},
		{"control-phase", func(r *ProductionBootstrap) { r.Control.InitialPhase = 2 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			record := productionTestRecord()
			test.mutate(&record)
			if !errors.Is(record.validate(), ErrProductionBootstrap) {
				t.Fatal("invalid bootstrap accepted")
			}
		})
	}
}

func TestProductionSemanticSnapshotCannotSupplyOrRetainAuthority(t *testing.T) {
	old := productionRuntime.Load()
	defer productionRuntime.Store(old)
	productionRuntime.Store(nil)
	if _, err := ProductionSemanticState(); err == nil || ProductionSemanticSelected() {
		t.Fatal("ordinary execution supplied semantic identity")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &Client{ctx: ctx, ownersRequired: true, phase: 6, ownerRequestSequence: 17}
	lifetime := &ProductionLifetime{program: ProgramPhebs, semanticMode: ProductionSemanticV3,
		producerID: 3, inputSHA256: [32]byte{9}, client: client}
	productionRuntime.Store(lifetime)
	observed, err := ProductionSemanticState()
	if err != nil || observed.ProducerID != 3 || observed.Phase != 6 || observed.RequestSequence != 17 || observed.InputSHA256 != ([32]byte{9}) {
		t.Fatal("snapshot differs from observed parent/client state", err)
	}
	observed.Phase, observed.RequestSequence, observed.InputSHA256 = 99, 99, [32]byte{}
	client.mu.Lock()
	client.phase, client.ownerRequestSequence = 7, 21
	client.mu.Unlock()
	if current, err := ProductionSemanticState(); err != nil || current.Phase != 7 || current.RequestSequence != 21 || current.InputSHA256 != ([32]byte{9}) {
		t.Fatal("snapshot did not copy the current phase/window", err)
	}
	for _, mode := range []string{"wrong-program", "no-owners", "closed", "failed", "canceled"} {
		lifetime.program, client.ownersRequired, client.closed, client.err = ProgramPhebs, true, false, nil
		switch mode {
		case "wrong-program":
			lifetime.program = ProgramCorpusAuthor
		case "no-owners":
			client.ownersRequired = false
		case "closed":
			client.closed = true
		case "failed":
			client.err = ErrIncomplete
		case "canceled":
			cancel()
		}
		if got, err := ProductionSemanticState(); err == nil || got != (ProductionSemanticSnapshot{}) || !ProductionSemanticSelected() {
			t.Fatal("selected unavailable semantic state fell back or returned authority", mode)
		}
	}
}

func TestProductionSemanticSnapshotOrdinaryOwnerFence(t *testing.T) {
	old := productionRuntime.Load()
	defer productionRuntime.Store(old)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	client := &Client{ctx: ctx, ownersRequired: true, ownersReady: make(chan struct{}), phase: 9,
		binding: [32]byte{4}, ownerRequestsOpen: true}
	productionRuntime.Store(&ProductionLifetime{program: ProgramPhebs, semanticMode: ProductionSemanticV3,
		producerID: 4, inputSHA256: [32]byte{9}, client: client})
	assertDrained := func(want bool) {
		t.Helper()
		state, err := ProductionSemanticState()
		if err != nil || state.OrdinaryOwnersDrained != want {
			t.Fatalf("ordinary owner fence = %v, want %v: %v", state.OrdinaryOwnersDrained, want, err)
		}
	}
	assertDrained(false) // Initial token precedes owner registration and drainage.
	owners, err := NewOwners(ctx, OwnerLimits{Owners: 1, Requests: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := BindProductionOwners(owners); err != nil {
		t.Fatal(err)
	}
	assertDrained(false) // Registration and an empty active set are not a fence.
	initialRequest, err := EnterProductionRequest(ctx, owners, ownerRequestToken(client.binding, client.phase, 0))
	if err != nil {
		t.Fatal(err)
	}
	assertDrained(false) // A valid initial token is not ordinary-owner drainage.
	initialRequest.End()
	turn, err := owners.Enter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pauseDone := make(chan error, 1)
	go func() { pauseDone <- owners.Pause(ctx) }()
	ownerTestWait(t, owners, func() bool { return owners.paused })
	assertDrained(false) // A requested fence must still join the actual turn.
	turn.End()
	if err := phaseTestResult(t, pauseDone); err != nil {
		t.Fatal(err)
	}
	assertDrained(true)
	if err := owners.FenceRequests(ctx); err != nil {
		t.Fatal(err)
	}
	if err := owners.OpenRequests(); err != nil {
		t.Fatal(err)
	}
	request, err := EnterProductionRequest(ctx, owners, ownerRequestToken(client.binding, client.phase, 0))
	if err != nil {
		t.Fatal(err)
	}
	assertDrained(true) // A preparation request does not reopen ordinary owners.
	requestDone := make(chan error, 1)
	go func() { requestDone <- owners.FenceRequests(ctx) }()
	ownerTestWait(t, owners, func() bool { return owners.requestsFenced })
	assertDrained(true) // Nor does it attest completion of that request's tail.
	request.End()
	if err := phaseTestResult(t, requestDone); err != nil {
		t.Fatal(err)
	}
	assertDrained(true)
	if err := owners.Resume(); err != nil {
		t.Fatal(err)
	}
	assertDrained(false)
	if err := owners.Pause(ctx); err != nil {
		t.Fatal(err)
	}
	assertDrained(true)
	owners.cancel(ErrIncomplete)
	assertDrained(false)
}

func TestProductionBootstrapMalformedAndCanceled(t *testing.T) {
	for _, mode := range []string{"magic", "oversize", "unknown-field", "duplicate-field", "empty-recipe", "duplicate-recipe", "digest", "other-endpoint", "other-program", "partial-canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			parent, child, err := NewPipe()
			if err != nil {
				t.Fatal(err)
			}
			controlParent, controlChild, err := NewPipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = parent.Close(); _ = child.Close(); _ = controlParent.Close(); _ = controlChild.Close() })
			done := make(chan error, 1)
			go func() { _, err := bootstrapProduction(ctx, child, controlChild); done <- err }()
			record := productionTestRecord()
			if mode == "other-program" {
				record.Program, record.Producer.Sites, record.Tools = ProgramCorpusAuthor, AuthorSites(), record.Tools[:1]
				record.InputSHA256 = [32]byte{7}
			}
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "unknown-field" {
				raw = append([]byte(`{"unknown":1,`), raw[1:]...)
			}
			if mode == "duplicate-field" {
				raw = append([]byte(`{"Phase":1,`), raw[1:]...)
			}
			if mode == "empty-recipe" || mode == "duplicate-recipe" {
				tool, err := json.Marshal(record.Tools[0])
				if err != nil {
					t.Fatal(err)
				}
				fields := `,"RuntimeRecipe":""`
				if mode == "duplicate-recipe" {
					fields += fields
				}
				noncanonical := append(slices.Clone(tool[:len(tool)-1]), []byte(fields+"}")...)
				raw = bytes.Replace(raw, tool, noncanonical, 1)
			}
			header := bootstrapHeader(raw, productionTestRecord().Producer.Binding)
			switch mode {
			case "magic":
				header[0] = 'X'
			case "oversize":
				binary.BigEndian.PutUint32(header[4:8], MaximumProductionBootstrapBytes+1)
			case "digest":
				header[71] ^= 1
			}
			if mode == "partial-canceled" {
				_, _ = parent.Write(header[:1])
				cancel()
			} else {
				_, _ = parent.Write(header[:])
				if mode != "magic" && mode != "oversize" {
					_, _ = parent.Write(raw)
				}
				if mode == "other-endpoint" {
					header[8] ^= 1
					_, _ = controlParent.Write(header[:])
				}
			}
			if err := <-done; !errors.Is(err, ErrProductionBootstrap) || productionRuntime.Load() != nil {
				t.Fatalf("invalid bootstrap installed: %v", err)
			}
			if _, err := child.Stat(); err == nil {
				t.Fatal("admission original was retained")
			}
			if _, err := controlChild.Stat(); err == nil {
				t.Fatal("control original was retained")
			}
		})
	}
}

func TestProductionOrdinaryPathAndInvalidSelector(t *testing.T) {
	t.Setenv(ProductionEnvironment, "placeholder")
	if err := os.Unsetenv(ProductionEnvironment); err != nil {
		t.Fatal(err)
	}
	lifetime, err := BootstrapProduction(t.Context())
	if err != nil || lifetime != nil || productionRuntime.Load() != nil || ProcessContext() != context.Background() || ProductionTool("git") != "git" {
		t.Fatal("absent selector changed ordinary runtime")
	}
	if lifetime, err := BootstrapAuthor(t.Context()); lifetime != nil || !errors.Is(err, ErrProductionBootstrap) {
		t.Fatal("author bootstrap allowed an absent selector")
	}
	if RequireAuthorBootstrap() == nil {
		t.Fatal("ordinary process claims author bootstrap")
	}
	commandWithoutAdmission := exec.Command("/usr/bin/true")
	if _, err := StartAuthor(t.Context(), commandWithoutAdmission); err == nil || commandWithoutAdmission.Process != nil {
		t.Fatal("author command fell back to uncounted execution")
	}
	command := exec.CommandContext(t.Context(), "/bin/sh", "-c", `printf '%s' "$ORDINARY_VALUE"`)
	command.Env = []string{"ORDINARY_VALUE=unchanged"}
	output, err := CombinedOutputProduction(t.Context(), 999, command)
	if err != nil || string(output) != "unchanged" {
		t.Fatalf("ordinary output/environment changed: %q, %v", output, err)
	}
	for _, selector := range []string{"", "unknown", ProductionSelector + " "} {
		t.Setenv(ProductionEnvironment, selector)
		if lifetime, err := BootstrapProduction(t.Context()); lifetime != nil || !errors.Is(err, ErrProductionBootstrap) {
			t.Fatal("unknown selector admitted")
		}
	}
}
