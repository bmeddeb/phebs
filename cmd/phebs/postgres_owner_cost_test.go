//go:build postgresintegration

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

// Integration counters are process-wide. Keep waves separate and report the
// wall time to complete the entire wave, including the slowest caller.
func measureOwnerWork(t *testing.T, db *postgres.Store, alice permissionClient, admin *http.Client) {
	t.Helper()
	ctx := t.Context()
	const samples = 15
	user, err := db.GetUserByEmail(ctx, "alice@example.com")
	requireACL(t, err)
	measureAuthenticatedSearch(t, alice, samples)
	for _, width := range []int{1, 8} {
		measure := func(name string, run func(int) error) {
			t.Helper()
			var queries, checks, ticks uint64
			var times []time.Duration
			// Warm the same workload once at this width. Use distinct jobs
			// for warm-up so claims and settlements are never replayed.
			for wave := range samples + 1 {
				start := make(chan struct{})
				errs := make([]error, width)
				var ready, done sync.WaitGroup
				ready.Add(width)
				for i := range width {
					done.Go(func() {
						ready.Done()
						<-start
						errs[i] = run(wave*width + i)
					})
				}
				ready.Wait()
				if wave == 0 {
					close(start)
					done.Wait()
					requireACL(t, errors.Join(errs...))
					continue
				}
				q, p, i := postgres.IntegrationChecks()
				began := time.Now()
				close(start)
				done.Wait()
				times = append(times, time.Since(began))
				a, b, c := postgres.IntegrationChecks()
				queries += a - q
				checks += b - p
				ticks += c - i
				requireACL(t, errors.Join(errs...))
			}
			slices.Sort(times)
			t.Logf("owner workload=%s width=%d samples=%d sql_total=%d owner_total=%d idle_total=%d median=%s", name, width, samples, queries, checks, ticks, times[samples/2])
		}

		// Isolate store renewal from login (which rotates a token), repository
		// listing and any contention on the same session row.
		tokens := make([]string, width)
		for i := range tokens {
			tokens[i] = fmt.Sprintf("owner-measurement-%d", i)
			requireACL(t, db.CommitAuthSession(ctx, tokens[i], []byte(user.ID), time.Now().Add(time.Hour)))
		}
		for _, mode := range []string{"session-read", "session-renew"} {
			measure(mode, func(i int) error {
				i %= width
				if err := db.Admit(ctx); err != nil {
					return err
				}
				data, found, err := db.FindAuthSession(ctx, tokens[i], time.Now())
				if err != nil {
					return err
				}
				if !found || string(data) != user.ID {
					return errors.New("missing fixture session")
				}
				principal, err := db.GetUserByID(ctx, string(data))
				if err != nil {
					return err
				}
				if principal.IsAdmin || principal.Disabled {
					return errors.New("expected enabled non-admin")
				}
				repos, err := db.ListPermittedRepos(ctx, []string{"host:alice"})
				if err != nil {
					return err
				}
				if !slices.Equal(repos, []string{"example.com/alpha"}) {
					return errors.New("unexpected grants")
				}
				if mode == "session-renew" {
					now := time.Now()
					return db.RefreshAuthSession(ctx, tokens[i], now, now.Add(time.Hour))
				}
				return nil
			})
		}
		for _, token := range tokens {
			requireACL(t, db.DeleteAuthSession(ctx, token))
		}
		for _, client := range []struct {
			name string
			http *http.Client
		}{{"cookie", alice.browser}, {"named", alice.key}, {"admin", admin}} {
			measure(client.name, func(_ int) error {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, alice.base+"/api/repos", nil)
				if err != nil {
					return err
				}
				res, err := client.http.Do(req)
				if err != nil {
					return err
				}
				defer func() { _ = res.Body.Close() }()
				data, err := io.ReadAll(res.Body)
				if err != nil {
					return err
				}
				if res.StatusCode != http.StatusOK || !bytes.Contains(data, []byte("example.com/alpha")) {
					return fmt.Errorf("unexpected %s result (HTTP %d)", client.name, res.StatusCode)
				}
				return nil
			})
		}
		measure("empty-claim", func(_ int) error {
			if _, err := db.ClaimJob(ctx, store.JobSync, "measure"); !errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("empty claim: %v", err)
			}
			return nil
		})
		// Keep job creation and the running transition outside timed sections.
		jobs := make([]*store.Job, (samples+1)*width)
		pending := make(map[string]bool, len(jobs))
		for i := range jobs {
			j, err := db.CreateJob(ctx, store.JobSync, fmt.Sprintf("measure-%d-%d", width, i))
			requireACL(t, err)
			pending[j.ID] = true
		}

		measure("claim", func(i int) error {
			j, err := db.ClaimJob(ctx, store.JobSync, "measure")
			if err != nil {
				return err
			}
			jobs[i] = j
			return nil
		})
		for _, job := range jobs {
			if !pending[job.ID] {
				t.Fatal("duplicate or unexpected claim")
			}
			delete(pending, job.ID)
			requireACL(t, db.SetJobStatus(ctx, *job, store.StatusRunning, ""))
		}
		for _, mode := range []string{"heartbeat", "settle"} {
			measure(mode, func(i int) error {
				job := jobs[i]
				if mode == "heartbeat" {
					return db.HeartbeatJob(ctx, *job)
				}
				return db.SetJobStatus(ctx, *job, store.StatusDone, "")
			})
		}
	}
}

// Run one request at a time. A fresh cookie, named key or MCP session
// setup would obscure steady-state search, so reuse the logged-in clients.
// Check the visible match after timing each response, including warm-up.
func measureAuthenticatedSearch(t *testing.T, alice permissionClient, samples int) {
	t.Helper()
	httpSearch := func(client *http.Client) func() []byte {
		return func() []byte {
			return assertStatus(t, client, http.MethodGet, alice.base+"/api/search?q=SharedNeedle", "", nil, http.StatusOK, "")
		}
	}
	args := map[string]any{"query": "SharedNeedle"}
	for _, tc := range []struct {
		name string
		run  func() []byte
	}{
		{"http-cookie", httpSearch(alice.browser)},
		{"http-key", httpSearch(alice.key)},
		{"mcp-key", func() []byte { return alice.tool(t, "search_code", args, true) }},
	} {
		for i := 0; i <= samples; i++ {
			var raw []byte
			measurePath(t, "search", tc.name, i, func() { raw = tc.run() })
			checkPermissionSearch(t, "example.com/alpha", "alphaOnly", raw)
		}
	}
}

func measurePath(t *testing.T, kind, transport string, sample int, run func()) {
	t.Helper()
	q, p, idle := postgres.IntegrationChecks()
	b, c, r := postgres.IntegrationTransactions()
	start := time.Now()
	run()
	elapsed := time.Since(start)
	queries, pings, ticks := postgres.IntegrationChecks()
	begins, commits, rollbacks := postgres.IntegrationTransactions()
	if sample > 0 {
		t.Logf("%s_sample transport=%s sample=%d wall_ns=%d sql=%d owner=%d idle=%d begin=%d commit=%d rollback=%d",
			kind, transport, sample, elapsed.Nanoseconds(), queries-q, pings-p, ticks-idle, begins-b, commits-c, rollbacks-r)
	}
}

func measureGenerationRetry(t *testing.T, db *postgres.Store) {
	t.Helper()
	ctx := t.Context()
	spec := store.GenerationScheduleSpec{Repository: "example.com/alpha", Stage: "test",
		ResourceClass: store.GenerationResourceCPU, TotalItems: 1, ChunkItems: 1, MaxAttempts: 2, RepositoryTokens: 1}
	for i := 0; i <= 5; i++ {
		spec.Generation = fmt.Sprintf("sha256:%064x", i+1)
		g, err := db.EnqueueGenerationSchedule(ctx, spec)
		requireACL(t, err)
		_, err = db.ExpandNextGenerationSchedule(ctx, spec.ResourceClass)
		requireACL(t, err)
		claim := func() *store.GenerationChunk {
			t.Helper()
			chunk, err := db.ClaimGenerationChunk(ctx, spec.ResourceClass, "worker")
			requireACL(t, err)
			if chunk == nil || chunk.ScheduleDigest != g.Digest {
				t.Fatal("missing fixture chunk")
			}
			return chunk
		}

		first := claim()
		var retry *store.GenerationChunk
		measurePath(t, "retry", "generation", i, func() {
			retry, err = db.RetryGenerationChunk(ctx, *first, "transient", time.Now())
		})
		requireACL(t, err)
		if retry == nil || retry.Attempt != 1 || retry.Offset != first.Offset {
			t.Fatal("wrong retry")
		}
		next := claim()
		if next.ID != retry.ID {
			t.Fatal("wrong retry claimed")
		}
		requireACL(t, db.CompleteGenerationChunk(ctx, *next))
	}
}
