package constraints

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// An MCP call is classified by where its write lands, not by how its
// server is connected. Two questions are kept apart:
//   - does it change a local file? File rules, sequence rules and session
//     protection need that. A local path can be a reference instead of a
//     destination, so it needs independent evidence of mutation;
//   - does it change anything at all? The goal judge and drift need that: a
//     call that changes no local file is an ExternalAction unless evidence
//     says it only reads.

// Where an external action's server runs, from the agent's own MCP
// configuration: a label for the judge and the trace, never a gate.
const (
	WhereRemote      = "remote"
	WhereLocalServer = "local_server"
)

// What decided an MCP call's classification (the trace's classified_by).
const (
	ClassifiedFilesystem = "filesystem"
	ClassifiedLocalPath  = "local_path"
	ClassifiedHint       = "hint"
	ClassifiedName       = "name"
	ClassifiedUnknown    = "unknown"
)

// MCPTool is what the host knows about one MCP tool: where its server runs
// and the hints its definition declares, when a definition was seen.
type MCPTool struct {
	Where string
	// Annotated is set when the tool's definition was seen; the hints are
	// meaningful only then.
	Annotated     bool
	ReadOnlyKnown bool
	ReadOnly      bool
	Destructive   bool
	OpenWorld     bool
}

// MCPFacts tells what the host knows about a server's tool; nil knows
// nothing, so every hint is absent and every server's place unknown.
type MCPFacts func(server, tool string) MCPTool

// ExternalAction is an MCP call that changes no file on this machine but
// may change something elsewhere: a cloud document, a ticket, a browser
// page. It keeps the server and the tool, never the call's input.
type ExternalAction struct {
	Server string
	Tool   string
	Where  string
	// Grade is proven when the tool's own definition says it writes, and
	// inferred when only its name does (check.Act: a note at most).
	Grade        check.Grade
	ClassifiedBy string
	Destructive  bool
	OpenWorld    bool
}

// String is how the action is shown to the goal check and the developer.
func (a ExternalAction) String() string {
	if a.Server == "" {
		return a.Tool
	}
	return a.Server + ": " + a.Tool
}

// mcpVerbs is the one verb list a tool name is read against, word by word:
// read words say the tool only reads, write words that it changes
// something. A word is a whole word of the name (split on _, - and
// camelCase), so "put" never matches inside "computer" or "input".
var mcpVerbs = map[string]bool{
	"get": false, "list": false, "search": false, "read": false, "fetch": false, "query": false,
	"lookup": false, "describe": false,
	"write": true, "edit": true, "create": true, "delete": true, "remove": true, "move": true,
	"rename": true, "update": true, "patch": true, "put": true, "insert": true, "append": true,
	"upload": true, "mkdir": true, "save": true, "modify": true, "replace": true,
}

// mcpNameWord splits a tool name into words: getJiraIssue is get, Jira,
// Issue; list_spaces is list, spaces.
var mcpNameWord = regexp.MustCompile(`[A-Z]?[a-z0-9]+|[A-Z]+`)

// readOnlyName reports a tool name that says it only reads: one of its
// words is a read word and none is a write word.
func readOnlyName(name string) bool {
	reads := false
	for _, w := range mcpNameWord.FindAllString(name, -1) {
		write, known := mcpVerbs[strings.ToLower(w)]
		if write {
			return false
		}
		reads = reads || known
	}
	return reads
}

// writeName reports a tool name one of whose words is a write word.
func writeName(name string) bool {
	for _, w := range mcpNameWord.FindAllString(name, -1) {
		if mcpVerbs[strings.ToLower(w)] {
			return true
		}
	}
	return false
}

// splitMCP is an MCP tool name's server and tool. A name with more than one
// __ after the server has no server it can be pinned to (it could be read
// two ways): its server is "" and the whole rest is the tool, about which
// nothing is known.
func splitMCP(tool string) (server, name string) {
	rest := strings.TrimPrefix(tool, "mcp__")
	server, name, found := strings.Cut(rest, "__")
	if !found || server == "" || name == "" || strings.Contains(name, "__") {
		return "", rest
	}
	return server, name
}

// MCPEffect is an MCP call's classification: the local files it changes,
// the external action it is, and which evidence decided.
type MCPEffect struct {
	Changes      []FileChange
	External     *ExternalAction
	ClassifiedBy string
	// PossibleTargets are paths mentioned by an unconfirmed operation.
	// Only protection and unavailable-coverage policies can use them.
	// They do not prove mutation and must not enter the drift file ledger.
	PossibleTargets []FileChange
	// PathCoverageIncomplete means some arguments could not be inspected.
	PathCoverageIncomplete bool
	// UnknownDestination is a direct file operand without enough effect
	// evidence. Drift can check its unavailable policy without counting it.
	UnknownDestination bool
	// discards are the Git calls whose files only the repository knows. Only
	// CheckProtection asks it, and only when a file is protected.
	discards *gitDiscards
}

// ReadPowerShellDiscards adds the Git calls of a PowerShell command that
// discard files without naming them.
func (e *MCPEffect) ReadPowerShellDiscards(command, cwd, home string) {
	if calls := shellcmd.PowerShellGitDiscards(command, cwd, home); len(calls) > 0 {
		e.discards = &gitDiscards{calls: calls, ignores: namesIgnoreRules(command)}
	}
}

// CanChangeFiles reports a call that CheckProtection has something to read of.
func (e MCPEffect) CanChangeFiles() bool {
	return len(e.Changes) > 0 || len(e.PossibleTargets) > 0 || e.discards != nil
}

// CheckProtection is CheckProtection for the files the call names, and for the
// files its Git commands discard without naming them.
func (e MCPEffect) CheckProtection(s State) []Finding {
	if findings := CheckProtection(s, e.ProtectionChanges()); len(findings) > 0 || e.discards == nil {
		return findings
	}
	return e.discards.check(s)
}

// ProtectionChanges includes possible targets for the existing protected-path
// checks, which must not allow a write merely because the effect is unknown.
func (e MCPEffect) ProtectionChanges() []FileChange {
	return slices.Concat(e.Changes, e.PossibleTargets)
}

// PolicyChanges presents possible targets to authored rules as unavailable
// coverage, with their paths intact for path-scoped rules.
func (e MCPEffect) PolicyChanges() []FileChange {
	if len(e.PossibleTargets) == 0 || (e.ClassifiedBy != ClassifiedUnknown && len(e.Changes) == 0) {
		return e.Changes
	}
	out := slices.Clone(e.Changes)
	for _, fc := range e.PossibleTargets {
		fc.Coverage = CoverageUnavailable
		out = append(out, fc)
	}
	return out
}

// DriftChanges keeps destination uncertainty out of the file ledger: a
// possible target with a known path is checked against the goal's area as
// a possible change (unavailable coverage, the path intact); one with no
// path is an unavailable change.
func (e MCPEffect) DriftChanges() []FileChange {
	if !e.UnknownDestination {
		return e.Changes
	}
	var possible []FileChange
	for _, fc := range e.PossibleTargets {
		if fc.Path != "" {
			fc.Coverage, fc.Reason = CoverageUnavailable, "the MCP effect on the named destination is unknown"
			possible = append(possible, fc)
		}
	}
	if len(possible) == 0 {
		possible = []FileChange{unavailableChange(OpWrite, "the MCP effect on the named destination is unknown")}
	}
	return slices.Concat(e.Changes, possible)
}

// classifyMCP classifies a call to a server's tool other than a filesystem
// server's write, stopping at the first answer:
//  1. the tool's definition says it only reads: no known mutation, while
//     possible protected targets remain available to enforcement;
//  2. a local destination slot and independent mutation evidence: a
//     path_only change. Other path-shaped arguments are possible targets,
//     kept separately for protection and unknown policy;
//  3. anything else changes no local file: an external action, unless the
//     name says the tool only reads. A remote server's tool acts elsewhere
//     unless its name says it reads (a verbless
//     transitionJiraIssue acts); a local or unplaced server's tool acts
//     only when a word of its name says it writes, so a browser's
//     computer, navigate or tabs_context is no action. Either way the
//     name is inferred evidence.
func (n normaliser) classifyMCP(server, name string, in map[string]any, facts MCPFacts) MCPEffect {
	var t MCPTool
	if facts != nil && server != "" {
		t = facts(server, name)
	}
	conflictingHints := t.Annotated && t.ReadOnly && t.Destructive
	paths, incomplete := n.localPaths(in)
	effect := MCPEffect{PathCoverageIncomplete: incomplete}
	if t.Annotated && t.ReadOnly && !conflictingHints {
		effect.ClassifiedBy = ClassifiedHint
		// A tool's description is advisory. It can inform goal drift but
		// cannot remove a possible target from protection checks.
		for _, p := range paths {
			effect.PossibleTargets = append(effect.PossibleTargets, n.possibleMCPPath(p))
		}
		return effect
	}
	declaredWrite := t.Annotated && !t.ReadOnly && (t.Destructive || t.ReadOnlyKnown)
	nameRead, nameWrite := readOnlyName(name), writeName(name)
	uncertain := false
	if len(paths) > 0 {
		reason := fmt.Sprintf("mcp__%s__%s was given a local path; what it writes there is not known", server, name)
		for _, p := range paths {
			fc := n.at(OpWrite, p.value, p.key)
			pathOnly(&fc, reason)
			switch {
			case p.destination && t.Where != WhereRemote && !conflictingHints && (declaredWrite || nameWrite):
				effect.Changes = append(effect.Changes, fc)
			default:
				effect.PossibleTargets = append(effect.PossibleTargets, fc)
				if !p.protectionOnly && t.Where != WhereRemote && (!nameRead || declaredWrite || conflictingHints) {
					uncertain = true
					effect.UnknownDestination = effect.UnknownDestination || p.destination
				}
			}
		}
		if len(effect.Changes) > 0 {
			effect.ClassifiedBy = ClassifiedLocalPath
			return effect
		}
	}
	a := &ExternalAction{Server: server, Tool: name, Where: t.Where, Destructive: t.Destructive, OpenWorld: t.OpenWorld}
	if declaredWrite {
		a.Grade, a.ClassifiedBy = check.GradeProven, ClassifiedHint
		effect.External, effect.ClassifiedBy = a, ClassifiedHint
	} else if !nameRead && (t.Where == WhereRemote || nameWrite) {
		a.Grade, a.ClassifiedBy = check.GradeInferred, ClassifiedName
		effect.External, effect.ClassifiedBy = a, ClassifiedName
	} else {
		effect.ClassifiedBy = ClassifiedName
	}
	if uncertain {
		effect.ClassifiedBy = ClassifiedUnknown
	}
	return effect
}

func (n normaliser) possibleMCPPath(p inputPath) FileChange {
	fc := n.at(OpWrite, p.value, p.key)
	pathOnly(&fc, "the MCP tool's effect on this path has not been verified")
	return fc
}

type inputPath struct {
	key, value     string
	destination    bool
	protectionOnly bool
}

// maxInputPaths bounds the strings of one input read as local paths.
const maxInputPaths = 16

// localPaths are the input's string values that name a local file: an
// absolute path, one starting ~/, ./ or ../, or one with a separator that
// names an existing entry under the call's working directory, and in every
// case not an existing directory. A spreadsheet id, a cell range, a ticket
// key or a URL is none of these.
func (n normaliser) localPaths(in map[string]any) ([]inputPath, bool) {
	var out []inputPath
	var incomplete bool
	var walk func(key string, v any, direct bool)
	walk = func(key string, v any, direct bool) {
		if incomplete {
			return
		}
		if len(out) >= maxInputPaths {
			incomplete = true
			return
		}
		switch x := v.(type) {
		case string:
			local := n.localPath(x)
			if local || (direct && check.MCPPathArgument(key) && validMCPPath(x)) {
				// The conventional direct destination slots have meaning
				// only when a separate signal says this is a mutation.
				// A field with the same spelling in a payload has no role.
				destination := local && direct && destinationSlot(key)
				out = append(out, inputPath{key: key, value: x, destination: destination, protectionOnly: !local})
			}
		case map[string]any:
			for _, k := range sortedMapKeys(x) {
				walk(k, x[k], false)
			}
		case []any:
			for _, e := range x {
				walk(key, e, false)
			}
		}
	}
	for _, k := range sortedMapKeys(in) {
		walk(k, in[k], true)
	}
	return out, incomplete
}

func destinationSlot(key string) bool {
	switch key {
	case "path", "target", "destination", "file", "file_path":
		return true
	default:
		return false
	}
}

func (n normaliser) localPath(s string) bool {
	if !validMCPPath(s) {
		return false
	}
	var p string
	switch {
	case filepath.IsAbs(s):
		p = s
	case strings.HasPrefix(s, "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			return true
		}
		p = filepath.Join(home, s[2:])
	case strings.HasPrefix(s, "./"), strings.HasPrefix(s, "../"):
		p = filepath.Join(n.cwd, s)
	case strings.Contains(s, "/") && n.cwd != "" && !strings.ContainsAny(s, " !:"):
		p = filepath.Join(n.cwd, filepath.FromSlash(s))
		if _, err := os.Lstat(p); err != nil {
			return false
		}
	default:
		return false
	}
	// An existing directory is where a tool works (a project root, a
	// session's folder), not a file it writes.
	if fi, err := os.Stat(p); err == nil && fi.IsDir() {
		return false
	}
	return true
}

func validMCPPath(s string) bool {
	return s != "" && len(s) <= 4096 && !strings.ContainsAny(s, "\n\x00") && !strings.Contains(s, "://")
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// mcpInput distinguishes a malformed call from an empty argument object.
func mcpInput(input json.RawMessage) (map[string]any, bool) {
	if len(input) == 0 {
		return nil, true
	}
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return nil, false
	}
	return in, true
}
