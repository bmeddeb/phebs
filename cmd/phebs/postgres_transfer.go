package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmeddeb/phebs/internal/dispatchadmission"
	"github.com/bmeddeb/phebs/internal/recovery"
	"github.com/bmeddeb/phebs/internal/store"
	"github.com/bmeddeb/phebs/internal/store/postgres"
)

type transferPreflight struct {
	Pending      []string                           `json:"pending,omitempty"`
	Excluded     []string                           `json:"excluded,omitempty"`
	Owners       map[string]postgres.TransferTotals `json:"owners,omitempty"`
	Operation    string                             `json:"operation"`
	SourceSchema string                             `json:"source_schema"`
	Manifest     string                             `json:"manifest_sha256"`
	Database     string                             `json:"database_sha256"`
	Artifacts    int                                `json:"artifacts"`
	Target       postgres.TransferTarget            `json:"target"`
}

// Resolve aliases before checking for nested targets. Preflight never creates
// a directory, starts a child, or opens the source database.
func transferDirectories(source, backup, target string) (string, string, string, error) {
	paths := []string{source, backup, target}
	invalid := errors.New("transfer requires separate existing source, backup and target directories")
	for i, raw := range paths {
		abs, err := filepath.Abs(raw)
		if err != nil || raw == "" {
			return "", "", "", invalid
		}
		info, err := os.Lstat(abs)
		if err != nil || !info.IsDir() {
			return "", "", "", invalid
		}
		dir, err := filepath.EvalSymlinks(abs)
		if err != nil || dir == string(os.PathSeparator) {
			return "", "", "", invalid
		}
		for _, prior := range paths[:i] {
			if dir == prior || strings.HasPrefix(dir, prior+string(os.PathSeparator)) || strings.HasPrefix(prior, dir+string(os.PathSeparator)) {
				return "", "", "", invalid
			}
		}
		paths[i] = dir
		if i == 2 && info.Mode().Perm() != 0700 {
			return "", "", "", errors.New("transfer target directory must have mode 0700")
		}
	}
	f, err := os.Open(paths[2])
	if err != nil {
		return "", "", "", invalid
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Readdirnames(1); !errors.Is(err, io.EOF) {
		return "", "", "", errors.New("transfer target directory must be empty")
	}
	return paths[0], paths[1], paths[2], nil
}

func preflightPostgresTransfer(ctx context.Context, args []string, out io.Writer) error {
	if dispatchadmission.ProductionWorkSelected() {
		return errors.New("transfer preflight does not support exact accounting")
	}
	flags := flag.NewFlagSet("preflight-postgres-transfer", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	rehearse := flags.Bool("rehearse", false, "copy supported owners into a rolled-back transaction")
	sourcePath := flags.String("config", "", "source configuration")
	targetPath := flags.String("target-config", "", "target migration configuration")
	backup := flags.String("backup", "", "source backup directory")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *sourcePath == "" || *targetPath == "" || *backup == "" {
		return errors.New("preflight-postgres-transfer requires -config, -backup and -target-config")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	source, raw, err := loadRecoveryConfig(*sourcePath, false)
	if err != nil {
		return errors.New("invalid or insecure transfer source configuration")
	}
	target, _, err := loadRecoveryConfig(*targetPath, false)
	if err != nil {
		return errors.New("invalid or insecure transfer target configuration")
	}
	backend, err := source.Storage.Selected()
	if err != nil || backend != "surrealdb" || target.Storage.Backend != "postgresql" {
		return errors.New("transfer requires SurrealDB source and PostgreSQL target")
	}
	if !sameRecoveryPolicy(source, target) {
		return errors.New("transfer application policy mismatch")
	}
	dir, archive, destination, err := transferDirectories(source.Server.DataDir, *backup, target.Server.DataDir)
	if err != nil {
		return err
	}
	release, err := store.LockOfflineSource(dir)
	if err != nil {
		return err
	}
	defer release()

	m, err := recovery.VerifyContext(ctx, archive, recovery.Options{Config: raw, DataDir: dir, PhebsVersion: version})
	if err != nil || m.Schema != recovery.ManifestSchema {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("transfer requires a verified current SurrealDB backup matching the source configuration and binaries")
	}
	cfg, err := target.Storage.ResolveServer()
	if err != nil {
		return errors.New("invalid transfer target connection configuration")
	}
	checked, err := postgres.InspectTransferTarget(ctx, cfg)
	if err != nil {
		return err
	}
	report := transferPreflight{
		Operation: "preflight", SourceSchema: m.Schema, Manifest: m.ManifestSHA256, Database: m.Inventory[0].SHA256, Artifacts: len(m.Inventory), Target: checked,
	}
	if *rehearse {
		report.Operation = "rehearse-rollback"
		report.Pending = []string{"service catalogs and tombstones", "evidence, proofs and pins", "typed intents", "artifact installation", "cutover and rebuild"}
		report.Excluded = []string{"typed jobs and requests", "generation schedules", "derived publication pointers", "worker leases"}
		err := recovery.WithTransferSource(ctx, dir, destination, m, func(db *store.Surreal) error {
			owners, err := postgres.RehearseTransfer(ctx, cfg, checked, db, m.CreatedAt)
			report.Owners = owners
			return err
		})
		if err != nil {
			return err
		}
	}
	return json.NewEncoder(out).Encode(report)
}
