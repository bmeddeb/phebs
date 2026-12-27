package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/bmeddeb/phebs/internal/reponame"
)

const (
	ManagedRevisionsFile     = "managed-revisions.json"
	MaxManagedRevisionsBytes = 4 << 20
)

var ErrManagedRevisionsCapacity = errors.New("managed revisions exceed the installation limit")

type managedDocument struct {
	Version   int               `json:"version"`
	Revisions RevisionAllowlist `json:"revisions"`
}

// EncodeManagedRevisions produces a canonical document. A repository without
// additional revisions has no entry, even while the operator delegates it.
func EncodeManagedRevisions(refs RevisionAllowlist) ([]byte, error) {
	if refs == nil {
		refs = RevisionAllowlist{}
	}
	for repo, mappings := range refs {
		if err := reponame.Validate(repo); err != nil {
			return nil, err
		}
		if err := ValidateRevisionMappings(repo, mappings); err != nil {
			return nil, err
		}
	}
	raw, err := json.Marshal(managedDocument{Version: 1, Revisions: refs})
	if err != nil {
		return nil, fmt.Errorf("encode managed revisions: %w", err)
	}
	if len(raw) > MaxManagedRevisionsBytes {
		return nil, ErrManagedRevisionsCapacity
	}
	return raw, nil
}

// DecodeManagedRevisions admits only the exact format written by the server.
// Canonical comparison also rejects duplicate keys and unknown fields.
func DecodeManagedRevisions(raw []byte) (RevisionAllowlist, error) {
	var doc managedDocument
	if len(raw) > MaxManagedRevisionsBytes || json.Unmarshal(raw, &doc) != nil || doc.Version != 1 || doc.Revisions == nil {
		return nil, errors.New("invalid managed revision document")
	}
	want, err := EncodeManagedRevisions(doc.Revisions)
	if err != nil || !bytes.Equal(raw, want) {
		return nil, errors.New("invalid managed revision mappings")
	}
	return doc.Revisions, nil
}

// ReadManagedRevisionBytes returns nil only for a missing file. Backups and
// startup apply the same custody, size and format checks.
func ReadManagedRevisionBytes(dataDir string) ([]byte, error) {
	raw, _, err := ReadManagedRevisions(dataDir)
	return raw, err
}

func ReadManagedRevisions(dataDir string) ([]byte, RevisionAllowlist, error) {
	raw, err := readManagedFile(dataDir, ManagedRevisionsFile, MaxManagedRevisionsBytes)
	if err != nil || raw == nil {
		return nil, nil, err
	}
	refs, err := DecodeManagedRevisions(raw)
	if err != nil {
		return nil, nil, err
	}
	return raw, refs, nil
}

func readManagedFile(dataDir, name string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(filepath.Join(dataDir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open managed configuration: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > limit {
		return nil, errors.New("managed configuration requires a private regular file within the size limit")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read managed configuration: %w", err)
	}
	return raw, nil
}
