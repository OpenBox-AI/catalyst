package hookflow

import (
	"bytes"
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// An append-only sink configured as <dir>/<stem><ext> (the enforcement log,
// the advisories) is written as dated segments beside that path:
// <stem>-<YYYY-MM-DD><ext> for the UTC day of the write, then
// <stem>-<YYYY-MM-DD>.1<ext>, .2 and so on once a segment reaches
// segmentMaxBytes. Nothing is ever renamed, so concurrent hook processes
// appending with O_APPEND can neither lose nor duplicate a line, and a segment
// that is no longer written to can be deleted once it is ingested. Concurrent
// writers may each pass the size check and overshoot the limit by a few
// lines; that is accepted. The undated file itself is never written: if it
// exists it is a legacy segment, read first.

const segmentDayLayout = "2006-01-02"

// segmentMaxBytes and segmentNow are seams for tests.
var (
	segmentMaxBytes int64 = 64 << 20
	segmentNow            = time.Now
)

// SegmentPath returns the segment an append to base made at now belongs in:
// the highest-numbered segment of now's UTC day that is under the size limit,
// or the next number once the last one is full. It costs one stat per segment
// already filled today, normally one in total.
func SegmentPath(base string, now time.Time) (string, error) {
	dir, stem, ext := splitSegmentBase(base)
	day := now.UTC().Format(segmentDayLayout)
	for n := 0; ; n++ {
		p := filepath.Join(dir, segmentName(stem, ext, day, n))
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return p, nil
		}
		if err != nil {
			return "", err
		}
		if fi.Size() < segmentMaxBytes {
			return p, nil
		}
	}
}

// AppendSegment appends one JSON line to the current segment of base.
func AppendSegment(base string, line []byte) error {
	p, err := SegmentPath(base, segmentNow())
	if err != nil {
		return err
	}
	return AppendJSONL(p, line)
}

// IsSegmentName identifies an owned legacy or dated segment for base.
func IsSegmentName(base, name string) bool {
	_, stem, ext := splitSegmentBase(base)
	_, ok := parseSegmentName(stem, ext, name)
	return ok
}

// Segments lists base's segments in reading order: the undated legacy file
// first when it exists, then the dated segments by day and number. A missing
// or unreadable directory lists nothing.
func Segments(base string) []string {
	dir, stem, ext := splitSegmentBase(base)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type seg struct {
		name string
		key  segmentKey
	}
	var segs []seg
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if k, ok := parseSegmentName(stem, ext, e.Name()); ok {
			segs = append(segs, seg{e.Name(), k})
		}
	}
	slices.SortFunc(segs, func(a, b seg) int { return a.key.compare(b.key) })
	out := make([]string, len(segs))
	for i, s := range segs {
		out[i] = filepath.Join(dir, s.name)
	}
	return out
}

// ReadSegments returns the contents of every segment of base, in reading
// order. A segment deleted between listing and reading is skipped.
func ReadSegments(base string) ([]byte, error) {
	var buf bytes.Buffer
	for _, p := range Segments(base) {
		raw, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		buf.Write(raw)
	}
	return buf.Bytes(), nil
}

// segmentKey orders segments: the legacy file has an empty day, so it sorts
// before every dated segment.
type segmentKey struct {
	day string
	n   int
}

func (k segmentKey) compare(o segmentKey) int {
	if c := strings.Compare(k.day, o.day); c != 0 {
		return c
	}
	return cmp.Compare(k.n, o.n)
}

func splitSegmentBase(base string) (dir, stem, ext string) {
	dir, name := filepath.Split(base)
	if dir == "" {
		dir = "."
	}
	ext = filepath.Ext(name)
	return filepath.Clean(dir), strings.TrimSuffix(name, ext), ext
}

func segmentName(stem, ext, day string, n int) string {
	if n == 0 {
		return stem + "-" + day + ext
	}
	return stem + "-" + day + "." + strconv.Itoa(n) + ext
}

// parseSegmentName reports whether name is the legacy file or a dated segment
// of stem+ext, written exactly as segmentName writes it.
func parseSegmentName(stem, ext, name string) (segmentKey, bool) {
	if name == stem+ext {
		return segmentKey{}, true
	}
	rest, ok := strings.CutPrefix(name, stem+"-")
	if !ok {
		return segmentKey{}, false
	}
	if rest, ok = strings.CutSuffix(rest, ext); !ok || len(rest) < len(segmentDayLayout) {
		return segmentKey{}, false
	}
	day, num := rest[:len(segmentDayLayout)], rest[len(segmentDayLayout):]
	if _, err := time.Parse(segmentDayLayout, day); err != nil {
		return segmentKey{}, false
	}
	if num == "" {
		return segmentKey{day: day}, true
	}
	digits, ok := strings.CutPrefix(num, ".")
	if !ok {
		return segmentKey{}, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 1 || strconv.Itoa(n) != digits {
		return segmentKey{}, false
	}
	return segmentKey{day: day, n: n}, true
}
