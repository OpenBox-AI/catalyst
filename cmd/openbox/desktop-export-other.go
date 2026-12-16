//go:build !unix && !windows

package main

import "os"

// Reject existing destinations where the file link count is unavailable.
func exportFileLinked(string, os.FileInfo) bool { return true }
