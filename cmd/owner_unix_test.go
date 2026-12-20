//go:build unix

package cmd

import (
	"os"
	"syscall"
)

// sameOwner tells whether two files have the same owner and group.
func sameOwner(a, b os.FileInfo) bool {
	x, y := a.Sys().(*syscall.Stat_t), b.Sys().(*syscall.Stat_t)
	return x.Uid == y.Uid && x.Gid == y.Gid
}
