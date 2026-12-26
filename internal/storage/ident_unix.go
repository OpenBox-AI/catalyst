//go:build darwin || linux

package storage

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// ident is what identifies a path's file and who owns it, read without
// following a link.
type ident struct {
	Links      uint64
	Dev, Ino   uint64
	Generation string
	Uid        uint32
	Kind       string
	Birth      time.Time // zero where the system does not say
}

func lstatIdent(p string) (ident, error) {
	return statIdentAt(unix.AT_FDCWD, p)
}

func fromStat(st *unix.Stat_t) ident {
	return ident{Links: uint64(st.Nlink), Dev: uint64(st.Dev), Ino: uint64(st.Ino), Uid: st.Uid, Kind: kindOf(uint32(st.Mode))}
}

func kindOf(mode uint32) string {
	switch mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return "dir"
	case unix.S_IFLNK:
		return "link"
	case unix.S_IFREG:
		return "file"
	default:
		return "other"
	}
}

func ownUID() uint32 { return uint32(os.Getuid()) }

func diskFree(path string) *int {
	var st unix.Statfs_t
	if unix.Statfs(path, &st) != nil || st.Blocks == 0 {
		return nil
	}
	percent := int(float64(st.Bavail) * 100 / float64(st.Blocks))
	return &percent
}
