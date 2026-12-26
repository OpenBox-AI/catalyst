package storage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Call is one tool call as the hooks see it. Input and Response are the
// tool's own JSON; only paths are read from them, never kept.
type Call struct {
	ToolUseID  string
	Tool       string
	Input      json.RawMessage
	Response   json.RawMessage
	Cwd        string
	ProjectDir string
}

// Evidence kinds.
const (
	ViaWrite  = "write"
	ViaShell  = "shell"
	ViaMktemp = "mktemp"
)

// toolVia is the kind of evidence a tool can give, by the tool names Claude
// Code, Codex and Muse use. Editing tools are absent: an edit changes a file
// that already exists.
func toolVia(tool string) string {
	switch tool {
	case "Bash", "bash", "shell", "exec_command", "local_shell", "run_shell_command":
		return ViaShell
	case "Write", "write_file", "create_file", "apply_patch", "patch_file":
		return ViaWrite
	}
	return ""
}

// Begin opens the session's scratch folder (making it, private to the
// account) and its ledger, and records the repositories it must never touch.
// tmpdir is the folder to point TMPDIR at, or "" when that is turned off.
func (s *Store) Begin(provider, session, projectDir, cwd string) (scratch, tmpdir string, err error) {
	if !Supported {
		return "", "", ErrUnsupported
	}
	cfg, _ := s.LoadConfig()
	if !cfg.Cleanup {
		return "", "", nil
	}
	key := Key(provider, session)
	base := s.scratchBase()
	if err := privateDir(base); err != nil {
		return "", "", err
	}
	scratch = filepath.Join(resolveDir(base), key)
	if err := privateDir(scratch); err != nil {
		return "", "", err
	}
	if cfg.SessionTmpdir {
		tmpdir = filepath.Join(scratch, "tmp")
		if err := privateDir(tmpdir); err != nil {
			tmpdir = ""
		}
	}
	err = s.update(provider, session, true, func(sess *Session) error {
		// A provider may reuse an ID after resume. Even repeated starts with
		// no provider run ID invalidate previously queued work.
		sess.Generation++
		if sess.Generation == 0 {
			return errors.New("storage: exhausted generation")
		}
		sess.Collected = nil
		sess.Pending = nil
		sess.Asked = false
		id, err := lstatIdent(scratch)
		if err != nil || id.Kind != "dir" || id.Uid != ownUID() {
			return errChanged
		}
		identity := operationEntry(scratch, id, sess.StartedAt)
		identity.Via = ViaScratch
		sess.ScratchIdentity = &identity
		sess.ScratchDir = scratch
		sess.EndedAt = nil
		sess.Finished = false
		addRoot(sess, projectRoot(projectDir))
		addRoot(sess, RepoRoot(cwd))
		return nil
	})
	return scratch, tmpdir, err
}

// Pre records, before a tool call runs, the paths it may create that do not
// exist yet. A call that names none costs no write.
func (s *Store) Pre(provider, session string, c Call) error {
	if !Supported || c.ToolUseID == "" {
		return nil
	}
	via := toolVia(c.Tool)
	if via == "" {
		return nil
	}
	var cands []string
	mktemp := false
	switch via {
	case ViaShell:
		cmd := shellCommand(c.Input)
		cands = shellPaths(cmd)
		mktemp = strings.Contains(cmd, "mktemp")
	case ViaWrite:
		cands = writePaths(c.Input, c.Cwd)
	}
	if len(cands) == 0 && !mktemp || !s.cleanupOn() {
		return nil
	}
	return s.update(provider, session, true, func(sess *Session) error {
		if pendingIndex(sess, c.ToolUseID) >= 0 {
			return nil
		}
		addRoot(sess, projectRoot(c.ProjectDir))
		addRoot(sess, RepoRoot(c.Cwd))
		g := s.guardFor(sess)
		var absent []string
		for _, p := range cands {
			rp := resolve(p)
			if a := topmostAbsent(g, rp, via); a != "" && !contains(absent, a) {
				absent = append(absent, a)
			}
		}
		if len(absent) == 0 && !mktemp {
			return nil
		}
		sess.Pending = append(sess.Pending, Pending{ToolUseID: c.ToolUseID, At: s.now(), Via: via, Absent: absent, Mktemp: mktemp})
		return nil
	})
}

// allowed reports whether evidence via may attribute a path in zone z: the
// shell only under a temporary folder, a write tool anywhere not protected.
// The scratch folder needs no attribution: it is the session's as a whole.
func allowed(z zone, via string) bool {
	switch via {
	case ViaShell, ViaMktemp:
		return z == zoneTemp
	case ViaWrite:
		return z == zoneTemp || z == zoneElsewhere
	}
	return false
}

// topmostAbsent is the highest missing path on the way down to p that stays
// in a zone via may attribute: creating p creates it. "" when p exists or no
// such path is missing.
func topmostAbsent(g guard, p, via string) string {
	if z, _ := g.zone(p); !allowed(z, via) {
		return ""
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		return ""
	}
	top := p
	for {
		parent := filepath.Dir(top)
		if parent == top {
			return top
		}
		if z, _ := g.zone(parent); !allowed(z, via) {
			return top
		}
		if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
			return top
		}
		top = parent
	}
}

// Post settles a tool call after it ran: each path that was absent before
// and now exists, owned by this account, is the session's; so is a path
// mktemp printed that was born during the call.
func (s *Store) Post(provider, session string, c Call) error {
	if !Supported || c.ToolUseID == "" {
		return nil
	}
	via := toolVia(c.Tool)
	if via == "" {
		return nil
	}
	// Read without the lock first: most calls have nothing to settle.
	sess, err := s.Session(provider, session)
	if err != nil || sess == nil {
		return err
	}
	if pendingIndex(sess, c.ToolUseID) < 0 {
		return nil
	}
	return s.update(provider, session, false, func(sess *Session) error {
		if sess == nil {
			return nil
		}
		g := s.guardFor(sess)
		now := s.now()
		i := pendingIndex(sess, c.ToolUseID)
		if i < 0 {
			return nil
		}
		p := sess.Pending[i]
		sess.Pending = append(sess.Pending[:i], sess.Pending[i+1:]...)
		for _, path := range p.Absent {
			attribute(sess, g, path, p.Via, now, time.Time{})
		}
		if p.Mktemp {
			for _, path := range printedPaths(c.Response) {
				attribute(sess, g, resolve(path), ViaMktemp, now, p.At)
			}
		}
		return nil
	})
}

// Drop forgets a pending call that failed or was refused.
func (s *Store) Drop(provider, session, toolUseID string) error {
	if !Supported || toolUseID == "" {
		return nil
	}
	sess, err := s.Session(provider, session)
	if err != nil || sess == nil || pendingIndex(sess, toolUseID) < 0 {
		return err
	}
	return s.update(provider, session, false, func(sess *Session) error {
		if sess == nil {
			return nil
		}
		if i := pendingIndex(sess, toolUseID); i >= 0 {
			sess.Pending = append(sess.Pending[:i], sess.Pending[i+1:]...)
		}
		return nil
	})
}

// attribute records path as the session's when it exists, is owned by this
// account, is in a zone via may attribute, and (bornAfter set) was born no
// later than the post-call observation and strictly after the pre-call observation.
func attribute(sess *Session, g guard, path, via string, now, bornAfter time.Time) {
	if path == "" {
		return
	}
	if z, _ := g.zone(path); !allowed(z, via) {
		return
	}
	id, err := lstatIdent(path)
	if err != nil || id.Uid != ownUID() || id.Kind == "other" || id.Generation == "" {
		return
	}
	if via == ViaMktemp && (bornAfter.IsZero() || !id.Birth.After(bornAfter) || id.Birth.After(now)) {
		return
	}
	// A path inside one already recorded goes with it.
	for _, e := range sess.Entries {
		if e.Trashed == "" && e.Kind == "dir" && strictlyWithin(path, e.Path) {
			return
		}
	}
	e := Entry{Path: path, Kind: id.Kind, Via: via, At: now, Dev: id.Dev, Ino: id.Ino, Generation: id.Generation}
	if i := sess.entryIndex(path); i >= 0 {
		sess.Entries[i] = e
		return
	}
	if len(sess.Entries) < maxEntries {
		sess.Entries = append(sess.Entries, e)
	}
}

func pendingIndex(sess *Session, id string) int {
	for i, p := range sess.Pending {
		if p.ToolUseID == id {
			return i
		}
	}
	return -1
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// shellCommand is the command a shell tool runs: a string, or an argv whose
// parts are joined.
func shellCommand(input json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(input, &m) != nil {
		return ""
	}
	for _, k := range []string{"command", "cmd"} {
		raw, ok := m[k]
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		var argv []string
		if json.Unmarshal(raw, &argv) == nil {
			return strings.Join(argv, " ")
		}
	}
	return ""
}

// shellPaths are the absolute paths a command names literally, with $TMPDIR
// expanded: anything holding a glob, a variable or a mktemp template is
// skipped, since what it will be is not known before it runs.
func shellPaths(cmd string) []string {
	if cmd == "" {
		return nil
	}
	if len(cmd) > 64<<10 {
		cmd = cmd[:64<<10]
	}
	tmp := strings.TrimRight(os.Getenv("TMPDIR"), "/")
	split := func(r rune) bool {
		return strings.ContainsRune(" \t\r\n;|&<>()'\"=`,", r)
	}
	var out []string
	for _, tok := range strings.FieldsFunc(cmd, split) {
		if tmp != "" {
			for _, v := range []string{"${TMPDIR}", "$TMPDIR"} {
				if strings.HasPrefix(tok, v) {
					tok = tmp + tok[len(v):]
				}
			}
		}
		if !strings.HasPrefix(tok, "/") || strings.ContainsAny(tok, "*?[]{}$~\\") || strings.Contains(tok, "XXX") {
			continue
		}
		tok = filepath.Clean(tok)
		if !contains(out, tok) {
			out = append(out, tok)
		}
		if len(out) == maxCandidates {
			break
		}
	}
	return out
}

// writePaths are the files a write tool creates: its path field, or the
// files an apply_patch adds, made absolute against cwd.
func writePaths(input json.RawMessage, cwd string) []string {
	abs := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" {
			return ""
		}
		if !filepath.IsAbs(p) {
			if !filepath.IsAbs(cwd) {
				return ""
			}
			p = filepath.Join(cwd, p)
		}
		return filepath.Clean(p)
	}
	var out []string
	var m map[string]json.RawMessage
	if json.Unmarshal(input, &m) == nil {
		for _, k := range []string{"file_path", "path", "filePath"} {
			var s string
			if json.Unmarshal(m[k], &s) == nil {
				if p := abs(s); p != "" {
					return []string{p}
				}
			}
		}
	}
	for _, text := range stringsIn(input, 256<<10) {
		for _, line := range strings.Split(text, "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "*** Add File:"); ok {
				if p := abs(rest); p != "" && !contains(out, p) && len(out) < maxCandidates {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

// printedPaths are the absolute paths a tool's output printed, one per line.
func printedPaths(response json.RawMessage) []string {
	var out []string
	for _, text := range stringsIn(response, 64<<10) {
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "/") && len(line) < 1024 && !strings.ContainsAny(line, " \t") {
				if p := filepath.Clean(line); !contains(out, p) && len(out) < maxCandidates {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

// stringsIn are the string values in a JSON document (or the document, if
// it is a bare string), up to limit bytes in all.
func stringsIn(raw json.RawMessage, limit int) []string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	var out []string
	total := 0
	var walk func(any)
	walk = func(v any) {
		if total >= limit {
			return
		}
		switch t := v.(type) {
		case string:
			if len(t) > limit-total {
				t = t[:limit-total]
			}
			total += len(t)
			out = append(out, t)
		case []any:
			for _, x := range t {
				walk(x)
			}
		case map[string]any:
			for _, x := range t {
				walk(x)
			}
		}
	}
	walk(v)
	return out
}
