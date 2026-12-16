//go:build unix

package systemscan

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func identity(f *os.File) (fileIdentity, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &stat); err != nil {
		return fileIdentity{}, err
	}
	return fileIdentity{device: uint64(stat.Dev), inode: uint64(stat.Ino)}, nil
}

const openFlags = unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC | unix.O_NOFOLLOW

func componentError(fd int, name string, err error) error {
	if errors.Is(err, unix.ELOOP) {
		return errLink
	}
	var stat unix.Stat_t
	if unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW) == nil {
		switch stat.Mode & unix.S_IFMT {
		case unix.S_IFLNK:
			return errLink
		case unix.S_IFREG, unix.S_IFDIR:
		default:
			return errSpecial
		}
	}
	if errors.Is(err, unix.ENOTDIR) {
		return errSpecial
	}
	return err
}

func openDirectory(path string) (int, error) {
	fd, err := unix.Open("/", openFlags|unix.O_DIRECTORY, 0)
	if err != nil || path == "/" {
		return fd, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, err := unix.Openat(fd, part, openFlags|unix.O_DIRECTORY, 0)
		if err != nil {
			err = componentError(fd, part, err)
		}
		unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

func openCandidate(path string, directory, finalLink bool) (*os.File, error) {
	if !filepath.IsAbs(path) {
		return nil, errSpecial
	}
	path = filepath.Clean(path)
	if directory {
		fd, err := openDirectory(path)
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(fd), path), nil
	}
	for links := 0; links <= 8; links++ {
		parent, name := filepath.Dir(path), filepath.Base(path)
		fd, err := openDirectory(parent)
		if err != nil {
			if links > 0 && errors.Is(err, os.ErrNotExist) {
				return nil, errRaced
			}
			return nil, err
		}
		next, err := unix.Openat(fd, name, openFlags, 0)
		if err == nil {
			unix.Close(fd)
			return os.NewFile(uintptr(next), path), nil
		}
		err = componentError(fd, name, err)
		if err != errLink || !finalLink {
			unix.Close(fd)
			if links > 0 && errors.Is(err, os.ErrNotExist) {
				return nil, errRaced
			}
			return nil, err
		}
		// Read the final component's link relative to the opened directory.
		// Each target gets the same no-follow walk on its parent components.
		var target [4096]byte
		n, linkErr := unix.Readlinkat(fd, name, target[:])
		unix.Close(fd)
		if linkErr != nil {
			return nil, errRaced
		}
		if n == 0 || n == len(target) {
			return nil, errLink
		}
		path = string(target[:n])
		if !filepath.IsAbs(path) {
			path = filepath.Join(parent, path)
		}
		path = filepath.Clean(path)
	}
	return nil, errLink
}
