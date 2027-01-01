package store

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// RotatingFile is an append-only log file that rolls over at a size limit, keeping a few old
// files (path.1 is the newest of them).
type RotatingFile struct {
	path  string
	limit int64
	keep  int
	mu    sync.Mutex
	f     *os.File
	size  int64
}

var _ io.Writer = (*RotatingFile)(nil)

func NewRotatingFile(path string, limit int64, keep int) *RotatingFile {
	return &RotatingFile{path: path, limit: limit, keep: keep}
}

func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	if r.size+int64(len(p)) > r.limit {
		r.rotate()
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *RotatingFile) open() error {
	f, err := os.OpenFile(r.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	fi, _ := f.Stat()
	r.f, r.size = f, 0
	if fi != nil {
		r.size = fi.Size()
	}
	return nil
}

func (r *RotatingFile) rotate() {
	if r.f != nil {
		r.f.Close()
	}
	for i := r.keep - 1; i >= 1; i-- {
		_ = os.Rename(r.path+"."+strconv.Itoa(i), r.path+"."+strconv.Itoa(i+1))
	}
	_ = os.Rename(r.path, r.path+".1")
	_ = r.open()
}

func (r *RotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	return r.f.Close()
}

// typedCommand is where versions before state 4 wrote a command as it was typed: after "auto: " or
// "(last command: " in the events log, in what is said of one that ran away, and at the end of a line of a receipt.
var typedCommand = regexp.MustCompile(`( auto: |RUNAWAY (?:stopped|refused|trial for|resolved:|some processes of) |allow one run of |keep blocking |\(last command: |next time ask [\d.]+ GB  )\S.*$`)

// eventLine is how each line of the events log starts. A line there that starts otherwise goes on
// with a command of several lines.
var eventLine = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d [A-Z]`)

func withoutCommands(log string, events bool) string {
	var out strings.Builder
	inCommand := false
	for line := range strings.Lines(log) {
		if events && inCommand && !eventLine.MatchString(line) {
			continue
		}
		body := strings.TrimSuffix(line, "\n")
		clean := typedCommand.ReplaceAllString(body, "${1}[command removed]")
		inCommand = clean != body
		out.WriteString(clean + line[len(body):])
	}
	return out.String()
}

// logsOf are the files that commands were written to: the events log, its older copies, the
// receipts and the service's own log beside dir.
func logsOf(dir string) []string {
	events, _ := filepath.Glob(filepath.Join(dir, "events.log*"))
	receipts, _ := filepath.Glob(filepath.Join(dir, "receipts", "*.txt"))
	return append(append(events, receipts...), filepath.Join(filepath.Dir(dir), "resources.log"))
}

// cleanLogs takes the commands out of files. It returns those it could not clean, with a note
// for each.
func cleanLogs(files []string) (left, notes []string) {
	for _, p := range files {
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			continue
		}
		if err == nil {
			clean := withoutCommands(string(b), strings.HasPrefix(filepath.Base(p), "events.log"))
			if clean == string(b) {
				continue
			}
			err = os.WriteFile(p, []byte(clean), 0o600) // in place: the service writes its log through an open file
		}
		if err != nil {
			left, notes = append(left, p), append(notes, "could not remove commands from "+p+": "+err.Error())
		}
	}
	return left, notes
}
