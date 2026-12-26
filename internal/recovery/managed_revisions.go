package recovery

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/bmeddeb/phebs/internal/config"
)

// Managed revisions are optional precious state, independent of the operator's
// YAML digest. Both backends append this one artifact after their existing
// six entries. No file means exactly the old inventory and manifest.
const baseArtifactCount = 6

func managedArtifact(data []byte) Artifact {
	if data == nil {
		return Artifact{}
	}
	return Artifact{
		Path: config.ManagedRevisionsFile, Classification: "precious", MediaType: "application/json",
		Size: int64(len(data)), SHA256: digestBytes(data),
	}
}

func validManagedInventory(m Manifest) bool {
	if len(m.Inventory) == baseArtifactCount {
		return true
	}
	if m.Schema != ManifestSchema || len(m.Inventory) != baseArtifactCount+1 {
		return false
	}
	a := m.Inventory[baseArtifactCount]
	return a.Path == config.ManagedRevisionsFile && a.Classification == "precious" &&
		a.MediaType == "application/json" && a.Size > 0 && a.Size <= config.MaxManagedRevisionsBytes &&
		validSHA256(a.SHA256)
}

// Keep the exact verified bytes until installation. In particular, an archive
// with no declared file cannot pick one up between preflight and extraction.
func verifiedManagedRevisions(dir string, inventory []Artifact) ([]byte, error) {
	data, err := config.ReadManagedRevisionBytes(dir)
	if err != nil {
		return nil, err
	}
	if len(inventory) == baseArtifactCount && data == nil ||
		len(inventory) == baseArtifactCount+1 && data != nil && managedArtifact(data) == inventory[baseArtifactCount] {
		return data, nil
	}
	return nil, errors.New("managed revisions differ from backup inventory")
}

// Called under the same exclusive backup lock as the database export.
func captureManagedRevisions(dir, stage string) (Artifact, error) {
	data, err := config.ReadManagedRevisionBytes(dir)
	if err != nil {
		return Artifact{}, err
	}
	if err := installManagedRevisions(stage, data); err != nil {
		return Artifact{}, err
	}
	return managedArtifact(data), nil
}

func installManagedRevisions(dir string, data []byte) error {
	path := filepath.Join(dir, config.ManagedRevisionsFile)
	if data == nil {
		return requireAbsent(path, "managed revisions")
	}
	f, err := os.OpenFile(path, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return syncDirectory(dir)
}
