//go:build !unix

package readindex

import "os"

// Without an inode, a replaced file is still caught by its first-line hash.
func inodeOf(os.FileInfo) int64 { return 0 }
