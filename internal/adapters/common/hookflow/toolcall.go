package hookflow

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// ToolClass is one builtin tool's classification in an adapter's table.
type ToolClass struct {
	Kind   client.ToolKind
	Sem    string
	FileOp string
}

// ClassifyTool classifies a tool by name: an `mcp__<server>__<fn>` name is an
// MCP call, a name in builtins is what the table says, and anything else is
// internal shell work.
func ClassifyTool[C ~struct {
	Kind   client.ToolKind
	Sem    string
	FileOp string
}](name string, builtins map[string]C) (kind client.ToolKind, sem, fileOp, mcpServer, function string) {
	if strings.HasPrefix(name, "mcp__") {
		server, fn := SplitMCPName(name)
		if server == "" {
			return client.ToolShell, "internal", "", "", ""
		}
		return client.ToolMCP, "mcp_tool_call", "", server, fn
	}
	if b, ok := builtins[name]; ok {
		c := ToolClass(b)
		return c.Kind, c.Sem, c.FileOp, "", ""
	}
	return client.ToolShell, "internal", "", "", ""
}

// ToolCall is what an adapter knows about one tool invocation: its identity,
// its classification (the same classifyTool for the observe event and the
// gate, so the two classify a tool identically) and lazy accessors for the
// payload fields only some branches read.
type ToolCall struct {
	SessionID       string
	DeveloperDID    string
	ToolName        string
	ToolUseID       string
	ToolInput       json.RawMessage
	PermissionMode  string
	PermissionModes map[string]bool

	Kind      client.ToolKind
	Sem       string
	FileOp    string
	MCPServer string
	Function  string

	// FilePath, when non-nil, is the structural file_path locator (INV-2) of a
	// file-semantic tool.
	FilePath func() string
	// Command is the shell command a shell call's operation id derives from.
	Command func() string
	// DecisionCommand, when non-nil, replaces Command as the command the local
	// decider sees. It goes only to the in-process decider and is never
	// egressed or logged.
	DecisionCommand func() string
	// FileText is the file body, attached for local redaction only.
	FileText func() string
	// Cwd is the folder that relative file paths start from.
	Cwd string
	// Patch marks FileText as an apply_patch body, which names its own files.
	Patch bool
}

// Tool is the call's normalized tool.
func (t ToolCall) Tool() client.Tool {
	tool := client.Tool{Name: CapIdent(t.ToolName), Kind: t.Kind}
	if t.Kind == client.ToolMCP {
		tool.MCPServer = CapIdent(t.MCPServer)
	}
	return tool
}

// Span is the call's span at stage.
func (t ToolCall) Span(stage string) *client.Span {
	span := &client.Span{SemanticType: t.Sem, Stage: stage}
	switch {
	case IsFileSemantic(t.Sem):
		if t.FilePath != nil {
			span.FilePath = CapIdent(t.FilePath()) // structural locator only (INV-2)
		}
		span.FileOp = t.FileOp
	case t.Kind == client.ToolMCP:
		span.MCPServer = CapIdent(t.MCPServer)
		span.Function = CapIdent(t.Function)
	}
	span.InvocationID = CapIdent(t.ToolUseID)
	span.OperationID = t.OperationID()
	return span
}

// OperationID is the call's stable operation id: the shell command's
// operation, an MCP call's arguments, else the invocation id. A gated class
// must never reach the last case; see TestHighRiskClassesHaveAStableOperationID.
func (t ToolCall) OperationID() string {
	switch t.Kind {
	case client.ToolShell:
		if op := client.OperationForCommand(t.Command()); op != "" {
			return op
		}
	case client.ToolMCP:
		return client.OperationForArgs(t.ToolInput)
	}
	return CapIdent(t.ToolUseID)
}

// Request assembles the local decision request for the pre-execution gate, a
// ToolCall decision.
func (t ToolCall) Request(localRedaction bool) decision.DecisionRequest {
	attrs := map[string]any{
		"permission_mode": EnumOr(t.PermissionMode, t.PermissionModes),
	}
	switch {
	case IsFileSemantic(t.Sem):
		if t.FilePath != nil {
			attrs["file_path"] = CapIdent(t.FilePath())
		}
		attrs["file_operation"] = t.FileOp
	case t.Kind == client.ToolMCP:
		attrs["mcp_function"] = CapIdent(t.Function)
	case t.Kind == client.ToolShell:
		command := t.Command
		if t.DecisionCommand != nil {
			command = t.DecisionCommand
		}
		attrs["command"] = CapCommand(command())
	}

	req := decision.DecisionRequest{
		SessionID:    t.SessionID,
		DeveloperDID: t.DeveloperDID,
		EventType:    client.EventToolCall,
		Tool:         t.Tool(),
		Attributes:   CompactAny(attrs),
	}

	if localRedaction && IsFileSemantic(t.Sem) {
		if body := t.FileText(); body != "" && len(body) <= MaxRedactBody {
			req.Content = &client.Content{FileText: body}
			switch {
			case t.Patch:
				req.InFile = patchInFile(body, t.Cwd)
			case t.FilePath != nil && t.FilePath() != "":
				req.InFile = textInFile(body, t.FilePath(), t.Cwd)
			}
		}
	}
	return req
}

// maxHeldFile bounds the file whose own secrets a change is compared with.
const maxHeldFile = 16 << 20

// heldText is the text of the file at path, with \n line ends, or "" when there
// is no such file. It is read on this machine only and never leaves it.
func heldText(path, cwd string) (text string, known bool) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	b, err := devconfig.ReadRegular(path, maxHeldFile)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return "", true
	}
	if err != nil || !utf8.Valid(b) {
		return "", false
	}
	return withoutCR(string(b)), true
}

func withoutCR(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// heldFile is one file that a change writes to. It is read only once a secret
// was found in the change.
type heldFile struct {
	path, cwd string
	read      sync.Once
	text      string
	known     bool
	// The secrets that the detector finds in the file, and whether that is all.
	found map[string]bool
	all   bool
	short map[string][2]bool
}

// distinctSecret is the length from which a value that stands in a file is no
// ordinary word there. The detector takes a password of any length.
const distinctSecret = 16

// holds reports whether value is a secret that the file already has.
func (f *heldFile) holds(value string) (held, known bool) {
	f.read.Do(func() { f.text, f.known = heldText(f.path, f.cwd) })
	value = withoutCR(value)
	if !f.known || value == "" || !strings.Contains(f.text, value) {
		return false, f.known
	}
	if len(value) >= distinctSecret {
		return true, true
	}
	if f.short == nil {
		f.short = map[string][2]bool{}
	}
	answer, asked := f.short[value]
	if !asked {
		answer[0], answer[1] = f.holdsShort(value)
		f.short[value] = answer
	}
	return answer[0], answer[1]
}

func (f *heldFile) holdsShort(value string) (held, known bool) {
	for line := range strings.Lines(f.text) {
		// The detector leaves out short ones with a name, such as DB_PASSWORD.
		name, after, ok := strings.Cut(line, value)
		if ok && (after == "" || strings.ContainsRune(" \t\r\n\"',;#", rune(after[0]))) && secretName.MatchString(name) {
			return true, true
		}
	}
	if len(f.text) <= MaxRedactBody {
		if found, all := f.secrets(); all || found[value] {
			return found[value], true
		}
	}
	// Only the lines with the value, each behind the one before it.
	var near strings.Builder
	before := ""
	for line := range strings.Lines(f.text) {
		if strings.Contains(line, value) {
			near.WriteString(before + line)
			before = ""
		} else {
			before = line
		}
	}
	if near.Len() > MaxRedactBody {
		return false, false
	}
	found, all := secretsIn(near.String())
	return found[value], found[value] || all
}

func (f *heldFile) secrets() (found map[string]bool, all bool) {
	if f.found == nil {
		f.found, f.all = secretsIn(f.text)
	}
	return f.found, f.all
}

var secretName = regexp.MustCompile(`(?i)(?:password|passwd|passphrase|pwd|(?:^|[\W_])pass|secret|token|credentials?|(?:api|app|secret|access|auth|private|encryption|signing|master|service)[_-]?key)(?:[_-](?:prod|production|staging|dev|development|test|local|\d+))?["']?\s*[:=]\s*["']?$`)

// secretsIn are the secrets that the detector finds in text, and whether those
// are all of them.
func secretsIn(text string) (found map[string]bool, all bool) {
	found = map[string]bool{}
	red, categories, _ := decision.NewRedactor().RedactText(text)
	for _, s := range decision.Spans(text, red, categories) {
		if !s.Located {
			return found, false
		}
		found[text[s.Start:s.End]] = true
	}
	return found, true
}

// textInFile answers for a body that is written to the file at path, whole or
// in part.
func textInFile(body, path, cwd string) decision.InFile {
	f := &heldFile{path: path, cwd: cwd}
	return func(s decision.Span) (held, known bool) {
		if s.Located {
			return f.holds(body[s.Start:s.End])
		}
		// Which value it is stays unknown, so the file must have none.
		if _, known := f.holds(""); !known || len(f.text) > MaxRedactBody {
			return false, false
		}
		found, all := f.secrets()
		return false, all && len(found) == 0
	}
}

// patchRow is one line of a patch: where its text stands in the patch, and
// what it does to the file at path.
type patchRow struct {
	start, end int
	adds       bool
	path       string
}

// patchInFile answers for an apply_patch body: a value that stands only in
// context or removed lines, or that the same file already holds, is not added.
// In a patch that does not read as Codex reads it, every value counts.
func patchInFile(body, cwd string) decision.InFile {
	rows := sync.OnceValue(func() []patchRow { return patchRows(body) })
	files := map[string]*heldFile{}
	return func(s decision.Span) (held, known bool) {
		if !s.Located {
			return false, true
		}
		covered := s.Start
		var added []patchRow
		for _, r := range rows() {
			if r.end < s.Start || r.start >= s.End {
				continue
			}
			if r.start > covered+1 {
				return false, true // part of it stands outside the lines read
			}
			covered = r.end + 1
			if r.adds {
				added = append(added, patchRow{max(s.Start, r.start), min(s.End, r.end), true, r.path})
			}
		}
		if covered < s.End {
			return false, true
		}
		for _, r := range added {
			f := files[r.path]
			if f == nil {
				f = &heldFile{path: r.path, cwd: cwd}
				files[r.path] = f
			}
			value := strings.TrimSuffix(body[r.start:r.end], "\r")
			held, known := f.holds(value)
			if len(added) > 1 && !held && known {
				// One line of a longer secret, such as a private key.
				held = strings.Contains(f.text, value)
			}
			if !held {
				return false, known
			}
		}
		return true, true
	}
}

// patchRows lists the added, removed and context lines of a patch, without
// their mark, or nothing when a line has no place in one.
func patchRows(body string) []patchRow {
	var rows []patchRow
	var section constraints.PatchHeader
	path, next, begun := "", 0, false
	for line := range constraints.PatchLines(body) {
		start := next
		end := len(body)
		if i := strings.IndexByte(body[start:], '\n'); i >= 0 {
			end = start + i
		}
		next = end + 1
		switch text := line.Text; {
		case !begun:
			if begun = strings.TrimSpace(text) == "*** Begin Patch"; !begun && strings.TrimSpace(text) != "" {
				return nil
			}
		case line.Header == constraints.PatchEnd:
			return rows
		case line.Header == constraints.PatchMove:
			if section != constraints.PatchUpdate {
				return nil
			}
		case line.Header != "":
			section, path = line.Header, line.Path
		case text == "*** End of File":
		case section == constraints.PatchAdd && strings.HasPrefix(text, "+"):
			rows = append(rows, patchRow{start + 1, end, true, path})
		case section != constraints.PatchUpdate:
			if strings.TrimSpace(text) != "" {
				return nil
			}
		case text == "":
			rows = append(rows, patchRow{start, end, false, path})
		case strings.HasPrefix(text, "@@"):
			rows = append(rows, patchRow{start + 2, end, false, path})
		case text[0] == '+', text[0] == '-', text[0] == ' ':
			rows = append(rows, patchRow{start + 1, end, text[0] == '+', path})
		default:
			return nil
		}
	}
	return nil
}
