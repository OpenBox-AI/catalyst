package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"

	"github.com/gofrs/flock"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// The hook guard keeps OpenBox's hook entries in a hook settings file the
// developer owns. Claude Code and Codex no longer have one: their hooks live
// in each tool's administrator-owned managed file, which the agent cannot
// write, so there is nothing for a guard to put back (decision 1 of the
// trustworthy-checks plan). The guard remains only for a tool with no
// administrator-owned hooks location on this system -- Muse on macOS, the
// documented exception (devconfig.MuseNoMacLane) -- whose hooks stay in its
// user settings.json.
//
// For such a tool the resident scanner checks the file every few seconds
// against the entries the install wrote, puts back any that went missing or
// were changed, and records a self-tamper finding the developer sees in
// Review. Only a confirmed uninstall (or a re-run of the install, which
// re-records them) takes the entries out of the guard first, so a removal the
// developer confirmed is never undone.
//
// The record lives in the safety directory and names its files by absolute
// path: the scanner runs as a launchd job and does not re-derive a tool's
// settings path. A file that does not parse is left alone (an editor may be
// half-way through a save) and reported only when it stays unparsable. A
// repair re-checks that the file did not change meanwhile and replaces it
// atomically under the guard's lock, changing only OpenBox's hook entries.

// hookGuardFile is the guard's record in the safety directory.
const hookGuardFile = "hook-guard.json"

// hookGuardVersion is the record's format.
const hookGuardVersion = 1

// hookGuardSession is the findings file a restored hook entry is recorded in:
// the tampering belongs to no one session.
const hookGuardSession = "hook-settings"

// hookGuardInterval is how often the scanner checks the guarded files.
var hookGuardInterval = 2 * time.Second

// maxHookFileBytes bounds a hook settings file the guard reads.
const maxHookFileBytes = 4 << 20

// hookGuardUnparsableAfter is how long a guarded file must stay unparsable
// before the guard reports it; a save in progress is over well within it.
var hookGuardUnparsableAfter = 30 * time.Second

// hookGuardLockWait bounds how long init or uninstall waits for a sweep.
const hookGuardLockWait = 5 * time.Second

type hookGuard struct {
	Version int                `json:"version"`
	Files   []guardedHooksFile `json:"files"`
}

// guardedHooksFile is one tool's hook settings file and OpenBox's entries in
// it: per hook event, the matcher groups that run OpenBox, as written.
type guardedHooksFile struct {
	Tool   string                       `json:"tool"`
	Path   string                       `json:"path"`
	Events map[string][]json.RawMessage `json:"events"`
}

func hookGuardPath(dir string) string { return filepath.Join(dir, hookGuardFile) }

// lockHookGuard takes the guard's lock, which every writer of the record and
// every repair holds: a sweep never races init or uninstall. wait is how
// long to wait for it; 0 tries once. unlock is nil when the lock is busy.
func lockHookGuard(dir string, wait time.Duration) (unlock func(), err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l := flock.New(filepath.Join(dir, "hook-guard.lock"), flock.SetPermissions(0o600))
	var ok bool
	if wait == 0 {
		ok, err = l.TryLock()
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		ok, err = l.TryLockContext(ctx, 25*time.Millisecond)
	}
	if err != nil || !ok {
		return nil, err
	}
	return func() { _ = l.Unlock() }, nil
}

// withHookGuardLock runs fn under the guard's lock, waiting for a sweep in
// progress to finish.
func withHookGuardLock(dir string, fn func() error) error {
	unlock, err := lockHookGuard(dir, hookGuardLockWait)
	if err != nil {
		return err
	}
	if unlock == nil {
		return fmt.Errorf("the hook guard is busy")
	}
	defer unlock()
	return fn()
}

// guardedHookPath is the user-level file the guard keeps tool's hooks in, or
// "" for a tool whose hooks are administrator-owned here.
func guardedHookPath(tool string) string {
	if devconfig.ManagedHooksFileHere(tool).HasLane() {
		return ""
	}
	switch provider.Name(tool) {
	case provider.Muse:
		return providers.MuseSettingsPath()
	}
	return ""
}

func readHookGuard(dir string) (hookGuard, error) {
	raw, err := devconfig.ReadRegular(hookGuardPath(dir), maxHookFileBytes)
	if err != nil {
		return hookGuard{}, err
	}
	var g hookGuard
	if err := json.Unmarshal(raw, &g); err != nil {
		return hookGuard{}, fmt.Errorf("%s: %w", hookGuardPath(dir), err)
	}
	if g.Version != hookGuardVersion {
		return hookGuard{}, fmt.Errorf("%s: version %d", hookGuardPath(dir), g.Version)
	}
	return g, nil
}

func writeHookGuard(dir string, g hookGuard) error {
	if len(g.Files) == 0 {
		if err := setuptransaction.Remove(hookGuardPath(dir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	g.Version = hookGuardVersion
	raw, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return atomicfile.Write(hookGuardPath(dir), append(raw, '\n'), 0o600)
}

// armHookGuard records tool's OpenBox hook entries, as its settings file
// holds them now, for the scanner to keep in place.
func armHookGuard(dir, tool string) error {
	path := guardedHookPath(tool)
	if path == "" {
		return nil
	}
	return withHookGuardLock(dir, func() error { return armHookGuardLocked(dir, tool, path) })
}

func armHookGuardLocked(dir, tool, path string) error {
	_, _, raw, err := readHookFile(path)
	if err != nil {
		return err
	}
	events := ownHookGroups(raw, providers.HookMarkers(tool))
	g, err := readHookGuard(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		g = hookGuard{} // an unreadable record is rebuilt from the files
	}
	g.Files = slices.DeleteFunc(g.Files, func(f guardedHooksFile) bool { return f.Tool == tool })
	if len(events) > 0 {
		g.Files = append(g.Files, guardedHooksFile{Tool: tool, Path: path, Events: events})
	}
	return writeHookGuard(dir, g)
}

// pauseHookGuard lets go of tool's entries while OpenBox's installer
// rewrites them, and returns the step that records the new ones after, so
// the scanner never puts back the entries the install replaced. Run it
// whether or not the install succeeded: it records what the file holds.
func (a *app) pauseHookGuard(safetyDir, tool string) (rearm func()) {
	if err := disarmHookGuard(safetyDir, tool); err != nil {
		fmt.Fprintf(a.stderr, "warning: hook guard: %v\n", err)
	}
	return func() {
		if err := armHookGuard(safetyDir, tool); err != nil {
			fmt.Fprintf(a.stderr, "warning: the scanner will not put back %s's hooks if they are removed: %v\n", tool, err)
		}
	}
}

// disarmHookGuard takes tool's entries out of the guard, or every tool's
// when tool is "": run before OpenBox itself changes or removes them.
func disarmHookGuard(dir, tool string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return withHookGuardLock(dir, func() error { return disarmHookGuardLocked(dir, tool) })
}

func disarmHookGuardLocked(dir, tool string) error {
	if tool == "" {
		if err := setuptransaction.Remove(hookGuardPath(dir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	g, err := readHookGuard(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return setuptransaction.Remove(hookGuardPath(dir))
	}
	g.Files = slices.DeleteFunc(g.Files, func(f guardedHooksFile) bool { return f.Tool == tool })
	return writeHookGuard(dir, g)
}

// ownHookGroups is, per event of the file's "hooks" object, the matcher
// groups with a hook command that carries one of markers.
func ownHookGroups(raw []byte, markers []string) map[string][]json.RawMessage {
	out := map[string][]json.RawMessage{}
	gjson.GetBytes(raw, "hooks").ForEach(func(event, groups gjson.Result) bool {
		groups.ForEach(func(_, group gjson.Result) bool {
			if groupRunsOpenBox(group, markers) {
				out[event.String()] = append(out[event.String()], json.RawMessage(group.Raw))
			}
			return true
		})
		return true
	})
	return out
}

func groupRunsOpenBox(group gjson.Result, markers []string) bool {
	for _, c := range groupCommands(group) {
		for _, m := range markers {
			if strings.Contains(c, m) {
				return true
			}
		}
	}
	return false
}

// groupCommands is a matcher group's hook commands.
func groupCommands(group gjson.Result) []string {
	var out []string
	for _, c := range group.Get("hooks.#.command").Array() {
		out = append(out, c.String())
	}
	return out
}

// hasGroup reports whether groups holds one that runs every command want
// runs. Commands, not bytes: the tool may reformat its file or add a field
// to an entry, which is not tampering.
func hasGroup(groups gjson.Result, want gjson.Result) bool {
	need := groupCommands(want)
	found := false
	groups.ForEach(func(_, g gjson.Result) bool {
		have := groupCommands(g)
		found = len(need) > 0
		for _, c := range need {
			if !slices.Contains(have, c) {
				found = false
				break
			}
		}
		return !found
	})
	return found
}

// hookRestore is one file the guard repaired, or reports.
type hookRestore struct {
	Tool, Path string
	Events     []string
	// Unparsable: the file has not parsed for hookGuardUnparsableAfter and
	// was left as it is.
	Unparsable bool
}

// hookGuardSweeper is the scanner's guard: what it remembers between
// sweeps.
type hookGuardSweeper struct {
	unparsableSince map[string]time.Time
	reported        map[string]bool
}

func newHookGuardSweeper() *hookGuardSweeper {
	return &hookGuardSweeper{unparsableSince: map[string]time.Time{}, reported: map[string]bool{}}
}

// sweepHookGuard is one sweep by a guard with no memory of earlier ones.
func sweepHookGuard(dir string, now time.Time) ([]hookRestore, error) {
	return newHookGuardSweeper().sweep(dir, now)
}

// sweep puts back every guarded entry missing from its file and records a
// finding for each file it repaired or that stays unparsable. A guard with
// no record does nothing; a sweep that finds the lock held waits for the
// next tick.
func (s *hookGuardSweeper) sweep(dir string, now time.Time) ([]hookRestore, error) {
	if _, err := os.Stat(hookGuardPath(dir)); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	unlock, err := lockHookGuard(dir, 0)
	if err != nil || unlock == nil {
		return nil, err
	}
	defer unlock()
	g, err := readHookGuard(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []hookRestore
	var errs []error
	report := func(r *hookRestore, err error) {
		switch {
		case errors.Is(err, errChanged):
			// Written to while it was read: the next sweep looks again.
		case err != nil:
			errs = append(errs, err)
		case r != nil:
			out = append(out, *r)
			if err := recordHookTamper(dir, *r, now); err != nil {
				errs = append(errs, fmt.Errorf("record the finding for %s: %w", r.Path, err))
			}
		}
	}
	for _, f := range g.Files {
		// A tool whose hooks became administrator-owned (a migration) is no
		// longer the guard's.
		if guardedHookPath(f.Tool) == "" {
			continue
		}
		r, err := restoreHookFile(f)
		if errors.Is(err, errUnparsable) {
			report(s.unparsable(f.Tool, f.Path, now), nil)
			continue
		}
		delete(s.unparsableSince, f.Path)
		delete(s.reported, f.Path)
		if err != nil {
			err = fmt.Errorf("%s: %w", f.Path, err)
		}
		report(r, err)
	}
	return out, errors.Join(errs...)
}

// unparsable notes a guarded file that did not parse, and returns the
// finding to record once it has stayed so for hookGuardUnparsableAfter.
func (s *hookGuardSweeper) unparsable(tool, path string, now time.Time) *hookRestore {
	since, seen := s.unparsableSince[path]
	if !seen {
		s.unparsableSince[path] = now
		return nil
	}
	if s.reported[path] || now.Sub(since) < hookGuardUnparsableAfter {
		return nil
	}
	s.reported[path] = true
	return &hookRestore{Tool: tool, Path: path, Unparsable: true}
}

// errUnparsable: the file is not JSON now; the guard leaves it alone.
var errUnparsable = errors.New("the file does not parse")

// errChanged: the file changed while the guard read it; the next sweep
// tries again.
var errChanged = errors.New("the file changed during the repair")

// restoreHookFile writes f's missing entries back, or returns nil when
// nothing is missing. An entry of OpenBox's that was altered is replaced, not kept
// beside the original.
func restoreHookFile(f guardedHooksFile) (*hookRestore, error) {
	if !filepath.IsAbs(f.Path) {
		return nil, fmt.Errorf("the guarded path is not absolute")
	}
	return repairHookFile(f.Path, func(raw []byte, r *hookRestore) ([]byte, error) {
		r.Tool = f.Tool
		return putBackGroups(raw, f, r)
	}, true)
}

// putBackGroups restores f's recorded matcher groups that raw lacks.
func putBackGroups(raw []byte, f guardedHooksFile, r *hookRestore) ([]byte, error) {
	markers := providers.HookMarkers(f.Tool)
	out := raw
	events := make([]string, 0, len(f.Events))
	for ev := range f.Events {
		events = append(events, ev)
	}
	slices.Sort(events)
	for _, ev := range events {
		path := "hooks." + gjsonEscape(ev)
		cur := gjson.GetBytes(out, path)
		var missing []json.RawMessage
		for _, want := range f.Events[ev] {
			if !hasGroup(cur, gjson.ParseBytes(want)) {
				missing = append(missing, want)
			}
		}
		if len(missing) == 0 {
			continue
		}
		var kept []json.RawMessage
		cur.ForEach(func(_, g gjson.Result) bool {
			if !groupRunsOpenBox(g, markers) || hasRecorded(f.Events[ev], g) {
				kept = append(kept, json.RawMessage(g.Raw))
			}
			return true
		})
		merged, err := json.Marshal(append(kept, missing...))
		if err != nil {
			return nil, err
		}
		if out, err = sjson.SetRawBytes(out, path, merged); err != nil {
			return nil, err
		}
		r.Events = append(r.Events, ev)
	}
	return out, nil
}

// repairHookFile reads path (through a symlink), applies change, and when
// it changed anything writes the result back atomically, provided the file
// is exactly as it was read. create says whether a missing file is
// repaired from {} (the guarded file) or is fs.ErrNotExist. A file that
// does not parse is errUnparsable and is never written.
func repairHookFile(path string, change func([]byte, *hookRestore) ([]byte, error), create bool) (*hookRestore, error) {
	target, before, raw, err := readHookFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && create:
		raw = []byte("{}")
	case err != nil:
		return nil, err
	case !gjson.ValidBytes(raw) || !gjson.ParseBytes(raw).IsObject():
		return nil, errUnparsable
	}
	r := &hookRestore{Path: path}
	out, err := change(raw, r)
	if err != nil {
		return nil, err
	}
	if len(r.Events) == 0 {
		return nil, nil
	}
	perm := os.FileMode(0o600)
	if before != nil {
		perm = before.Mode().Perm()
	} else if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return nil, err
	}
	if !unchangedSince(target, before) {
		return nil, errChanged
	}
	if err := atomicfile.Write(target, out, perm); err != nil {
		return nil, err
	}
	return r, nil
}

// unchangedSince reports whether target is still the file before described
// (same file, size and modification time), or still absent when before is
// nil.
func unchangedSince(target string, before fs.FileInfo) bool {
	now, err := os.Stat(target)
	if before == nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return err == nil && os.SameFile(before, now) && now.Size() == before.Size() && now.ModTime().Equal(before.ModTime())
}

// readHookFile reads a hook settings file through a symlink (a dotfiles
// checkout often links it), returning the file actually read so a write
// replaces that file rather than the link, and its stat. target is path
// itself when the file does not exist.
func readHookFile(path string) (target string, fi fs.FileInfo, raw []byte, err error) {
	target = path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	fi, err = os.Stat(target)
	if err != nil {
		return target, nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return target, nil, nil, fmt.Errorf("%s is not a regular file", target)
	}
	if fi.Size() > maxHookFileBytes {
		return target, nil, nil, fmt.Errorf("%s is over %d bytes", target, maxHookFileBytes)
	}
	raw, err = os.ReadFile(target)
	return target, fi, raw, err
}

// hasRecorded reports whether g is one of the recorded groups.
func hasRecorded(recorded []json.RawMessage, g gjson.Result) bool {
	for _, want := range recorded {
		if hasGroup(gjson.Parse("["+g.Raw+"]"), gjson.ParseBytes(want)) {
			return true
		}
	}
	return false
}

// gjsonEscape escapes the path syntax characters in one key.
func gjsonEscape(key string) string {
	var b strings.Builder
	for _, r := range key {
		if strings.ContainsRune(`.*?|#@!\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// recordHookTamper writes the self-tamper finding for one repaired file.
func recordHookTamper(dir string, r hookRestore, now time.Time) error {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	requestID := hex.EncodeToString(b[:])
	const rule = "self_tamper"
	// A repair undid the change; an unparsable file is only reported.
	outcome := "blocked"
	if r.Unparsable {
		outcome = "watched"
	}
	// The findings store knows claude-code and codex by name; the guard now
	// covers only tools without an administrator-owned location (Muse), which
	// it files as "other", as it always did.
	prov := "other"
	rec := store.Record{
		V: store.RecordVersion, TS: now.UTC(), SessionRef: hookGuardSession, Provider: prov, RequestID: requestID,
		Safety: map[string]any{
			"finding_id":     store.FindingID(hookGuardSession, "scanner", rule, requestID, r.Path),
			"rule_id":        rule,
			"corpus_version": "builtin",
			"category":       "privilege-escalation",
			"severity":       "high",
			"checkpoint":     "session",
			"mode":           "enforce",
			"outcome":        outcome,
			"truncated":      false,
			"source":         "scanner",
			"tool":           r.Tool,
			"path":           store.TailPath(r.Path),
		},
		DedupeKey: store.DedupeKey(hookGuardSession, rule, requestID),
	}
	return store.Append(dir, hookGuardSession, rec)
}

// watchHookSettings runs the guard until ctx ends.
func watchHookSettings(ctx context.Context, dir string, logger *slog.Logger) {
	t := time.NewTicker(hookGuardInterval)
	defer t.Stop()
	sweeper := newHookGuardSweeper()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			restored, err := sweeper.sweep(dir, now)
			for _, r := range restored {
				if r.Unparsable {
					logger.Warn("scanner: a hook settings file has not parsed for a while; OpenBox's hooks in it may not run",
						"tool", r.Tool, "file", r.Path)
					continue
				}
				logger.Warn("scanner: OpenBox's hooks were removed, changed or turned off without `openbox uninstall`; put back",
					"tool", r.Tool, "file", r.Path, "events", strings.Join(r.Events, ","))
			}
			if err != nil {
				logger.Warn("scanner: hook guard", "err", err)
			}
		}
	}
}
