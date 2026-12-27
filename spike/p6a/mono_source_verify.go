package p6a

import (
	"cmp"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"reflect"
	"slices"
	"strings"

	"github.com/sourcegraph/zoekt/ignore"

	"github.com/bmeddeb/phebs/internal/gitobj"
	"github.com/bmeddeb/phebs/internal/repopath"
	"github.com/bmeddeb/phebs/internal/repositoryindex"
)

func (in monoInput) digest() string {
	in.Digest = ""
	h := sha256.New()
	_, _ = h.Write([]byte("phebs-bucket-input-v1\x00" + monoPartitionPolicy + "\x00"))
	if err := json.NewEncoder(h).Encode(in); err != nil {
		return ""
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Equal content only makes a bucket a candidate for reuse. The full
// digest also binds its source root, revision metadata and desired commits.
func (in monoInput) contents() string {
	in.Source.Head, in.Source.Commits, in.Revisions = "", nil, nil
	in.SourceDigest, in.ContentDigest = "", ""
	return in.digest()
}

func monoEntryOrder(a, b monoEntry) int {
	return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Mode, b.Mode),
		strings.Compare(a.Kind, b.Kind), strings.Compare(a.ObjectID, b.ObjectID))
}

func (e monoEntry) validBlob() bool {
	if e.Schema != repositoryindex.SourceMemberSchema || repopath.Validate(e.Path) != nil ||
		!gitobj.IsObjectID(e.ObjectID) || e.DeclaredBytes < 0 || e.TooLarge != (e.DeclaredBytes > monoFileLimit) {
		return false
	}
	switch e.Kind {
	case "regular":
		if e.Mode != "100644" && e.Mode != "100755" {
			return false
		}
	case "symlink":
		if e.Mode != "120000" {
			return false
		}
	case "gitlink":
		return e.Mode == "160000" && e.DeclaredBytes == 0 && len(e.Content) == 0 && len(e.Branches) == 0
	default:
		return false
	}
	if e.Path != ignore.IgnoreFile && (len(e.Branches) == 0 || e.TooLarge) {
		return len(e.Content) == 0
	}
	if int64(len(e.Content)) != e.DeclaredBytes {
		return false
	}
	// Verify transported bytes using the mirror's Git object format.
	var h hash.Hash
	if len(e.ObjectID) == 2*sha1.Size {
		h = sha1.New()
	} else {
		h = sha256.New()
	}
	_, _ = fmt.Fprintf(h, "blob %d\x00", len(e.Content))
	_, _ = h.Write(e.Content)
	return hex.EncodeToString(h.Sum(nil)) == e.ObjectID
}

// A worker validates independently before giving any input to the builder.
// The source owner also checks omissions and exclusions across buckets.
func validateMonoInput(in monoInput) error {
	revs, err := monoRevisions(in.Source)
	if err != nil || !slices.Equal(revs, in.Revisions) || in.Count < 2 || in.Count > 16 ||
		in.Index < 0 || in.Index >= in.Count || len(in.Entries) > monoMaxBucketEntries ||
		!strings.HasPrefix(in.SourceDigest, "sha256:") || len(in.SourceDigest) != len("sha256:")+64 ||
		!gitobj.IsObjectID(strings.TrimPrefix(in.SourceDigest, "sha256:")) {
		return errMonoSource
	}
	left := monoMaxBucketBytes
	seen := make([]bool, len(revs))
	for k, e := range in.Entries {
		left -= len(e.Content)
		if left < 0 || !e.validBlob() || monoBucket(e.Path, in.Count) != in.Index ||
			len(e.Revisions) == 0 || !slices.IsSorted(e.Revisions) ||
			(k > 0 && monoEntryOrder(in.Entries[k-1], e) >= 0) {
			return errMonoSource
		}
		if k == 0 || in.Entries[k-1].Path != e.Path {
			clear(seen)
		}
		branch := 0
		for _, j := range e.Revisions {
			if j < 0 || j >= len(revs) || seen[j] {
				return errMonoSource
			}
			seen[j] = true
			if branch < len(e.Branches) && e.Branches[branch] == revs[j].Branch {
				branch++
			}
		}
		if branch != len(e.Branches) {
			return errMonoSource
		}
	}
	if in.Digest == "" || in.ContentDigest == "" || in.ContentDigest != in.contents() || in.Digest != in.digest() {
		return errMonoSource
	}
	// Reserve room in the RPC envelope for the assignment and publication.
	_, err = rpcEncode(in, rpcRequestLimit-(32<<10))
	return err
}

func validateMonoPlan(p monoPlan) error {
	m := p.Manifest
	if len(p.Buckets) < 2 || len(p.Buckets) > 16 || m.OwnerCount > monoMaxEntries ||
		repositoryindex.ValidateSourceManifest(m) != nil || m.Digest != p.Digest ||
		m.Repository != p.Source.Repo || !slices.Equal(m.Revisions, p.Revisions) {
		return errMonoSource
	}
	entries := make([]monoEntry, 0, m.OwnerCount)
	for i, b := range p.Buckets {
		if b.Index != i || b.Count != len(p.Buckets) || b.SourceDigest != p.Digest ||
			!reflect.DeepEqual(b.Source, p.Source) || !slices.Equal(b.Revisions, p.Revisions) ||
			len(entries)+len(b.Entries) > m.OwnerCount || validateMonoInput(b) != nil {
			return errMonoSource
		}
		entries = append(entries, b.Entries...)
	}
	if len(entries) != m.OwnerCount {
		return errMonoSource
	}
	match, err := p.ignores()
	if err != nil {
		return err
	}
	// Reconstruct the canonical ordered census, including every excluded
	// entry, then check each original member independently. Matching counts
	// alone cannot detect a dropped owner replaced by a different object.
	slices.SortFunc(entries, monoEntryOrder)
	for _, member := range m.Members {
		if member.RecordCount > len(entries) {
			return errMonoSource
		}
		h := sha256.New()
		enc := json.NewEncoder(h)
		for _, e := range entries[:member.RecordCount] {
			if !slices.Equal(e.Branches, p.branches(e, match)) || enc.Encode(e.SourceRecord) != nil {
				return errMonoSource
			}
		}
		if member.Digest != "sha256:"+hex.EncodeToString(h.Sum(nil)) {
			return errMonoSource
		}
		entries = entries[member.RecordCount:]
	}
	return nil
}
