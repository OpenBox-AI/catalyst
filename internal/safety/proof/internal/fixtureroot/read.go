package fixtureroot

import (
	"io"
	"os"
)

func Lstat(name string) (os.FileInfo, error) {
	p := Map(name)
	if p == "" {
		return nil, os.ErrNotExist
	}
	return os.Lstat(p)
}

func Stat(name string) (os.FileInfo, error) {
	p := Map(name)
	if p == "" {
		return nil, os.ErrNotExist
	}
	return os.Stat(p)
}

func Readlink(name string) (string, error) {
	p := Map(name)
	if p == "" {
		return "", os.ErrNotExist
	}
	target, err := os.Readlink(p)
	return Unmap(target), err
}

// Open admits only regular files and directories. Untrusted command arguments
// can name devices or pipes, which must never be consumed during inspection.
func Open(name string) (*os.File, error) {
	p := Map(name)
	if p == "" {
		return nil, os.ErrNotExist
	}
	info, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return nil, os.ErrInvalid
	}
	file, err := openForInspection(p)
	if err != nil {
		return nil, err
	}
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		file.Close()
		return nil, os.ErrInvalid
	}
	return file, nil
}

// ReadText is the content of a regular file of at most limit bytes. It is
// empty for any other file and for one that cannot be read.
func ReadText(name string, limit int64) string {
	info, err := Stat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return ""
	}
	f, err := Open(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return ""
	}
	return string(b)
}
