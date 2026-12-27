package p6a

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/bmeddeb/phebs/internal/reponame"
	"github.com/bmeddeb/phebs/internal/store"
)

var (
	ErrFenced  = errors.New("p6a assignment unavailable or expired")
	ErrClaimed = errors.New("p6a build already claimed")
)

// Registry is the sole authority for grants. The high half of an epoch is
// reserved durably on startup. The low half advances for each assignment.
// A restart reconstructs placement from the coordinator's source list and
// requires a new publication for every repository. No worker reply, staged
// build or persisted reader from a previous session can authorize a read.
type Registry struct {
	mu      sync.RWMutex
	release func()
	epoch   uint64
	slots   map[string]*assignment
	ttl     time.Duration
	now     func() time.Time
}

type assignment struct {
	grant     Grant // Lease is empty when no build is pending.
	pin       string
	expires   time.Time
	published Publication
}

func OpenRegistry(dir string, ttl time.Duration) (*Registry, error) {
	if dir == "" || ttl <= 0 {
		return nil, errors.New("p6a requires a coordinator directory and positive lease duration")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	// The coordinator store owns its own lock. Keep the sidecar lock and
	// generation separate and never treat a missing counter as a fresh start.
	state := filepath.Join(dir, "p6a-assignments")
	err := os.Mkdir(state, 0700)
	fresh := err == nil
	if !fresh && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(state)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("p6a requires a private assignment directory")
	}
	release, err := store.ClaimDataDirectory(state)
	if err != nil {
		return nil, err
	}
	epoch, err := reserveEpoch(state, fresh)
	if err != nil {
		release()
		return nil, fmt.Errorf("reserve p6a epochs: %w", err)
	}
	return &Registry{release: release, epoch: epoch, slots: make(map[string]*assignment), ttl: ttl, now: time.Now}, nil
}

func reserveEpoch(dir string, fresh bool) (uint64, error) {
	// A fixed-size counter and its complement detect torn or corrupt state.
	path := filepath.Join(dir, "session")
	var data [8]byte
	var previous uint32
	if !fresh {
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return 0, err
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(data)) || info.Mode().Perm()&0077 != 0 {
			return 0, errors.New("invalid session file")
		}
		if _, err := io.ReadFull(f, data[:]); err != nil {
			return 0, err
		}
		previous = binary.BigEndian.Uint32(data[:])
		if previous == 0 || previous == math.MaxUint32 || binary.BigEndian.Uint32(data[4:]) != ^previous {
			return 0, errors.New("invalid or exhausted session counter")
		}
	}
	next := previous + 1
	binary.BigEndian.PutUint32(data[:], next)
	binary.BigEndian.PutUint32(data[4:], ^next)
	f, err := os.CreateTemp(dir, ".session-")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data[:])
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return 0, err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return 0, err
	}
	for _, name := range []string{dir, filepath.Dir(dir)} {
		d, err := os.Open(name)
		if err != nil {
			return 0, err
		}
		if err = errors.Join(d.Sync(), d.Close()); err != nil {
			return 0, err
		}
	}
	return uint64(next) << 32, nil
}

func (r *Registry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.release != nil {
		r.slots = nil
		r.release()
		r.release = nil
	}
	return nil
}

func validID(id string, limit int) bool {
	return len(id) > 0 && len(id) <= limit && utf8.ValidString(id) &&
		strings.TrimSpace(id) == id && !strings.ContainsRune(id, 0)
}

// Place takes a snapshot of authenticated live peers. An absent pinned peer
// leaves its repository unavailable. Retired grants identify the only files
// the caller may drop, even if a worker disappears and then rejoins.
func (r *Registry) Place(repo, incarnation, pin string, live []string) (string, []Grant, error) {
	if len(repo) > 256 || reponame.Validate(repo) != nil || !validID(incarnation, 128) ||
		(pin != "" && !validID(pin, 64)) || len(live) > 8 {
		return "", nil, errors.New("invalid p6a placement")
	}
	var owner string
	var best [sha256.Size]byte
	for i, worker := range live {
		if !validID(worker, 64) || slices.Contains(live[:i], worker) {
			return "", nil, errors.New("invalid p6a membership")
		}
		if pin != "" && pin != worker {
			continue
		}
		score := sha256.Sum256([]byte(repo + "\x00" + worker))
		if owner == "" || bytes.Compare(score[:], best[:]) > 0 {
			owner, best = worker, score
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	old := r.slots[repo]
	if old != nil && old.grant.Owner == owner && old.grant.Incarnation == incarnation && old.pin == pin {
		return owner, nil, nil
	}
	if r.release == nil || uint32(r.epoch) == math.MaxUint32 || (old == nil && len(r.slots) >= 64) {
		// No replacement can be admitted, but a lost owner must still
		// lose authority even when the epoch range has been exhausted.
		delete(r.slots, repo)
		return "", old.retired(), ErrFenced
	}
	r.epoch++
	r.slots[repo] = &assignment{grant: Grant{Repo: repo, Owner: owner, Incarnation: incarnation, Epoch: r.epoch}, pin: pin}
	return owner, old.retired(), nil
}

func (a *assignment) retired() []Grant {
	var grants []Grant
	if a != nil {
		if a.published.Grant.Lease != "" {
			grants = append(grants, a.published.Grant)
		}
		if a.grant.Lease != "" {
			grants = append(grants, a.grant)
		}
	}
	return grants
}

func (r *Registry) Retire(repo string) []Grant {
	r.mu.Lock()
	defer r.mu.Unlock()
	old := r.slots[repo]
	delete(r.slots, repo)
	return old.retired()
}

func (r *Registry) Claim(repo string) (Grant, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.slots[repo]
	if a == nil || a.grant.Owner == "" {
		return Grant{}, ErrFenced
	}
	now := r.now()
	if a.grant.Lease != "" && now.Before(a.expires) {
		return Grant{}, ErrClaimed
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	a.grant.Lease = hex.EncodeToString(nonce[:])
	a.expires = now.Add(r.ttl)
	return a.grant, nil
}

func (a *assignment) active(g Grant, now time.Time) bool {
	return a != nil && g.Lease != "" && a.grant == g && now.Before(a.expires)
}

func (r *Registry) Renew(g Grant) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, now := r.slots[g.Repo], r.now()
	if !a.active(g, now) {
		return ErrFenced
	}
	a.expires = now.Add(r.ttl)
	return nil
}

func (r *Registry) Abort(g Grant) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.slots[g.Repo]
	if !a.active(g, r.now()) {
		return ErrFenced
	}
	a.grant.Lease = ""
	return nil
}

func (a *assignment) matches(p Publication) bool {
	if a == nil || p.Grant.Lease == "" {
		return false
	}
	v := a.published
	return p.flags(v.IsFork, v.IsArchived, v.IsPublic) && v.Grant == p.Grant && v.Head == p.Head && v.Bytes == p.Bytes && v.CopiedBytes == p.CopiedBytes &&
		v.Digest == p.Digest && slices.Equal(v.Revisions, p.Revisions) && reflect.DeepEqual(v.Partition, p.Partition)
}

// Publish accepts a verified worker result. A duplicate completion is a
// no-op and never repeats a retirement. A failed build keeps the old reader.
func (r *Registry) Publish(p Publication) (*Grant, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.slots[p.Grant.Repo]
	if a.matches(p) {
		return nil, nil
	}
	if !a.active(p.Grant, r.now()) {
		return nil, ErrFenced
	}
	old := a.published.Grant
	p.Revisions = slices.Clone(p.Revisions)
	if p.Partition != nil {
		p.Partition = p.Partition.clone()
	}
	a.published = p
	a.grant.Lease = ""
	if old.Lease == "" {
		return nil, nil
	}
	return &old, nil
}

func (r *Registry) Current(repo string) (Publication, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a := r.slots[repo]
	if a == nil || a.published.Grant.Lease == "" {
		return Publication{}, false
	}
	p := a.published
	p.Revisions = slices.Clone(p.Revisions)
	if p.Partition != nil {
		p.Partition = p.Partition.clone()
	}
	return p, true
}

func (r *Registry) Valid(p Publication) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.slots[p.Grant.Repo].matches(p)
}
