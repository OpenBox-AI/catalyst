package trace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// A day's trace is one or more parts: trace-YYYY-MM-DD.jsonl, then
// trace-YYYY-MM-DD.p001.jsonl, .p002 and so on once the part before reaches
// partBytes. Bounded parts keep every file inside the read index's per-file
// budget, so one busy day cannot make the timeline unreadable. Lexical order
// of the names is still chronological order (".jsonl" < ".p001.jsonl").

// partBytes is the size at which Emit starts the day's next part. It is a
// soft cap: concurrent writers that each saw room may append past it.
var partBytes int64 = 128 << 20

// maxParts bounds the parts a day may have; the last one absorbs any overflow.
const maxParts = 1000

// dateFileRE matches a day's trace part, plain or gzipped, and captures its
// UTC date (m[1]) and gzip suffix (m[2]) so rotation/retention/prune can all
// key off the filename alone rather than re-opening every file to find its date.
var dateFileRE = regexp.MustCompile(`^trace-(\d{4}-\d{2}-\d{2})(?:\.p\d{3})?\.jsonl(\.gz)?$`)

// FileDate is the UTC date (YYYY-MM-DD) a trace file name belongs to.
func FileDate(name string) (string, bool) {
	m := dateFileRE.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func partName(date string, n int) string {
	if n == 0 {
		return "trace-" + date + ".jsonl"
	}
	return fmt.Sprintf("trace-%s.p%03d.jsonl", date, n)
}

// currentPart is the first part of date in dir with room left, or the last
// part when all are full.
func currentPart(dir, date string) (string, error) {
	for n := 0; n < maxParts-1; n++ {
		name := partName(date, n)
		info, err := os.Stat(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			return name, nil
		}
		if err != nil {
			return "", err
		}
		if info.Size() < partBytes {
			return name, nil
		}
	}
	return partName(date, maxParts-1), nil
}
