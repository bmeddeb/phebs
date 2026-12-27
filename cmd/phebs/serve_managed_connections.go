package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bmeddeb/phebs/internal/api"
	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/focusedindex"
	reposync "github.com/bmeddeb/phebs/internal/sync"
	"gopkg.in/yaml.v3"
)

type connectionEditor struct {
	key      []byte
	previews chan struct{}
	requests chan connectionRequest
	raw      []byte // owned by the reload loop
}

func (d *serveDeps) loadManagedConnections() error {
	if !d.cfg.ManagesConnections() {
		return nil
	}
	raw, entries, err := config.ReadManagedConnections(d.cfg.Server.DataDir)
	if err != nil {
		return err
	}
	cfg, err := d.cfg.WithManagedConnections(entries)
	if err != nil {
		return err
	}
	d.cfg = cfg
	d.connections = connectionEditor{
		key: []byte(rand.Text()), raw: raw, previews: make(chan struct{}, 1),
		requests: make(chan connectionRequest),
	}
	return nil
}

func (e *connectionEditor) token(version uint64) string {
	mac := hmac.New(sha256.New, e.key)
	_, _ = fmt.Fprintf(mac, "connections/%d", version)
	return fmt.Sprintf("%x", mac.Sum(nil))
}

// Seal exactly the proposed action and settings. No server-side draft cache,
// credentials or list of discovered repositories travels in this token.
func (e *connectionEditor) previewToken(edit api.ConnectionEdit, claims []connectionClaim, expires int64) string {
	edit.PreviewToken, edit.ConfirmRemove = "", ""
	mac := hmac.New(sha256.New, e.key)
	_, _ = fmt.Fprintf(mac, "preview/%d/", expires)
	enc := json.NewEncoder(mac)
	_ = enc.Encode(edit)
	_ = enc.Encode(claims)
	return fmt.Sprintf("%d.%x", expires, mac.Sum(nil))
}

func (e *connectionEditor) validPreview(edit api.ConnectionEdit, claims []connectionClaim) bool {
	prefix, _, ok := strings.Cut(edit.PreviewToken, ".")
	expires, err := strconv.ParseInt(prefix, 10, 64)
	return ok && err == nil && expires > time.Now().Unix() &&
		hmac.Equal([]byte(edit.PreviewToken), []byte(e.previewToken(edit, claims, expires)))
}

func publicSource(c config.Connection) api.ConnectionSource {
	source := api.ConnectionSource{
		Name: c.Name, Type: c.Type, Target: c.URL, Local: config.IsLocalURL(c.URL),
		Authenticated: c.Token != "" || !c.App.IsZero() || !c.HTTPAuth.IsZero(),
		Scope:         []string{}, ExcludeRepos: append([]string{}, c.Exclude.Repos...),
		ExcludeArchived: c.Exclude.Archived, ExcludeForks: c.Exclude.Forks,
	}
	if c.Type == "github" {
		source.Target = "https://github.com"
	}
	if c.Type == "gitlab" && c.URL == "" {
		source.Target = "https://gitlab.com"
	}
	scope := func(kind string, values []string) {
		for _, v := range values {
			source.Scope = append(source.Scope, kind+" "+v)
		}
	}
	scope("Organization", c.Orgs)
	scope("Group", c.Groups)
	scope("User", c.Users)
	scope("Repository", c.Repos)
	if !c.App.IsZero() && len(source.Scope) == 0 {
		source.Scope = []string{"All installation repositories"}
	}
	return source
}

func (d *serveDeps) ListConnections(context.Context) (api.ConnectionAdmin, error) {
	snap, release := d.snapshots.Acquire()
	defer release()
	p := snap.Config.ManagedConnections
	if !snap.Config.ManagesConnections() {
		return api.ConnectionAdmin{}, api.ErrConnectionInvalid
	}
	response := api.ConnectionAdmin{
		Version: snap.Generation, EditToken: d.connections.token(snap.Generation),
		CleanupOrphans: snap.Config.Sync.CleanupOrphans,
		Connections:    append([]config.ManagedConnection{}, p.Entries()...),
	}
	for _, source := range p.Sources {
		response.Sources = append(response.Sources, publicSource(source))
	}
	if len(response.Connections) > 0 {
		raw, err := yaml.Marshal(struct {
			Bindings []config.ManagedConnection `yaml:"bindings"`
		}{response.Connections})
		if err != nil {
			return api.ConnectionAdmin{}, err
		}
		response.YAML = string(raw)
	}
	return response, nil
}

func (d *serveDeps) connectionCandidate(snap *config.Snapshot, edit api.ConnectionEdit) (*config.Config, error) {
	if !snap.Config.ManagesConnections() {
		return nil, api.ErrConnectionInvalid
	}
	if edit.Version != snap.Generation || edit.EditToken != d.connections.token(snap.Generation) {
		return nil, api.ErrConnectionConflict
	}
	entries := slices.Clone(snap.Config.ManagedConnections.Entries())
	idx := slices.IndexFunc(entries, func(c config.ManagedConnection) bool { return c.Name == edit.Connection.Name })
	switch {
	case edit.Action == "add" && idx < 0:
		entries = append(entries, edit.Connection)
	case edit.Action == "edit" && idx >= 0:
		entries[idx] = edit.Connection
	case edit.Action == "remove" && idx >= 0:
		old := entries[idx]
		row := edit.Connection
		if row.Source != old.Source || row.Watch != old.Watch || row.ExcludeArchived != old.ExcludeArchived ||
			row.ExcludeForks != old.ExcludeForks || !slices.Equal(row.ExcludeRepos, old.ExcludeRepos) {
			return nil, api.ErrConnectionInvalid
		}
		entries = slices.Delete(entries, idx, idx+1)
	default:
		return nil, api.ErrConnectionInvalid
	}
	candidate, err := snap.Config.WithManagedConnections(entries)
	if err != nil {
		return nil, api.ErrConnectionInvalid
	}
	return candidate, nil
}

func connectionNamed(cfg *config.Config, name string) config.Connection {
	for _, c := range cfg.Connections {
		if c.Name == name {
			return c
		}
	}
	return config.Connection{}
}

func watcherChange(before, after config.Connection) string {
	switch {
	case before.Watch && !after.Watch:
		return "stop"
	case !before.Watch && after.Watch:
		return "start"
	case before.Watch && after.Watch && before.URL != after.URL:
		return "restart"
	default:
		return "unchanged"
	}
}

// Do not hold a snapshot reader, transition or backup lock across remote
// discovery. A concurrent publication invalidates the entire preview.
func (d *serveDeps) PreviewConnection(ctx context.Context, edit api.ConnectionEdit) (api.ConnectionPreview, error) {
	var empty api.ConnectionPreview
	snap := d.snapshots.Current()
	candidate, err := d.connectionCandidate(snap, edit)
	if err != nil {
		return empty, err
	}
	select {
	case d.connections.previews <- struct{}{}:
		defer func() { <-d.connections.previews }()
	default:
		return empty, errors.New("another preview is in progress")
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	name := edit.Connection.Name
	before, after := connectionNamed(snap.Config, name), connectionNamed(candidate, name)
	out := api.ConnectionPreview{
		Version: snap.Generation, Name: name, Action: edit.Action, CleanupOrphans: candidate.Sync.CleanupOrphans,
		Watcher: watcherChange(before, after), Discovered: []string{}, Released: []string{}, Shared: []string{},
	}
	const maxNames = 10_000
	if edit.Action != "remove" {
		names, err := reposync.PreviewConnection(ctx, after)
		if err != nil {
			return empty, err
		}
		if len(names) > maxNames {
			return empty, errors.New("discovery exceeds preview limit")
		}
		out.Discovered = append(out.Discovered, names...)
	}
	claims, err := d.currentClaims(ctx, candidate, edit)
	if err != nil {
		return empty, err
	}
	for _, claim := range claims {
		if _, kept := slices.BinarySearch(out.Discovered, claim.Name); kept {
			continue
		}
		if claim.Shared {
			out.Shared = append(out.Shared, claim.Name)
		} else {
			out.Released = append(out.Released, claim.Name)
		}
	}

	if d.snapshots.Current() != snap {
		return empty, api.ErrConnectionConflict
	}
	out.PreviewToken = d.connections.previewToken(edit, claims, time.Now().Add(5*time.Minute).Unix())
	return out, nil
}

type connectionClaim struct {
	Name   string
	Shared bool
}

// Compare against the last successful membership, even when discovery for
// the old source would now fail. Ignore already retired claimants.
func (d *serveDeps) currentClaims(ctx context.Context, candidate *config.Config, edit api.ConnectionEdit) ([]connectionClaim, error) {
	if edit.Action == "add" {
		return nil, nil
	}
	rows, err := d.st.RepoStatuses(ctx)
	if err != nil {
		return nil, err
	}
	active := make(map[string]bool, len(candidate.Connections))
	for _, c := range candidate.Connections {
		active[c.Name] = true
	}
	var claims []connectionClaim
	name := edit.Connection.Name
	for _, row := range rows {
		if !slices.Contains(row.Connections, name) {
			continue
		}
		if len(claims) >= 10_000 {
			return nil, errors.New("membership exceeds preview limit")
		}
		shared := slices.ContainsFunc(row.Connections, func(other string) bool { return other != name && active[other] })
		claims = append(claims, connectionClaim{Name: row.Name, Shared: shared})
	}
	slices.SortFunc(claims, func(a, b connectionClaim) int { return strings.Compare(a.Name, b.Name) })
	return claims, nil
}

type connectionRequest struct {
	claims []connectionClaim
	ctx    context.Context
	edit   api.ConnectionEdit
	reply  chan connectionResponse
}
type connectionResponse struct {
	result api.SavedConnection
	err    error
}

func (req connectionRequest) respond(result reloadResult, err error, pending connectionSyncQueue) {
	out := api.SavedConnection{Action: req.edit.Action, Name: req.edit.Connection.Name, Version: req.edit.Version, Scheduling: "unchanged"}
	if result.Generation != 0 {
		out.Version = result.Generation
		out.DurabilityUncertain = result.DigestErr != nil
		switch {
		case len(result.Changes.Connections) == 0:
			out.Scheduling = "configured"
		case slices.Contains(pending, out.Name):
			out.Scheduling = "deferred"
		case req.edit.Action == "remove":
			out.Scheduling = "retiring"
		default:
			out.Scheduling = "scheduled"
		}
	}
	req.reply <- connectionResponse{result: out, err: err}
}

func (d *serveDeps) SaveConnection(ctx context.Context, edit api.ConnectionEdit) (api.SavedConnection, error) {
	req := connectionRequest{ctx: ctx, edit: edit, reply: make(chan connectionResponse, 1)}
	candidate, err := d.connectionCandidate(d.snapshots.Current(), edit)
	if err != nil {
		return api.SavedConnection{}, err
	}
	if edit.Action != "add" {
		// Discovery can change claims without publishing a new config. Freeze
		// membership before the reload transition, in retirement's lock order.
		work, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		select {
		case <-d.ctx.Done():
			return api.SavedConnection{}, d.ctx.Err()
		case <-work.Done():
			return api.SavedConnection{}, work.Err()
		case d.retirement.discovery <- struct{}{}:
			defer func() { <-d.retirement.discovery }()
		}
		req.claims, err = d.currentClaims(work, candidate, edit)
		if err != nil {
			return api.SavedConnection{}, err
		}
	}
	select {
	case <-ctx.Done():
		return api.SavedConnection{}, ctx.Err()
	case <-d.ctx.Done():
		return api.SavedConnection{}, d.ctx.Err()
	case d.connections.requests <- req:
		response := <-req.reply
		return response.result, response.err
	}
}

func (d *serveDeps) applyConnectionEdit(ctx context.Context, req connectionRequest) (reloadResult, error) {
	var result reloadResult
	reload := d.snapshots.BeginReload()
	defer reload.End()
	snap := reload.Current()
	candidate, err := d.connectionCandidate(snap, req.edit)
	if err != nil {
		return result, err
	}
	if req.edit.Action == "remove" && req.edit.ConfirmRemove != req.edit.Connection.Name {
		return result, api.ErrConnectionInvalid
	}
	if !d.connections.validPreview(req.edit, req.claims) {
		return result, api.ErrConnectionConflict
	}
	raw, err := config.EncodeManagedConnections(candidate.ManagedConnections.Entries())
	if err != nil {
		return result, api.ErrConnectionInvalid
	}
	work, cancel := context.WithCancel(req.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	dir := candidate.Server.DataDir
	release, err := focusedindex.AcquireMutationLock(work, filepath.Join(dir, "index"))
	if err != nil {
		return result, err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	existing, err := config.ReadManagedConnectionBytes(dir)
	if err != nil || !bytes.Equal(existing, d.connections.raw) {
		return result, errors.New("managed connections changed outside the server")
	}
	if bytes.Equal(existing, raw) {
		return result, nil
	}
	changes := config.Diff(snap.Config, candidate)
	published, err := publishManagedFile(work, reload, candidate, config.ManagedConnectionsFile, raw)
	if published == nil {
		return result, err
	}
	d.connections.raw = raw
	result.DigestErr = err
	release()
	release = nil
	return reconcilePublished(ctx, d, reload, snap.Config, published, changes, result), nil
}
