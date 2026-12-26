//go:build !unix

package hookflow

import "io/fs"

// linkCount is unknown here, so no file is proven to have one name.
func linkCount(fs.FileInfo) uint64 { return 0 }
