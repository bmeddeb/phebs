package store

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// LockOfflineSource only opens an existing lock. Unlike startup it must
// never initialize credentials or remove a stale runtime descriptor.
func LockOfflineSource(dir string) (func(), error) {
	invalid := errors.New("expected a stopped, initialized SurrealDB installation")
	lock, err := os.OpenFile(filepath.Join(dir, localRuntimeLockName), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, invalid
	}
	release := func() { _ = lock.Close() }
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		release()
		return nil, invalid
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		release()
		return nil, errLocalRuntimeOwned
	}
	for _, name := range []string{localRuntimeName, ".phebs-postgres-id"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			release()
			return nil, invalid
		}
	}
	if empty, err := dbDirHasNoEntries(dir); err != nil || empty {
		release()
		return nil, invalid
	}
	if _, err := readChildPassFile(dir); err != nil {
		release()
		return nil, invalid
	}
	return release, nil
}

const transferFence = ".phebs-transferred"

func CheckTransferSource(dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, transferFence)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("SurrealDB source is fenced by PostgreSQL transfer")
	}
	return nil
}

// Caller holds the source owner lock. Never silently replace a prior fence.
func FenceTransferSource(dir, binding string) error {
	if err := CheckTransferSource(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".transfer-fence-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.WriteString(binding)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Link(f.Name(), filepath.Join(dir, transferFence)); err != nil {
		return err
	}
	return syncTransferDir(dir)
}

func ReleaseTransferSource(dir, binding string) error {
	path := filepath.Join(dir, transferFence)
	st, err := os.Lstat(path)
	// The matching target is already durably quarantined. A crash may
	// have occurred before linking the fence or after unlinking it.
	if errors.Is(err, os.ErrNotExist) {
		return syncTransferDir(dir)
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() != int64(len(binding)) {
		return errors.New("source fence unavailable")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != binding {
		return errors.New("source fence mismatch")
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncTransferDir(dir)
}

func syncTransferDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
