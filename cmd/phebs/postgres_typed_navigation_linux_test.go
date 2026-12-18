//go:build linux && postgresintegration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/auth"
	"github.com/bmeddeb/phebs/internal/codenav"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/readaccounting"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
	"github.com/bmeddeb/phebs/internal/typedindex"
)

type navigationPublishProbe struct {
	navigationFixtureStore
	t          *testing.T
	invalidate func()
}

// Exhaust the write budget on the final attempt update, after the other
// rows changed. A retry must still observe the original database state.
func (p navigationPublishProbe) rollback(ctx context.Context, writes uint64, run func(context.Context) error) {
	p.t.Helper()
	if _, ok := p.navigationFixtureStore.(*postgres.Store); !ok {
		return
	}
	limited, ledger, err := readaccounting.Start(ctx, readaccounting.Counts{StoreReadAttempts: 32, StoreWriteAttempts: writes})
	requireACL(p.t, err)
	err = run(limited)
	counts, finish := ledger.Finish()
	if !errors.Is(err, readaccounting.ErrLimit) || !errors.Is(finish, readaccounting.ErrLimit) || counts.StoreWriteAttempts != writes+1 {
		p.t.Fatal("unexpected rollback point", err, finish, counts)
	}
}

func (p navigationPublishProbe) SealTypedIndexPlan(ctx context.Context, c store.GenerationChunk, plan typedindex.PackagePlan) (typedindex.Admission, error) {
	db := p.navigationFixtureStore
	p.rollback(ctx, 2, func(limited context.Context) error { _, err := db.SealTypedIndexPlan(limited, c, plan); return err })
	work, err := db.BeginTypedIndex(ctx, c)
	requireACL(p.t, err)
	if work.Stage != store.TypedPlanning || work.PlanDigest != "" || work.Admission.Digest() != c.Generation {
		p.t.Fatal("partial seal")
	}
	admission, err := db.SealTypedIndexPlan(ctx, c, plan)
	requireACL(p.t, err)
	spec, err := db.TypedIndexSchedule(ctx, c.Repository)
	requireACL(p.t, err)
	if spec.Generation != c.Generation || admission.Digest() == c.Generation {
		p.t.Fatal("lost planning identity")
	}
	return admission, nil
}

func (p navigationPublishProbe) PublishTypedIndexReplacement(ctx context.Context, c store.GenerationChunk, expected store.TypedIndexReplacement, b typedindex.Bundle) (typedindex.PublicationPointer, error) {
	db := p.navigationFixtureStore
	work, err := db.BeginTypedIndex(ctx, c)
	requireACL(p.t, err)
	if work.Stage != store.TypedPublication || work.Custody == nil || work.Custody.Revision != 3 || work.PlanDigest == "" {
		p.t.Fatal("lost publication custody")
	}
	if _, err := db.InspectTypedIndexGrowthRelease(ctx, work.AttemptDigest); !errors.Is(err, typedindex.Stale) {
		p.t.Fatal("released running lease", err)
	}
	if _, err := db.PublishTypedIndexReplacement(ctx, c, store.TypedIndexReplacement{}, b); !errors.Is(err, typedindex.Stale) {
		p.t.Fatal("accepted unobserved replacement", err)
	}
	p.rollback(ctx, 1, func(limited context.Context) error {
		_, err := db.PublishTypedIndexReplacement(limited, c, expected, b)
		return err
	})
	if p.invalidate == nil {
		return db.PublishTypedIndexReplacement(ctx, c, expected, b)
	}
	p.invalidate()
	if _, err := db.PublishTypedIndexReplacement(ctx, c, expected, b); err == nil {
		p.t.Fatal("late publication succeeded")
	}
	// Let the fixture settle the scheduler and release its growth after refusal.
	return typedindex.PublicationPointer{}, nil
}

func TestPostgresTypedNavigation(t *testing.T) {
	var baseline []any
	for _, backend := range []string{"surrealkv", "postgresql"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			open := func() navigationFixtureStore {
				return requestDB(t, backend, dir, "phebs_typed_nav").(navigationFixtureStore)
			}
			db := open()
			defer func() { requireACL(t, db.Close(context.Background())) }()
			f := newNavigationFixture(t, db)
			queue := func(key string) []byte {
				source, err := db.GetTypedSource(ctx, f.repo)
				requireACL(t, err)
				intent, err := db.GetTypedIndexIntent(ctx, f.repo)
				requireACL(t, err)
				raw := typedNavigationJSON(t, typedindex.NewRequest(source, f.profile, uint64(intent.ProfileEpoch), intent.UniverseDigest, key))
				_, err = db.EnqueueTypedIndex(ctx, f.repo, raw)
				requireACL(t, err)
				return raw
			}
			firstRaw := queue("first")
			first := f.publishWithStore(t, navigationPublishProbe{db, t, nil}, true, nil)
			requireACL(t, db.Close(ctx))
			db = open()
			status, err := db.EnqueueTypedIndex(ctx, f.repo, firstRaw)
			requireACL(t, err)
			if status.Desired != first.execution.Digest() || status.Current == nil || status.Current.Epoch != 1 || status.Stage != store.TypedComplete {
				t.Fatal("lost sealed request", status)
			}
			resolver, err := newTypedCodeNavigationResolver(db, f.base)
			requireACL(t, err)
			service := codenav.New(codenav.Options{DataDir: filepath.Join(f.base, "no-git"), RoutedResolver: resolver})
			q := codenav.Query{Repo: f.repo, Revision: first.parent.Request().Source.Commit, Path: f.document, Line: 0, Character: 2, Encoding: codenav.EncodingUTF16}
			d, err := service.Definition(ctx, q)
			requireACL(t, err)
			refs, err := service.References(ctx, q)
			requireACL(t, err)
			h, err := service.Hover(ctx, q)
			requireACL(t, err)
			if d.Location == nil || d.Location.Range.Start.Character != 2 || len(refs.Locations) != 1 || refs.Locations[0].Range.Start.Line != 1 || h.Hover == nil || len(h.Hover.Documentation) != 1 {
				t.Fatal(d, refs, h)
			}
			historical := q
			historical.Revision = strings.Repeat("b", 40)
			absent, err := service.Definition(ctx, historical)
			requireACL(t, err)
			if absent.Available {
				t.Fatal("incorrect revision routed")
			}
			checkTypedVisibility(t, db.(requestBackend), f, service)
			results := []any{d, refs, h, absent}
			if baseline == nil {
				baseline = results
			} else if !reflect.DeepEqual(baseline, results) {
				t.Fatal("navigation differs", baseline, results)
			}
			t.Log("reopened Unicode fixture, matched definition, references, hover and unavailable history, verified grant revocation")
			binding, err := resolver.ResolveRoutedIndex(ctx, f.repo, q.Revision)
			requireACL(t, err)
			reject := func() {
				if reader, _, err := resolver.OpenRoutedIndex(ctx, binding, nil); err == nil {
					_ = reader.Close()
					t.Fatal("opened invalid workspace")
				}
			}
			attempt := filepath.Join(f.base, first.owner.RelativeName())
			bundle := filepath.Join(attempt, first.owner.PublicationName)
			requireACL(t, os.Rename(bundle, bundle+".missing"))
			reject()
			requireACL(t, os.Rename(bundle+".missing", bundle))
			owner := filepath.Join(attempt, "owner.json")
			requireACL(t, os.Rename(owner, owner+".saved"))
			reject()
			requireACL(t, os.WriteFile(owner, []byte("{"), 0600))
			reject()
			requireACL(t, os.Rename(owner+".saved", owner))
			queue("cancel")
			f.publishWithStore(t, navigationPublishProbe{db, t, func() {
				intent, err := db.GetTypedIndexIntent(ctx, f.repo)
				requireACL(t, err)
				requireACL(t, db.CancelTypedIndex(ctx, f.repo, intent.Desired))
			}}, true, nil)
			current, err := db.ReadTypedIndexCurrentCustody(ctx, f.repo)
			requireACL(t, err)
			if current.Pointer != *status.Current {
				t.Fatal("cancellation replaced current")
			}
			t.Log("canceled replacement left current unchanged")
			queue("stale")
			stale := f.publishWithStore(t, navigationPublishProbe{db, t, func() {
				for _, head := range []string{historical.Revision, q.Revision} {
					requireACL(t, db.SetRepoIndexed(ctx, f.repo, head, time.Now()))
				}
			}}, true, nil)
			reject()
			if _, err = db.ReadTypedIndexCurrentCustody(ctx, f.repo); !errors.Is(err, typedindex.Stale) {
				t.Fatal("source ABA selected stale publication", err)
			}
			queue("replacement")
			last := f.publishWithStore(t, navigationPublishProbe{db, t, nil}, true, nil)
			current, err = db.ReadTypedIndexCurrentCustody(ctx, f.repo)
			requireACL(t, err)
			if current.Pointer.Epoch != 2 || current.Admission.Digest() != last.execution.Digest() {
				t.Fatal("wrong replacement")
			}
			queue("profile")
			f.publishWithStore(t, navigationPublishProbe{db, t, func() {
				intent, err := db.GetTypedIndexIntent(ctx, f.repo)
				requireACL(t, err)
				_, err = db.InstallTypedProfile(ctx, f.repo, f.profile, intent.UniverseDigest, intent.ProfileEpoch)
				requireACL(t, err)
			}}, true, nil)
			if _, err = db.ReadTypedIndexCurrentCustody(ctx, f.repo); !errors.Is(err, typedindex.Stale) {
				t.Fatal("reinstalled profile selected old publication", err)
			}
			queue("new-profile")
			last = f.publishWithStore(t, navigationPublishProbe{db, t, nil}, true, nil)
			current, err = db.ReadTypedIndexCurrentCustody(ctx, f.repo)
			requireACL(t, err)
			if current.Pointer.Epoch != 3 {
				t.Fatal("late worker advanced epoch")
			}
			t.Log("source change and revert and identical profile reinstall blocked late publication")
			if backend == "postgresql" {
				t.Log("failed final writes rolled back sealing and publication before retry")
			}
			mismatch := filepath.Join(f.base, last.owner.RelativeName(), "owner.json")
			requireACL(t, os.Rename(mismatch, mismatch+".saved"))
			requireACL(t, os.Rename(filepath.Join(f.base, stale.owner.RelativeName(), "owner.json"), mismatch))
			binding, err = resolver.ResolveRoutedIndex(ctx, f.repo, q.Revision)
			requireACL(t, err)
			reject()
			requireACL(t, db.SetRepoDeleting(ctx, f.repo, true))
			unavailable, err := resolver.ResolveRoutedIndex(ctx, f.repo, q.Revision)
			requireACL(t, err)
			if !unavailable.Selected || unavailable.RootDigest != "" {
				t.Fatal("deleting repo fell back to legacy navigation")
			}
			t.Log("missing bundle and missing, malformed and mismatched owner files refused")
		})
	}
}

func checkTypedVisibility(t *testing.T, db requestBackend, f typedNavigationFixture, nav *codenav.Service) {
	t.Helper()
	ctx := t.Context()
	requireACL(t, db.SetRepoPermissions(ctx, f.repo, []string{"host:alice"}))
	visible := repositoryVisibility(&config.Permissions{Users: map[string][]string{"alice@example.com": {"host:alice"}}}, db)
	handler := api.New(api.Options{Store: db, CodeNav: nav, Visible: visible})
	secure := false
	svc, err := auth.New(ctx, auth.Options{Store: db, Config: config.Auth{CookieSecure: &secure, BootstrapUser: config.BootstrapUser{Email: "admin@example.com", Password: "integration-password"}}})
	requireACL(t, err)
	defer svc.WaitCleanup()
	admin, err := db.GetUserByEmail(ctx, "admin@example.com")
	requireACL(t, err)
	now := time.Now().UTC()
	email := "alice@example.com"
	_, err = db.CreateUser(ctx, store.User{ID: "alice", Email: email, NormalizedEmail: email, PasswordHash: admin.PasswordHash, CreatedAt: now, UpdatedAt: now})
	requireACL(t, err)
	server := httptest.NewServer(newHTTPHandler(svc, handler, http.NotFoundHandler(), http.NotFoundHandler(), http.NotFoundHandler(), config.Server{}))
	defer server.Close()
	browser, key, _ := loginWithKey(t, server.URL, email)
	ref, err := typedindex.GeneratedPath(f.unit, "reference.go")
	requireACL(t, err)
	endpoint := server.URL + "/api/find_definitions?" + url.Values{"repo": {f.repo}, "path": {ref}, "line": {"1"}, "character": {"0"}, "encoding": {"utf16"}}.Encode()
	for _, client := range []*http.Client{browser, key} {
		var result codenav.DefinitionResult
		raw := assertStatus(t, client, "GET", endpoint, "", nil, http.StatusOK, "")
		requireACL(t, json.Unmarshal(raw, &result))
		if !result.Available || result.Location == nil || result.Location.Path != f.document {
			t.Fatal("missing cross-member definition")
		}
	}
	requireACL(t, db.SetRepoPermissions(ctx, f.repo, nil))
	for _, client := range []*http.Client{browser, key} {
		assertStatus(t, client, "GET", endpoint, "", nil, http.StatusNotFound, "")
	}
}
