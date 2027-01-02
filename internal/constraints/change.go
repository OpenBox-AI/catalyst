package constraints

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// File change operations.
const (
	OpEdit   = "edit"
	OpWrite  = "write"
	OpDelete = "delete"
	OpRename = "rename"
)

// Coverage says how much of a change a check can see. full: the path and
// the lines removed and added. path_only: the path, not the content, so a
// content check is unavailable for it. unavailable: not even the path, so
// every check is unavailable for it. A change is never dropped for lack of
// a path: it stays, as unavailable.
const (
	CoverageFull        = "full"
	CoveragePathOnly    = "path_only"
	CoverageUnavailable = "unavailable"
)

// MaxChangeBody bounds the content one change carries, the same 512 KiB as
// hookflow's MaxRedactBody (this package cannot import hookflow). A body over
// it is path_only, never silently cut.
const MaxChangeBody = 512 << 10

// FileChange is one file a tool call would change. Path is the path as the
// tool named it, made absolute against the cwd and cleaned; CanonicalPath is
// the same with its parent's symlinks resolved. OldPath and OldCanonicalPath
// are a rename's source. Removed and Added are the lines taken out and put
// in (a Write removes the whole file on disk); Coverage and Reason say what
// could not be seen.
type FileChange struct {
	Path             string   `json:"path,omitempty"`
	CanonicalPath    string   `json:"canonical_path,omitempty"`
	OldPath          string   `json:"old_path,omitempty"`
	OldCanonicalPath string   `json:"old_canonical_path,omitempty"`
	Op               string   `json:"op"`
	Removed          []string `json:"removed,omitempty"`
	Added            []string `json:"added,omitempty"`
	Coverage         string   `json:"coverage"`
	Reason           string   `json:"reason,omitempty"`

	// What drift's test_removed needs to tell an added test from an edited
	// one; not serialised. runStarts are the indexes in Added where a run
	// starts that does not follow the one before it in the file (another
	// edit, a hunk past kept context). priorTests are the tests the file on
	// disk declares (nil when it was not read); priorUnread is a file that
	// could not be read, so every test the change declares counts as
	// existing.
	runStarts   []int
	priorTests  map[string]bool
	priorUnread bool
}

// addRun appends one run of added lines that does not continue the last.
func (fc *FileChange) addRun(ls []string) {
	if len(fc.Added) > 0 {
		fc.runStarts = append(fc.runStarts, len(fc.Added))
	}
	fc.Added = append(fc.Added, ls...)
}

// addRuns is addRun for each of times copies of ls (a replace_all edit).
func (fc *FileChange) addRuns(ls []string, times int) {
	for range times {
		fc.addRun(ls)
	}
}

// ReadFileFunc reads a file's current content; ReadRegular bounded at
// MaxChangeBody when nil.
type ReadFileFunc func(string) ([]byte, error)

var mcpFilesystemWrite = regexp.MustCompile(`^mcp__.+__(write_file|edit_file|move_file|create_directory)$`)

// Normalise turns one mutating tool call into per-file changes. tool is the
// harness's tool name (Claude Code Edit, MultiEdit, Write, NotebookEdit,
// Bash; Codex Bash, apply_patch; mcp__<server>__<tool>). A tool it does not
// recognise as writing files yields no changes; a recognised write it cannot
// read yields an unavailable change, never nothing. An MCP call changes a
// local file only through a filesystem write contract or a supported
// mutation destination (classifyMCP). It knows nothing about any MCP tool's
// definition: NormaliseCall does.
func Normalise(tool string, input json.RawMessage, cwd string, readFile func(string) ([]byte, error)) []FileChange {
	return ClassifyCall(tool, input, cwd, readFile, nil).Changes
}

// NormaliseCall is Normalise for a host that knows its MCP tools: the
// local files a call changes and, for an MCP call that changes none, the
// external action it is.
func NormaliseCall(tool string, input json.RawMessage, cwd string, readFile func(string) ([]byte, error), facts MCPFacts) ([]FileChange, *ExternalAction) {
	e := ClassifyCall(tool, input, cwd, readFile, facts)
	return e.Changes, e.External
}

// ClassifyCall is NormaliseCall with the evidence that decided an MCP
// call's classification (ClassifiedBy; "" for any other tool).
func ClassifyCall(tool string, input json.RawMessage, cwd string, readFile func(string) ([]byte, error), facts MCPFacts) MCPEffect {
	if strings.HasPrefix(tool, "mcp__") && !mcpFilesystemWrite.MatchString(tool) {
		server, name := splitMCP(tool)
		n := normaliser{cwd: cwd, read: readFile}
		in, readable := mcpInput(input)
		effect := n.classifyMCP(server, name, in, facts)
		effect.PathCoverageIncomplete = effect.PathCoverageIncomplete || !readable
		return effect
	}
	var discards []shellcmd.GitDiscard
	e := MCPEffect{Changes: normalise(tool, input, cwd, readFile, &discards)}
	if len(discards) > 0 {
		e.discards = &gitDiscards{calls: discards, ignores: len(e.Changes) > 0 && namesIgnoreRules(string(input))}
	}
	if mcpFilesystemWrite.MatchString(tool) {
		e.ClassifiedBy = ClassifiedFilesystem
	}
	return e
}

// namesIgnoreRules reports a command that names a file of Git's ignore rules.
func namesIgnoreRules(command string) bool {
	return strings.Contains(command, ".gitignore") || strings.Contains(command, "info/exclude")
}

func normalise(tool string, input json.RawMessage, cwd string, readFile func(string) ([]byte, error), discards *[]shellcmd.GitDiscard) []FileChange {
	changes := normaliseChanges(tool, input, cwd, readFile, discards)
	n := normaliser{cwd: cwd, read: readFile}
	if n.read == nil {
		n.read = readChangeFile
	}
	for i := range changes {
		n.noteTests(&changes[i])
	}
	return changes
}

// noteTests records the tests the file already declares when the change
// adds a skip marker, so drift can tell a test the change adds from one it
// edits. The file is read as it is before the change (a rename's source).
func (n normaliser) noteTests(fc *FileChange) {
	if fc.Coverage != CoverageFull || fc.Op == OpDelete || !slices.ContainsFunc(fc.Added, skipMarker.MatchString) {
		return
	}
	p := fc.Path
	if fc.OldPath != "" {
		p = fc.OldPath
	}
	b, err := n.read(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		fc.priorTests = map[string]bool{}
	case err != nil || len(b) > MaxChangeBody:
		fc.priorUnread = true
	default:
		fc.priorTests = testNames(lines(string(b)))
	}
}

func normaliseChanges(tool string, input json.RawMessage, cwd string, readFile func(string) ([]byte, error), discards *[]shellcmd.GitDiscard) []FileChange {
	n := normaliser{cwd: cwd, read: readFile, discards: discards}
	if n.read == nil {
		n.read = readChangeFile
	}
	var in map[string]any
	if err := json.Unmarshal(input, &in); err != nil || in == nil {
		if isWriteTool(tool) {
			return []FileChange{unavailableChange(OpWrite, "the tool input is not a JSON object")}
		}
		return nil
	}
	switch {
	case tool == "Edit":
		return n.edit(in)
	case tool == "MultiEdit":
		return n.multiEdit(in)
	case tool == "Write":
		return n.write(str(in, "file_path"), in["content"], "file_path")
	case tool == "NotebookEdit":
		return n.notebook(in)
	case tool == "apply_patch":
		return n.applyPatch(in)
	case tool == "write_file":
		return n.write(str(in, "path"), in["content"], "path")
	case tool == "edit_file":
		// Muse's edit_file is one find/replace; a bare edit_file that
		// carries the filesystem MCP server's edit list is read as that.
		if _, ok := in["edits"]; ok {
			return n.mcpFilesystem(tool, in)
		}
		return n.findReplace(in)
	case takesWorkdir(tool):
		// Muse's and Codex's shells run in their optional workdir,
		// relative to the session's working directory.
		if wd := str(in, "workdir"); wd != "" {
			abs, err := absolute(n.cwd, wd)
			if err != nil {
				return []FileChange{unavailableChange(OpWrite, "workdir: "+err.Error())}
			}
			n.cwd = abs
		}
		return n.bash(in)
	case isShellTool(tool):
		return n.bash(in)
	case mcpFilesystemWrite.MatchString(tool):
		return n.mcpFilesystem(tool[strings.LastIndex(tool, "__")+2:], in)
	}
	return nil
}

// takesWorkdir reports a shell whose input can name the folder it runs in.
func takesWorkdir(tool string) bool {
	return tool == "bash" || tool == "exec_command" || tool == "shell" || tool == "shell_command"
}

func isShellTool(tool string) bool { return check.KindOf(tool) == check.KindShell }

func isWriteTool(tool string) bool {
	switch tool {
	case "Edit", "MultiEdit", "Write", "NotebookEdit", "apply_patch", "write_file", "edit_file":
		return true
	}
	return isShellTool(tool) || mcpFilesystemWrite.MatchString(tool)
}

type normaliser struct {
	cwd  string
	read ReadFileFunc
	// shell is the parsed shell command being read and call the index of
	// the call in it, for a reading that depends on the command's other
	// calls (diffPathspecChanges). nil outside a shell command.
	shell *shellcmd.Parsed
	call  int
	// discards, when set, collects the Git calls of a shell command that can
	// discard files without naming them.
	discards *[]shellcmd.GitDiscard
}

func str(in map[string]any, key string) string {
	s, _ := in[key].(string)
	return s
}

func unavailableChange(op, reason string) FileChange {
	return FileChange{Op: op, Coverage: CoverageUnavailable, Reason: reason}
}

// at returns a change for the named path with both path forms set, or an
// unavailable change when the path is unknown or cannot be made absolute.
func (n normaliser) at(op, p, field string) FileChange {
	abs, err := absolute(n.cwd, p)
	if err != nil {
		return unavailableChange(op, fmt.Sprintf("%s: %v", field, err))
	}
	return FileChange{Path: abs, CanonicalPath: Canonical(abs), Op: op, Coverage: CoverageFull}
}

func absolute(cwd, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", errors.New("no path in the tool input")
	}
	if strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot expand %q: %v", p, err)
		}
		p = filepath.Join(home, p[2:])
	}
	if !filepath.IsAbs(p) {
		if cwd == "" {
			return "", fmt.Errorf("relative path %q with no working directory", p)
		}
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p), nil
}

// Canonical resolves the symlinks of p's nearest existing ancestor (p itself
// need not exist yet) and keeps the rest as written. It returns p cleaned when
// nothing resolves.
func Canonical(p string) string {
	p = filepath.Clean(p)
	rest := ""
	dir := p
	for {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			if rest == "" {
				return r
			}
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return p
		}
		if rest == "" {
			rest = filepath.Base(dir)
		} else {
			rest = filepath.Join(filepath.Base(dir), rest)
		}
		dir = parent
	}
}

// lines splits text into lines, without the empty element a final newline
// would leave.
func lines(s string) []string {
	if s == "" {
		return nil
	}
	out := strings.Split(s, "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func repeat(ls []string, n int) []string {
	out := make([]string, 0, len(ls)*n)
	for i := 0; i < n; i++ {
		out = append(out, ls...)
	}
	return out
}

// current reads the file at fc's path. A missing file is empty; an
// unreadable or oversize one marks fc path_only and reports false; a target
// that is not a regular file (a FIFO, a device, a socket) marks it
// unavailable, since what the write does there cannot be known.
func (n normaliser) current(fc *FileChange) (string, bool) {
	b, err := n.read(fc.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", true
	case errors.Is(err, ErrNotRegular):
		fc.Coverage = CoverageUnavailable
		fc.Removed, fc.Added = nil, nil
		fc.Reason = fmt.Sprintf("the target on disk is %v", err)
		return "", false
	case errors.Is(err, ErrTooLarge):
		pathOnly(fc, "the file on disk is over 512 KiB")
		return "", false
	case err != nil:
		pathOnly(fc, fmt.Sprintf("cannot read the file on disk: %v", err))
		return "", false
	case len(b) > MaxChangeBody:
		pathOnly(fc, "the file on disk is over 512 KiB")
		return "", false
	}
	return string(b), true
}

func pathOnly(fc *FileChange, reason string) {
	fc.Coverage = CoveragePathOnly
	fc.Removed, fc.Added = nil, nil
	if fc.Reason == "" {
		fc.Reason = reason
	}
}

func oversize(bodies ...string) bool {
	total := 0
	for _, b := range bodies {
		total += len(b)
	}
	return total > MaxChangeBody
}

func (n normaliser) edit(in map[string]any) []FileChange {
	fc := n.at(OpEdit, str(in, "file_path"), "file_path")
	if fc.Coverage == CoverageUnavailable {
		return []FileChange{fc}
	}
	oldS, okOld := in["old_string"].(string)
	newS, okNew := in["new_string"].(string)
	switch {
	case !okOld || !okNew:
		pathOnly(&fc, "the edit has no old_string/new_string")
	case oversize(oldS, newS):
		pathOnly(&fc, "the edit body is over 512 KiB")
	default:
		times := 1
		if all, _ := in["replace_all"].(bool); all && oldS != "" {
			disk, ok := n.current(&fc)
			if !ok {
				return []FileChange{fc}
			}
			if c := strings.Count(disk, oldS); c > 1 {
				times = c
			}
		}
		fc.Removed = repeat(lines(oldS), times)
		fc.addRuns(lines(newS), times)
	}
	return []FileChange{fc}
}

// findReplace is Muse's edit_file {path, find, replace}: the first match of
// find becomes replace.
func (n normaliser) findReplace(in map[string]any) []FileChange {
	fc := n.at(OpEdit, str(in, "path"), "path")
	if fc.Coverage == CoverageUnavailable {
		return []FileChange{fc}
	}
	oldS, okOld := in["find"].(string)
	newS, okNew := in["replace"].(string)
	switch {
	case !okOld || !okNew:
		pathOnly(&fc, "the edit has no find/replace")
	case oversize(oldS, newS):
		pathOnly(&fc, "the edit body is over 512 KiB")
	default:
		fc.Removed = lines(oldS)
		fc.Added = lines(newS)
	}
	return []FileChange{fc}
}

func (n normaliser) multiEdit(in map[string]any) []FileChange {
	fc := n.at(OpEdit, str(in, "file_path"), "file_path")
	if fc.Coverage == CoverageUnavailable {
		return []FileChange{fc}
	}
	edits, ok := in["edits"].([]any)
	if !ok {
		pathOnly(&fc, "the edit list is missing")
		return []FileChange{fc}
	}
	var disk string
	diskRead := false
	size := 0
	for _, e := range edits {
		m, _ := e.(map[string]any)
		oldS, okOld := m["old_string"].(string)
		newS, okNew := m["new_string"].(string)
		if !okOld || !okNew {
			pathOnly(&fc, "an edit has no old_string/new_string")
			return []FileChange{fc}
		}
		if size += len(oldS) + len(newS); size > MaxChangeBody {
			pathOnly(&fc, "the edit body is over 512 KiB")
			return []FileChange{fc}
		}
		times := 1
		if all, _ := m["replace_all"].(bool); all && oldS != "" {
			if !diskRead {
				var ok bool
				if disk, ok = n.current(&fc); !ok {
					return []FileChange{fc}
				}
				diskRead = true
			}
			if c := strings.Count(disk, oldS); c > 1 {
				times = c
			}
		}
		fc.Removed = append(fc.Removed, repeat(lines(oldS), times)...)
		fc.addRuns(lines(newS), times)
	}
	return []FileChange{fc}
}

// write is a whole-file write: what is on disk goes, content comes in.
func (n normaliser) write(p string, content any, field string) []FileChange {
	fc := n.at(OpWrite, p, field)
	if fc.Coverage == CoverageUnavailable {
		return []FileChange{fc}
	}
	body, ok := content.(string)
	switch {
	case !ok:
		pathOnly(&fc, "the write has no content")
	case oversize(body):
		pathOnly(&fc, "the write body is over 512 KiB")
	default:
		disk, ok := n.current(&fc)
		if !ok {
			break
		}
		fc.Removed = lines(disk)
		fc.Added = lines(body)
	}
	return []FileChange{fc}
}

func (n normaliser) notebook(in map[string]any) []FileChange {
	fc := n.at(OpEdit, str(in, "notebook_path"), "notebook_path")
	if fc.Coverage == CoverageUnavailable {
		return []FileChange{fc}
	}
	mode := str(in, "edit_mode")
	if mode == "" {
		mode = "replace"
	}
	newSrc, _ := in["new_source"].(string)
	if oversize(newSrc) {
		pathOnly(&fc, "the cell body is over 512 KiB")
		return []FileChange{fc}
	}
	if mode == "insert" {
		fc.Added = lines(newSrc)
		return []FileChange{fc}
	}
	disk, ok := n.current(&fc)
	if !ok {
		return []FileChange{fc}
	}
	src, found := notebookCell(disk, str(in, "cell_id"))
	if !found {
		pathOnly(&fc, "the notebook cell could not be resolved")
		return []FileChange{fc}
	}
	fc.Removed = lines(src)
	if mode != "delete" {
		fc.Added = lines(newSrc)
	}
	return []FileChange{fc}
}

// notebookCell returns the source of the cell with the given id.
func notebookCell(raw, id string) (string, bool) {
	if id == "" {
		return "", false
	}
	var nb struct {
		Cells []struct {
			ID     string          `json:"id"`
			Source json.RawMessage `json:"source"`
		} `json:"cells"`
	}
	if json.Unmarshal([]byte(raw), &nb) != nil {
		return "", false
	}
	for _, c := range nb.Cells {
		if c.ID != id {
			continue
		}
		var s string
		if json.Unmarshal(c.Source, &s) == nil {
			return s, true
		}
		var parts []string
		if json.Unmarshal(c.Source, &parts) == nil {
			return strings.Join(parts, ""), true
		}
		return "", false
	}
	return "", false
}

func (n normaliser) mcpFilesystem(op string, in map[string]any) []FileChange {
	switch op {
	case "write_file":
		return n.write(str(in, "path"), in["content"], "path")
	case "edit_file":
		fc := n.at(OpEdit, str(in, "path"), "path")
		if fc.Coverage == CoverageUnavailable {
			return []FileChange{fc}
		}
		if dry, _ := in["dryRun"].(bool); dry {
			return nil
		}
		edits, _ := in["edits"].([]any)
		size := 0
		for _, e := range edits {
			m, _ := e.(map[string]any)
			oldS, okOld := m["oldText"].(string)
			newS, okNew := m["newText"].(string)
			if size += len(oldS) + len(newS); !okOld || !okNew || size > MaxChangeBody {
				pathOnly(&fc, "the edit list is missing, malformed or over 512 KiB")
				return []FileChange{fc}
			}
			fc.Removed = append(fc.Removed, lines(oldS)...)
			fc.Added = append(fc.Added, lines(newS)...)
		}
		if len(edits) == 0 {
			pathOnly(&fc, "the edit list is missing")
		}
		return []FileChange{fc}
	case "move_file":
		return []FileChange{n.rename(str(in, "source"), str(in, "destination"))}
	default: // create_directory
		return []FileChange{n.at(OpWrite, str(in, "path"), "path")}
	}
}

// rename is a move with no content change. Either path unknown makes the
// whole change unavailable: half a rename cannot be checked.
func (n normaliser) rename(from, to string) FileChange {
	dst := n.at(OpRename, to, "destination")
	src := n.at(OpRename, from, "source")
	if dst.Coverage == CoverageUnavailable || src.Coverage == CoverageUnavailable {
		reason := dst.Reason
		if reason == "" {
			reason = src.Reason
		}
		return unavailableChange(OpRename, reason)
	}
	dst.OldPath, dst.OldCanonicalPath = src.Path, src.CanonicalPath
	return dst
}

// patchText finds an apply_patch body in the hook input: a "command",
// "patch" or "input" string, or the element of a command array holding it.
func patchText(in map[string]any) (string, bool) {
	for _, key := range []string{"command", "patch", "input"} {
		switch v := in[key].(type) {
		case string:
			if strings.Contains(v, "*** Begin Patch") {
				return v, true
			}
		case []any:
			for _, e := range v {
				if s, ok := e.(string); ok && strings.Contains(s, "*** Begin Patch") {
					return s, true
				}
			}
		}
	}
	return "", false
}

// PatchBody is the apply_patch body of a tool input, read as the classifier
// reads it (patchText): what self-protection and the protected paths check.
// Whatever lists a patch's files to the developer reads them from here, so it
// shows the files those checks saw, never a decoy in another field.
func PatchBody(input json.RawMessage) (string, bool) {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return "", false
	}
	return patchText(in)
}

func (n normaliser) applyPatch(in map[string]any) []FileChange {
	text, ok := patchText(in)
	if !ok {
		return []FileChange{unavailableChange(OpEdit, "the patch text is not in the hook input")}
	}
	if oversize(text) {
		return n.salvagePatchPaths(text, "the patch is over 512 KiB")
	}
	out, err := n.parseApplyPatch(text)
	if err != nil {
		return n.salvagePatchPaths(text, "the patch did not parse: "+err.Error())
	}
	return out
}

// PatchHeader is what a header line of an apply_patch body starts or ends.
type PatchHeader string

const (
	PatchAdd    PatchHeader = "*** Add File:"
	PatchDelete PatchHeader = "*** Delete File:"
	PatchUpdate PatchHeader = "*** Update File:"
	PatchMove   PatchHeader = "*** Move to:"
	PatchEnd    PatchHeader = "*** End Patch"
)

// PatchLine is one line of an apply_patch body: a header with the path it
// names, without the white space around it, or any other line as written,
// without its line end.
type PatchLine struct {
	Header PatchHeader
	Path   string
	Text   string
}

// PatchLines reads the lines of an apply_patch body with the headers Codex
// finds in them. Codex trims a line before it looks for a header, except in an
// Update section, where a line with leading white space is never a header: with
// a space it is text of the file, and with any other white space Codex refuses
// the patch. An indented End Patch in an Update section therefore ends the
// patch only as its last line. Every reader that names a patch's files uses
// this, so none misses a file that another one lists.
func PatchLines(body string) iter.Seq[PatchLine] {
	return func(yield func(PatchLine) bool) {
		update := false
		for rest, more := body, true; more; {
			var text string
			text, rest, more = strings.Cut(rest, "\n")
			line := PatchLine{Text: strings.TrimSuffix(text, "\r")}
			trimmed := strings.TrimSpace(text)
			if trimmed == string(PatchEnd) {
				if !update || strings.HasPrefix(text, "*") || strings.TrimSpace(rest) == "" {
					line = PatchLine{Header: PatchEnd, Text: trimmed}
				}
			} else if !update || strings.HasPrefix(text, "*") {
				for _, h := range []PatchHeader{PatchAdd, PatchDelete, PatchUpdate, PatchMove} {
					path, ok := strings.CutPrefix(trimmed, string(h))
					if path = strings.TrimSpace(path); !ok || path == "" {
						continue
					}
					line = PatchLine{Header: h, Path: path, Text: trimmed}
					if h != PatchMove {
						update = h == PatchUpdate
					}
					break
				}
			}
			if !yield(line) {
				return
			}
		}
	}
}

// salvagePatchPaths keeps the paths a patch names when its content cannot be
// read: path_only for each, or one unavailable change when it names none.
func (n normaliser) salvagePatchPaths(text, reason string) []FileChange {
	var out []FileChange
	for l := range PatchLines(text) {
		if l.Path == "" {
			continue
		}
		fc := n.at(OpEdit, l.Path, "patch path")
		if fc.Coverage != CoverageUnavailable {
			pathOnly(&fc, reason)
		}
		out = append(out, fc)
	}
	if len(out) == 0 {
		return []FileChange{unavailableChange(OpEdit, reason)}
	}
	return out
}

// parseApplyPatch reads the Codex patch envelope: Begin/End Patch around
// Add, Delete and Update File sections, an optional Move to after Update,
// and @@ hunks whose - and + lines are the change.
func (n normaliser) parseApplyPatch(text string) ([]FileChange, error) {
	begun, number := false, 0
	var out []FileChange
	var cur *FileChange
	section, gap := "", false
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}
	for line := range PatchLines(text) {
		number++
		l := line.Text
		if !begun {
			switch strings.TrimSpace(l) {
			case "":
				continue
			case "*** Begin Patch":
				begun = true
				continue
			}
			break
		}
		switch {
		case line.Header == PatchEnd:
			flush()
			if len(out) == 0 {
				return nil, errors.New("the patch changes no file")
			}
			return out, nil
		case line.Header == PatchAdd:
			flush()
			fc := n.at(OpWrite, line.Path, "patch path")
			cur, section = &fc, "add"
		case line.Header == PatchDelete:
			flush()
			fc := n.at(OpDelete, line.Path, "patch path")
			if fc.Coverage == CoverageFull {
				if disk, ok := n.current(&fc); ok {
					fc.Removed = lines(disk)
				}
			}
			cur, section = &fc, "delete"
		case line.Header == PatchUpdate:
			flush()
			fc := n.at(OpEdit, line.Path, "patch path")
			cur, section, gap = &fc, "update", false
		case line.Header == PatchMove:
			if cur == nil || section != "update" || cur.OldPath != "" {
				return nil, fmt.Errorf("line %d: Move to outside an Update File section", number)
			}
			dst := n.at(OpRename, line.Path, "patch path")
			if dst.Coverage == CoverageUnavailable || cur.Coverage == CoverageUnavailable {
				return nil, fmt.Errorf("line %d: a rename with an unknown path", number)
			}
			cur.OldPath, cur.OldCanonicalPath = cur.Path, cur.CanonicalPath
			cur.Path, cur.CanonicalPath, cur.Op = dst.Path, dst.CanonicalPath, OpRename
		case l == "*** End of File":
		case strings.HasPrefix(l, "***"):
			return nil, fmt.Errorf("line %d: unknown patch directive", number)
		case cur == nil:
			if strings.TrimSpace(l) != "" {
				return nil, fmt.Errorf("line %d: content outside a file section", number)
			}
		case section == "add":
			if !strings.HasPrefix(l, "+") {
				return nil, fmt.Errorf("line %d: Add File lines must start with +", number)
			}
			cur.Added = append(cur.Added, l[1:])
		case section == "delete":
			if strings.TrimSpace(l) != "" {
				return nil, fmt.Errorf("line %d: content in a Delete File section", number)
			}
		default: // update
			switch {
			case strings.HasPrefix(l, "@@"), strings.HasPrefix(l, " "), l == "":
				gap = true
			case strings.HasPrefix(l, "-"):
				cur.Removed = append(cur.Removed, l[1:])
			case strings.HasPrefix(l, "+"):
				if gap {
					cur.addRun([]string{l[1:]})
				} else {
					cur.Added = append(cur.Added, l[1:])
				}
				gap = false
			default:
				return nil, fmt.Errorf("line %d: not a hunk line", number)
			}
		}
	}
	if !begun {
		return nil, errors.New("no *** Begin Patch line")
	}
	return nil, errors.New("no *** End Patch line")
}

// parseUnifiedDiff reads a git-style unified diff (what `git apply` takes)
// into per-file changes, stripping the a/ and b/ prefixes.
func (n normaliser) parseUnifiedDiff(text string) ([]FileChange, error) {
	var out []FileChange
	var cur *FileChange
	var oldName, newName string
	inHunk, gap := false, false
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
		}
		cur, oldName, newName, inHunk = nil, "", "", false
	}
	start := func() {
		if cur == nil {
			cur = &FileChange{}
		}
	}
	finishHeader := func() error {
		if cur == nil || cur.Path != "" || cur.Coverage == CoverageUnavailable {
			return nil
		}
		var fc FileChange
		switch {
		case newName == "/dev/null" && oldName != "":
			fc = n.at(OpDelete, stripDiffPrefix(oldName), "diff path")
		case oldName == "/dev/null" && newName != "":
			fc = n.at(OpWrite, stripDiffPrefix(newName), "diff path")
		case newName != "" && oldName != "" && stripDiffPrefix(oldName) != stripDiffPrefix(newName):
			fc = n.rename(stripDiffPrefix(oldName), stripDiffPrefix(newName))
		case newName != "":
			fc = n.at(OpEdit, stripDiffPrefix(newName), "diff path")
		default:
			return errors.New("a file section names no path")
		}
		fc.Removed, fc.Added, fc.runStarts = cur.Removed, cur.Added, cur.runStarts
		*cur = fc
		return nil
	}
	all := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, l := range all {
		// A plain diff (no "diff --git" line) starts its next file with a
		// ---/+++ pair, which inside a hunk would otherwise read as a removal.
		if inHunk && strings.HasPrefix(l, "--- ") && i+1 < len(all) && strings.HasPrefix(all[i+1], "+++ ") {
			inHunk = false
		}
		switch {
		case strings.HasPrefix(l, "diff --git "):
			if err := finishHeader(); err != nil {
				return nil, err
			}
			flush()
			start()
			if f := strings.Fields(l); len(f) >= 4 {
				oldName, newName = f[2], f[3]
			}
		case !inHunk && strings.HasPrefix(l, "--- "):
			if cur != nil && cur.Path != "" {
				flush()
			}
			start()
			oldName = strings.Fields(strings.TrimPrefix(l, "--- ") + " ")[0]
		case !inHunk && strings.HasPrefix(l, "+++ "):
			start()
			newName = strings.Fields(strings.TrimPrefix(l, "+++ ") + " ")[0]
		case !inHunk && strings.HasPrefix(l, "rename from "):
			start()
			oldName = "a/" + strings.TrimPrefix(l, "rename from ")
		case !inHunk && strings.HasPrefix(l, "rename to "):
			start()
			newName = "b/" + strings.TrimPrefix(l, "rename to ")
		case strings.HasPrefix(l, "@@"):
			if cur == nil {
				return nil, errors.New("a hunk before any file header")
			}
			if err := finishHeader(); err != nil {
				return nil, err
			}
			inHunk, gap = true, true
		case inHunk && strings.HasPrefix(l, "-"):
			cur.Removed = append(cur.Removed, l[1:])
		case inHunk && strings.HasPrefix(l, "+"):
			if gap {
				cur.addRun([]string{l[1:]})
			} else {
				cur.Added = append(cur.Added, l[1:])
			}
			gap = false
		case inHunk && (strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\\") || l == ""):
			gap = true
		case inHunk:
			inHunk = false
		}
	}
	if err := finishHeader(); err != nil {
		return nil, err
	}
	flush()
	if len(out) == 0 {
		return nil, errors.New("no file in the diff")
	}
	return out, nil
}

func stripDiffPrefix(p string) string {
	if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
		return p[2:]
	}
	return p
}

// shellScript is the script a Bash or shell tool input runs: a command
// string, or an argv whose shell -c argument is the script.
func shellScript(in map[string]any) (string, bool) {
	for _, key := range []string{"command", "cmd"} {
		switch v := in[key].(type) {
		case string:
			return v, true
		case []any:
			argv := make([]string, 0, len(v))
			for _, e := range v {
				s, ok := e.(string)
				if !ok {
					return "", false
				}
				argv = append(argv, s)
			}
			if len(argv) >= 3 && isShellName(argv[0]) && strings.HasPrefix(argv[len(argv)-2], "-") &&
				strings.Contains(argv[len(argv)-2], "c") {
				return argv[len(argv)-1], true
			}
			quoted := make([]string, len(argv))
			for i, a := range argv {
				quoted[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
			}
			return strings.Join(quoted, " "), true
		}
	}
	return "", false
}

// RunDirs reports the directories a tool call runs in, so that a change whose
// path cannot be resolved can still be placed where the action runs: the
// working directory, the native shell's explicit workdir, and the directory of every call in
// a shell command. ok is false when a call's directory is only known when the
// shell runs (a cd to a variable or to -): nothing can place the action then.
// A shell command that does not parse runs, as far as anything can tell, in
// the directory it starts in.
func RunDirs(tool string, input json.RawMessage, cwd string) (dirs []string, ok bool) {
	return runDirs(tool, input, cwd, func(shellcmd.Call) bool { return true })
}

// WriteDirs is RunDirs without the calls that are known to write nothing: a
// change whose path cannot be resolved is never theirs, so the directory of
// a git -C DIR status does not place it. The directory the command starts in
// always counts.
func WriteDirs(tool string, input json.RawMessage, cwd string) (dirs []string, ok bool) {
	return runDirs(tool, input, cwd, func(c shellcmd.Call) bool {
		return !shellcmd.ReadsOnly(c) || slices.ContainsFunc(c.Redirects, shellcmd.Redirect.Output)
	})
}

func runDirs(tool string, input json.RawMessage, cwd string, counts func(shellcmd.Call) bool) (dirs []string, ok bool) {
	if !filepath.IsAbs(cwd) {
		return nil, false
	}
	dir := filepath.Clean(cwd)
	var in map[string]any
	if !isShellTool(tool) || json.Unmarshal(input, &in) != nil || in == nil {
		return []string{dir}, true
	}
	if wd := str(in, "workdir"); takesWorkdir(tool) && wd != "" {
		abs, err := absolute(dir, wd)
		if err != nil {
			return nil, false
		}
		dir = abs
	}
	script, found := shellScript(in)
	if !found {
		return []string{dir}, true
	}
	home, _ := os.UserHomeDir()
	p := shellcmd.Parse(script, dir, home)
	dirs = []string{dir}
	if p.Unavailable {
		return dirs, true
	}
	for _, c := range p.CallsByDirectory {
		if !counts(c) {
			continue
		}
		if c.Cwd == "" {
			return nil, false
		}
		if d := filepath.Clean(c.Cwd); !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return dirs, true
}

func isShellName(p string) bool {
	switch filepath.Base(p) {
	case "bash", "sh", "zsh", "dash":
		return true
	}
	return false
}

// ---- Shell: the writes the shared effect model reads ----
//
// A shell command's changes are its effect (shellcmd.Effect), the one
// answer every check shares: each output redirect and each write of a
// program the model reads. Drift adds what it can know of each body: a
// redirect or tee of output the command spells out (echo, printf, cat of a
// here-document), a copy of a file it can read, a removal of a file it can
// read, the patch git apply is given. A write whose destination cannot be
// read (a word only known when the shell runs, a relative path after a cd
// the parser cannot follow, a glob) and a command that does not parse are
// unavailable. A script a shell or interpreter reads from its input (cat x
// | sh, curl ... | bash) runs code the command does not contain in its
// working directory: a possible change to that directory. A program the model knows nothing of (npm, go, python3 -c)
// is seen only through its redirects: the goal and self-protection checks
// read its unknown effect strictly, and drift asks only where a write it
// cannot read is certain.

func (n normaliser) bash(in map[string]any) []FileChange {
	script, ok := shellScript(in)
	if !ok {
		return []FileChange{unavailableChange(OpWrite, "the shell command is not in the hook input")}
	}
	home, _ := os.UserHomeDir() // no home leaves ~ unexpanded: a ~ path is then unavailable
	p := shellcmd.Parse(script, n.cwd, home)
	if p.Unavailable {
		return []FileChange{unavailableChange(OpWrite, "the shell command cannot be read: "+p.Reason)}
	}
	if n.discards != nil {
		*n.discards = shellcmd.GitDiscards(p, home)
	}
	var out []FileChange
	n.shell = &p
	for i, c := range p.CallsByDirectory {
		n.call = i
		out = append(out, n.shellCall(c)...)
	}
	// Keep the original unavailable coverage, but give every protected-path
	// and policy check the same proven destination as the rule lookup.
	if len(out) == 1 && out[0].Op == OpWrite && out[0].Path == "" && out[0].Coverage == CoverageUnavailable {
		if cleanup, ok := shellcmd.ResolveWorktreeCleanup(script, n.cwd, p); ok && cleanup.Destination != "" && backupFile(cleanup.Destination) {
			out[0].Path = cleanup.Destination
			out[0].CanonicalPath = Canonical(cleanup.Destination)
		}
	}
	return out
}

// ShellReadsOnly reports a shell tool call whose command, by the shared
// effect model, only reads: every program in it is known to write nothing
// and its output goes only to the terminal, a pipe or a device. A command
// that cannot be read is not reads-only.
func ShellReadsOnly(tool string, input json.RawMessage, cwd string) bool {
	parsed, ok := parseShellInput(tool, input, cwd)
	return ok && shellcmd.Effect(parsed).Kind == shellcmd.EffectReadsOnly
}

// ShellReadTarget reports the literal file operand of a simple cat invocation.
// A compound command, redirect, wrapper, or computed operand has no single
// confirmed read target.
func ShellReadTarget(tool string, input json.RawMessage, cwd string) string {
	parsed, ok := parseShellInput(tool, input, cwd)
	if !ok || parsed.Unavailable || len(parsed.Calls) != 1 {
		return ""
	}
	call := parsed.Calls[0]
	if call.Name != "cat" || len(call.Argv) != 2 || !call.Literal || len(call.Wrappers) != 0 || len(call.Redirects) != 0 {
		return ""
	}
	target := call.Argv[1]
	if strings.HasPrefix(target, "-") || strings.ContainsAny(target, "*?[{~") {
		return ""
	}
	return target
}

func parseShellInput(tool string, input json.RawMessage, cwd string) (shellcmd.Parsed, bool) {
	if !isShellTool(tool) {
		return shellcmd.Parsed{}, false
	}
	var in map[string]any
	if err := json.Unmarshal(input, &in); err != nil || in == nil {
		return shellcmd.Parsed{}, false
	}
	script, ok := shellScript(in)
	if !ok {
		return shellcmd.Parsed{}, false
	}
	home, _ := os.UserHomeDir()
	return shellcmd.Parse(script, shellCwd(in, cwd), home), true
}

// shellCall is one call's changes: its output redirects, paired in order
// with the effect's first changes, then its program's writes.
func (n normaliser) shellCall(c shellcmd.Call) []FileChange {
	e := shellcmd.CallEffect(c)
	patch := c.Name == "apply_patch" || c.Name == "applypatch"
	if len(e.Changes) == 0 && !patch {
		return nil
	}
	var out []FileChange
	k := 0
	for _, r := range c.Redirects {
		if !r.Output() {
			continue
		}
		fc := e.Changes[k]
		k++
		if passes, ok := n.loopRedirects(c, r); ok {
			out = append(out, passes...)
			continue
		}
		out = append(out, n.redirect(c, r, fc))
	}
	if patch {
		return append(out, n.shellPatch(c)...)
	}
	reason := e.Reason
	if reason == "" {
		reason = shellcmd.ReasonDestination
	}
	return append(out, n.programWrites(c, e.Changes[k:], reason)...)
}

// shellPatch reads the patch Codex's apply_patch is given on its command line
// or its input as the changes it makes, as the tool of that name is read.
func (n normaliser) shellPatch(c shellcmd.Call) []FileChange {
	body, known := "", false
	if len(c.Argv) > 1 {
		body, known = c.Argv[1], c.Literal && len(c.Argv) == 2
	} else {
		body, known = callInput(c)
	}
	if !known {
		return []FileChange{unavailableChange(OpEdit, "apply_patch of a patch that is not in the command")}
	}
	nn := normaliser{cwd: c.Cwd, read: n.read}
	return nn.applyPatch(map[string]any{"input": body})
}

const cwdUnknown = "the working directory is only known when the shell runs (a cd to a variable or to -)"

// redirect is one output redirect's change, with the body when the call's
// output is spelled out in the command.
func (n normaliser) redirect(c shellcmd.Call, r shellcmd.Redirect, fc check.FileChange) FileChange {
	appendOnly := r.Op == ">>" || r.Op == "&>>"
	op := OpWrite
	if appendOnly || r.Op == "<>" {
		op = OpEdit
	}
	switch {
	case fc.Coverage == check.CoverageUnavailable && !r.Literal:
		return unavailableChange(op, fmt.Sprintf("the write target %q is only known when the shell runs", r.Target))
	case fc.Coverage == check.CoverageUnavailable:
		return unavailableChange(op, cwdUnknown)
	}
	out, ok := shellTarget(op, fc.Path, fc.Possible)
	if !ok {
		return out
	}
	if r.Fd == "" || r.Fd == "1" {
		body, known := callOutput(c)
		n.content(&out, body, known, appendOnly, "a redirect of a command whose output is not known")
	} else {
		pathOnly(&out, "a redirect of a command whose output is not known")
	}
	return out
}

// loopRedirects are the changes of a redirect whose target names only the
// variables of enclosing for loops over literal words
// (shellcmd.Redirect.LoopTargets): each pass's exact target read as a
// literal redirect, checked like any other. ok is false for any other
// redirect, and for one whose pass would not write a file (>& to a
// descriptor), which keeps its single unavailable change.
func (n normaliser) loopRedirects(c shellcmd.Call, r shellcmd.Redirect) ([]FileChange, bool) {
	if r.Literal || len(r.LoopTargets) == 0 {
		return nil, false
	}
	passes := make([]shellcmd.Redirect, len(r.LoopTargets))
	for i, t := range r.LoopTargets {
		passes[i] = shellcmd.Redirect{Op: r.Op, Fd: r.Fd, Target: t, Literal: true}
	}
	e := shellcmd.CallEffect(shellcmd.Call{Cwd: c.Cwd, Redirects: passes})
	if len(e.Changes) != len(passes) || e.Kind == shellcmd.EffectUnknown {
		return nil, false
	}
	out := make([]FileChange, len(passes))
	for i, p := range passes {
		out[i] = n.redirect(c, p, e.Changes[i])
	}
	return out, true
}

// programWrites are the changes of the call's program, from the effect's
// writes. reason explains one the model could not read.
func (n normaliser) programWrites(c shellcmd.Call, writes []check.FileChange, reason string) []FileChange {
	if len(writes) == 0 {
		return nil
	}
	sub := ""
	if c.Name == "git" && len(c.Operands) > 0 {
		sub = c.Operands[0]
	}
	// A glob (a Possible change) names no file a move or copy can follow.
	readable := !slices.ContainsFunc(writes, func(fc check.FileChange) bool { return fc.Coverage == check.CoverageUnavailable || fc.Possible })
	switch {
	case sub == "apply":
		return n.gitApply(c)
	case readable && (c.Name == "mv" || sub == "mv"):
		return n.moveWrites(c, writes)
	case readable && c.Name == "cp" && len(writes) == 1:
		return n.copyWrites(c, writes[0].Path)
	}
	var out []FileChange
	inPlace := shellcmd.EditsInPlace(c)
	for _, w := range writes {
		op := w.Op
		if inPlace || (c.Name == "tee" && c.Flags["a"]) {
			op = OpEdit
		}
		if w.Coverage == check.CoverageUnavailable {
			if reason == shellcmd.ReasonStdinScript && c.Cwd != "" {
				// Code the command does not contain (read from a pipe or
				// a download) runs in this directory: a possible change
				// there, whatever it writes.
				out = append(out, FileChange{Path: c.Cwd, CanonicalPath: Canonical(c.Cwd), Op: op, Coverage: CoverageUnavailable,
					Reason: "it runs a script read from its input in this directory; what it writes is not computed"})
				continue
			}
			out = append(out, unavailableChange(op, "the shell command has "+reason))
			continue
		}
		fc, ok := shellTarget(op, w.Path, w.Possible)
		switch {
		case !ok:
		case w.Op == OpDelete:
			if info, err := os.Stat(fc.Path); err == nil && info.Mode().IsRegular() {
				if text, ok := n.current(&fc); ok {
					fc.Removed = lines(text)
				}
			}
		case c.Name == "tee":
			body, known := callInput(c)
			n.content(&fc, body, known, op == OpEdit, "tee of input that is not known")
		case inPlace:
			pathOnly(&fc, c.Name+" -i edits by script; its content is not computed")
		case c.Name == "touch":
		default:
			pathOnly(&fc, "the content "+c.Name+" writes is not computed")
		}
		out = append(out, fc)
	}
	return out
}

// shellTarget is a change at a path a shell write names. A glob's files are
// only known when the shell runs (the effect model's Possible change): its
// change is unavailable, at the directory its matches lie in, a possible
// change there.
func shellTarget(op, p string, glob bool) (FileChange, bool) {
	if glob {
		return FileChange{Path: p, CanonicalPath: Canonical(p), Op: op, Coverage: CoverageUnavailable,
			Reason: "the write target is a glob: the files it matches in this directory are only known when the shell runs"}, false
	}
	return FileChange{Path: p, CanonicalPath: Canonical(p), Op: op, Coverage: CoverageFull}, true
}

// callOutput is what a call writes to its output when the command spells
// it out: echo, printf of one literal format, or cat of its input.
func callOutput(c shellcmd.Call) (string, bool) {
	if len(c.Argv) == 0 || !c.Literal {
		return "", false
	}
	switch c.Name {
	case "echo":
		rest, nl := c.Argv[1:], "\n"
		if len(rest) > 0 && rest[0] == "-n" {
			rest, nl = rest[1:], ""
		}
		return strings.Join(rest, " ") + nl, true
	case "printf":
		if len(c.Argv) == 2 {
			return strings.ReplaceAll(c.Argv[1], `\n`, "\n"), true
		}
	case "cat":
		if len(c.Argv) == 1 {
			return callInput(c)
		}
	}
	return "", false
}

// callInput is what a call reads on its input when the command spells it
// out: a here-document, a here-string, or the spelled-out output piped in.
func callInput(c shellcmd.Call) (string, bool) {
	for _, r := range c.Redirects {
		if r.Fd != "" && r.Fd != "0" {
			continue
		}
		switch r.Op {
		case "<<", "<<-":
			return c.Heredoc, r.Literal
		case "<<<":
			return r.Target + "\n", r.Literal
		}
	}
	if c.PipeFrom != nil {
		return callOutput(*c.PipeFrom)
	}
	return "", false
}

// content fills a whole-file write's lines: what is on disk goes, body
// comes in (appending removes nothing).
func (n normaliser) content(fc *FileChange, body string, known, appendOnly bool, why string) {
	if fc.Coverage == CoverageUnavailable {
		return
	}
	if !known {
		pathOnly(fc, why)
		return
	}
	if oversize(body) {
		pathOnly(fc, "the written body is over 512 KiB")
		return
	}
	if !appendOnly {
		text, ok := n.current(fc)
		if !ok {
			return
		}
		fc.Removed = lines(text)
	}
	fc.Added = lines(body)
}

// moveWrites are mv's and git mv's renames: each source lands at the
// destination, or under it when it is a directory or there are several.
func (n normaliser) moveWrites(c shellcmd.Call, writes []check.FileChange) []FileChange {
	var dest string
	var srcs []string
	for _, w := range writes {
		if w.Op == OpRename {
			srcs = append(srcs, w.Path)
		} else {
			dest = w.Path
		}
	}
	into := len(c.FlagArgs["t"]) > 0 || len(srcs) > 1 || isDir(dest)
	var out []FileChange
	for _, s := range srcs {
		d := dest
		if into {
			d = filepath.Join(dest, filepath.Base(s))
		}
		dst, ok := shellTarget(OpRename, d, false)
		src, srcOK := shellTarget(OpRename, s, false)
		switch {
		case !ok:
			out = append(out, dst)
		case !srcOK:
			out = append(out, src)
		default:
			dst.OldPath, dst.OldCanonicalPath = src.Path, src.CanonicalPath
			out = append(out, dst)
		}
	}
	return out
}

// copyWrites are cp's writes: each source at the destination, or under it
// when it is a directory or there are several, with the source's content
// when one plain file is copied and can be read.
func (n normaliser) copyWrites(c shellcmd.Call, dest string) []FileChange {
	srcs := c.Operands
	toDir := len(c.FlagArgs["t"]) > 0
	if !toDir {
		srcs = srcs[:len(srcs)-1]
	}
	into := toDir || len(srcs) > 1 || isDir(dest)
	recursive := c.Flags["r"] || c.Flags["a"]
	var out []FileChange
	for i, s := range srcs {
		d := dest
		if into {
			d = filepath.Join(dest, filepath.Base(s))
		}
		fc, ok := shellTarget(OpWrite, d, false)
		if !ok {
			out = append(out, fc)
			continue
		}
		src, err := absolute(c.Cwd, s)
		if _, glob := c.OperandGlob(i); recursive || err != nil || !c.OperandLiteral(i) || glob {
			pathOnly(&fc, "a copy whose source content is not read")
			out = append(out, fc)
			continue
		}
		b, err := n.read(src)
		if err != nil || len(b) > MaxChangeBody {
			pathOnly(&fc, "a copy whose source cannot be read or is over 512 KiB")
			out = append(out, fc)
			continue
		}
		n.content(&fc, string(b), true, false, "")
		out = append(out, fc)
	}
	return out
}

// gitApply reads the patch git apply is given (its files, or its input
// spelled out in the command) as the changes it makes; a check, stat or
// index-only apply changes no file. A patch piped from a git diff limited
// to pathspecs changes at most those paths (diffPathspecChanges).
func (n normaliser) gitApply(c shellcmd.Call) []FileChange {
	for _, f := range []string{"check", "stat", "numstat", "summary", "cached"} {
		if c.Flags[f] {
			return nil
		}
	}
	files := c.Operands[1:]
	var texts []string
	if len(files) == 0 {
		body, known := callInput(c)
		if !known {
			if out, ok := n.diffPathspecChanges(); ok {
				return out
			}
			return []FileChange{unavailableChange(OpEdit, "git apply of a patch that is not in the command")}
		}
		texts = append(texts, body)
	}
	for i, f := range files {
		p, err := absolute(c.Cwd, f)
		if err != nil || !c.OperandLiteral(i+1) {
			return []FileChange{unavailableChange(OpEdit, "git apply of a patch file whose path is only known when the shell runs")}
		}
		b, err := n.read(p)
		if err != nil || len(b) > MaxChangeBody {
			return []FileChange{unavailableChange(OpEdit, "git apply of a patch file that cannot be read or is over 512 KiB")}
		}
		texts = append(texts, string(b))
	}
	nn := normaliser{cwd: c.Cwd, read: n.read}
	var out []FileChange
	for _, t := range texts {
		fcs, err := nn.parseUnifiedDiff(t)
		if err != nil {
			return []FileChange{unavailableChange(OpEdit, "git apply of a patch that did not parse: "+err.Error())}
		}
		out = append(out, fcs...)
	}
	return out
}

// diffPathspecChanges are the changes of the git apply being read when its
// only input is a git diff limited to pathspecs
// (shellcmd.GitApplyDiffPaths): a path-only edit of each pathspec, when
// each names a regular file and git's configuration keeps the diff's names
// and text (gitDiffKeepsNames). A pathspec naming a directory covers every
// file under it, and one naming nothing on disk may stand for a deleted
// file or directory, so either leaves the patch's files unknown, as does a
// link, whose diff changes where it points.
func (n normaliser) diffPathspecChanges() ([]FileChange, bool) {
	if n.shell == nil {
		return nil, false
	}
	paths, ok := shellcmd.GitApplyDiffPaths(*n.shell, n.call)
	if !ok {
		return nil, false
	}
	out := make([]FileChange, 0, len(paths))
	for _, p := range paths {
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			return nil, false
		}
		out = append(out, FileChange{Path: p, CanonicalPath: Canonical(p), Op: OpEdit, Coverage: CoveragePathOnly,
			Reason: "git apply of a diff limited to this path; the lines it changes are not computed"})
	}
	if !gitDiffKeepsNames(n.shell.Calls[n.call].Cwd, paths) {
		return nil, false
	}
	return out, true
}

// gitDiffTimeout bounds the two git reads gitDiffKeepsNames makes while a
// hook waits: each takes a few milliseconds, and a git that is slower than
// this leaves the patch's files unknown.
const gitDiffTimeout = time.Second

// gitDiffRenames matches the configuration keys that rename a git diff's
// files (a prefix that is not one directory deep, paths relative to a
// subdirectory) or replace its text with another program's output (an
// external diff, a diff driver's command or text conversion).
const gitDiffRenames = `^diff\.(external|noprefix|relative|srcprefix|dstprefix|mnemonicprefix)$|^diff\..+\.(textconv|command)$`

// gitDiffEnv are the environment variables that, set for this process and so
// for git run from the same environment, move git to another repository or
// run an external diff.
var gitDiffEnv = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_EXTERNAL_DIFF"}

// gitDiffKeepsNames reports whether git diff, run in dir on paths, writes
// git's own text diff under its standard a/ and b/ names, so that git apply
// edits those paths and no others. It reads the effective configuration
// as git there reads it (every scope, includes, and the GIT_CONFIG_*
// overrides git takes from the environment) and the diff attribute of each
// path. Any key of gitDiffRenames, any diff driver, any variable of
// gitDiffEnv, a failure or a timeout answers no. The reads run no program
// the repository names: fsmonitor, the one a read of the index could start,
// is turned off.
//
// The answer holds for the configuration and attributes as they are when
// the hook runs, not when the command does. A change made between the two
// is not seen: an earlier command that left a delayed job behind, such as
// `(sleep 3; git config diff.external ./x.sh) &`, can land while the hook
// waits on a judge and turn this command's diff into another program's
// output. A change inside this command is refused before this is asked
// (shellcmd.GitApplyDiffPaths takes any call that is not read-only as
// unknown, a background one included), so the gap is left to earlier
// commands. Requiring --no-ext-diff, --no-textconv, --no-relative and
// explicit --src-prefix=a/ --dst-prefix=b/ on the diff would make it
// independent of the configuration, but would refuse the plain
// `git diff -- f | git apply` this bound exists for, so the gap is
// documented instead.
func gitDiffKeepsNames(dir string, paths []string) bool {
	if dir == "" || len(paths) == 0 {
		return false
	}
	for _, name := range gitDiffEnv {
		if _, set := os.LookupEnv(name); set {
			return false
		}
	}
	rel := make([]string, len(paths))
	for i, p := range paths {
		r, err := filepath.Rel(dir, p)
		if err != nil {
			return false
		}
		rel[i] = r
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
	defer cancel()
	git := func(args ...string) ([]byte, error) {
		cmd := gitexec.CommandContext(ctx, args...)
		cmd.Dir = dir
		cmd.WaitDelay = 100 * time.Millisecond
		return cmd.Output()
	}
	// git config exits 1, printing nothing, when no key matches.
	out, err := git("config", "--includes", "--get-regexp", gitDiffRenames)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 || ctx.Err() != nil {
		return false
	}
	out, err = git(append([]string{"check-attr", "-z", "diff", "--"}, rel...)...)
	if err != nil {
		return false
	}
	// -z output is path, attribute and value, each ended by NUL.
	fields := strings.Split(string(out), "\x00")
	if len(fields) != 3*len(rel)+1 || fields[len(fields)-1] != "" {
		return false
	}
	for k := 2; k < len(fields); k += 3 {
		switch fields[k] {
		case "unspecified", "set", "unset":
		default:
			return false
		}
	}
	return true
}
