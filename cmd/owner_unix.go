//go:build unix

package cmd

import (
	"os"
	"syscall"
)

// keepOwner gives f, the temporary file of a report, the owner and group of
// the report it replaces (fi), which a rename would otherwise change to the
// running user's: a report set up as root:www-data would stop being served.
// It returns false when the system refuses.
func keepOwner(f *os.File, fi os.FileInfo) bool {
	old, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	if nfi, err := f.Stat(); err == nil {
		if cur, ok := nfi.Sys().(*syscall.Stat_t); ok && cur.Uid == old.Uid && cur.Gid == old.Gid {
			return true
		}
	}
	return f.Chown(int(old.Uid), int(old.Gid)) == nil
}
