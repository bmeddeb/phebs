package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/bmeddeb/phebs/internal/store/postgres"
)

// Keep the PostgreSQL envelope separate. Decoding it as a SurrealDB manifest
// must never select the legacy replay path or its database command.
const postgresManifestSchema = "phebs-backup-manifest-v10"
const postgresDataName = "database.pgdata"

type PostgresManifest struct {
	Schema         string                `json:"schema"`
	Backend        string                `json:"backend"`
	CreatedAt      time.Time             `json:"created_at"`
	Source         postgres.BackupSource `json:"source"`
	ConfigSHA256   string                `json:"config_sha256"`
	Phebs          ToolIdentity          `json:"phebs"`
	Inventory      []Artifact            `json:"inventory"`
	ManifestSHA256 string                `json:"manifest_sha256"`
}

func (m PostgresManifest) digest() (string, error) {
	m.ManifestSHA256 = ""
	data, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return digestBytes(data), nil
}

func postgresInventory(ctx context.Context, dir string, sealed bool) ([]Artifact, error) {
	// Never use paths supplied by a manifest. Check the entire directory
	// before hashing even the first (potentially large) file.
	names := [...]string{postgresDataName, FocusedIndexName, ResolverCatalogName, CallerPublicationName, ObservationPublicationName, RelationshipPublicationName}
	count := len(names)
	if sealed {
		count++
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("invalid PostgreSQL backup directory")
	}
	root, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	entries, err := root.ReadDir(count + len(managedFiles) + 1) // optional artifacts plus an overflow sentinel
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	regular := make(map[string]bool, count)
	for _, entry := range entries {
		regular[entry.Name()] = entry.Type().IsRegular()
	}
	for _, file := range managedFiles {
		if regular[file.name] {
			count++
		}
	}
	if len(entries) != count {
		return nil, errors.New("unexpected PostgreSQL backup inventory")
	}
	if sealed && !regular[ManifestName] {
		return nil, errors.New("missing PostgreSQL backup manifest")
	}
	for _, name := range names {
		if !regular[name] {
			return nil, errors.New("missing or special PostgreSQL backup artifact")
		}
	}
	managed, err := readManagedFiles(dir)
	if err != nil {
		return nil, err
	}
	for i, file := range managedFiles {
		if regular[file.name] != (managed[i] != nil) {
			return nil, errors.New("managed files changed during PostgreSQL backup verification")
		}
	}
	inventory := make([]Artifact, 0, count)
	for _, name := range names {
		class, media := "derived-byte-exact", "application/x-tar"
		if name == postgresDataName {
			class, media = "precious", "application/octet-stream"
		}
		a, err := inspectArtifact(ctx, filepath.Join(dir, name), name, class, media)
		if err != nil {
			return nil, err
		}
		inventory = append(inventory, a)
	}
	return append(inventory, managed.artifacts()...), nil
}

// SealPostgresInventory operates only on a private staging directory. It
// verifies bytes and provenance, leaving content validation and publication
// to the backup coordinator. Operator credentials and the snapshot token
// stay out of the manifest.
func SealPostgresInventory(ctx context.Context, dir string, opts Options, src postgres.BackupSource, now time.Time) (PostgresManifest, error) {
	if err := ctx.Err(); err != nil {
		return PostgresManifest{}, err
	}
	if !src.Valid() || now.IsZero() {
		return PostgresManifest{}, errors.New("invalid PostgreSQL backup source")
	}
	binary, err := inspectPhebs(ctx, opts.PhebsBinary, opts.PhebsVersion)
	if err != nil {
		return PostgresManifest{}, err
	}
	inventory, err := postgresInventory(ctx, dir, false)
	if err != nil {
		return PostgresManifest{}, err
	}
	m := PostgresManifest{Schema: postgresManifestSchema, Backend: "postgresql", CreatedAt: now.UTC(), Source: src, ConfigSHA256: ConfigDigest(opts.Config), Phebs: binary, Inventory: inventory}
	m.ManifestSHA256, err = m.digest()
	if err != nil {
		return PostgresManifest{}, err
	}
	if err := writeManifestFile(filepath.Join(dir, ManifestName), m); err != nil {
		return PostgresManifest{}, err
	}
	if err := syncDirectory(dir); err != nil {
		return PostgresManifest{}, err
	}
	return VerifyPostgresInventory(ctx, dir, opts)
}

// VerifyPostgresInventory is a read-only preflight. It cannot establish
// semantic validity of the database stream or its referenced publications.
func VerifyPostgresInventory(ctx context.Context, dir string, opts Options) (PostgresManifest, error) {
	if err := ctx.Err(); err != nil {
		return PostgresManifest{}, err
	}
	invalid := errors.New("invalid PostgreSQL backup manifest")
	path := filepath.Join(dir, ManifestName)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxManifestBytes {
		return PostgresManifest{}, invalid
	}
	f, err := openRecoveryRegular(path)
	if err != nil {
		return PostgresManifest{}, invalid
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil || len(raw) > maxManifestBytes {
		return PostgresManifest{}, invalid
	}
	var m PostgresManifest
	if json.Unmarshal(raw, &m) != nil || m.Schema != postgresManifestSchema || m.Backend != "postgresql" || m.CreatedAt.IsZero() || !m.Source.Valid() {
		return PostgresManifest{}, invalid
	}
	// Canonical encoding rejects duplicate, unknown and case-aliased keys.
	encoded, err := json.Marshal(m)
	if err != nil || !bytes.Equal(raw, append(encoded, '\n')) {
		return PostgresManifest{}, invalid
	}
	digest, err := m.digest()
	if err != nil || m.ManifestSHA256 != digest {
		return PostgresManifest{}, invalid
	}
	if m.ConfigSHA256 != ConfigDigest(opts.Config) {
		return PostgresManifest{}, errors.New("PostgreSQL backup configuration mismatch")
	}
	binary, err := inspectPhebs(ctx, opts.PhebsBinary, opts.PhebsVersion)
	if err != nil {
		return PostgresManifest{}, err
	}
	if binary != m.Phebs {
		return PostgresManifest{}, errors.New("PostgreSQL backup binary mismatch")
	}
	actual, err := postgresInventory(ctx, dir, true)
	if err != nil {
		return PostgresManifest{}, err
	}
	if !slices.Equal(actual, m.Inventory) {
		return PostgresManifest{}, errors.New("PostgreSQL backup inventory mismatch")
	}
	if err := ctx.Err(); err != nil {
		return PostgresManifest{}, err
	}
	return m, nil
}
