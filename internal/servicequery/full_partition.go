//go:build linux && phebs_p6_full

package servicequery

import (
	"strings"

	"github.com/sourcegraph/zoekt/query"

	"github.com/bmeddeb/phebs/internal/repopath"
)

// FullPartition binds a verified native query receipt to the full P6B
// experiment's partition root. The caller pins the segmented V3 runtime and
// verifies the partition members for the same HEAD. The receipt schema is
// shared across catalog backends, so it cannot establish either fact alone.
// Source is the repository source manifest digest, including its prefix.
// Root is the bare lowercase SHA-256 digest of the partition manifest.
func FullPartition(a Authority, repo, key, commit, source, expr, root string, paths []string) (Authority, error) {
	if err := ValidateAuthority(a); err != nil {
		return Authority{}, err
	}
	if a.Repository != repo || a.ServiceKey != key || a.RevisionCommit != commit ||
		a.RepositorySourceGeneration != source || len(paths) != a.PathCount {
		return Authority{}, invalidf("native query does not match the selected repository, service or source")
	}
	if len(expr) > MaxExpressionBytes || !validText(expr) || a.ExpressionDigest != expressionDigest(expr) {
		return Authority{}, invalidf("native service expression mismatch")
	}
	if _, err := query.Parse(expr); err != nil {
		return Authority{}, invalidWrap("native service expression", err)
	}
	total := 0
	for i, path := range paths {
		if len(path) > a.PathBytes-total || repopath.Validate(path) != nil || i > 0 && paths[i-1] >= path {
			return Authority{}, invalidf("invalid native placement")
		}
		total += len(path)
	}
	placements, err := pathDigest(paths)
	if err != nil || placements != a.PathDigest || total != a.PathBytes {
		return Authority{}, invalidf("native service paths mismatch")
	}
	_, size, err := compilePaths(paths)
	if err != nil || size != a.PredicateBytes {
		return Authority{}, invalidf("native service predicate mismatch")
	}
	generation := "sha256:" + root
	if !validDigest(generation) || root != strings.ToLower(root) || generation == a.RepositorySearchGeneration {
		return Authority{}, invalidf("invalid partition manifest digest")
	}
	a.TopologyPolicy, a.RepositorySearchGeneration = PartitionTopology, generation
	a.Digest, err = authorityDigest(a)
	if err != nil {
		return Authority{}, err
	}
	// This additionally requires a current service, HEAD selector and
	// branch, and coincident active and current catalog generations.
	if err := ValidatePartitionAuthority(a); err != nil {
		return Authority{}, err
	}
	return a, nil
}
