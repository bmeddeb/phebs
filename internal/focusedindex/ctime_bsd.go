//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package focusedindex

import (
	"os"
	"syscall"
)

func fileChangeTime(info os.FileInfo) ChangeTime {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ChangeTime{}
	}
	return ChangeTime{Seconds: int64(stat.Ctimespec.Sec), Nanoseconds: int64(stat.Ctimespec.Nsec), Available: true} //nolint:unconvert // widths differ by OS.
}
