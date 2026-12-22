//go:build linux && phebs_combined_scale_native

package t421

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/bmeddeb/phebs/internal/config"
	"github.com/bmeddeb/phebs/internal/servicecatalog"
	"gopkg.in/yaml.v3"
)

func (run *combinedScaleRun) epochConfig(index int, logical string) (string, error) {
	raw, _, err := epochConfigBytesParsed(run.plan, ExecutionEpochConfig{
		Epoch: uint64(index + 1), LogicalRevision: logical, CatalogPath: run.catalogs[logical],
		Repository: run.repository, Listen: run.listen, APIKey: run.apiKey, DataRoot: run.dataRoot,
	}, run.bare)
	if err != nil {
		return "", fmt.Errorf("frozen epoch config: %w", err)
	}
	if run.request.Mode == "continuous" {
		raw, err = combinedCommittedConfig(raw, run.repository, run.catalogPath())
		if err != nil {
			return "", err
		}
	}
	if run.request.PackageDefault == "off" {
		// The frozen config has no release_selection key; adding the
		// operator's off switch keeps exactly the plan's extraction domains.
		raw = append(raw, []byte("release_selection:\n  package_default: \"off\"\n")...)
	}
	configPath := filepath.Join(run.request.Work, fmt.Sprintf("config-%d.yaml", index+1))
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		return "", err
	}
	return configPath, nil
}

// A single process cannot change the configured operator version per epoch.
// The committed kind selects a normalized projection by indexed HEAD. Keep
// the same watched connection, data root, diagnostics and package selection.
func combinedCommittedConfig(raw []byte, repository, path string) ([]byte, error) {
	want, err := config.ParseLiteral(raw)
	if err != nil {
		return nil, err
	}
	selection, ok := want.ServiceCatalogs[repository]
	if !ok || selection.Kind != servicecatalog.AuthorityOperator || len(want.ServiceCatalogs) != 1 {
		return nil, errors.New("expected a single operator catalog")
	}
	selection.Kind, selection.Version, selection.Path = servicecatalog.AuthorityCommitted, "", path
	want.ServiceCatalogs[repository] = selection
	var values map[string]any
	if err := yaml.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	values["service_catalogs"] = want.ServiceCatalogs
	encoded, err := yaml.Marshal(values)
	if err != nil {
		return nil, err
	}
	got, err := config.ParseLiteral(encoded)
	if err != nil || !reflect.DeepEqual(got, want) {
		return nil, errors.New("continuous config differs outside catalog binding")
	}
	return encoded, nil
}

func (run *combinedScaleRun) catalogPath() string {
	return filepath.Join(run.request.Work, "catalogs", "current.json")
}

func (run *combinedScaleRun) installCatalog(logical, commit string) error {
	raw, err := os.ReadFile(run.catalogs[logical])
	if err != nil {
		return err
	}
	var catalog servicecatalog.Catalog
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return err
	}
	catalog.Authority.Kind, catalog.Authority.Version = servicecatalog.AuthorityCommitted, commit
	if err := servicecatalog.ValidateAuthority(catalog.Authority); err != nil {
		return err
	}
	raw, err = json.Marshal(catalog)
	if err != nil {
		return err
	}
	path := run.catalogPath()
	if err := os.WriteFile(path+".next", raw, 0600); err != nil {
		return err
	}
	return os.Rename(path+".next", path)
}

// A generation seen in an earlier epoch must never contribute a report,
// including when the corpus returns to its previous contents.
type combinedEpochLog struct {
	path   string
	offset int64
}

func (log combinedEpochLog) open() (*os.File, error) {
	f, err := os.Open(log.path)
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(log.offset, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (server *combinedScaleServer) nextEpoch() error {
	info, err := os.Stat(server.log.path)
	if err != nil {
		return err
	}
	server.log.offset = info.Size()
	s := server.sampler
	s.mu.Lock()
	s.tree, s.server, s.available = 0, 0, ^uint64(0)
	s.mu.Unlock()
	return nil
}

func TestCombinedScaleContinuousEpoch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.log")
	if err := os.WriteFile(path, []byte("earlier\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &combinedScaleServer{log: combinedEpochLog{path: path}, sampler: newCombinedScaleSampler(1)}
	s.sampler.tree, s.sampler.server, s.sampler.available = 100, 50, 12
	if err := s.nextEpoch(); err != nil {
		t.Fatal(err)
	}
	if tree, rss, avail := s.sampler.peaks(); tree != 0 || rss != 0 || avail != 0 {
		t.Fatal("prior samples leaked")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("current\n")
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	input, err := s.log.open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	raw, err := io.ReadAll(input)
	if err != nil || string(raw) != "current\n" {
		t.Fatalf("current epoch log %q: %v", raw, err)
	}
}

func TestCombinedScaleSearchTrace(t *testing.T) {
	var trace combinedSearchTrace
	for i := range 60 {
		trace.record(combinedSearchProbe{StartSeconds: float64(i), Outcome: "warming"})
	}
	trace.record(combinedSearchProbe{Outcome: "current"})
	if len(trace.Probes) != 32 || trace.Omitted != 29 || trace.Probes[30].StartSeconds != 30 || trace.Probes[31].Outcome != "current" {
		t.Fatal("unbounded or missing samples")
	}
}

func TestCombinedScaleCommittedProjection(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "catalogs"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "b.json")
	run := combinedScaleRun{request: combinedScaleRequest{Work: dir}, catalogs: map[string]string{"b": path}}
	catalog := servicecatalog.Catalog{
		Authority: servicecatalog.Authority{Kind: servicecatalog.AuthorityOperator, ID: combinedAuthorityID, Version: combinedAuthorityB},
		Services:  []servicecatalog.Service{{Key: "example", DisplayName: "example-b"}},
	}
	raw, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	const commit = "0123456789012345678901234567890123456789"
	if err := run.installCatalog("b", commit); err != nil {
		t.Fatal(err)
	}
	if err := run.installCatalog("b", "invalid"); err == nil {
		t.Fatal("invalid commit replaced projection")
	}
	installed, err := os.ReadFile(run.catalogPath())
	if err != nil {
		t.Fatal(err)
	}
	catalog.Authority.Kind, catalog.Authority.Version = servicecatalog.AuthorityCommitted, commit
	var got servicecatalog.Catalog
	if err := json.Unmarshal(installed, &got); err != nil || !reflect.DeepEqual(got, catalog) {
		t.Fatalf("projection changed catalog: %v", err)
	}
}
