//go:build !unix

package cmd

import "os"

// sameOwner has nothing to compare where files have no owner and group.
func sameOwner(a, b os.FileInfo) bool {
	return true
}
