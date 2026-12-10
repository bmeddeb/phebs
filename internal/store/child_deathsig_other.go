//go:build !linux

package store

import (
	"os/exec"

	"github.com/bmeddeb/phebs/internal/dispatchadmission"
)

// ownerLockProvesChildGone is false where no parent-death binding exists: a
// store child can outlive a hard-killed owner, so a predecessor descriptor's
// recorded child PID still decides whether that child is live (PHEBS-65).
const ownerLockProvesChildGone = false

// startBoundToParent has no parent-death binding outside Linux; Darwin keeps
// its existing supervision unchanged.
func startBoundToParent(_ *exec.Cmd, start func() (dispatchadmission.Handle, error)) (dispatchadmission.Handle, func(), error) {
	handle, err := start()
	return handle, func() {}, err
}
