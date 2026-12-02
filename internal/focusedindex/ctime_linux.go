//go:build linux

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
	return ChangeTime{Seconds: stat.Ctim.Sec, Nanoseconds: stat.Ctim.Nsec, Available: true}
}
