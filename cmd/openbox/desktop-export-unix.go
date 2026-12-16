//go:build unix

package main

import (
	"os"
	"syscall"
)

func exportFileLinked(_ string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return !ok || stat.Nlink != 1
}
