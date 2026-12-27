package p6a

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/bmeddeb/phebs/internal/search"
)

// Intercept actual authenticated replies between transport validation and
// the coordinator. Keep the backing workers and published grants unchanged.
type monoFaultPeer struct {
	Peer
	intercept func(Batch, func(Batch) error) error
}

func (p monoFaultPeer) Search(ctx context.Context, q Query, emit func(Batch) error) error {
	return p.Peer.Search(ctx, q, func(b Batch) error { return p.intercept(b, emit) })
}

func checkMonoFences(t *testing.T, f *corpus, m *monoCoordinator) {
	t.Helper()
	src := f.sources[0]
	v := m.View(restrictedID, false) // all buckets, no whole-repository companion
	opts := search.Options{MaxMatches: 1}
	const expr = "sharedNeedle"
	for _, tc := range []struct {
		fault       string
		stream      bool
		wantEmitted int
	}{
		{"missing-empty", false, 0},
		{"missing-after-cap", true, 1},
		{"duplicate", false, 0},
		{"cross-bucket", false, 0},
		{"mixed-commit", true, 1},
		{"wrong-service", true, 0},
		{"late-error", true, 1},
		{"late-timeout", false, 0},
		{"cancel", true, 1},
		{"revoke-before-first", true, 0},
		{"revoke-before-receipt", true, 1},
		{"revoke-ranked", false, 0},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			scope := search.ScopeSelector{Kind: search.ScopeAllCode}
			raw := expr
			if tc.fault == "missing-empty" {
				raw = "absentToken"
			}
			if tc.fault == "wrong-service" {
				scope = search.ScopeSelector{Kind: search.ScopeService, Repository: src.Repo, ServiceKey: "orders"}
			}
			if strings.HasPrefix(tc.fault, "revoke") {
				defer func() { must(t, m.c.st.SetRepoPermissions(t.Context(), src.Repo, []string{readerID, restrictedID})) }()
			}
			revoke := func() error {
				err := m.c.st.SetRepoPermissions(ctx, src.Repo, []string{readerID})
				if err != nil {
					t.Error(err)
				}
				return err
			}
			var mu sync.Mutex
			injected, replies := false, 0
			firstPath := ""
			intercept := func(b Batch, send func(Batch) error) error {
				mu.Lock()
				defer mu.Unlock()
				if b.Target.Partition == nil {
					t.Error("dispatched to hidden repository")
					return unavailable
				}
				replies++
				files := b.Result.Files
				if replies == 1 && len(files) > 0 {
					firstPath = files[0].Path
				}
				if tc.fault == "revoke-before-first" && replies == 1 {
					injected = true
					if err := revoke(); err != nil {
						return err
					}
				}
				if tc.fault == "wrong-service" && !injected && len(files) > 0 {
					// A real, ranked path on the same bucket and revision,
					// outside the service's primary and shared directories.
					for path := range m.current.root.Ranks.Files["HEAD"] {
						if strings.HasPrefix(path, "lib/") && monoBucket(path, m.count) == b.Target.Partition.Index {
							files[0].Path = path
							injected = true
							break
						}
					}
				}
				if replies != m.count {
					return send(b)
				}
				switch tc.fault {
				case "missing-empty", "missing-after-cap":
					injected = true
					return nil
				case "cross-bucket", "mixed-commit":
					if len(files) == 0 || firstPath == "" {
						return unavailable
					}
					injected = true
					if tc.fault == "cross-bucket" {
						files[0].Path = firstPath
					} else {
						files[0].Ref = src.Commits["stable"]
					}
				case "cancel":
					injected = true
					cancel()
					return ctx.Err()
				}
				if err := send(b); err != nil {
					return err
				}
				switch tc.fault {
				case "duplicate":
					injected = true
					return send(b)
				case "late-error":
					injected = true
					return errors.New("private worker details")
				case "late-timeout":
					injected = true
					return context.DeadlineExceeded
				case "revoke-before-receipt", "revoke-ranked":
					injected = true
					return revoke()
				}
				return nil
			}
			m.c.members.Lock()
			peers := m.c.peers
			m.c.peers = make(map[string]Peer, len(peers))
			for id, p := range peers {
				m.c.peers[id] = monoFaultPeer{p, intercept}
			}
			m.c.members.Unlock()
			defer func() { m.c.members.Lock(); m.c.peers = peers; m.c.members.Unlock() }()
			if tc.stream {
				emitted := 0
				st, r, err := v.StreamScoped(ctx, scope, raw, opts, func(b *search.Result) {
					emitted += len(b.Files)
					for _, file := range b.Files {
						if file.Repo != src.Repo || file.Ref != src.Head {
							t.Errorf("invalid streamed citation %s@%s", file.Repo, file.Ref)
						}
					}
				})
				if !injected || st != nil || r != nil || err != unavailable || emitted != tc.wantEmitted {
					t.Fatalf("injected=%t replies=%d emitted=%d stats=%v receipt=%v error=%v", injected, replies, emitted, st, r, err)
				}
			} else {
				result, err := v.SearchScoped(ctx, scope, raw, opts)
				if !injected || result != nil || err != unavailable {
					t.Fatalf("injected=%t replies=%d result=%v error=%v", injected, replies, result, err)
				}
			}
		})
	}
	got, err := v.SearchScoped(t.Context(), search.ScopeSelector{}, expr, opts)
	must(t, err)
	if len(got.Files) != 1 || got.Files[0].Ref != src.Head {
		t.Fatal("healthy query failed after fault injection")
	}
}
