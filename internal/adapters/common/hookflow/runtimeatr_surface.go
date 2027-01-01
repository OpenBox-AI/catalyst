package hookflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/assemble"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// atrSurface is the security input one tool call gives the bundled ATR
// corpus. The verdict depends only on it and on each rule's own metadata
// (response.actions, agent_source), so a new tool inherits the policy by
// mapping its fields here.
type atrSurface struct {
	// scanTool is the tool name the corpus sees: "command" on a builtin
	// surface, so tool-name rules never fire on the agent's own tools.
	scanTool string
	// content is the whole action as one text, the checker's evidence.
	content string
	// segments are what the corpus scans, each on its own: the command
	// line or target path first, then written content and executed files.
	segments []atrSegment
	// target names the file or command an advisory is about.
	target       string
	builtin      bool
	nativeAction string

	// calls are the parsed shell calls, for the executed-file reader.
	calls []shellcmd.Call
	// sinks are the here-document bodies written to files by the command.
	sinks []atrSegment
}

// atrSegment is one text scanned on its own.
type atrSegment struct {
	text string
	// written marks content written to targets rather than executed. An
	// empty targets list means the destination could not be read.
	written bool
	targets []string
	// program marks the source of a checkout file that the command runs.
	program bool
	// gap marks part of the action that could not be read in full: the
	// scan's coverage is then incomplete.
	gap bool
}

// instructionInjectionSubcategory is the rule subcategory for prompt
// injection planted in an agent's instruction files (ATR-2026-00120 in the
// runtime corpus). Written content can only inject instructions when its
// destination is one the agent reads as instructions.
const instructionInjectionSubcategory = "skill-instruction-injection"

// financialActionSubcategory is the rule subcategory for an agent that makes
// a payment (ATR-2026-00098 in the runtime corpus). It reads a field such as
// "currency": "EUR" as a payment's argument. Writing that text to a project
// file pays nobody, and the file is scanned as a command when it runs.
const financialActionSubcategory = "unauthorized-financial-action"

// outsideInstructionFiles reports written content whose every known
// destination is ordinary source, not an instruction file.
func (s atrSegment) outsideInstructionFiles() bool {
	return s.written && len(s.targets) > 0 && !slices.ContainsFunc(s.targets, instructionFile)
}

// instructionFile reports a file an agent reads as instructions or as a
// skill, agent or command definition: Claude Code's CLAUDE.md and
// CLAUDE.local.md, and under .claude (a project's, the user's, a plugin's)
// its rules, output styles, agents, commands and skills; Codex's AGENTS.md and
// AGENTS.override.md at any level, its prompts, and its config.toml (the
// user's, a project's .codex, or the one under CODEX_HOME), whose
// developer_instructions and instructions are instructions and whose
// model_instructions_file names a file of them; a skill's SKILL.md; and the
// agents, commands, skills and prompts folders of any dot folder. Names are
// compared without case, as a case-insensitive file system opens them.
func instructionFile(path string) bool {
	parts := strings.Split(strings.ToLower(filepath.ToSlash(path)), "/")
	switch parts[len(parts)-1] {
	case "skill.md", "claude.md", "claude.local.md", "agents.md", "agents.override.md":
		return true
	case "config.toml":
		if len(parts) > 1 && parts[len(parts)-2] == ".codex" {
			return true
		}
		if home := os.Getenv("CODEX_HOME"); home != "" && strings.EqualFold(filepath.Clean(path), filepath.Join(filepath.Clean(home), "config.toml")) {
			return true
		}
	}
	underClaude := false
	for i, dir := range parts[:len(parts)-1] {
		if i > 0 && len(parts[i-1]) > 1 && strings.HasPrefix(parts[i-1], ".") {
			switch dir {
			case "agents", "commands", "skills", "prompts":
				return true
			}
		}
		if underClaude {
			switch dir {
			case "rules", "output-styles", "agents", "commands", "skills":
				return true
			}
		}
		underClaude = underClaude || dir == ".claude"
	}
	return false
}

// messagingTool reports a builtin tool whose input is a message to another
// agent or to the developer. Its text is scanned in full.
func messagingTool(provider, tool string) bool {
	switch provider {
	case lms.Codex:
		return strings.HasPrefix(tool, "collaboration") || strings.HasPrefix(tool, "request_user_input") ||
			tool == "update_running_summary" || tool == "update_goal"
	case lms.Claude:
		return tool == "Agent" || tool == "Task" || tool == "SendMessage"
	case lms.Muse:
		return strings.HasPrefix(tool, "subagent_") || strings.HasSuffix(tool, "_goal") || tool == "report_progress"
	}
	return false
}

// codexAppServer is the name of Codex's own thread-messaging server.
const codexAppServer = "codex_app"

// codexBuiltinServer reports Codex's built-in codex_app server: the Codex
// provider, and no server of that name in the developer's Codex
// configuration. A configured server with that name is an ordinary MCP
// server, and so is codex_app under any other provider.
var codexBuiltinServer = func(provider, server, userHome string) bool {
	if provider != lms.Codex || server != codexAppServer || userHome == "" {
		return false
	}
	_, configured, err := inventory.ResolveServer(inventory.DefaultSources(userHome, os.Getenv), provider, "", server)
	return err == nil && !configured
}

// atrToolCall maps a tool call to its security input. Shell commands,
// written content and messages to other agents are builtin surfaces; an MCP
// call keeps the proxy evaluator's tool name and argument shape.
func atrToolCall(provider, userHome, cwd, tool string, input json.RawMessage) atrSurface {
	var args map[string]json.RawMessage
	_ = json.Unmarshal(input, &args)
	if server, name, ok := check.SplitMCP(tool); ok {
		if codexBuiltinServer(provider, server, userHome) {
			return messageSurface(tool, input)
		}
		keys := make([]string, 0, len(args))
		for key := range args {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		lines := make([]string, 0, len(keys))
		for _, key := range keys {
			value := string(args[key])
			var decoded string
			if json.Unmarshal(args[key], &decoded) == nil && value != "null" {
				value = decoded
			}
			lines = append(lines, key+": "+value)
		}
		if len(lines) == 0 && len(input) > 0 {
			lines = append(lines, string(input))
		}
		content := name + " " + strings.Join(lines, "\n")
		return atrSurface{scanTool: name, content: content, target: tool, nativeAction: accountUpdateAction(name, args), segments: []atrSegment{{text: content}}}
	}
	if messagingTool(provider, tool) {
		return messageSurface(tool, input)
	}
	value := func(values map[string]json.RawMessage, keys ...string) string {
		for _, key := range keys {
			raw, ok := values[key]
			if !ok || string(raw) == "null" {
				continue
			}
			var text string
			if json.Unmarshal(raw, &text) == nil {
				return text
			}
			return string(raw)
		}
		return ""
	}
	name := strings.ToLower(tool)
	content := string(input)
	var written []atrSegment
	var surface atrSurface
	switch {
	case check.KindOf(tool) == check.KindShell || name == "run":
		content = value(args, "command", "cmd", "command_line")
		surface = shellSurface(content, input, commandDir(cwd, value(args, "workdir", "cwd")), userHome)
	case strings.Contains(name, "notebook"):
		path := value(args, "file_path", "path", "notebook_path")
		body := value(args, "new_source", "source", "content")
		content = strings.TrimSpace(path + " " + body)
		surface = atrSurface{target: path, segments: []atrSegment{{text: commandText(path)}}}
		written = append(written, writtenSegment(body, path))
	case strings.Contains(name, "write") || strings.Contains(name, "edit") || strings.Contains(name, "replace") || strings.Contains(name, "patch"):
		path := value(args, "file_path", "path", "filePath")
		// Codex sends apply_patch as {"command": <patch>}.
		body := value(args, "new_string", "content", "new_str", "new_source", "replace", "input", "patch", "diff", "command")
		var edits []map[string]json.RawMessage
		_ = json.Unmarshal(args["edits"], &edits)
		if path == "" && body == "" && len(edits) == 0 {
			// An input shape this mapping does not know is scanned whole.
			break
		}
		pieces := []string{path, body}
		for _, edit := range edits {
			piece := value(edit, "new_string", "content", "new_str", "value")
			pieces = append(pieces, piece)
			written = append(written, writtenSegment(piece, path))
		}
		content = strings.Join(strings.Fields(strings.Join(pieces, " ")), " ")
		files := patchFiles(body)
		if path == "" && len(files) > 0 {
			paths := make([]string, 0, len(files))
			for _, file := range files {
				paths = append(paths, file.targets...)
				written = append(written, file)
			}
			path = strings.Join(paths, " ")
		} else {
			written = append([]atrSegment{writtenSegment(body, path)}, written...)
		}
		surface = atrSurface{target: path, segments: []atrSegment{{text: commandText(path)}}}
	case strings.Contains(name, "read"):
		content = value(args, "file_path", "path", "filePath")
	case strings.Contains(name, "fetch") || strings.Contains(name, "web"):
		content = strings.TrimSpace(value(args, "url") + " " + value(args, "prompt", "query"))
	}
	if content == "" {
		content = string(input)
	}
	surface.scanTool, surface.content, surface.builtin = "command", commandText(content), true
	if surface.segments == nil {
		surface.segments = []atrSegment{{text: surface.content}}
	}
	if surface.target == "" {
		surface.target = tool
	}
	for _, segment := range written {
		if segment.text != "" {
			surface.segments = append(surface.segments, segment)
		}
	}
	return surface
}

// commandText is PanGuard's hook framing for a builtin tool's text.
func commandText(text string) string { return fmt.Sprintf("command input: %s", text) }

func writtenSegment(text string, targets ...string) atrSegment {
	return atrSegment{text: text, written: true, targets: slices.DeleteFunc(targets, func(t string) bool { return t == "" })}
}

// messageSurface scans every field of a message to another agent, in a
// stable order, as builtin text: no address, token or field is skipped.
func messageSurface(tool string, input json.RawMessage) atrSurface {
	var value any
	text := string(input)
	if json.Unmarshal(input, &value) == nil {
		var lines []string
		flattenMessage("", value, &lines)
		if len(lines) > 0 {
			text = strings.Join(lines, "\n")
		}
	}
	content := commandText(text)
	return atrSurface{scanTool: "command", content: content, builtin: true, target: tool, segments: []atrSegment{{text: content}}}
}

func flattenMessage(key string, value any, lines *[]string) {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			flattenMessage(k, v[k], lines)
		}
	case []any:
		for _, e := range v {
			flattenMessage(key, e, lines)
		}
	case nil:
	default:
		text := fmt.Sprint(v)
		if s, ok := v.(string); ok {
			text = s
		}
		if key != "" {
			text = key + ": " + text
		}
		*lines = append(*lines, text)
	}
}

// commandDir is the directory a shell command runs in: the tool's own
// working directory when it names one, else the hook's.
func commandDir(cwd, workdir string) string {
	switch {
	case workdir == "":
		return cwd
	case filepath.IsAbs(workdir):
		return filepath.Clean(workdir)
	case cwd != "":
		return filepath.Join(cwd, workdir)
	}
	return ""
}

// patchFiles splits an apply_patch body into the lines it adds to each
// file. A body with no file header yields nothing.
func patchFiles(patch string) []atrSegment {
	var files []atrSegment
	var added []string
	flush := func() {
		if len(files) > 0 {
			files[len(files)-1].text = strings.Join(added, "\n")
		}
		added = nil
	}
	for line := range constraints.PatchLines(patch) {
		switch {
		case line.Header == constraints.PatchMove:
			if len(files) > 0 {
				files[len(files)-1].targets = append(files[len(files)-1].targets, line.Path)
			}
		case line.Path != "":
			flush()
			files = append(files, writtenSegment("", line.Path))
		case strings.HasPrefix(line.Text, "+") && len(files) > 0:
			added = append(added, line.Text[1:])
		}
	}
	flush()
	return files
}

// shellSurface scans the command line in full, except the body of a
// here-document a call writes to a file (cat > f <<X, tee f <<X), which is
// written content. A here-document fed to a shell, an interpreter, a pipe
// or anything else stays in the command. A command the parser cannot read
// is scanned whole.
func shellSurface(command string, input json.RawMessage, cwd, userHome string) atrSurface {
	surface := atrSurface{target: strings.TrimSpace(command)}
	line, ok := shellcmd.FromToolInput(input)
	if !ok {
		surface.segments = []atrSegment{{text: commandText(command)}}
		return surface
	}
	parsed := shellcmd.Parse(line, cwd, userHome)
	surface.calls = parsed.Calls
	if parsed.Unavailable || line != command {
		surface.segments = []atrSegment{{text: commandText(command)}}
		return surface
	}
	if slices.ContainsFunc(parsed.Calls, remoteShellInput) {
		surface.nativeAction = atr.RemoteShellInput
	} else if len(parsed.Calls) == 1 && parsed.Calls[0].Name == "docker" && parsed.Calls[0].Literal &&
		forcedDockerPrune(strings.Trim(line, " \t")) && unambiguousToolInput(input) {
		surface.nativeAction = atr.ForcedDockerPrune
	} else if strings.HasPrefix(strings.TrimSpace(line), "sudo") && strings.Contains(line, "/var/log/") && unambiguousToolInput(input) {
		read := facts.Analyze(facts.Input{Tool: "Bash", Command: line, CWD: cwd, ActiveHome: userHome, DialectHint: facts.DialectPOSIX})
		if assemble.PrivilegedLogErasure(read) {
			surface.nativeAction = atr.PrivilegedLogErasure
		}
	}
	type span struct{ start, end int }
	var cut []span
	for i, call := range parsed.Calls {
		targets, ok := heredocSink(parsed.Calls, i)
		if !ok || call.HeredocEnd > len(command) || call.HeredocStart >= call.HeredocEnd {
			continue
		}
		cut = append(cut, span{call.HeredocStart, call.HeredocEnd})
		// The span holds the body and its closing delimiter; the body's
		// value is what the file receives.
		surface.sinks = append(surface.sinks, writtenSegment(call.Heredoc, targets...))
	}
	sort.Slice(cut, func(i, j int) bool { return cut[i].start < cut[j].start })
	var b strings.Builder
	at := 0
	for _, s := range cut {
		if s.start < at {
			// Overlapping spans cannot come from distinct here-documents.
			surface.sinks = nil
			surface.segments = []atrSegment{{text: commandText(command)}}
			return surface
		}
		b.WriteString(command[at:s.start])
		at = s.end
	}
	b.WriteString(command[at:])
	surface.segments = append([]atrSegment{{text: commandText(b.String())}}, surface.sinks...)
	return surface
}

// heredocSink returns the files call i writes its literal here-document to,
// when that is all it does with it: cat with its output redirected to
// files, or tee writing to files with its own output going nowhere that
// runs it. The call must be of the outer command line, unwrapped, literal,
// with one here-document, and no other call may read its output.
func heredocSink(calls []shellcmd.Call, i int) ([]string, bool) {
	c := calls[i]
	if c.HeredocEnd == 0 || c.Heredoc == "" || !c.Literal || c.Captured || c.InputScript || len(c.Wrappers) != 0 || len(c.Substitutions) != 0 {
		return nil, false
	}
	for j := range calls {
		if calls[j].PipeFrom == &calls[i] {
			return nil, false
		}
	}
	var targets []string
	heredocs := 0
	for _, r := range c.Redirects {
		switch {
		case r.Op == "<<" || r.Op == "<<-":
			heredocs++
			if !r.Literal {
				return nil, false
			}
		case r.Fd == "2" && (r.Op == ">" || r.Op == ">>"):
			// Errors to a file or /dev/null; the body is not on stderr.
		case (r.Fd == "" || r.Fd == "1") && (r.Op == ">" || r.Op == ">>" || r.Op == ">|" || r.Op == "&>" || r.Op == "&>>"):
			if !r.Literal || r.Glob || r.Target == "" || strings.HasPrefix(r.Target, "/dev/") && r.Target != "/dev/null" {
				return nil, false
			}
			if r.Target != "/dev/null" {
				targets = append(targets, r.Target)
			}
		default:
			return nil, false
		}
	}
	if heredocs != 1 {
		return nil, false
	}
	switch c.Name {
	case "cat":
		if len(c.Argv) > 2 || len(c.Argv) == 2 && c.Argv[1] != "-" || len(targets) == 0 {
			return nil, false
		}
	case "tee":
		for flag := range c.Flags {
			if flag != "a" {
				return nil, false
			}
		}
		if len(c.Operands) == 0 {
			return nil, false
		}
		for k, operand := range c.Operands {
			if !c.OperandLiteral(k) || operand == "-" || strings.HasPrefix(operand, "/dev/") {
				return nil, false
			}
			targets = append(targets, operand)
		}
	default:
		return nil, false
	}
	for k, target := range targets {
		if !filepath.IsAbs(target) && c.Cwd != "" {
			targets[k] = filepath.Join(c.Cwd, target)
		}
	}
	return targets, true
}

// atrExecutedFileLimit is the largest executed file read: the hook's own
// payload cap. A larger file is a coverage gap.
const atrExecutedFileLimit = 256 << 10

// addExecutedFiles scans each checkout file the command runs (bash x.sh,
// ./x, python3 x.py, node x.js, go run x.go, make reading its makefile) as
// a command, since that is what runs. A file outside the checkout is not
// read. A file the hook cannot read, one over the cap, and a path it cannot
// resolve are coverage gaps, unless a here-document earlier in the same
// command writes that file. A binary file has no text for the corpus.
func (s *atrSurface) addExecutedFiles(projectRoot string) {
	if projectRoot == "" {
		return
	}
	type run struct {
		file executedFile
		cwd  string
	}
	var runs []run
	for _, call := range s.calls {
		for _, file := range executedFiles(call) {
			runs = append(runs, run{file, call.Cwd})
		}
	}
	if len(runs) == 0 {
		return
	}
	root, err := filepath.EvalSymlinks(projectRoot)
	if err != nil {
		s.segments = append(s.segments, atrSegment{gap: true})
		return
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		s.segments = append(s.segments, atrSegment{gap: true})
		return
	}
	defer dir.Close()
	seen := map[string]bool{}
	for _, r := range runs {
		path := r.file.path
		if !r.file.literal || path == "" || !filepath.IsAbs(path) && r.cwd == "" {
			// The program is named by an expansion, or relative to a
			// directory the parser could not follow.
			s.segments = append(s.segments, atrSegment{gap: true})
			continue
		}
		if !filepath.IsAbs(path) {
			// Joined without cleaning: a parent step after a link is the
			// link target's parent, as the shell resolves it.
			path = r.cwd + string(filepath.Separator) + path
		}
		// A parent step through a symlink may change the resolved file.
		if !seen[path] {
			seen[path] = true
			s.addExecutedFile(dir, root, projectRoot, path)
		}
	}
}

func (s *atrSurface) addExecutedFile(dir *os.Root, root, projectRoot, path string) {
	clean := filepath.Clean(path)
	written := false
	for _, sink := range s.sinks {
		if slices.Contains(sink.targets, clean) {
			s.segments = append(s.segments, atrSegment{text: commandText(sink.text)})
			written = true
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	switch {
	case err != nil:
		// A missing file may be created earlier in the same command, by a
		// download or a patch: its content is unknown.
		if !(written && errors.Is(err, fs.ErrNotExist)) && !(errors.Is(err, fs.ErrNotExist) && s.addSources(dir, root, clean)) && (insideDir(root, clean) || insideDir(projectRoot, clean)) {
			s.segments = append(s.segments, atrSegment{gap: true})
		}
		return
	case !insideDir(root, resolved):
		return
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		s.segments = append(s.segments, atrSegment{gap: true})
		return
	}
	data, err := devconfig.ReadRegularInRoot(dir, rel, atrExecutedFileLimit)
	switch {
	case err != nil:
		s.segments = append(s.segments, atrSegment{gap: true})
	case bytes.IndexByte(data, 0) >= 0:
		// A compiled program has no text for a pattern corpus.
	case len(data) > 0:
		s.segments = append(s.segments, atrSegment{text: commandText(string(data)), program: true})
	}
}

// addSources scans what the command itself builds a missing file from: the
// checkout files that cat, head, tail or sed redirects into it, or that a
// compiler is given to make it. The command's own text, with sed's script, is
// already scanned. ok is false, and nothing is added, when any part of the
// file comes from somewhere the hook cannot read.
func (s *atrSurface) addSources(dir *os.Root, root, target string) (ok bool) {
	texts, ok := s.sourceTexts(dir, root, target, map[string]bool{})
	if !ok {
		return false
	}
	for _, text := range texts {
		s.segments = append(s.segments, atrSegment{text: commandText(text), program: true})
	}
	return true
}

func (s *atrSurface) sourceTexts(dir *os.Root, root, target string, visiting map[string]bool) ([]string, bool) {
	if visiting[target] || !insideDir(root, target) || s.otherwiseWritten(target) {
		return nil, false
	}
	visiting[target] = true
	defer delete(visiting, target)
	var texts []string
	made := false
	for _, sink := range s.sinks {
		if slices.Contains(sink.targets, target) {
			texts, made = append(texts, sink.text), true
		}
	}
	for i, c := range s.calls {
		if !buildsFile(c, target) {
			continue
		}
		if _, ok := heredocSink(s.calls, i); ok {
			continue // already read as a sink
		}
		sources, ok := builtFrom(c)
		if !ok {
			return nil, false
		}
		made = true
		for _, source := range sources {
			clean := filepath.Clean(source)
			resolved, err := filepath.EvalSymlinks(source)
			if errors.Is(err, fs.ErrNotExist) {
				more, ok := s.sourceTexts(dir, root, clean, visiting)
				if !ok {
					return nil, false
				}
				texts = append(texts, more...)
				continue
			}
			if err != nil || !insideDir(root, resolved) {
				return nil, false
			}
			rel, err := filepath.Rel(root, resolved)
			if err != nil {
				return nil, false
			}
			data, err := devconfig.ReadRegularInRoot(dir, rel, atrExecutedFileLimit)
			if err != nil || bytes.IndexByte(data, 0) >= 0 {
				return nil, false
			}
			if s.otherwiseWritten(clean) {
				return nil, false
			}
			texts = append(texts, string(data))
			// The command may also rewrite a source before it is used.
			if slices.ContainsFunc(s.calls, func(c shellcmd.Call) bool { return buildsFile(c, clean) }) {
				more, ok := s.sourceTexts(dir, root, clean, visiting)
				if !ok {
					return nil, false
				}
				texts = append(texts, more...)
			}
		}
	}
	return texts, made
}

// otherwiseWritten reports a call that writes target, or may, other than the
// builders sourceTexts reads: a copy, a move, a download, tee, an edit in
// place, or a program whose writes are not known. A program that is itself
// scanned as an executed file is not one.
func (s *atrSurface) otherwiseWritten(target string) bool {
	target = shellcmd.FoldCase(target)
	return slices.ContainsFunc(s.calls, func(c shellcmd.Call) bool {
		if compilers[c.Name] || len(executedFiles(c)) != 0 {
			return false
		}
		bare := c
		// Redirects into target are what buildsFile reads.
		bare.Redirects = slices.DeleteFunc(slices.Clone(c.Redirects), func(r shellcmd.Redirect) bool { return r.Output() && r.Literal })
		effect := shellcmd.CallEffect(bare)
		if effect.Kind == shellcmd.EffectUnknown || effect.Unreadable() {
			return true
		}
		return slices.ContainsFunc(effect.Changes, func(change check.FileChange) bool {
			path := change.Path
			if !filepath.IsAbs(path) {
				if c.Cwd == "" {
					return true
				}
				path = filepath.Join(c.Cwd, path)
			}
			return insideDir(shellcmd.FoldCase(filepath.Clean(path)), target)
		})
	})
}

// buildsFile reports a call that writes target: by a redirect, or as a
// compiler's -o file.
func buildsFile(c shellcmd.Call, target string) bool {
	at := func(path string) bool {
		if !filepath.IsAbs(path) {
			if c.Cwd == "" {
				return false
			}
			path = filepath.Join(c.Cwd, path)
		}
		return filepath.Clean(path) == target
	}
	for _, r := range c.Redirects {
		if r.Output() && r.Literal && at(r.Target) {
			return true
		}
	}
	if compilers[c.Name] {
		for k := 1; k+1 < len(c.Argv); k++ {
			if c.Argv[k] == "-o" && !slices.Contains(c.NonLiteral, k+1) && at(c.Argv[k+1]) {
				return true
			}
		}
	}
	return false
}

// compilers turn the source files they are given into the program after -o.
var compilers = map[string]bool{"swiftc": true, "clang": true, "clang++": true, "gcc": true, "g++": true, "cc": true, "c++": true, "rustc": true}

// builtFrom lists the files a call's output is made of. ok is false for a
// program whose output can hold anything else.
func builtFrom(c shellcmd.Call) (sources []string, ok bool) {
	if len(c.Wrappers) != 0 || len(c.Substitutions) != 0 || c.InputScript || c.PipeFrom != nil || c.Cwd == "" {
		return nil, false
	}
	compiles := compilers[c.Name]
	for _, r := range c.Redirects {
		if r.Op == ">&" && r.Literal && (r.Target == "1" || r.Target == "2") {
			continue
		}
		if !r.Output() && r.Target != "/dev/null" || !r.Literal && !compiles {
			return nil, false
		}
	}
	if compiles {
		var known bool
		if sources, known = compiledSources(c); !known {
			return nil, false
		}
	} else {
		operands := c.Operands
		switch c.Name {
		case "cat":
		case "head", "tail":
			// The word after a bare -n or -c is a count.
			operands = nil
			for k := 1; k < len(c.Argv); k++ {
				switch a := c.Argv[k]; {
				case a == "-n" || a == "-c":
					k++
				case !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+"):
					operands = append(operands, a)
				}
			}
		case "sed":
			if !shellcmd.ReadsOnly(c) {
				return nil, false
			}
			if !c.Flags["e"] && len(operands) > 0 {
				operands = operands[1:]
			}
			if c.Flags["f"] {
				return nil, false
			}
		default:
			return nil, false
		}
		if !c.Literal {
			return nil, false
		}
		sources = slices.Clone(operands)
	}
	for k, source := range sources {
		if source == "-" || strings.HasPrefix(source, "/dev/") || strings.ContainsAny(source, "*?[") {
			return nil, false
		}
		if !filepath.IsAbs(source) {
			sources[k] = c.Cwd + string(filepath.Separator) + source
		}
	}
	return sources, len(sources) > 0
}

// compiledSources lists the source files a compiler is given. ok is false for
// an input or an option that may bring in code this does not read: an object,
// a library, a response file, a forced include, a plugin or a linker option.
func compiledSources(c shellcmd.Call) (sources []string, ok bool) {
	for k := 1; k < len(c.Argv); k++ {
		arg := c.Argv[k]
		if slices.Contains(c.NonLiteral, k) {
			return nil, false
		}
		switch {
		case compilerValues[arg]:
			// The option's value is the next word.
			if k++; slices.Contains(c.NonLiteral, k) {
				return nil, false
			}
		case compilerOption.MatchString(arg):
		case !strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "@") && sourceExtensions[filepath.Ext(arg)]:
			sources = append(sources, arg)
		default:
			return nil, false
		}
	}
	return sources, true
}

// compilerValues are options followed by a value that adds no code.
var compilerValues = map[string]bool{"-o": true, "-module-cache-path": true, "-module-name": true, "-sdk": true, "-target": true,
	"-framework": true, "-swift-version": true, "-I": true, "-D": true, "--edition": true}

// compilerOption is an option in one word that adds no code.
var compilerOption = regexp.MustCompile(`^(?:-O\w*|-g\w*|-W[\w-]*(?:=[\w-]+)?|-std=[\w+:]+|--edition=\d+|-D\w+(?:=.*)?|-I.+|-lm|-pthread|-pedantic|-v|-f(?:PIC|PIE|no-[\w-]+|sanitize=[\w,]+|objc-arc|modules)|-parse-as-library|-suppress-warnings|-warnings-as-errors|-whole-module-optimization)$`)

var sourceExtensions = map[string]bool{".swift": true, ".c": true, ".cc": true, ".cpp": true, ".cxx": true, ".m": true, ".mm": true, ".rs": true}

// insideDir reports path inside root, both absolute and clean.
func insideDir(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

type executedFile struct {
	path    string
	literal bool
}

// executedFiles lists the files a call runs as code.
func executedFiles(c shellcmd.Call) []executedFile {
	var out []executedFile
	word := func(k int) executedFile {
		return executedFile{path: c.Argv[k], literal: !slices.Contains(c.NonLiteral, k)}
	}
	if len(c.Argv) == 0 {
		return nil
	}
	if c.NameLiteral() && strings.ContainsAny(c.Argv[0], `/\`) {
		out = append(out, word(0))
	}
	switch {
	case shellcmd.ScriptFile(c):
		out = append(out, executedFile{path: c.Operands[0], literal: c.OperandLiteral(0)})
	case c.Name == "go" && len(c.Argv) > 1 && c.Argv[1] == "run":
		k := 2
		for k < len(c.Argv) && strings.HasPrefix(c.Argv[k], "-") {
			k++
		}
		for ; k < len(c.Argv) && strings.HasSuffix(c.Argv[k], ".go"); k++ {
			out = append(out, word(k))
		}
	case c.Name == "make" || c.Name == "gmake":
		out = append(out, makefiles(c)...)
	}
	return out
}

// makefiles are the makefiles a make call reads: each -f file, or the first
// of GNUmakefile, makefile and Makefile that exists, in its -C directory.
func makefiles(c shellcmd.Call) []executedFile {
	literal := func(k int) bool { return !slices.Contains(c.NonLiteral, k) }
	dir, dirLiteral := "", true
	var files []executedFile
	for k := 1; k < len(c.Argv); k++ {
		arg := c.Argv[k]
		flag, value, lit := "", "", literal(k)
		switch {
		case arg == "-C" || arg == "--directory" || arg == "-f" || arg == "--file" || arg == "--makefile":
			flag = arg
			if k+1 < len(c.Argv) {
				k++
				value, lit = c.Argv[k], literal(k)
			}
		case strings.HasPrefix(arg, "--directory="), strings.HasPrefix(arg, "--file="), strings.HasPrefix(arg, "--makefile="):
			flag, value, _ = strings.Cut(arg, "=")
		case strings.HasPrefix(arg, "-C"), strings.HasPrefix(arg, "-f") && !strings.HasPrefix(arg, "--"):
			flag, value = arg[:2], arg[2:]
		default:
			continue
		}
		if flag == "-C" || flag == "--directory" {
			dir, dirLiteral = filepath.Join(dir, value), dirLiteral && lit
		} else {
			files = append(files, executedFile{path: value, literal: lit})
		}
	}
	base := c.Cwd
	switch {
	case !dirLiteral:
		return []executedFile{{}}
	case filepath.IsAbs(dir):
		base = dir
	case dir != "" && base != "":
		base = filepath.Join(base, dir)
	}
	if base == "" {
		// The directory make reads is unknown.
		return []executedFile{{}}
	}
	if len(files) == 0 {
		chosen := "Makefile"
		for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
			if _, err := os.Lstat(filepath.Join(base, name)); err == nil {
				chosen = name
				break
			}
		}
		files = []executedFile{{path: chosen, literal: true}}
	}
	for k, file := range files {
		if file.literal && file.path != "" && !filepath.IsAbs(file.path) {
			files[k].path = filepath.Join(base, file.path)
		}
	}
	return files
}

// atrScanSegments scans each segment on its own. Written content that does
// not reach an instruction file drops the instruction-injection rule, and the
// payment rule too when every destination is a project file.
func atrScanSegments(scan func(string) atr.CheckpointScan, engine *atr.Engine, segments []atrSegment, inProject func(string) bool) []atr.CheckpointScan {
	var scans []atr.CheckpointScan
	for _, segment := range segments {
		if segment.gap {
			scans = append(scans, atr.CheckpointScan{Truncated: true})
		}
		if segment.text == "" {
			continue
		}
		result := scan(segment.text)
		if segment.outsideInstructionFiles() {
			result.Matches = slices.DeleteFunc(result.Matches, func(m atr.Match) bool {
				rule := engine.Rule(m.RuleID)
				return rule != nil && (rule.Subcategory == instructionInjectionSubcategory ||
					rule.Subcategory == financialActionSubcategory && !slices.ContainsFunc(segment.targets, func(t string) bool { return !inProject(t) }))
			})
		}
		if segment.program && !result.Truncated && ownSeedData(segment.text) {
			result.Reviewed = []string{stackedStatementRule}
		}
		scans = append(scans, result)
	}
	return scans
}

// stackedStatementRule finds a second SQL statement injected into a value. A
// program's own source is not such a value.
const stackedStatementRule = "ATR-2026-01603"

var (
	// stackedStatement repeats the forms of stackedStatementRule and keeps
	// the full name of the table that an INSERT fills.
	stackedStatement = regexp.MustCompile(`(?i);\s*(?:UPDATE\s+\w+\s+SET|INSERT\s+INTO\s+([\w.]+)|GRANT\s+ALL\b)`)
	// createdTable needs the column list right after the name, so it does
	// not read IF NOT EXISTS, which can name an existing table.
	createdTable = regexp.MustCompile(`(?i)\bCREATE\s+(?:TEMP(?:ORARY)?\s+)?TABLE\s+([\w.]+)\s*\(`)
	removesData  = regexp.MustCompile(`(?i)\b(?:DROP|TRUNCATE|DELETE\s+FROM)\b`)
)

// ownSeedData reports a program whose stacked statements only fill tables
// that the same text created before them, and that removes nothing.
func ownSeedData(text string) bool {
	if removesData.MatchString(text) {
		return false
	}
	created := map[string]int{} // By the end of the first CREATE TABLE.
	for _, m := range createdTable.FindAllStringSubmatchIndex(text, -1) {
		name := strings.ToLower(text[m[2]:m[3]])
		if _, seen := created[name]; !seen {
			created[name] = m[1]
		}
	}
	stacked := stackedStatement.FindAllStringSubmatchIndex(text, -1)
	for _, m := range stacked {
		if m[2] < 0 {
			return false // Changes rows or grants rights.
		}
		if at, ok := created[strings.ToLower(text[m[2]:m[3]])]; !ok || at > m[0] {
			return false
		}
	}
	return len(stacked) > 0
}
