package focusedindex

import (
	"os"
	"sync"
	"time"
)

// PHEBS-63 link-count attestations. Immutable generations share inodes with
// their flat view and, after a delta build, with the generation they were
// built on. Every link, unlink or rename of such an inode changes its ctime,
// and the search reader's identity fence (correctly) treats a ctime change as
// a possible content change. This process-local registry records only ctime
// transitions this process itself caused with a link-count operation, observed
// with an unchanged inode, size and modification time and a pre-operation
// ctime equal to the last one recorded. A reader accepts a ctime change only
// when the registry holds its bound ctime followed by the observed one; any
// other change — a write, utimes, a foreign link, or a transition this process
// did not observe — still fails the fence.
//
// The residual window runs from the pre-operation stat to the post-operation
// stat; any change in that window that keeps the size and modification time
// (a write followed by utimes, within microseconds) is attributed to the
// operation. Fences that observe a size or modification-time change are
// unaffected.

type inodeKey struct{ device, inode uint64 }

// ChangeTime is a portable ctime value; Available is false where the host
// reports none, in which case no transition is ever attested.
type ChangeTime struct {
	Seconds, Nanoseconds int64
	Available            bool
}

type inodeChain struct {
	size     int64
	modified time.Time
	ctimes   []ChangeTime
}

const (
	maxAttestedInodes = 1 << 16
	maxAttestedCtimes = 32
)

var attestations = struct {
	sync.Mutex
	chains map[inodeKey]*inodeChain
}{chains: make(map[inodeKey]*inodeChain)}

// FileChangeTime extracts the host ctime of a stat result.
func FileChangeTime(info os.FileInfo) ChangeTime { return fileChangeTime(info) }

// AttestedChangeTime reports whether this process caused every ctime change
// of the inode described by current between bound and observed, through
// link-count operations that preserved its size and modification time.
func AttestedChangeTime(current os.FileInfo, bound, observed ChangeTime) bool {
	if !bound.Available || !observed.Available || bound == observed {
		return bound == observed && bound.Available
	}
	key, ok := fileInodeKey(current)
	if !ok {
		return false
	}
	attestations.Lock()
	defer attestations.Unlock()
	chain := attestations.chains[key]
	if chain == nil || chain.size != current.Size() || !chain.modified.Equal(current.ModTime()) {
		return false
	}
	from := -1
	for index, value := range chain.ctimes {
		if value == bound && from < 0 {
			from = index
		}
		if value == observed && from >= 0 && index > from {
			return true
		}
	}
	return false
}

// latestAttested reports whether info's ctime is the newest attested value
// for its inode and that chain contains since (a ctime the caller verified).
func latestAttested(info os.FileInfo, since ChangeTime) bool {
	key, ok := fileInodeKey(info)
	current := fileChangeTime(info)
	if !ok || !current.Available || !since.Available {
		return false
	}
	attestations.Lock()
	defer attestations.Unlock()
	chain := attestations.chains[key]
	if chain == nil || len(chain.ctimes) == 0 || chain.size != info.Size() ||
		!chain.modified.Equal(info.ModTime()) || chain.ctimes[len(chain.ctimes)-1] != current {
		return false
	}
	for _, value := range chain.ctimes {
		if value == since {
			return true
		}
	}
	return false
}

// recordAttestedTransition appends after to the inode's chain when before is
// the same inode, size and modification time, and before's ctime is either
// the chain's newest value or starts a new chain.
// The caller holds the attestation lock.
func recordAttestedTransition(before, after os.FileInfo) {
	if before == nil || after == nil || !os.SameFile(before, after) ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return
	}
	key, ok := fileInodeKey(after)
	from, to := fileChangeTime(before), fileChangeTime(after)
	if !ok || !from.Available || !to.Available {
		return
	}
	chain := attestations.chains[key]
	if chain != nil && (chain.size != after.Size() || !chain.modified.Equal(after.ModTime()) ||
		chain.ctimes[len(chain.ctimes)-1] != from) {
		// The inode changed outside an attested operation; restart from the
		// observed pre-operation value so older bindings stay refused.
		chain = nil
	}
	if chain == nil {
		if len(attestations.chains) >= maxAttestedInodes {
			for stale := range attestations.chains {
				delete(attestations.chains, stale)
				break
			}
		}
		chain = &inodeChain{size: after.Size(), modified: after.ModTime(), ctimes: []ChangeTime{from}}
		attestations.chains[key] = chain
	}
	if to != from {
		chain.ctimes = append(chain.ctimes, to)
		if len(chain.ctimes) > maxAttestedCtimes {
			chain.ctimes = append([]ChangeTime(nil), chain.ctimes[len(chain.ctimes)-maxAttestedCtimes:]...)
		}
	}
}

// attestedOperation runs op, a link, unlink or rename involving the regular
// file at path, and records the ctime transition it causes. The file is held
// open so its post-operation identity is observable even after an unlink.
func attestedOperation(path string, op func() error) error {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return op()
	}
	file, err := os.Open(path)
	if err != nil {
		return op()
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return op()
	}
	// A reader of the immutable generation can see the new ctime as soon
	// as the flat link is removed. Keep that lookup behind the record.
	attestations.Lock()
	defer attestations.Unlock()
	if err := op(); err != nil {
		return err
	}
	after, err := file.Stat()
	if err == nil {
		recordAttestedTransition(before, after)
	}
	return nil
}

func attestedRemove(path string) error {
	return attestedOperation(path, func() error { return os.Remove(path) })
}

func attestedLink(source, destination string) error {
	return attestedOperation(source, func() error { return os.Link(source, destination) })
}

func attestedRename(source, destination string) error {
	return attestedOperation(source, func() error { return os.Rename(source, destination) })
}
