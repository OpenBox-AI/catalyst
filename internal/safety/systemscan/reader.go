package systemscan

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	errLink        = errors.New("symlink")
	errSpecial     = errors.New("special file")
	errRaced       = errors.New("file changed during access")
	errUnsupported = errors.New("secure filesystem acquisition unavailable")
)

type readResult struct {
	id        fileIdentity
	data      []byte
	reason    SkipReason
	truncated bool
	present   bool
	size      int64
	modified  time.Time
}

type fileIdentity struct {
	device, inode uint64
	record        string
}

type readKey struct {
	id         fileIdentity
	structured bool
}

type SafeReader struct {
	ctx    context.Context
	limits Limits
	bytes  int64
	cache  map[readKey]readResult
	open   func(string, bool, bool) (*os.File, error)
}

func newSafeReader(ctx context.Context, limits Limits) *SafeReader {
	return &SafeReader{ctx: ctx, limits: limits, cache: make(map[readKey]readResult), open: openCandidate}
}

func reasonFor(err error) SkipReason {
	switch {
	case errors.Is(err, errLink):
		return Symlink
	case errors.Is(err, errSpecial):
		return SpecialFile
	case errors.Is(err, errRaced):
		return Raced
	case errors.Is(err, errUnsupported):
		return UnsupportedSurface
	case errors.Is(err, fs.ErrPermission):
		return Permission
	case errors.Is(err, fs.ErrNotExist):
		return Absent
	default:
		return ReadFailed
	}
}

func (r *SafeReader) read(path string, structured bool) readResult {
	return r.readFile(path, structured, structured)
}

func (r *SafeReader) readFile(path string, structured, finalLink bool) readResult {
	if r.ctx.Err() != nil {
		return readResult{reason: TimeBudget}
	}
	f, err := r.open(path, false, finalLink)
	if err != nil {
		return readResult{reason: reasonFor(err)}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return readResult{reason: reasonFor(err)}
	}
	if !info.Mode().IsRegular() {
		return readResult{reason: SpecialFile}
	}
	id, err := identity(f)
	if err != nil {
		return readResult{reason: reasonFor(err), present: true}
	}
	key := readKey{id, structured}
	if previous, ok := r.cache[key]; ok {
		if previous.size != info.Size() || !previous.modified.Equal(info.ModTime()) {
			return readResult{id: id, present: true, reason: Raced}
		}
		return previous
	}
	result := readResult{id: id, present: true, size: info.Size(), modified: info.ModTime()}
	limit := r.limits.TextBytes
	if structured {
		limit = r.limits.StructuredBytes
	}
	left := r.limits.TotalBytes - r.bytes
	switch {
	case info.Size() > left && (structured || left < limit):
		result.reason = ByteBudget
	case structured && info.Size() > limit:
		result.reason = Oversize
	default:
		result.data, result.truncated, result.reason = r.readContent(f, info, min(limit, left), structured)
	}
	r.cache[key] = result
	return result
}

func (r *SafeReader) readContent(f *os.File, info fs.FileInfo, limit int64, structured bool) ([]byte, bool, SkipReason) {
	data, err := io.ReadAll(io.LimitReader(f, min(limit, info.Size())))
	r.bytes += int64(len(data))
	if err != nil {
		return nil, false, reasonFor(err)
	}
	after, err := f.Stat()
	if err != nil || after.Size() != info.Size() || after.ModTime() != info.ModTime() || int64(len(data)) != min(limit, info.Size()) {
		return nil, false, Raced
	}
	if r.ctx.Err() != nil {
		return nil, false, TimeBudget
	}
	truncated := info.Size() > limit
	if !structured && truncated {
		// A valid UTF-8 prefix may end inside a multi-byte rune.
		n := len(data)
		for n > 0 && n > len(data)-utf8.UTFMax && !utf8.RuneStart(data[n-1]) {
			n--
		}
		if n > 0 && !utf8.FullRune(data[n-1:]) {
			data = data[:n-1]
		}
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, false, InvalidText
	}
	return data, truncated, ""
}

func (r *SafeReader) list(path string, limit int) ([]fs.DirEntry, SkipReason) {
	if r.ctx.Err() != nil {
		return nil, TimeBudget
	}
	f, err := r.open(path, true, false)
	if err != nil {
		return nil, reasonFor(err)
	}
	defer f.Close()
	entries, err := f.ReadDir(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, reasonFor(err)
	}
	if len(entries) > limit {
		return nil, EntryBudget
	}
	return entries, ""
}

// folder names a folder's own folders and its files with the extension. A link
// counts as either, so that it is reported when it is not followed.
func (r *SafeReader) folder(path, extension string, limit int) (dirs, files []string, count int, reason SkipReason) {
	entries, reason := r.list(path, limit)
	for _, e := range entries {
		switch {
		case e.IsDir():
			dirs = append(dirs, e.Name())
		case strings.EqualFold(filepath.Ext(e.Name()), extension):
			files = append(files, e.Name())
		case e.Type()&os.ModeSymlink != 0:
			dirs = append(dirs, e.Name())
		}
	}
	slices.Sort(dirs)
	slices.Sort(files)
	return dirs, files, len(entries), reason
}

func (r *SafeReader) children(path string) ([]string, SkipReason) {
	entries, reason := r.list(path, r.limits.DirectoryEntries)
	if reason != "" {
		return nil, reason
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, ""
}
