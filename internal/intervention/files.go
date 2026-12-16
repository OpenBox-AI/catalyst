package intervention

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Append writes one complete JSON line with O_APPEND, as the diagnostic
// stream does. Concurrent hook processes need neither an index nor a lock.
func Append(home string, e Entry) error {
	if home == "" || !e.valid() {
		return errors.New("intervention: invalid history entry or home")
	}
	e.At = e.At.UTC()
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	dir := Dir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := checkDir(dir); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	name := FileName(e.At)
	if info, err := root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return errors.New("intervention: history shard is not a regular file")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := openAppendShard(root, name)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("intervention: history shard is not a regular file")
	}
	if err == nil && info.Mode().Perm() != 0o600 {
		err = f.Chmod(0o600)
	}
	if err == nil && info.Size() > 0 {
		// A killed writer may have left a partial line. Delimit it so a
		// subsequent successful append can still be read independently.
		var last [1]byte
		if _, err = f.ReadAt(last[:], info.Size()-1); err == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	if err == nil {
		_, err = f.Write(append(line, '\n'))
	}
	return errors.Join(err, f.Close())
}

func openAppendShard(root *os.Root, name string) (*os.File, error) {
	const flags = os.O_RDWR | os.O_APPEND
	// Separate open and exclusive creation. On simultaneous first writes,
	// os.Root can observe an absent name before a peer creates it.
	for range 3 {
		f, err := root.OpenFile(name, flags, 0)
		if !errors.Is(err, fs.ErrNotExist) {
			return f, err
		}
		f, err = root.OpenFile(name, flags|os.O_CREATE|os.O_EXCL, 0o600)
		if !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrNotExist) {
			return f, err
		}
	}
	return nil, fmt.Errorf("intervention: could not open history shard %s", name)
}

func checkDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("intervention: history directory is not a directory")
	}
	return nil
}

func readDir(dir string) ([]os.DirEntry, error) {
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	return os.ReadDir(dir)
}

func fileDay(name string) (string, bool) {
	date, ok := strings.CutPrefix(name, "alignment-")
	date, ok2 := strings.CutSuffix(date, ".jsonl")
	_, err := time.Parse(time.DateOnly, date)
	return date, ok && ok2 && err == nil
}

// ListFiles returns the UTC shards a window retains, in filename order.
// Non-regular files and other files under the history directory do not
// contribute entries.
func ListFiles(dir string, now time.Time, window time.Duration) ([]string, error) {
	entries, err := readDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	oldest, latest := WindowStart(now, window).Format(time.DateOnly), now.UTC().Format(time.DateOnly)
	var out []string
	for _, e := range entries {
		if day, ok := fileDay(e.Name()); e.Type().IsRegular() && ok && day >= oldest && day <= latest {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Read returns retained events in ascending time and ID order, tolerating
// malformed and partial lines without exposing arbitrary JSON fields.
func Read(home string, since, now time.Time, window time.Duration) ([]Entry, error) {
	if home == "" {
		return nil, nil
	}
	dir := Dir(home)
	names, err := ListFiles(dir, now, window)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var entries []Entry
	var errs []error
	for _, name := range names {
		err := readFile(root, name, &entries)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return InWindow(entries, since, now, window), errors.Join(errs...)
}

func readFile(root *os.Root, name string, entries *[]Entry) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, maxLineBytes+1)
	long := false
	for {
		line, err := br.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			long = true
			continue
		case errors.Is(err, io.EOF):
			return nil // unfinished trailing line
		case err != nil:
			return err
		}
		if !long {
			if e, ok := DecodeLine(line[:len(line)-1]); ok && FileName(e.At) == name {
				*entries = append(*entries, e)
			}
		}
		long = false
	}
}

// Sweep removes the daily shards wholly outside window. It never rewrites a
// live shard while another process may append. Reads still apply the exact
// time cutoff within the boundary day.
func Sweep(home string, now time.Time, window time.Duration) error {
	if home == "" {
		return nil
	}
	dir := Dir(home)
	entries, err := readDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	oldest := WindowStart(now, window).Format(time.DateOnly)
	var errs []error
	for _, e := range entries {
		if day, ok := fileDay(e.Name()); e.Type().IsRegular() && ok && day < oldest {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("intervention: prune %s: %w", e.Name(), err))
			}
		}
	}
	return errors.Join(errs...)
}
