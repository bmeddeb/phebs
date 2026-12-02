package repositoryindex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/bmeddeb/phebs/internal/dispatchadmission"
	"github.com/bmeddeb/phebs/internal/gitobj"
	"github.com/bmeddeb/phebs/internal/store"
)

// MaxIncrementalChanges bounds the per-revision diff the incremental census
// holds in memory. Larger moves take the full streamed census.
const MaxIncrementalChanges = 1 << 18

// ErrIncrementalRefused marks a prior generation the incremental census
// cannot extend; callers fall back to BuildSourceGeneration.
var ErrIncrementalRefused = errors.New("incremental source census refused")

type treeSide struct {
	mode, objectID string
}

type treeChange struct {
	path     string
	old, new *treeSide
}

// BuildSourceGenerationIncremental produces the source generation that
// BuildSourceGeneration would produce for revisions, without listing every
// tree (PHEBS-63). It streams the prior generation's validated owner
// records, replaces each changed revision's placements with
// `git diff-tree -r` between the prior and new commit, and re-emits through
// the same accumulator, so member names, member bytes, per-revision digests
// and the root digest are byte-identical to a full census. Every diff's old
// side must match the prior placement exactly, and every unchanged
// revision's recomputed digest must equal the prior's; any disagreement,
// unsupported entry, or oversized delta refuses with ErrIncrementalRefused.
//
// Source members themselves cannot be reused by name: their names embed the
// revision-set digest and their boundaries are record counts, so one
// inserted path shifts every later member.
func BuildSourceGenerationIncremental(
	ctx context.Context,
	repositoryDir, stageDir, repository string,
	revisions []store.IndexedRevision,
	priorDir string,
	prior SourceManifest,
) (SourceManifest, error) {
	if err := validateRevisions(revisions); err != nil {
		return SourceManifest{}, err
	}
	if dispatchadmission.ProductionSemanticSelected() {
		// Frozen T42 accounting counts the streamed ls-tree census exactly.
		return SourceManifest{}, refusef("semantic accounting requires the streamed census")
	}
	if err := ValidateSourceManifest(prior); err != nil {
		return SourceManifest{}, refusef("prior manifest: %v", err)
	}
	if prior.Repository != repository || prior.CensusPolicy != CensusPolicy ||
		len(prior.Revisions) != len(revisions) {
		return SourceManifest{}, refusef("prior generation shape differs")
	}
	changes := make([][]treeChange, len(revisions))
	total := 0
	for ordinal, revision := range revisions {
		was := prior.Revisions[ordinal]
		if was.Selector != revision.Selector || was.Branch != revision.Branch {
			return SourceManifest{}, refusef("revision %d selector or branch differs", ordinal)
		}
		if was.Commit == revision.Commit {
			continue
		}
		list, err := diffTree(ctx, repositoryDir, was.Commit, revision.Commit, MaxIncrementalChanges-total)
		if err != nil {
			return SourceManifest{}, err
		}
		total += len(list)
		changes[ordinal] = list
	}
	sizes, err := blobSizes(ctx, repositoryDir, revisions, changes)
	if err != nil {
		return SourceManifest{}, err
	}
	if err := os.Mkdir(stageDir, 0o700); err != nil {
		return SourceManifest{}, err
	}
	merge := incrementalMerge{
		acc:     newCensusAccumulator(stageDir, repository, revisions, nil),
		changes: changes,
		cursor:  make([]int, len(revisions)),
		sizes:   sizes,
		width:   len(revisions),
	}
	if err := validateSourceMembers(ctx, priorDir, prior, func(record SourceRecord) error {
		return merge.visit(ctx, record)
	}); err != nil {
		if errors.Is(err, ErrIncrementalRefused) {
			return SourceManifest{}, err
		}
		return SourceManifest{}, refusef("prior source members: %v", err)
	}
	if err := merge.flushGroup(ctx); err != nil {
		return SourceManifest{}, err
	}
	if err := merge.flushChangesBefore(ctx, ""); err != nil {
		return SourceManifest{}, err
	}
	for ordinal, list := range changes {
		if merge.cursor[ordinal] != len(list) {
			return SourceManifest{}, refusef("revision %d changes were not consumed", ordinal)
		}
	}
	for ordinal, revision := range revisions {
		if prior.Revisions[ordinal].Commit != revision.Commit {
			continue
		}
		got := "sha256:" + fmt.Sprintf("%x", merge.acc.sums[ordinal].Sum(nil))
		if got != prior.RevisionMembers[ordinal].Digest {
			return SourceManifest{}, refusef("unchanged revision %d digest differs from its prior", ordinal)
		}
	}
	return merge.acc.finish(stageDir)
}

type incrementalMerge struct {
	acc       *censusAccumulator
	changes   [][]treeChange
	cursor    []int
	sizes     map[string]int64
	width     int
	groupPath string
	group     map[int]treeRecord
	last      string
}

// visit receives prior owner records in key order; records for one path are
// contiguous.
func (merge *incrementalMerge) visit(ctx context.Context, record SourceRecord) error {
	if record.Path != merge.groupPath || merge.group == nil {
		if err := merge.flushGroup(ctx); err != nil {
			return err
		}
		if err := merge.flushChangesBefore(ctx, record.Path); err != nil {
			return err
		}
		merge.groupPath = record.Path
		merge.group = make(map[int]treeRecord, merge.width)
	}
	for _, ordinal := range record.Revisions {
		merge.group[ordinal] = treeRecord{
			mode: record.Mode, kind: record.Kind, objectID: record.ObjectID,
			path: record.Path, declaredBytes: record.DeclaredBytes,
		}
	}
	return nil
}

// flushChangesBefore emits paths that exist only in the change lists and sort
// before limit ("" means all remaining).
func (merge *incrementalMerge) flushChangesBefore(ctx context.Context, limit string) error {
	for {
		next := ""
		for ordinal, list := range merge.changes {
			if merge.cursor[ordinal] < len(list) {
				path := list[merge.cursor[ordinal]].path
				if next == "" || path < next {
					next = path
				}
			}
		}
		if next == "" || (limit != "" && next >= limit) {
			return nil
		}
		merge.groupPath = next
		merge.group = make(map[int]treeRecord, merge.width)
		if err := merge.flushGroup(ctx); err != nil {
			return err
		}
	}
}

// flushGroup applies every revision's change at groupPath to the prior
// placements and emits the result through the shared accumulator.
func (merge *incrementalMerge) flushGroup(ctx context.Context) error {
	if merge.group == nil {
		return nil
	}
	path := merge.groupPath
	group := merge.group
	merge.group = nil
	if merge.last != "" && path <= merge.last {
		return refusef("incremental census paths are unordered at %q", path)
	}
	merge.last = path
	for ordinal, list := range merge.changes {
		cursor := merge.cursor[ordinal]
		if cursor >= len(list) || list[cursor].path != path {
			continue
		}
		change := list[cursor]
		merge.cursor[ordinal]++
		current, present := group[ordinal]
		switch {
		case change.old == nil && present:
			return refusef("revision %d adds %q, which the prior already places", ordinal, path)
		case change.old != nil && (!present || current.mode != change.old.mode || current.objectID != change.old.objectID):
			return refusef("revision %d prior placement of %q disagrees with the diff", ordinal, path)
		}
		if change.new == nil {
			delete(group, ordinal)
			continue
		}
		record, err := merge.newRecord(path, *change.new)
		if err != nil {
			return err
		}
		group[ordinal] = record
	}
	if len(group) == 0 {
		return nil
	}
	ordinals := make([]int, 0, len(group))
	for ordinal := range group {
		ordinals = append(ordinals, ordinal)
	}
	sort.Ints(ordinals)
	placements := make([]censusPlacement, 0, len(ordinals))
	for _, ordinal := range ordinals {
		placements = append(placements, censusPlacement{ordinal: ordinal, record: group[ordinal]})
	}
	return merge.acc.addPath(ctx, placements)
}

// newRecord validates a diff's new side exactly as ls-tree output is parsed.
func (merge *incrementalMerge) newRecord(path string, side treeSide) (treeRecord, error) {
	objectType, size := "blob", "-"
	switch side.mode {
	case "160000":
		objectType = "commit"
	case "100644", "100755", "120000":
		declared, ok := merge.sizes[side.objectID]
		if !ok {
			return treeRecord{}, refusef("no size for %s", side.objectID)
		}
		size = strconv.FormatInt(declared, 10)
	default:
		return treeRecord{}, refusef("unsupported tree mode %s at %q", side.mode, path)
	}
	record, err := parseTreeRecord([]byte(side.mode + " " + objectType + " " + side.objectID + " " + size + "\t" + path))
	if err != nil {
		return treeRecord{}, refusef("%v", err)
	}
	return record, nil
}

// diffTree lists one revision's changed paths in byte order. Renames are
// reported as a delete and an add, and gitlink moves are always reported.
func diffTree(ctx context.Context, dir, from, to string, limit int) ([]treeChange, error) {
	if !gitobj.IsObjectID(from) || !gitobj.IsObjectID(to) {
		return nil, refusef("diff commits are not object IDs")
	}
	args := []string{
		"diff-tree", "-r", "-z", "--no-renames", "--no-commit-id",
		"--ignore-submodules=none", "--no-ext-diff", from, to,
	}
	raw, err := gitobj.Output(ctx, dir, maxIncrementalGitOutput, args...)
	if err != nil {
		if errors.Is(err, gitobj.ErrTooLarge) {
			return nil, refusef("diff-tree output exceeds %d bytes", maxIncrementalGitOutput)
		}
		return nil, err
	}
	byPath := make(map[string]*treeChange)
	fields := bytes.Split(raw, []byte{0})
	if len(fields) > 0 && len(fields[len(fields)-1]) == 0 {
		fields = fields[:len(fields)-1]
	}
	if len(fields)%2 != 0 {
		return nil, refusef("malformed diff-tree output")
	}
	for index := 0; index < len(fields); index += 2 {
		header := strings.Fields(strings.TrimPrefix(string(fields[index]), ":"))
		path := string(fields[index+1])
		if len(header) != 5 || !strings.HasPrefix(string(fields[index]), ":") {
			return nil, refusef("malformed diff-tree record")
		}
		change := treeChange{path: path}
		if header[0] != "000000" {
			change.old = &treeSide{mode: header[0], objectID: header[2]}
		}
		if header[1] != "000000" {
			change.new = &treeSide{mode: header[1], objectID: header[3]}
		}
		if change.old == nil && change.new == nil {
			return nil, refusef("diff-tree record has no side")
		}
		existing := byPath[path]
		switch {
		case existing == nil:
			if len(byPath) >= limit {
				return nil, refusef("revision delta exceeds %d paths", MaxIncrementalChanges)
			}
			byPath[path] = &change
		case existing.new == nil && change.old == nil:
			existing.new = change.new // type change split into delete + add
		case existing.old == nil && change.new == nil:
			existing.old = change.old
		default:
			return nil, refusef("diff-tree repeats %q", path)
		}
	}
	result := make([]treeChange, 0, len(byPath))
	for _, change := range byPath {
		result = append(result, *change)
	}
	slices.SortFunc(result, func(left, right treeChange) int { return strings.Compare(left.path, right.path) })
	return result, nil
}

// blobSizes reads the declared size of every new blob from `git ls-tree -l`
// of the revision's new commit, restricted to the changed paths as literal
// pathspecs, through the ordinary bounded git_output boundary. Each listed
// record must carry the diff's new mode and object ID.
func blobSizes(ctx context.Context, dir string, revisions []store.IndexedRevision, changes [][]treeChange) (map[string]int64, error) {
	sizes := make(map[string]int64)
	for ordinal, list := range changes {
		wanted := make(map[string]treeSide)
		paths := make([]string, 0, len(list))
		for _, change := range list {
			if change.new == nil || change.new.mode == "160000" {
				continue
			}
			if !gitobj.IsObjectID(change.new.objectID) {
				return nil, refusef("diff-tree emitted a malformed object ID")
			}
			wanted[change.path] = *change.new
			paths = append(paths, change.path)
		}
		for start := 0; start < len(paths); {
			end, width := start, 0
			for end < len(paths) && end-start < lsTreeChunkPaths &&
				(end == start || width+len(paths[end]) <= lsTreeChunkBytes) {
				width += len(paths[end]) + 1
				end++
			}
			args := append([]string{
				"--literal-pathspecs", "ls-tree", "-r", "-l", "-z", "--full-tree",
				revisions[ordinal].Commit, "--",
			}, paths[start:end]...)
			raw, err := gitobj.Output(ctx, dir, maxIncrementalGitOutput, args...)
			if err != nil {
				if errors.Is(err, gitobj.ErrTooLarge) {
					return nil, refusef("ls-tree output exceeds %d bytes", maxIncrementalGitOutput)
				}
				return nil, err
			}
			found := 0
			for _, field := range splitNULRecords(raw) {
				record, err := parseTreeRecord(field)
				if err != nil {
					return nil, refusef("%v", err)
				}
				side, ok := wanted[record.path]
				if !ok {
					continue
				}
				if record.mode != side.mode || record.objectID != side.objectID {
					return nil, refusef("ls-tree disagrees with diff-tree at %q", record.path)
				}
				if prior, seen := sizes[record.objectID]; seen && prior != record.declaredBytes {
					return nil, refusef("object %s has two sizes", record.objectID)
				}
				sizes[record.objectID] = record.declaredBytes
				found++
			}
			if found != end-start {
				return nil, refusef("ls-tree listed %d of %d changed paths", found, end-start)
			}
			start = end
		}
	}
	return sizes, nil
}

func splitNULRecords(raw []byte) [][]byte {
	fields := bytes.Split(raw, []byte{0})
	if len(fields) > 0 && len(fields[len(fields)-1]) == 0 {
		fields = fields[:len(fields)-1]
	}
	return fields
}

const (
	lsTreeChunkPaths = 1024
	lsTreeChunkBytes = 96 << 10
	// maxIncrementalGitOutput bounds one diff-tree or ls-tree read held in
	// memory; a larger delta takes the full streamed census.
	maxIncrementalGitOutput int64 = 128 << 20
)

func refusef(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrIncrementalRefused}, args...)...)
}
