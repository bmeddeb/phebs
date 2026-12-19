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
