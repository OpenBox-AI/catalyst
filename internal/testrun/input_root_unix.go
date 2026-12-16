//go:build !windows

package testrun

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

type inputRoot struct{ file *os.File }

// Every component is opened relative to an already pinned directory descriptor.
// O_NOFOLLOW applies to each component, not just the final input filename.
func openInputRoot(path string) (*inputRoot, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("input root must be a canonical absolute directory")
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if part == "" {
			continue
		}
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		_ = unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	return &inputRoot{file: os.NewFile(uintptr(fd), path)}, nil
}

func (r *inputRoot) Close() error { return r.file.Close() }

func (r *inputRoot) open(name string, directory bool) (*os.File, error) {
	if !filepath.IsLocal(name) || filepath.Clean(name) != name {
		return nil, fmt.Errorf("input path must stay relative to its pinned root")
	}
	fd, err := unix.Openat(int(r.file.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(name, string(os.PathSeparator))
	for i, part := range parts {
		if part == "." {
			continue
		}
		flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
		if i < len(parts)-1 || directory {
			flags |= unix.O_DIRECTORY
		}
		next, err := unix.Openat(fd, part, flags, 0)
		_ = unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (r *inputRoot) OpenRegular(name string, limit int64) (*os.File, os.FileInfo, error) {
	f, err := r.open(name, false)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		_ = f.Close()
		return nil, nil, fmt.Errorf("evidence path is not a bounded regular file")
	}
	return f, info, nil
}

func (r *inputRoot) OpenDirectory(name string) (*os.File, error) { return r.open(name, true) }
