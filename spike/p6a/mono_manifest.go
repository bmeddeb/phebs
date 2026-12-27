package p6a

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"github.com/bmeddeb/phebs/internal/servicequery"
	"github.com/bmeddeb/phebs/internal/store"
)

const monoSchema = "phebs-partition-publication-v1"

// The standalone repositoryindex.SearchManifest never names remote data.
// This independent root records the exact source, rank history, logical
// placement and all physical readers in bucket order, including empty ones.
type monoManifest struct {
	Schema, Policy, Repository, SourceDigest, CatalogDigest string
	Revisions                                               []store.IndexedRevision
	Buckets                                                 []Publication
	Ranks                                                   *monoRanks
	Digest                                                  string
}

type monoGeneration struct {
	root     monoManifest
	services map[string]servicequery.PartitionScope
	pins     sync.WaitGroup
}

func (m monoManifest) checksum() string {
	m.Digest = ""
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(b))
}

func (m monoManifest) verify(plan monoPlan, catalog []byte) error {
	if m.Schema != monoSchema || m.Policy != monoPartitionPolicy || m.Repository != plan.Source.Repo ||
		m.SourceDigest != plan.Digest || m.CatalogDigest != monoCatalogDigest(catalog) ||
		!slices.Equal(m.Revisions, plan.Revisions) || len(m.Buckets) != len(plan.Buckets) || m.Ranks == nil ||
		m.Digest == "" || m.checksum() != m.Digest {
		return ErrFenced
	}
	for i, p := range m.Buckets {
		if p.Grant.Repo != monoKey(m.Repository, i) || p.Grant.Epoch == 0 || p.Grant.Lease == "" ||
			!matchesBuild(plan.Source, p.Grant, p) || !slices.Equal(p.Revisions, m.Revisions) ||
			validateMonoReceipt(p, plan.Buckets[i]) != nil {
			return ErrFenced
		}
	}
	return nil
}

// Restart uses a separately retained digest. A checkpoint never grants read
// access. Reconstruct the inventory, verify this binding and rebuild under
// new grants before opening the first reader of the new session.
func readMonoCheckpoint(path, expected string, plan monoPlan, catalog []byte) (*monoRanks, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4<<20 {
		return nil, ErrFenced
	}
	data, err := io.ReadAll(io.LimitReader(file, (4<<20)+1))
	if err != nil || len(data) > 4<<20 {
		return nil, ErrFenced
	}
	var root monoManifest
	if json.Unmarshal(data, &root) != nil || root.Digest != expected || root.verify(plan, catalog) != nil {
		return nil, ErrFenced
	}
	canonical, err := json.Marshal(root)
	if err != nil || !bytes.Equal(data, canonical) {
		return nil, ErrFenced
	}
	return root.Ranks, nil
}

func stageMono(root monoManifest, path string) (string, error) {
	data, err := json.Marshal(root)
	if err != nil || len(data) > 4<<20 {
		return "", ErrFenced
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".mono-")
	if err != nil {
		return "", err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if e := file.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func (m *monoCoordinator) prepareServices(ctx context.Context, g *monoGeneration, p monoPlan, catalog []byte) error {
	if len(catalog) == 0 {
		return nil
	}
	s := &indexSnapshot{repo: store.Repo{Name: p.Source.Repo, IndexedCommitHash: p.Source.Head, IndexedRevisions: p.Revisions}, searchDigest: g.root.Digest}
	if err := s.ingest(ctx, m.sourceDir, filepath.Join(m.sourceDir, "catalog.json"), catalog); err != nil {
		return err
	}
	g.services = make(map[string]servicequery.PartitionScope)
	for key, entry := range s.services {
		scope, err := servicequery.PreparePartition(servicequery.Scope{
			CurrentCatalog: s.catalog, ActiveCatalog: s.catalog, Summary: s.summary, State: entry.State,
		}, p.Manifest, g.root.Digest)
		if err != nil {
			return err
		}
		g.services[key] = scope
	}
	return nil
}

// No network or database operations occur under either lock. Publication
// linearizes at one rename after every lease has passed the same time check.
// A pinned reader may finish on the old generation across an ordinary edit.
func (m *monoCoordinator) install(ctx context.Context, g *monoGeneration, stage string) (*monoGeneration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.c.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for _, p := range g.root.Buckets {
		if !r.slots[p.Grant.Repo].active(p.Grant, now) {
			return nil, ErrFenced
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.Rename(stage, m.path); err != nil {
		return nil, err
	}
	for _, p := range g.root.Buckets {
		a := r.slots[p.Grant.Repo]
		a.published = p
		a.grant.Lease = ""
	}
	old := m.current
	m.current = g
	return old, nil
}

func monoCatalogDigest(catalog []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(catalog))
}
