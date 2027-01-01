// Package store keeps the resource lane's state and config on disk.
//
// Writes are atomic (temp file, fsync, rename, fsync the directory), so a crash leaves either
// the old file or the new one, never a torn one. They are debounced: the manager marks the
// state dirty and a writer flushes at most once a second, and on shutdown.
package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

// WriteAtomic writes b to path so that a crash never leaves a partial file.
//
// When path is a symlink (dotfiles kept in a repository and linked into ~), the file it points
// to is written and the link is left in place; an existing file keeps its permissions, and perm
// applies only to a new one.
func WriteAtomic(path string, b []byte, perm os.FileMode) error {
	target, err := resolveLink(path)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(target); err == nil {
		perm = fi.Mode().Perm()
	}
	dir := filepath.Dir(target)
	f, err := os.CreateTemp(dir, "."+filepath.Base(target)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// resolveLink follows path through any symlinks to the file they name, which need not exist
// yet (a link to a file not created yet is written through, not replaced).
func resolveLink(path string) (string, error) {
	for i := 0; i < 40; i++ {
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			return path, nil
		}
		dest, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(path), dest)
		}
		path = dest
	}
	return "", fmt.Errorf("%s: too many levels of symbolic links", path)
}

// ---- config ----

// LoadConfig reads config.json over the defaults. On first run it writes the defaults, sized
// to this machine's memory. A config.json that does not parse is kept aside, not overwritten.
func LoadConfig(dir string, totalMB float64) (model.Config, []string) {
	var notes []string
	cfg := model.DefaultConfig()
	p := filepath.Join(dir, "config.json")
	b, err := os.ReadFile(p)
	switch {
	case os.IsNotExist(err):
		model.ScaleToMachine(&cfg, totalMB)
		if err := SaveConfig(dir, cfg); err != nil {
			notes = append(notes, "could not write config.json: "+err.Error())
		}
	case err != nil:
		notes = append(notes, "could not read config.json, using defaults: "+err.Error())
	default:
		if err := json.Unmarshal(b, &cfg); err != nil {
			bad := p + ".invalid-" + time.Now().Format("20060102-150405")
			_ = os.Rename(p, bad)
			cfg = model.DefaultConfig()
			model.ScaleToMachine(&cfg, totalMB)
			_ = SaveConfig(dir, cfg)
			notes = append(notes, fmt.Sprintf("config.json did not parse (%v); moved it to %s and wrote fresh defaults", err, bad))
		}
	}
	notes = append(notes, cfg.Sanitize(totalMB)...)
	return cfg, notes
}

func SaveConfig(dir string, cfg model.Config) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return WriteAtomic(filepath.Join(dir, "config.json"), append(b, '\n'), 0o644)
}

// ---- state ----

func statePath(dir string) string { return filepath.Join(dir, "state.json") }

// LoadState reads state.json and migrates it to the current version. A state file that does
// not parse is kept aside and a fresh state is used: the daemon rebuilds most of it from what
// is running within one sweep.
func LoadState(dir string, now time.Time) (model.State, []string) {
	st, notes, loaded := readState(dir)
	logs := st.UncleanedLogs
	if slices.ContainsFunc(logs, func(p string) bool { return strings.HasPrefix(filepath.Base(p), "events.log") }) {
		older, _ := filepath.Glob(filepath.Join(dir, "events.log.*")) // it may have been renamed since
		logs = append(logs, older...)
	}
	if !loaded || st.Version < 4 {
		logs = logsOf(dir)
	}
	if loaded {
		notes = append(notes, Migrate(&st, now)...)
	}
	var failed []string
	st.UncleanedLogs, failed = cleanLogs(logs)
	return st, append(notes, failed...)
}

// readState reads state.json as it is, or gives a fresh state and says why.
func readState(dir string) (st model.State, notes []string, loaded bool) {
	b, err := os.ReadFile(statePath(dir))
	if os.IsNotExist(err) {
		return model.NewState(), nil, false
	}
	if err != nil {
		return model.NewState(), []string{"could not read state.json: " + err.Error()}, false
	}
	if err := json.Unmarshal(b, &st); err != nil {
		bad := statePath(dir) + ".invalid-" + time.Now().Format("20060102-150405")
		_ = os.Rename(statePath(dir), bad)
		return model.NewState(), []string{fmt.Sprintf("state.json did not parse (%v); moved it to %s and started fresh", err, bad)}, false
	}
	return st, nil, true
}

// Saver writes the state at most once per interval, and on Flush.
type Saver struct {
	dir      string
	mu       sync.Mutex
	pending  []byte
	interval time.Duration
	stop     chan struct{}
	done     chan struct{}
	onErr    func(error)
}

func NewSaver(dir string, interval time.Duration, onErr func(error)) *Saver {
	s := &Saver{dir: dir, interval: interval, stop: make(chan struct{}), done: make(chan struct{}), onErr: onErr}
	go s.loop()
	return s
}

// Queue hands over a serialized state to be written. Only the latest one is kept.
func (s *Saver) Queue(b []byte) {
	s.mu.Lock()
	s.pending = b
	s.mu.Unlock()
}

func (s *Saver) loop() {
	defer close(s.done)
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			s.Flush()
		case <-s.stop:
			s.Flush()
			return
		}
	}
}

// Flush writes any queued state now.
func (s *Saver) Flush() {
	s.mu.Lock()
	b := s.pending
	s.pending = nil
	s.mu.Unlock()
	if b == nil {
		return
	}
	if err := WriteAtomic(statePath(s.dir), b, 0o600); err != nil && s.onErr != nil {
		s.onErr(err)
	}
}

// Close flushes and stops the writer.
func (s *Saver) Close() {
	close(s.stop)
	<-s.done
}
