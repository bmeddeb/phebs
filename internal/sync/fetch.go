package sync

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/repowork"
	"github.com/bmeddeb/phebs/internal/store"
)

// basicExtraheader wraps basic-auth userinfo in the per-invocation git
// config every adapter uses; redactArgs scrubs it from persisted errors so
// tokens never land anywhere durable.
func basicExtraheader(userinfo string) []string {
	basic := base64.StdEncoding.EncodeToString([]byte(userinfo))
	return []string{"-c", "http.extraheader=Authorization: Basic " + basic}
}

// cloneAuth rebuilds a connection's clone/fetch credentials outside a full
// sync (the webhook fetch path). Each host wants a different basic-auth
// userinfo shape; app-authed github connections exchange a fresh
// installation token here.
func cloneAuth(ctx context.Context, conn config.Connection) ([]string, error) {
	switch conn.Type {
	case "github":
		tok := conn.Token
		if !conn.App.IsZero() {
			t, err := appToken(ctx, ghAPIBase, conn.App)
			if err != nil {
				return nil, err
			}
			tok = t
		}
		if tok == "" {
			return nil, nil
		}
		return basicExtraheader("x-access-token:" + tok), nil
	case "gitlab":
		if conn.Token == "" {
			return nil, nil
		}
		return basicExtraheader("oauth2:" + conn.Token), nil
	case "gitea":
		if conn.Token == "" {
			return nil, nil
		}
		// Gitea resolves basic-auth usernames as tokens
		return basicExtraheader(conn.Token + ":"), nil
	case "git":
		return HTTPBasicAuthConfig(conn.HTTPAuth.Username, conn.HTTPAuth.Password), nil
	default:
		return nil, nil
	}
}

// FetchHandler adapts single-repo webhook and reload fetches to the store.Runner
// (T7.4): the job target is a repo name; the mirror is fetched with the
// claiming connection's credentials and indexing is chained. Unlike a
// connection sync this never lists the host — one push, one fetch. Each job
// acquires one configuration snapshot and uses it for the whole fetch: the
// data directory and the claiming connection's credentials come from the same
// generation.
func FetchHandler(source config.Source, st store.Store) func(context.Context, store.Job) error {
	return func(ctx context.Context, job store.Job) error {
		snap, release := source.Acquire()
		defer release()
		cfg := snap.Config
		dir, err := SafeRepoDir(cfg.Server.DataDir, job.Target)
		if err != nil {
			return fmt.Errorf("fetch %s: %w", job.Target, err)
		}
		unlock, err := repowork.LockContext(ctx, dir)
		if err != nil {
			return fmt.Errorf("fetch %s: lock mirror: %w", job.Target, err)
		}
		defer unlock()

		repo, err := st.GetRepo(ctx, job.Target)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil // cleanup won after this fetch was queued
			}
			return fmt.Errorf("fetch %s: %w", job.Target, err)
		}
		if repo.Deleting {
			return nil
		}
		if repo.Name != job.Target {
			return fmt.Errorf("fetch %s: stored repository name mismatch", job.Target)
		}
		conn, err := claimingConnection(ctx, cfg.Connections, st, repo)
		if err != nil {
			return err
		}
		gitCfg, err := cloneAuth(ctx, conn)
		if err != nil {
			return fmt.Errorf("fetch %s: %w", job.Target, err)
		}
		if err := mirrorLocked(ctx, repo.CloneURL, dir, gitCfg...); err != nil {
			return fmt.Errorf("fetch %s: %w", job.Target, err)
		}
		// Cleanup may mark the row while the fetch owns the mirror lock. Keep
		// the lock through this identity check so an old job cannot mutate a
		// delete-and-recreated repository generation.
		current, err := st.GetRepo(ctx, job.Target)
		if errors.Is(err, store.ErrNotFound) || err == nil && current.Deleting {
			return os.RemoveAll(dir)
		}
		if err != nil {
			return fmt.Errorf("fetch %s: reload repo: %w", job.Target, err)
		}
		if current.Name != job.Target || current.CloneURL != repo.CloneURL || current.TypedIncarnation != repo.TypedIncarnation {
			return fmt.Errorf("fetch %s: repository changed during fetch", job.Target)
		}
		if conn.Type == "git" && config.IsLocalURL(conn.URL) {
			// A local checkout can switch or rename branches at the same
			// commit. Follow its symbolic HEAD as syncGeneric does. Keep the
			// latest row's other metadata and leave membership to discovery.
			followSourceHead(ctx, LocalPath(current.CloneURL), dir)
			branch, err := DefaultBranch(ctx, dir)
			if err != nil {
				return fmt.Errorf("fetch %s: default branch: %w", job.Target, err)
			}
			if branch != current.DefaultBranch {
				updated := *current
				updated.DefaultBranch = branch
				if err := st.UpsertRepo(ctx, updated); err != nil {
					return fmt.Errorf("fetch %s: update default branch: %w", job.Target, err)
				}
			}
		}
		return store.EnqueueUnlessInFlight(ctx, st, store.JobIndex, job.Target)
	}
}

// Recheck ownership when the job runs. A queued fetch may outlive a
// connection replacement, and discovery may have updated the clone URL.
func claimingConnection(ctx context.Context, conns []config.Connection, st store.Store, repo *store.Repo) (config.Connection, error) {
	claims, err := st.GetRepoConnections(ctx, repo.Name)
	if err != nil {
		return config.Connection{}, err
	}
	return selectFetchConnection(conns, claims, repo)
}

// ConnectionClaimsRepo applies the worker's eligibility check at submission.
func ConnectionClaimsRepo(conns []config.Connection, claims []string, repo *store.Repo) bool {
	_, err := selectFetchConnection(conns, claims, repo)
	return err == nil
}

// Use the first configured claimant compatible with the stored clone URL.
// Check each candidate before choosing credentials: a stale claim or a second
// spelling of the same Git repository must not mask a valid later claimant.
func selectFetchConnection(conns []config.Connection, claims []string, repo *store.Repo) (config.Connection, error) {
	var mismatch error
	for _, c := range conns {
		if !slices.Contains(claims, c.Name) {
			continue
		}
		if c.Type == "git" {
			source, err := resolveGenericGitSource(c.URL)
			if err != nil || source.repoName != repo.Name {
				continue
			}
		}
		if err := checkCloneURL(c, repo.CloneURL); err != nil {
			mismatch = err
			continue
		}
		return c, nil
	}
	if mismatch != nil {
		return config.Connection{}, fmt.Errorf("fetch %s: %w", repo.Name, mismatch)
	}
	return config.Connection{}, store.WithTerminal(fmt.Errorf("fetch %s: no configured connection claims it", repo.Name))
}
