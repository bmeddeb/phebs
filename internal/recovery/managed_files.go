package recovery

import (
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/bmeddeb/phebs/internal/config"
)

// Preserve the six required entries and the existing revisions-only wire
// format. Append only present managed files, in this order on both backends.
// The server's readers enforce the same custody and format rules on restore.
const baseArtifactCount = 6

var managedFiles = [...]struct {
	name  string
	limit int64
	read  func(string) ([]byte, error)
}{
	{config.ManagedRevisionsFile, config.MaxManagedRevisionsBytes, config.ReadManagedRevisionBytes},
	{config.ManagedConnectionsFile, config.MaxManagedConnectionsBytes, config.ReadManagedConnectionBytes},
}

type managedContents [len(managedFiles)][]byte

func readManagedFiles(dir string) (managedContents, error) {
	var data managedContents
	for i, file := range managedFiles {
		raw, err := file.read(dir)
		if err != nil {
			return managedContents{}, err
		}
		data[i] = raw
	}
	return data, nil
}

func (data managedContents) artifacts() []Artifact {
	var out []Artifact
	for i, raw := range data {
		if raw != nil {
			out = append(out, Artifact{
				Path: managedFiles[i].name, Classification: "precious", MediaType: "application/json",
				Size: int64(len(raw)), SHA256: digestBytes(raw),
			})
		}
	}
	return out
}

func validManagedInventory(m Manifest) bool {
	if len(m.Inventory) == baseArtifactCount {
		return true
	}
	if m.Schema != ManifestSchema || len(m.Inventory) < baseArtifactCount {
		return false
	}
	extra := m.Inventory[baseArtifactCount:]
	for _, file := range managedFiles {
		if len(extra) == 0 || extra[0].Path != file.name {
			continue
		}
		a := extra[0]
		if a.Classification != "precious" || a.MediaType != "application/json" ||
			a.Size <= 0 || a.Size > file.limit || !validSHA256(a.SHA256) {
			return false
		}
		extra = extra[1:]
	}
	return len(extra) == 0
}

// Keep the exact verified bytes until installation. Neither file can be
// introduced or substituted between preflight and extraction.
func verifiedManagedFiles(dir string, inventory []Artifact) (managedContents, error) {
	data, err := readManagedFiles(dir)
	if err != nil {
		return managedContents{}, err
	}
	if len(inventory) < baseArtifactCount || !slices.Equal(data.artifacts(), inventory[baseArtifactCount:]) {
		return managedContents{}, errors.New("managed files differ from backup inventory")
	}
	return data, nil
}

// Called under the same exclusive backup lock as the database export.
func captureManagedFiles(dir, stage string) (managedContents, error) {
	data, err := readManagedFiles(dir)
	if err != nil {
		return managedContents{}, err
	}
	if err := data.install(stage); err != nil {
		return managedContents{}, err
	}
	return data, nil
}

func (data managedContents) install(dir string) error {
	written := false
	for i, file := range managedFiles {
		path := filepath.Join(dir, file.name)
		if data[i] == nil {
			if err := requireAbsent(path, file.name); err != nil {
				return err
			}
			continue
		}
		f, err := os.OpenFile(path, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if _, err := f.Write(data[i]); err != nil {
			return errors.Join(err, f.Close())
		}
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			return err
		}
		written = true
	}
	if written {
		return syncDirectory(dir)
	}
	return nil
}
