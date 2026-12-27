package servicequery

import (
	"slices"

	"github.com/sourcegraph/zoekt/query"

	"github.com/bmeddeb/phebs/internal/repopath"
	"github.com/bmeddeb/phebs/internal/repositoryindex"
	"github.com/bmeddeb/phebs/internal/servicecatalog"
)

// PartitionTopology is exclusive to the bounded P6B experiment. Neither
// Prepare nor persisted direct cursors accept this authority.
const PartitionTopology = "phebs-path-buckets-v1"

// PartitionScope binds a current operator catalog to a verified partition
// root. The caller holds that root and has verified every physical member.
// Keep this type separate from direct runtime scope and reader selection.
type PartitionScope struct{ prepared PreparedScope }

func PreparePartition(s Scope, source repositoryindex.SourceManifest, root string) (PartitionScope, error) {
	if err := repositoryindex.ValidateSourceManifest(source); err != nil {
		return PartitionScope{}, err
	}
	if !validDigest(root) || s.State.ActiveSearchGeneration != root || s.State.Status != servicecatalog.StatusCurrent ||
		s.CurrentCatalog.GenerationDigest != s.ActiveCatalog.GenerationDigest || s.CurrentCatalog.SourceCommit != source.Revisions[0].Commit {
		return PartitionScope{}, invalidf("partition service generation mismatch")
	}
	s.Search = repositoryindex.SearchManifest{Repository: source.Repository, Revisions: source.Revisions,
		SourceGenerationDigest: source.Digest, Digest: root, TopologyPolicy: PartitionTopology}
	resolved, err := validateScope(s, PartitionTopology)
	if err != nil {
		return PartitionScope{}, err
	}
	return PartitionScope{PreparedScope{resolved: resolved, valid: true}}, nil
}

// Bind derives the worker predicates and the final receipt from the same
// placement snapshot. As on the direct service endpoint, only HEAD is used.
func (s PartitionScope) Bind(expression string) (Authority, []string, error) {
	c, err := Compile(Request{Expression: expression, RevisionSelector: "HEAD", Scopes: []PreparedScope{s.prepared}})
	if err != nil {
		return Authority{}, nil, err
	}
	return c.Authority, slices.Clone(s.prepared.resolved.paths), nil
}

// PartitionPaths reconstructs the exact prefix predicate before scoring.
func PartitionPaths(paths []string) (query.Q, error) {
	if len(paths) == 0 || len(paths) > servicecatalog.MaxServicePaths {
		return nil, invalidf("partition path count")
	}
	total := 0
	for _, p := range paths {
		total += len(p)
		if total > servicecatalog.MaxServicePathBytes || repopath.Validate(p) != nil {
			return nil, invalidf("invalid partition path")
		}
	}
	q, _, err := compilePaths(paths)
	return q, err
}

func ValidatePartitionAuthority(a Authority) error {
	if a.Status != servicecatalog.StatusCurrent || a.RevisionSelector != "HEAD" || a.RevisionBranch != "HEAD" || a.CurrentCatalogGeneration != a.ActiveCatalogGeneration {
		return invalidf("partition authority must name the current HEAD")
	}
	return validateTopology(a, PartitionTopology)
}
