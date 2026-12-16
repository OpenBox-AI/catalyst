package devconfig

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"syscall"
)

// ErrNotRegular is ReadRegular's refusal of anything but a regular file: a
// FIFO, a device, a socket or a directory, directly or through a symlink.
var ErrNotRegular = errors.New("not a regular file")

// ErrTooLarge is ReadRegular's refusal of a regular file over its limit.
var ErrTooLarge = errors.New("file is over the size limit")

// ReadRegular reads a regular file of at most limit bytes without ever
// blocking or reading without bound: it opens non-blocking (a FIFO with no
// writer opens at once instead of waiting), checks the open descriptor is a
// regular file, and reads at most limit+1 bytes. Every file a hook reads on
// the gate path goes through it, because the governed agent chooses or can
// replace those paths: `mkfifo p; echo x > p` or a symlink to /dev/zero
// would otherwise hang the hook until the harness kills it, or grow memory
// until the process dies. A missing file is fs.ErrNotExist, as from
// os.ReadFile.
func ReadRegular(path string, limit int64) ([]byte, error) {
	return readRegular(os.OpenFile, path, readOpenFlags, limit)
}

// ReadRegularInRoot bounds a worktree read and prevents traversal outside
// the open root even when a path component is concurrently replaced.
func ReadRegularInRoot(root *os.Root, path string, limit int64) ([]byte, error) {
	return readRegular(root.OpenFile, path, readOpenFlags|noFollowOpenFlags, limit)
}

func readRegular(open func(string, int, os.FileMode) (*os.File, error), path string, flags int, limit int64) ([]byte, error) {
	f, _, err := openRegularWith(open, path, flags, limit)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, ErrTooLarge // grew while it was read
	}
	return b, nil
}

// ReadRegularNoFollow reads at most limit bytes from a regular file and
// refuses a symlink at the final path component. The caller supplies the
// directory path. The descriptor must keep the same size and modification
// time throughout the read.
func ReadRegularNoFollow(path string, limit int64) ([]byte, error) {
	f, before, err := openRegular(path, readOpenFlags|noFollowOpenFlags, limit)
	if errors.Is(err, syscall.ELOOP) {
		return nil, ErrNotRegular
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, before.Size()))
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if after.Size() > limit {
		return nil, ErrTooLarge
	}
	if int64(len(b)) != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return nil, errors.New("file changed while being read")
	}
	return b, nil
}

func openRegular(path string, flags int, limit int64) (*os.File, os.FileInfo, error) {
	return openRegularWith(os.OpenFile, path, flags, limit)
}

func openRegularWith(open func(string, int, os.FileMode) (*os.File, error), path string, flags int, limit int64) (*os.File, os.FileInfo, error) {
	f, err := open(path, flags, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil {
		switch {
		case !info.Mode().IsRegular():
			err = fmt.Errorf("%w (%s)", ErrNotRegular, info.Mode().Type())
		case info.Size() > limit:
			err = ErrTooLarge
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// SameFileContents identifies installed copies of the same binary. A missing
// destination compares unequal so a first install can proceed.
func SameFileContents(src, dst string) (bool, error) {
	a, ai, err := openRegular(src, readOpenFlags, math.MaxInt64)
	if err != nil {
		return false, err
	}
	defer a.Close()
	b, bi, err := openRegular(dst, readOpenFlags, math.MaxInt64)
	if os.IsNotExist(err) || errors.Is(err, ErrNotRegular) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer b.Close()
	if os.SameFile(ai, bi) {
		return true, nil
	}
	if ai.Size() != bi.Size() {
		return false, nil
	}
	first, second := sha256.New(), sha256.New()
	if _, err := io.Copy(first, a); err != nil {
		return false, err
	}
	if _, err := io.Copy(second, b); err != nil {
		return false, err
	}
	return bytes.Equal(first.Sum(nil), second.Sum(nil)), nil
}

// OpenRegularInRoot opens the selected file for a descriptor-bound metadata check.
func OpenRegularInRoot(root *os.Root, path string) (*os.File, os.FileInfo, error) {
	return openRegularWith(root.OpenFile, path, readOpenFlags|noFollowOpenFlags, math.MaxInt64)
}
