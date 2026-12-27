package p6a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/search"
	"google.golang.org/grpc/metadata"
)

// Only the test subprocess implements this barrier. Keep the actual Search
// RPC open after its first authenticated batch so buffering cannot turn a
// mid-stream worker loss into an already completed stream.
const holdAfterFirst = "phebs-test-hold-after-first"

type holdStreamPeer struct{ Peer }

func (p holdStreamPeer) Search(ctx context.Context, q Query, send func(Batch) error) error {
	if len(metadata.ValueFromIncomingContext(ctx, holdAfterFirst)) == 0 {
		return p.Peer.Search(ctx, q, send)
	}
	if len(q.Targets) < 2 {
		return errors.New("fault needs a second acknowledgement")
	}
	return p.Peer.Search(ctx, q, func(b Batch) error {
		if err := send(b); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	})
}

type streamLossPeer struct {
	*processPeer
	lost time.Time
	err  error
}

func (p *streamLossPeer) Search(ctx context.Context, q Query, emit func(Batch) error) error {
	ctx = metadata.AppendToOutgoingContext(ctx, holdAfterFirst, "1")
	p.err = p.processPeer.Search(ctx, q, func(b Batch) error {
		if err := emit(b); err != nil {
			return err
		}
		p.lost = time.Now()
		p.Stop()
		return nil
	})
	return p.err
}

// Kill the worker after the display cap, leaving a real reply outstanding.
// Neither a success receipt nor final statistics can survive the disconnect.
func loseStream(t *testing.T, c *Coordinator, owner string, worker *processPeer, identity string, sources []Source) time.Time {
	t.Helper()
	fault := &streamLossPeer{processPeer: worker}
	c.peers[owner] = fault
	defer func() { c.peers[owner] = worker }()
	heads := map[string]string{}
	for _, src := range sources {
		heads[src.Repo] = src.Head
	}
	handler := api.New(api.Options{Version: "p6a", APIKey: "test-key", ScopedSearch: c.View(identity, false)})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/stream_search?q=sharedNeedle&max_matches=1", nil)
	req.Header.Set("Authorization", "Bearer test-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	frames := strings.Split(strings.TrimSpace(rec.Body.String()), "\n\n")
	if rec.Code != http.StatusOK || len(frames) != 2 || fault.lost.IsZero() || !errors.Is(fault.err, errRPCUnavailable) {
		t.Fatalf("worker=%s status=%d events=%d loss=%t rpc=%v", owner, rec.Code, len(frames), !fault.lost.IsZero(), fault.err)
	}
	batch, first := strings.CutPrefix(frames[0], "event: results\ndata: ")
	message, failed := strings.CutPrefix(frames[1], "event: error\ndata: ")
	if !first || !failed {
		t.Fatal("expected only results followed by an explicit SSE error")
	}
	var result search.Result
	var failure struct{ Message string }
	must(t, json.Unmarshal([]byte(batch), &result))
	must(t, json.Unmarshal([]byte(message), &failure))
	hits := result.Files
	if len(hits) != 1 || hits[0].Ref == "" || hits[0].Ref != heads[hits[0].Repo] ||
		result.Scope != nil || failure.Message != api.SearchGenerationWarmingDetail {
		t.Fatalf("bad interrupted stream hits=%d receipt=%v error=%q", len(hits), result.Scope, failure.Message)
	}
	t.Logf("worker=%s stream_after_cap emitted=1 rpc=%v SSE=results,error receipt=none", owner, fault.err)
	return fault.lost
}

func checkSurvivor(ctx context.Context, v search.ScopedSearcher, src Source) error {
	r, err := v.SearchScoped(ctx, search.ScopeSelector{}, "initialToken", search.Options{})
	if err != nil {
		return err
	}
	if r == nil || r.Scope == nil || len(r.Scope.Revisions) != 1 || len(r.Files) != 1 ||
		r.Files[0].Repo != src.Repo || r.Files[0].Ref != src.Head || r.Files[0].Path != "000.txt" {
		return fmt.Errorf("missing isolated result for %s@%s", src.Repo, src.Head)
	}
	return nil
}

func logRecovery(t *testing.T, track, event string, lost time.Time) {
	t.Helper()
	elapsed := time.Since(lost)
	t.Logf("%s loss=%s loss_to_verified=%s target_30s_met=%t", track, event, elapsed, elapsed < 30*time.Second)
}
