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
	Relationships []string                           `json:"verified_relationships,omitempty"`
	Rebuild       []string                           `json:"rebuild,omitempty"`
	Pending       []string                           `json:"pending,omitempty"`
	Excluded      []string                           `json:"excluded,omitempty"`
	Owners        map[string]postgres.TransferTotals `json:"owners,omitempty"`
	Operation     string                             `json:"operation"`
	SourceSchema  string                             `json:"source_schema"`
	Manifest      string                             `json:"manifest_sha256"`
	Database      string                             `json:"database_sha256"`
	Artifacts     int                                `json:"artifacts"`
	Target        postgres.TransferTarget            `json:"target"`
}

// Resolve aliases before checking for nested targets. Preflight never creates
// a directory, starts a child, or opens the source database.
func transferDirectories(source, backup, target string, rollback bool) (string, string, string, error) {
	paths := []string{source, backup, target}
	invalid := errors.New("transfer requires separate existing source, backup and target directories")
	for i, raw := range paths {
		abs, err := filepath.Abs(raw)
		if err != nil || raw == "" {
			return "", "", "", invalid
		}
		info, err := os.Lstat(abs)
		// Publication removes the empty target just before exclusive rename.
		// Rollback must also work after a crash between these two syscalls.
		var dir string
		if rollback && i == 2 && errors.Is(err, os.ErrNotExist) {
			var parent string
			parent, err = filepath.EvalSymlinks(filepath.Dir(abs))
			dir = filepath.Join(parent, filepath.Base(abs))
		} else {
			if err != nil || !info.IsDir() {
				return "", "", "", invalid
			}
			if i == 2 && info.Mode().Perm() != 0700 {
				return "", "", "", errors.New("transfer target directory must have mode 0700")
			}
			dir, err = filepath.EvalSymlinks(abs)
		}
		if err != nil || dir == string(os.PathSeparator) {
			return "", "", "", invalid
		}
		for _, prior := range paths[:i] {
			if dir == prior || strings.HasPrefix(dir, prior+string(os.PathSeparator)) || strings.HasPrefix(prior, dir+string(os.PathSeparator)) {
				return "", "", "", invalid
			}
		}
		paths[i] = dir
	}
	if rollback {
		return paths[0], paths[1], paths[2], nil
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
	return runPostgresTransfer(ctx, args, out, false)
}

func runPostgresTransfer(ctx context.Context, args []string, out io.Writer, durable bool) error {
	if dispatchadmission.ProductionWorkSelected() {
		return errors.New("offline transfer does not support exact accounting")
	}
	flags := flag.NewFlagSet("preflight-postgres-transfer", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var rehearse, rollback bool
	var manifest, installation string
	if durable {
		flags.BoolVar(&rollback, "rollback", false, "quarantine this transfer and release the original before first PostgreSQL admission")
		flags.StringVar(&manifest, "manifest", "", "verified v9 digest")
		flags.StringVar(&installation, "installation", "", "preflight target identity")
	} else {
		flags.BoolVar(&rehearse, "rehearse", false, "compare all owners and roll back")
	}
	sourcePath := flags.String("config", "", "source configuration")
	targetPath := flags.String("target-config", "", "target migration configuration")
	backup := flags.String("backup", "", "source backup directory")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *sourcePath == "" || *targetPath == "" || *backup == "" {
		return errors.New("transfer requires -config, -backup and -target-config")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if durable && (installation == "" || manifest == "") {
		return errors.New("transfer-postgres requires the preflight -manifest and -installation")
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
	dir, archive, destination, err := transferDirectories(source.Server.DataDir, *backup, target.Server.DataDir, rollback)
	if err != nil {
		return err
	}
	release, err := store.LockOfflineSource(dir)
	if err != nil {
		return err
	}
	defer release()

	cfg, err := target.Storage.ResolveServer()
	if err != nil {
		return errors.New("invalid transfer target connection configuration")
	}
	binding := ""
	if durable {
		binding = "transfer:" + recovery.ConfigDigest([]byte(strings.Join([]string{dir, destination, installation, manifest, recovery.ConfigDigest(raw)}, "\x00")))
	}
	if rollback {
		if err := postgres.RollbackOffline(ctx, cfg, installation, binding, destination, func() error {
			return store.ReleaseTransferSource(dir, binding)
		}); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]string{"operation": "rolled-back", "manifest_sha256": manifest, "installation": installation})
	}
	if err := store.CheckTransferSource(dir); err != nil {
		return err
	}
	m, err := recovery.VerifyContext(ctx, archive, recovery.Options{Config: raw, DataDir: dir, PhebsVersion: version})
	if err != nil || m.Schema != recovery.ManifestSchema {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("transfer requires a verified current SurrealDB backup matching the source configuration and binaries")
	}
	checked, err := postgres.InspectTransferTarget(ctx, cfg)
	if err != nil {
		return err
	}
	report := transferPreflight{
		Operation: "preflight", SourceSchema: m.Schema, Manifest: m.ManifestSHA256, Database: m.Inventory[0].SHA256, Artifacts: len(m.Inventory), Target: checked,
	}
	if durable && (manifest != m.ManifestSHA256 || installation != checked.Installation) {
		return errors.New("transfer preflight identity changed")
	}
	if rehearse || durable {
		report.Operation = "rehearse-rollback"
		report.Pending = []string{"cutover", "rebuild"}
		if durable {
			report.Operation = "transferred"
			report.Pending = []string{"rebuild"}
		}
		report.Excluded = []string{"typed jobs and requests", "generation schedules and workspaces", "derived publication pointers", "worker leases", "unselected V3 state revisions"}
		report.Rebuild = []string{"candidate manifests", "resolver catalogs", "caller maps", "extraction roots", "typed navigation after profile revalidation"}
		report.Relationships = []string{"API key owners", "repository connections and grants", "evidence accounting and pins", "proof run membership", "catalog members and service runtime selections"}
		report.Owners, err = recovery.TransferPostgres(ctx, dir, archive, destination, m, cfg, checked, binding)
		if err != nil {
			return err
		}
	}
	return json.NewEncoder(out).Encode(report)
}
