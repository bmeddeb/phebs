package indexer

import (
	"context"
	"errors"
	"os"

	"github.com/bmeddeb/phebs/internal/focusedindex"
	"github.com/bmeddeb/phebs/internal/repositoryindex"
	"github.com/bmeddeb/phebs/internal/store"
)

// resetStage discards a delta attempt's private stage. Seeded entries are
// symbolic links or hard links, so removal never writes a published inode.
func resetStage(stageDir string) error {
	if err := os.RemoveAll(stageDir); err != nil {
		return err
	}
	return os.Mkdir(stageDir, 0o700)
}

// buildSourceGeneration applies the commit delta to the current generation's
// source manifest when one exists with the same revision shape (PHEBS-63),
// and otherwise, or on any refusal, performs the full streamed census. Both
// paths produce byte-identical source generations.
func (ix *Indexer) buildSourceGeneration(
	ctx context.Context,
	repositoryDir, stageDir, indexDir, repository string,
	revisions []store.IndexedRevision,
	delta *focusedindex.WholeDeltaSeed,
	allowIncremental bool,
) (repositoryindex.SourceManifest, error) {
	var priorDir string
	var prior repositoryindex.SourceManifest
	available := false
	// Forced rebuilds and the frozen T42 semantic accounting keep the full
	// streamed census.
	switch {
	case allowIncremental && delta != nil:
		priorDir, prior, _ = delta.PriorSource()
		available = true
	case allowIncremental:
		var err error
		priorDir, prior, available, err = focusedindex.CurrentSearchSource(ctx, indexDir, repository)
		if err != nil {
			ix.verbosef("index %s: prior source unavailable, full census: %v", repository, err)
			available = false
		}
	}
	if available {
		manifest, err := repositoryindex.BuildSourceGenerationIncremental(
			ctx, repositoryDir, stageDir, repository, revisions, priorDir, prior,
		)
		if err == nil {
			ix.verbosef("index %s: incremental source census reused %s", repository, prior.Digest)
			return manifest, nil
		}
		if ctx.Err() != nil {
			return repositoryindex.SourceManifest{}, err
		}
		ix.verbosef("index %s: incremental census refused, full census: %v", repository, err)
		if err := os.RemoveAll(stageDir); err != nil {
			return repositoryindex.SourceManifest{}, err
		}
	}
	return repositoryindex.BuildSourceGeneration(
		ctx, repositoryDir, stageDir, repository, revisions,
	)
}

// reportDeltaRefusal records why a delta was abandoned for a full build. A
// current generation that no longer matches its manifest is always logged:
// it is at-rest corruption the full build replaces, not a routine fallback.
func (ix *Indexer) reportDeltaRefusal(repository, what string, err error) {
	if errors.Is(err, focusedindex.ErrInheritedCorrupt) {
		ix.logger().Printf("index %s: %s, full build: %v", repository, what, err)
		return
	}
	ix.verbosef("index %s: %s, full build: %v", repository, what, err)
}
