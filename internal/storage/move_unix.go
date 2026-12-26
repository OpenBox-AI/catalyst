//go:build darwin || linux

package storage

import (
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Supported says whether cleanup runs on this system.
const Supported = true

// errOtherVolume is a move that would have to copy across file systems,
// which cleanup never does: the path is left where it is.
var errOtherVolume = errors.New("on another volume")

// errChanged is a path that is no longer the file the session created.
var errChanged = errors.New("no longer the file the session created")

// moveExact moves the entry name in the folder from (resolved, opened
// without following a link) to name to in the folder dst, only if it is
// still want (same object, owned by this account) and to does not
// exist. Nothing is ever replaced and no link is followed.
func moveExact(from string, want *ident, dst, to string) error {
	return moveWithRename(from, want, dst, to, renameNoReplace)
}

func moveWithRename(from string, want *ident, dst, to string, rename func(int, string, int, string) error) error {
	dir, name := filepath.Split(from)
	sfd, err := unix.Open(filepath.Clean(dir), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(sfd)
	current, err := statIdentAt(sfd, name)
	if err != nil {
		return err
	}
	if current.Uid != ownUID() || (want != nil && !sameObject(current, *want)) {
		return errChanged
	}
	dfd, err := unix.Open(dst, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	if err := rename(sfd, name, dfd, to); err != nil {
		if errors.Is(err, unix.EXDEV) {
			return errOtherVolume
		}
		if errors.Is(err, unix.EEXIST) || errors.Is(err, unix.ENOTEMPTY) {
			return fmt.Errorf("%s already exists; nothing was replaced", filepath.Join(dst, to))
		}
		return err
	}
	return verifyMoved(sfd, name, dfd, to, current)
}

func sameObject(a, b ident) bool {
	return a.Uid == b.Uid && a.Dev == b.Dev && a.Ino == b.Ino && a.Kind == b.Kind && a.Generation == b.Generation
}

// A name can change between the pre-move stat and the rename. Check the
// resulting object before the trash record can become eligible for purge.
func verifyMoved(sourceFD int, sourceName string, destFD int, destName string, want ident) error {
	got, err := statIdentAt(destFD, destName)
	if err == nil && sameObject(got, want) {
		return nil
	}
	if rollback := renameNoReplace(destFD, destName, sourceFD, sourceName); rollback != nil {
		return fmt.Errorf("%w; could not return it to the original name: %v", errChanged, rollback)
	}
	return fmt.Errorf("%w; returned the moved entry to its original name", errChanged)
}
