//go:build !darwin && !linux && !windows

package hookflow

import "os"

// Without a change timestamp, read the contents to verify the digest.
func worktreeFileID(*os.Root, string, os.FileInfo) (string, int64) { return "", 0 }
