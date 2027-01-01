package constraints

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const (
	ProtectionVersion         = 1
	ProtectionUntilSessionEnd = "until_session_end"
	ProtectionPathsLimit      = 32
	ProtectionActiveLimit     = 32
	ProtectionHistoryLimit    = 64
	protectionHistoryBytes    = 32 << 10
	protectionReserveBytes    = 16 << 10
	protectionHistoryAge      = 30 * 24 * time.Hour
)

var (
	ErrProtectionRevision    = errors.New("session protection revision changed; reload the session and retry")
	ErrProtectionUnsupported = errors.New("session protection requires a compatible CLI; saved enforcement state was not changed")
)

type ProtectionPreset struct {
	ID             string    `json:"id"`
	Paths          []string  `json:"paths"`
	CanonicalPaths []string  `json:"canonical_paths,omitempty"`
	Origin         string    `json:"origin"`
	Lifetime       string    `json:"lifetime"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
	EndedAt        time.Time `json:"ended_at,omitzero"`
}
type ProtectionState struct {
	SchemaVersion  int                `json:"schema_version"`
	Revision       int                `json:"revision"`
	Presets        []ProtectionPreset `json:"presets"`
	LastSessionEnd time.Time          `json:"last_session_end,omitzero"`
}

// ProtectionViewOf omits on-disk canonical anchors from the UI contract.
func ProtectionViewOf(s State) ProtectionState {
	v := ProtectionState{SchemaVersion: ProtectionVersion, Presets: []ProtectionPreset{}}
	if s.Protection == nil {
		return v
	}
	v = *s.Protection
	v.Presets = append([]ProtectionPreset{}, s.Protection.Presets...)
	for i := range v.Presets {
		v.Presets[i].CanonicalPaths = nil
	}
	return v
}
func ActiveProtectionCount(s State) int {
	n := 0
	if s.Protection != nil {
		for _, p := range s.Protection.Presets {
			if p.Status == "active" {
				n++
			}
		}
	}
	return n
}

// Required enforcement state must never be reset as an empty session.
func hasProtectionRaw(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	_, ok := fields["protection"]
	return ok
}

func validateProtectionRaw(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	p, ok := fields["protection"]
	if !ok {
		return nil
	}
	var v ProtectionState
	d := json.NewDecoder(bytes.NewReader(p))
	d.DisallowUnknownFields()
	if d.Decode(&v) != nil || v.SchemaVersion != ProtectionVersion || v.Revision < 0 || len(v.Presets) > ProtectionActiveLimit+ProtectionHistoryLimit {
		return ErrProtectionUnsupported
	}
	ids := map[string]bool{}
	for _, p := range v.Presets {
		if p.ID == "" || ids[p.ID] || p.Origin != "developer" || p.Lifetime != ProtectionUntilSessionEnd || p.CreatedAt.IsZero() {
			return ErrProtectionUnsupported
		}
		ids[p.ID] = true
		if p.Status != "active" && p.Status != "released" && p.Status != "expired" {
			return ErrProtectionUnsupported
		}
		if p.Status == "active" {
			if len(p.Paths) == 0 || len(p.Paths) > ProtectionPathsLimit || len(p.Paths) != len(p.CanonicalPaths) {
				return ErrProtectionUnsupported
			}
			for i, g := range p.Paths {
				if validateProtectionPath(g) != nil || !filepath.IsAbs(p.CanonicalPaths[i]) {
					return ErrProtectionUnsupported
				}
			}
		}
	}
	return nil
}
func validateProtectionPath(p string) error {
	if p == "" || len(p) > 512 || !utf8.ValidString(p) || filepath.IsAbs(p) || strings.ContainsAny(p, "\\{}:") || strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return errors.New("protection paths must be relative UTF-8 paths/globs of at most 512 bytes")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "**") && seg != "**" {
			return errors.New("protection paths cannot contain traversal, empty segments or partial ** segments")
		}
		if _, err := path.Match(seg, ""); err != nil {
			return fmt.Errorf("invalid protection glob: %w", err)
		}
	}
	return nil
}

// Missing leaves are allowed, but broken symlinks, loops and access errors
// never silently fall back to a lexical spelling.
func strictCanonical(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", errors.New("path is not absolute")
	}
	p = filepath.Clean(p)
	rest := []string{}
	for {
		_, err := os.Lstat(p)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(p)
			if err != nil {
				return "", err
			}
			return filepath.Join(append([]string{resolved}, rest...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", err
		}
		rest = append([]string{filepath.Base(p)}, rest...)
		p = parent
	}
}
func canonicalProtectionPattern(root, g string) (string, error) {
	parts := strings.Split(g, "/")
	i := 0
	for i < len(parts) && !strings.ContainsAny(parts[i], "*?[") {
		i++
	}
	anchor := filepath.Join(append([]string{root}, parts[:i]...)...)
	canonical, err := strictCanonical(anchor)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(append([]string{canonical}, parts[i:]...)...)), nil
}
func SetProtection(ctx context.Context, scope Scope, expected int, paths []string, lifetime string) (State, error) {
	if lifetime != ProtectionUntilSessionEnd {
		return State{}, errors.New("lifetime must be until_session_end")
	}
	if len(paths) == 0 || len(paths) > ProtectionPathsLimit {
		return State{}, errors.New("provide between 1 and 32 protection paths")
	}
	paths = append([]string(nil), paths...)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	for _, p := range paths {
		if err := validateProtectionPath(p); err != nil {
			return State{}, err
		}
	}
	return UpdateCtx(ctx, scope, func(s *State) error {
		if s.Recovery != nil {
			return errors.New("restore the session before adding protection")
		}
		if !s.SealedAt.IsZero() || s.AdoptedBy != "" {
			return errors.New("session has ended; start or resume a session before adding protection")
		}
		if ProtectionViewOf(*s).Revision != expected {
			return ErrProtectionRevision
		}
		root, err := filepath.EvalSymlinks(scope.Checkout)
		if err != nil || root != scope.Checkout {
			return errors.New("canonical checkout identity is unavailable or changed")
		}
		if ActiveProtectionCount(*s) >= ProtectionActiveLimit {
			return errors.New("session already has 32 active protection presets")
		}
		canonical := make([]string, len(paths))
		for i, p := range paths {
			canonical[i], err = canonicalProtectionPattern(root, p)
			if err != nil {
				return fmt.Errorf("cannot resolve protected path: %w", err)
			}
		}
		if s.Protection == nil {
			s.Protection = &ProtectionState{SchemaVersion: ProtectionVersion}
		}
		sum := sha256.Sum256([]byte(scope.Key() + "\x00" + strconv.Itoa(expected+1) + "\x00" + strings.Join(paths, "\x00")))
		p := ProtectionPreset{ID: "P-" + hex.EncodeToString(sum[:12]), Paths: paths, CanonicalPaths: canonical, Origin: "developer", Lifetime: lifetime, Status: "active", CreatedAt: nowFn().UTC()}
		s.Protection.Presets = append(s.Protection.Presets, p)
		protectionChanged(s)
		return nil
	})
}
func RemoveProtection(ctx context.Context, scope Scope, expected int, id string) (State, error) {
	return UpdateCtx(ctx, scope, func(s *State) error {
		if ProtectionViewOf(*s).Revision != expected {
			return ErrProtectionRevision
		}
		if s.Protection != nil {
			for i := range s.Protection.Presets {
				p := &s.Protection.Presets[i]
				if p.ID == id && p.Status == "active" {
					p.Status = "released"
					p.EndedAt = nowFn().UTC()
					protectionChanged(s)
					return nil
				}
			}
		}
		return errors.New("active session protection preset not found")
	})
}
func protectionChanged(s *State) {
	s.Protection.Revision++
	s.Verdicts = nil
	s.AlignmentRetries = nil
	// Outstanding desktop grants cannot survive changes to protection.
	if s.DesktopTurnNonce != "" {
		s.DesktopTurnNonce = NewUID()
	}
	s.InjectionPending = true
}
func expireProtection(s *State, at time.Time) {
	if s.Protection == nil {
		return
	}
	changed := false
	for i := range s.Protection.Presets {
		p := &s.Protection.Presets[i]
		if p.Status == "active" {
			p.Status = "expired"
			p.EndedAt = at
			changed = true
		}
	}
	s.Protection.LastSessionEnd = at
	if changed {
		protectionChanged(s)
	}
}
func compactProtection(s *State, now time.Time) {
	if s.Protection == nil {
		return
	}
	var history []ProtectionPreset
	for _, p := range s.Protection.Presets {
		if p.Status != "active" && now.Sub(p.EndedAt) <= protectionHistoryAge {
			p.CanonicalPaths = nil
			history = append(history, p)
		}
	}
	slices.SortStableFunc(history, func(a, b ProtectionPreset) int { return b.EndedAt.Compare(a.EndedAt) })
	keep := map[string]bool{}
	size := 0
	for _, p := range history {
		b, _ := json.Marshal(p)
		if len(keep) >= ProtectionHistoryLimit || size+len(b) > protectionHistoryBytes {
			continue
		}
		keep[p.ID] = true
		size += len(b)
	}
	kept := make([]ProtectionPreset, 0, len(s.Protection.Presets))
	for _, p := range s.Protection.Presets {
		if p.Status == "active" {
			kept = append(kept, p)
		} else if keep[p.ID] {
			p.CanonicalPaths = nil
			kept = append(kept, p)
		}
	}
	s.Protection.Presets = kept
}

// CheckProtection is independent of inferred rules, alignment settings, cached
// verdicts, accepted allow rules, acknowledgements and timeout waivers.
func CheckProtection(s State, changes []FileChange) []Finding {
	if ActiveProtectionCount(s) == 0 || len(changes) == 0 {
		return nil
	}
	unavailable := protectionUnavailable
	root, err := filepath.EvalSymlinks(s.ProjectRoot)
	if err != nil || root != s.ProjectRoot {
		return unavailable("protected checkout identity cannot be resolved")
	}
	for _, fc := range changes {
		if fc.Path == "" || fc.Coverage == CoverageUnavailable || fc.Op == OpRename && fc.OldPath == "" {
			return unavailable("protected change path cannot be resolved")
		}
		for _, pair := range [][2]string{{fc.Path, fc.CanonicalPath}, {fc.OldPath, fc.OldCanonicalPath}} {
			if pair[0] == "" {
				continue
			}
			canon, err := strictCanonical(pair[0])
			if err != nil {
				return unavailable("protected change path cannot be resolved")
			}
			for _, p := range s.Protection.Presets {
				if p.Status != "active" {
					continue
				}
				for i, g := range p.Paths {
					patterns, err := p.patterns(root, i)
					if err != nil {
						return unavailable("protected pattern cannot be resolved")
					}
					for _, pattern := range patterns {
						for _, candidate := range []string{pair[0], canon, pair[1]} {
							if candidate != "" && (protectionPatternMatches(pattern, candidate, false) || (fc.Op == OpRename || fc.Op == OpDelete) && protectionPatternMatches(pattern, candidate, true)) {
								return []Finding{{Kind: KindPathScope, Result: ResultViolation, ConstraintUID: p.ID, DisplayID: p.ID, Path: canon, Match: g, Fingerprint: Fingerprint("session_protection", canon), Reason: "session protected path matches " + g}}
							}
						}
					}
				}
			}
		}
	}
	return nil
}

func protectionUnavailable(reason string) []Finding {
	return []Finding{{Kind: KindPathScope, Result: ResultUnavailable, Reason: reason, Fingerprint: Fingerprint("session_protection", reason)}}
}

// patterns are the absolute spellings of the preset's path i: as written, as
// it resolved when it was set, and as it resolves now.
func (p ProtectionPreset) patterns(root string, i int) ([]string, error) {
	current, err := canonicalProtectionPattern(root, p.Paths[i])
	if err != nil {
		return nil, err
	}
	return []string{filepath.ToSlash(filepath.Join(root, p.Paths[i])), p.CanonicalPaths[i], current}, nil
}

// gitDiscards are the Git calls of one command that discard files without
// naming them. It asks each repository once, however often the call is checked.
type gitDiscards struct {
	calls []shellcmd.GitDiscard
	// ignores reports that the command also changes a .gitignore.
	ignores bool
	once    sync.Once
	files   []discardedFile
	err     error
}

type discardedFile struct {
	path   string
	folder bool // everything in it goes
}

// gitDiscardTimeout bounds the reads of a hook that waits.
const gitDiscardTimeout = 4 * time.Second

func (d *gitDiscards) check(s State) []Finding {
	if ActiveProtectionCount(s) == 0 {
		return nil
	}
	root, err := filepath.EvalSymlinks(s.ProjectRoot)
	if err != nil || root != s.ProjectRoot {
		return protectionUnavailable("protected checkout identity cannot be resolved")
	}
	d.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), gitDiscardTimeout)
		defer cancel()
		for _, call := range d.calls {
			files, err := discardedFiles(ctx, root, call, d.ignores || slices.ContainsFunc(d.files, func(f discardedFile) bool { return filepath.Base(f.path) == ".gitignore" }))
			if err != nil {
				d.err = err
				return
			}
			d.files = append(d.files, files...)
		}
	})
	if errors.Is(d.err, errEarlierCall) {
		return protectionUnavailable("another Git command in this line changes the repository before this one discards files, so a session protected path can be one of them; run the Git commands one at a time")
	}
	if d.err != nil {
		return protectionUnavailable("the files this Git command would discard cannot be read, so a session protected path can be one of them")
	}
	if len(d.files) == 0 {
		return nil
	}
	for _, p := range s.Protection.Presets {
		if p.Status != "active" {
			continue
		}
		for i, g := range p.Paths {
			patterns, err := p.patterns(root, i)
			if err != nil {
				return protectionUnavailable("protected pattern cannot be resolved")
			}
			for _, f := range d.files {
				if !slices.ContainsFunc(patterns, func(pattern string) bool { return protectionPatternMatches(pattern, f.path, f.folder) }) {
					continue
				}
				name := f.path
				if rel, err := filepath.Rel(root, f.path); err == nil && filepath.IsLocal(rel) {
					name = rel
				}
				return []Finding{{Kind: KindPathScope, Result: ResultViolation, ConstraintUID: p.ID, DisplayID: p.ID, Path: f.path, Match: g, Fingerprint: Fingerprint("session_protection", f.path),
					Reason: "this Git command would discard " + strconv.Quote(filepath.ToSlash(name)) + ", and session protected path matches " + g}}
			}
		}
	}
	return nil
}

var errEarlierCall = errors.New("another Git call in the command changes the repository first")

// discardedFiles asks Git which files one call would replace or remove. It
// starts no program that the repository names, takes no lock and fetches
// nothing. ignores reports that the same command changes the ignore rules. An error means that the answer is not known.
func discardedFiles(ctx context.Context, root string, d shellcmd.GitDiscard, ignores bool) ([]discardedFile, error) {
	if d.Unread || d.Dir == "" {
		return nil, errors.New("only the shell knows what the command discards")
	}
	var filters []string
	git := func(args ...string) (string, error) {
		args = slices.Concat([]string{"--no-optional-locks", "-c", "diff.relative=false"}, filters, d.Globals, args)
		cmd := gitexec.CommandContext(ctx, args...)
		cmd.Dir = d.Dir
		cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
		cmd.WaitDelay = 100 * time.Millisecond
		out, err := cmd.Output()
		return string(out), err
	}
	tracked := func(dir string, words ...string) bool {
		_, err := git(append([]string{"-C", dir, "ls-files", "--error-unmatch", "-z", "--"}, words...)...)
		return err == nil
	}
	repository, at, exists := repositoryOf(d.Dir)
	// A protected file is in this checkout, so what happens before a call in an
	// unrelated repository does not matter.
	elsewhere := len(d.Globals) == 0 && unrelated(root, repository, at, exists)
	if !exists && elsewhere && slices.ContainsFunc(d.Earlier, func(e shellcmd.GitEarlier) bool { return e.Makes }) {
		return nil, nil // a clone, say, makes it there
	} else if !exists {
		return nil, errors.New("the command makes the folder first")
	}
	if !elsewhere {
		for _, e := range d.Earlier {
			if e.Path == "" || !tracked(e.Dir, e.Path) {
				return nil, errEarlierCall
			}
			if _, err := git("-C", e.Dir, "rev-parse", "--quiet", "--verify", e.Path+"^{commit}"); err == nil || ctx.Err() != nil {
				return nil, errEarlierCall
			}
		}
	}
	if len(d.Globals) == 0 && repository == "" {
		return nil, nil // Git refuses to run there
	}
	if len(d.Paths) > 0 && !tracked(d.Dir, d.Paths...) {
		return nil, errors.New("the command can name a range of commits")
	}
	// Without the ignore rules it had, Git no longer spares the same files.
	if ignores && slices.ContainsFunc(d.Reads, func(l shellcmd.GitFileList) bool { return l.Args[0] == "ls-files" }) {
		return nil, errors.New("the ignore rules change first")
	}
	top, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	if top, err = filepath.EvalSymlinks(filepath.FromSlash(strings.TrimRight(top, "\r\n"))); err != nil {
		return nil, err
	}
	drivers, err := gitexec.FilterDrivers(git)
	if err != nil {
		return nil, err
	}
	filters = gitexec.FiltersOff(drivers)
	var files []discardedFile
	for _, list := range d.Reads {
		if len(list.If) > 0 {
			out, err := git(list.If...)
			if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && ctx.Err() == nil {
				continue
			} else if err != nil {
				return nil, err
			}
			if list.Is != "" && strings.TrimSpace(out) != list.Is {
				continue
			}
		}
		out, err := git(list.Args...)
		if err != nil {
			return nil, err
		}
		for name := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
			f := discardedFile{path: filepath.Join(top, filepath.FromSlash(name)), folder: strings.HasSuffix(name, "/")}
			if name == "" || f.folder && list.SkipFolders {
				continue
			}
			if list.OnDisk {
				if _, err := os.Lstat(f.path); errors.Is(err, fs.ErrNotExist) {
					continue
				}
			}
			files = append(files, f)
		}
	}
	return files, nil
}

// repositoryOf is the .git in dir or in the closest folder above it, "" when
// there is none. at is dir, or when it is missing the closest folder above it
// that exists. What cannot be read counts as a repository.
func repositoryOf(dir string) (git, at string, exists bool) {
	exists = true
	at, err := filepath.EvalSymlinks(dir)
	for errors.Is(err, fs.ErrNotExist) && filepath.Dir(dir) != dir {
		dir, exists = filepath.Dir(dir), false
		at, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return dir, dir, exists
	}
	for folder := at; ; folder = filepath.Dir(folder) {
		git := filepath.Join(folder, ".git")
		if _, err := os.Lstat(git); err == nil || !errors.Is(err, fs.ErrNotExist) {
			return git, at, exists
		}
		if filepath.Dir(folder) == folder {
			return "", at, exists
		}
	}
}

// unrelated reports a repository whose folder neither holds root nor is in it.
// With no repository yet, the command can make one in at, or in a new folder
// there when exists is false. Names that differ only in case count as one.
func unrelated(root, git, at string, exists bool) bool {
	within := func(a, b string) bool {
		rel, err := filepath.Rel(strings.ToLower(a), strings.ToLower(b))
		return err != nil || filepath.IsLocal(rel)
	}
	if git == "" {
		return !within(root, at) && (!exists || !within(at, root))
	}
	top := filepath.Dir(git)
	return !within(root, top) && !within(top, root)
}

// Reserve room for lifecycle mutations and the envelope.
func protectionStateBudget(s *State) error {
	if s.Protection == nil {
		return nil
	}
	compactProtection(s, nowFn())
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(b) > sessionstate.MaxFileBytes-protectionReserveBytes {
		s.Protection.Presets = slices.DeleteFunc(s.Protection.Presets, func(p ProtectionPreset) bool { return p.Status != "active" })
		b, err = json.Marshal(s)
		if err != nil {
			return err
		}
		if len(b) > sessionstate.MaxFileBytes-protectionReserveBytes {
			return errors.New("session protection storage limit: active enforcement is retained; reduce optional session data")
		}
	}
	return nil
}

// ProtectionDenyText gives no legacy acknowledgement that could waive a preset.
func ProtectionDenyText(findings []Finding) string {
	if len(findings) == 0 {
		return ""
	}
	return "OpenBox blocked this call: " + findings[0].Reason + ". Session file protection is active; the developer can review or remove the preset in OpenBox Desktop or their own terminal."
}

// protectionPatternMatches uses at most one visit per pattern/path segment
// pair. Descendants accepts a directory if any protected path may lie beneath
// it, including when wildcard segments precede the protected leaf.
func protectionPatternMatches(pattern, candidate string, descendants bool) bool {
	patternParts := splitSegments(strings.ToLower(pattern))
	candidateParts := splitSegments(strings.ToLower(filepath.ToSlash(candidate)))
	type position struct{ pattern, path int }
	memo := map[position]bool{}
	visited := map[position]bool{}
	var match func(int, int) bool
	match = func(i, j int) bool {
		key := position{i, j}
		if visited[key] {
			return memo[key]
		}
		visited[key] = true
		ok := false
		switch {
		case j == len(candidateParts) && descendants:
			ok = true
		case i == len(patternParts):
			ok = j == len(candidateParts)
		case patternParts[i] == "**":
			ok = match(i+1, j) || (j < len(candidateParts) && match(i, j+1))
		case j < len(candidateParts):
			segment, _ := path.Match(patternParts[i], candidateParts[j])
			ok = segment && match(i+1, j+1)
		}
		memo[key] = ok
		return ok
	}
	return match(0, 0)
}

// StartProtection handles an explicit SessionStart without treating a resume
// or a reconnect as an end. A recorded clear ends only this ID's presets.
func StartProtection(scope Scope, clear bool) error {
	current, err := Load(scope)
	if err != nil || current.Protection == nil {
		return err
	}
	_, err = Update(scope, func(s *State) error {
		if clear {
			expireProtection(s, nowFn().UTC())
		}
		s.SealedAt, s.SealedReason = time.Time{}, ""
		return nil
	})
	return err
}

func protectionStatuses(s State) map[string]string {
	out := map[string]string{}
	if s.Protection != nil {
		for _, p := range s.Protection.Presets {
			out[p.ID] = p.Status
		}
	}
	return out
}
func traceProtectionChanges(scope Scope, previous map[string]string, s State) {
	if s.Protection == nil {
		return
	}
	for _, p := range s.Protection.Presets {
		if previous[p.ID] == p.Status {
			continue
		}
		paths, _ := json.Marshal(p.Paths)
		trace.Emit(trace.Record{Provider: scope.Provider, SessionID: scope.SessionID, SessionRef: "sref1_" + scope.Key(), Stage: "session.protection", Outcome: p.Status,
			Summary: "Protected files: " + protectionStatusWord(p.Status), Detail: map[string]any{"id": p.ID, "revision": s.Protection.Revision, "origin": p.Origin, "lifetime": p.Lifetime, "paths": trace.Body(string(paths)), "created_at": p.CreatedAt, "ended_at": p.EndedAt}})
	}
}

// EndProtection expires only typed presets while legacy goal memory is off.
// It leaves legacy seal and adoption fields unchanged, including nil presets.
func EndProtection(scope Scope) error {
	_, err := Update(scope, func(s *State) error {
		s.clearActions()
		expireProtection(s, nowFn().UTC())
		return nil
	})
	return err
}

// protectionStatusWord is a preset's status as a person reads it.
func protectionStatusWord(status string) string {
	switch status {
	case "active":
		return "on"
	case "released":
		return "turned off"
	case "expired":
		return "expired"
	}
	return status
}
