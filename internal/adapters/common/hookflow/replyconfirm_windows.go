//go:build windows

package hookflow

import "os"

// checkPrivate accepts the file: on Windows the confirmation folder sits in
// the developer's profile, whose access list already keeps other standard
// accounts out, and link checks happen before this is called.
func checkPrivate(string, os.FileInfo) error { return nil }
