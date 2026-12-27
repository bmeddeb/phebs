package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
)

// Ownership and epoch are immutable. Only the reload loop changes the
// persisted view, including dormant entries no longer delegated by YAML.
type managedRevisions struct {
	owners   map[string]bool
	epoch    string
	requests chan revisionEditRequest
	raw      []byte
	refs     config.RevisionAllowlist
}

func (d *serveDeps) loadManagedRevisions() error {
	if len(d.cfg.ManagedRevisions) == 0 {
		return nil
	}
	raw, refs, err := config.ReadManagedRevisions(d.cfg.Server.DataDir)
	if err != nil {
		return err
	}
	d.managed = managedRevisions{
		owners: make(map[string]bool), epoch: rand.Text(),
		requests: make(chan revisionEditRequest), raw: raw, refs: refs,
	}
	for _, repo := range d.cfg.ManagedRevisions {
		d.managed.owners[repo] = true
	}
	d.managed.overlay(d.cfg)
	return nil
}

// overlay is called only on newly parsed configurations. Parse already
// rejected inline rules for a managed name. Ownership changes require restart.
func (m *managedRevisions) overlay(cfg *config.Config) {
	for _, repo := range cfg.ManagedRevisions {
		if refs := m.refs[repo]; len(refs) > 0 {
			if cfg.Revisions == nil {
				cfg.Revisions = config.RevisionAllowlist{}
			}
			cfg.Revisions[repo] = refs
		}
	}
}

// Generations restart at one. Bind the editor to this server lifetime and
// repository too, independently of authorization on every request.
func (m *managedRevisions) editToken(repo string, version uint64) string {
	if !m.owners[repo] {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%s", m.epoch, version, repo))))
}

type revisionEditRequest struct {
	ctx     context.Context
	repo    string
	version uint64
	token   string
	refs    map[string]string
	reply   chan revisionEditReply
}

type revisionEditReply struct {
	result api.RevisionSaveResult
	err    error
}

func (r revisionEditRequest) respond(result reloadResult, err error) {
	out := api.RevisionSaveResult{Version: r.version, Scheduling: "unchanged"}
	if result.Generation != 0 {
		out.Version = result.Generation
		out.DurabilityUncertain = result.DigestErr != nil
		pass := result.revisionOutcomes[result.Generation]
		out.Scheduling = revisionScheduling(revisionEdit{changed: 1, submitted: pass.submitted, skipped: pass.skipped, pending: pass.pending})
	}
	r.reply <- revisionEditReply{result: out, err: err}
}

func (d *serveDeps) saveRepoRevisions(ctx context.Context, repo string, version uint64, token string, refs map[string]string) (api.RevisionSaveResult, error) {
	if !d.managed.owners[repo] {
		return api.RevisionSaveResult{}, api.ErrRevisionForbidden
	}
	req := revisionEditRequest{ctx: ctx, repo: repo, version: version, token: token, refs: refs, reply: make(chan revisionEditReply, 1)}
	select {
	case <-ctx.Done():
		return api.RevisionSaveResult{}, ctx.Err()
	case <-d.ctx.Done():
		return api.RevisionSaveResult{}, d.ctx.Err()
	case d.managed.requests <- req:
		// Once admitted the loop always replies. A disconnect after rename
		// must not cancel the worker handoff or turn acceptance into a failure.
		response := <-req.reply
		return response.result, response.err
	}
}

func (d *serveDeps) applyRevisionEdit(ctx context.Context, req revisionEditRequest) (reloadResult, error) {
	var result reloadResult
	m := &d.managed
	reload := d.snapshots.BeginReload()
	defer reload.End()
	active := reload.Current()
	if !m.owners[req.repo] {
		return result, api.ErrRevisionForbidden
	}
	if req.version != active.Generation || req.token != m.editToken(req.repo, active.Generation) {
		return result, api.ErrRevisionConflict
	}
	if err := req.ctx.Err(); err != nil {
		return result, err
	}
	dir := active.Config.Server.DataDir
	work, cancel := context.WithCancel(req.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	release, err := focusedindex.AcquireMutationLock(work, filepath.Join(dir, "index"))
	if err != nil {
		return result, err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	// The installation owns this file. Refuse an out-of-band replacement
	// rather than losing it, including when an earlier file was removed.
	current, err := config.ReadManagedRevisionBytes(dir)
	if err != nil || !bytes.Equal(current, m.raw) {
		return result, errors.New("managed revisions changed outside the server")
	}
	repo, err := d.st.GetRepo(work, req.repo)
	if err != nil || repo == nil || repo.Deleting || repo.Name != req.repo {
		return result, errors.New("repository unavailable before revision publication")
	}
	if maps.Equal(active.Config.Revisions[req.repo], req.refs) {
		return result, nil
	}
	// Keep all older snapshots immutable. Only the selected inner map is new.
	candidate := *active.Config
	candidate.Revisions = withRevision(candidate.Revisions, req.repo, req.refs)
	next := withRevision(m.refs, req.repo, req.refs)
	raw, err := config.EncodeManagedRevisions(next)
	if errors.Is(err, config.ErrManagedRevisionsCapacity) {
		return result, api.ErrRevisionCapacity
	}
	if err != nil {
		return result, err
	}
	changes := config.Diff(active.Config, &candidate)
	published, err := publishManagedFile(work, reload, &candidate, config.ManagedRevisionsFile, raw)
	if published == nil {
		return result, err
	}
	m.raw, m.refs = raw, next
	result.DigestErr = err
	release()
	release = nil
	return reconcilePublished(ctx, d, reload, active.Config, published, changes, result), nil
}

func withRevision(current config.RevisionAllowlist, repo string, refs map[string]string) config.RevisionAllowlist {
	next := maps.Clone(current)
	if next == nil {
		next = config.RevisionAllowlist{}
	}
	if len(refs) == 0 {
		delete(next, repo)
	} else {
		next[repo] = maps.Clone(refs)
	}
	return next
}

// The caller owns both the reload transition and backup exclusion. A non-nil
// snapshot means the write committed even if syncing the directory failed.
func publishManagedFile(ctx context.Context, reload *config.Reload, candidate *config.Config, name string, raw []byte) (*config.Snapshot, error) {
	dir := candidate.Server.DataDir
	file, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(raw)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	published, err := reload.PublishPrepared(candidate, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return os.Rename(file.Name(), filepath.Join(dir, name))
	})
	if err != nil {
		return nil, err
	}
	// Rename committed the save. A directory-sync warning must not cause
	// callers to retry an edit that has already gone live.
	parent, err := os.Open(dir)
	if err == nil {
		err = errors.Join(parent.Sync(), parent.Close())
	}
	return published, err
}
