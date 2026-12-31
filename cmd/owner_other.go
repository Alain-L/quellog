//go:build !unix

package cmd

import "os"

// keepOwner has nothing to keep where files have no owner and group to set.
func keepOwner(f *os.File, fi os.FileInfo) bool {
	return true
}
