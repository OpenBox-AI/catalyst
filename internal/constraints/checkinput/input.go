// Package checkinput builds the one documented input every exact check (a
// CEL expression) is evaluated over: the action a tool call takes, the
// session it belongs to and the repository. See README.md for every field.
// The input is built and evaluated locally.
package checkinput

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Version is the input's version; a lock entry records the version its
// expression was written against.
const Version = 1

// Action kinds.
const (
	KindChange  = "change"
	KindCommand = "command"
	KindRead    = "read"
	KindSearch  = "search"
	KindFetch   = "fetch"
)

// Bounds on what one input carries.
const (
	MaxHistory      = 200
	MaxCommandBytes = constraints.MaxCheckedCommandBytes
	MaxTargetBytes  = 1 << 10
	MaxLines        = 2000
	MaxLineBytes    = 4 << 10
)

// maxLineBytes bounds Line.
const maxLineBytes = 128 << 10

// Line is the command to find the commands of a line in, and whether it is cut
// too. An expression reads only Command, whose cut can leave a quote or a
// here-document open.
func (a Action) Line() (line string, cut bool) {
	if a.line != "" {
		return a.line, a.lineCut
	}
	return a.Command, false
}

// Change is one file a call changes. Path and OldPath are repo-relative
// with forward slashes inside the repository, absolute outside it, and
// empty when the path is not known.
type Change struct {
	Path     string   `json:"path" cel:"path"`
	OldPath  string   `json:"old_path" cel:"old_path"`
	Op       string   `json:"op" cel:"op"`
	Added    []string `json:"added" cel:"added"`
	Removed  []string `json:"removed" cel:"removed"`
	Coverage string   `json:"coverage" cel:"coverage"`
}

// Action is the call being checked.
type Action struct {
	Tool    string   `json:"tool" cel:"tool"`
	Kind    string   `json:"kind" cel:"kind"`
	Changes []Change `json:"changes" cel:"changes"`
	Command string   `json:"command" cel:"command"`
	// line is the command before it is cut to MaxCommandBytes.
	line    string
	lineCut bool
	Target  string `json:"target" cel:"target"`
}

// Call is one earlier call of the session.
type Call struct {
	Tool   string `json:"tool" cel:"tool"`
	Kind   string `json:"kind" cel:"kind"`
	Target string `json:"target" cel:"target"`
	// unknown is what is not known of the call. No check can read it: a check
	// that needs such a call to decide is an error.
	unknown unknownPart
	failed  bool
}

type unknownPart uint8

const (
	unknownTarget unknownPart = iota + 1
	unknownCall
)

// UnknownTarget is an earlier call whose target was not kept.
func UnknownTarget(tool, kind string) Call {
	return Call{Tool: tool, Kind: kind, unknown: unknownTarget}
}

// UnknownCalls stands for any number of earlier calls that were not kept.
func UnknownCalls() Call { return Call{unknown: unknownCall} }

// AsFailed is the call, marked as one that the agent reported as failed. No
// check can read the mark: see celcheck's Eval for what it means.
func (c Call) AsFailed() Call {
	c.failed = true
	return c
}

// Failed reports whether the agent reported the call as failed.
func (c Call) Failed() bool { return c.failed }

// Known reports whether every field of the call is known.
func (c Call) Known() bool { return c.unknown == 0 }

// KindKnown reports whether the call's kind is known.
func (c Call) KindKnown() bool { return c.unknown != unknownCall }

// Session is what the session knows: its earlier calls (newest last), the
// ticket the branch or prompts reference, the tickets read, whether this
// is the session's first change, whether a read can be proven on this
// host at all, and the goal.
type Session struct {
	History        []Call   `json:"history" cel:"history"`
	TicketKey      string   `json:"ticket_key" cel:"ticket_key"`
	TicketsRead    []string `json:"tickets_read" cel:"tickets_read"`
	FirstChange    bool     `json:"first_change" cel:"first_change"`
	ReadUnprovable bool     `json:"read_unprovable" cel:"read_unprovable"`
	Goal           string   `json:"goal" cel:"goal"`
}

// Repo is the repository the call is checked against.
type Repo struct {
	Root string `json:"root" cel:"root"`
}

// Input is one check input.
type Input struct {
	InputVersion int     `json:"input_version" cel:"input_version"`
	Action       Action  `json:"action" cel:"action"`
	Session      Session `json:"session" cel:"session"`
	Repo         Repo    `json:"repo" cel:"repo"`
}

// Params are what the hook knows about one call.
type Params struct {
	Tool      string
	ToolInput json.RawMessage
	RepoRoot  string // canonical checkout root
	Changes   []constraints.FileChange
	Session   Session
}

// Build builds the input for one call. Changes keep the order of
// p.Changes, one for one, so a caller can pair each with its raw change.
func Build(p Params) Input {
	in := Input{InputVersion: Version, Repo: Repo{Root: filepath.ToSlash(p.RepoRoot)}}
	in.Action.Tool = p.Tool
	in.Action.Changes = make([]Change, 0, len(p.Changes))
	for _, fc := range p.Changes {
		removed, added := fc.ChangedLines()
		in.Action.Changes = append(in.Action.Changes, Change{
			Path: rel(p.RepoRoot, fc.CanonicalPath, fc.Path), OldPath: rel(p.RepoRoot, fc.OldCanonicalPath, fc.OldPath),
			Op: fc.Op, Added: lines(added), Removed: lines(removed), Coverage: fc.Coverage,
		})
	}
	in.Action.Kind = Kind(p.Tool, len(p.Changes) > 0)
	fields := toolFields(p.ToolInput)
	if in.Action.Kind == KindCommand {
		command := fields["command"]
		if native, present := fields["cmd"]; p.Tool == "exec_command" && present {
			command = native
		}
		in.Action.Command, in.Action.line = capBytes(command, MaxCommandBytes), capBytes(command, maxLineBytes)
		in.Action.lineCut = len(command) > maxLineBytes
	}
	in.Action.Target = capBytes(target(in.Action, fields, p.RepoRoot), MaxTargetBytes)
	s := p.Session
	if len(s.History) > MaxHistory {
		s.History = append([]Call{UnknownCalls()}, s.History[len(s.History)-MaxHistory+1:]...)
	}
	s.History = nonNil(s.History)
	s.TicketsRead = nonNil(s.TicketsRead)
	in.Session = s
	return in
}

// Kind classifies a tool: a call that changes files is a change, a shell
// command is a command, and the rest are reads, searches or fetches.
func Kind(tool string, hasChanges bool) string {
	switch check.KindOf(tool) {
	case check.KindShell, check.KindPowerShell:
		// Codex's local_shell sends an argument list. Build reads no command from
		// one, so its changes, not the command, are what a rule can see.
		if tool != "local_shell" {
			return KindCommand
		}
	}
	switch tool {
	case "Grep", "Glob", "LS":
		return KindSearch
	case "WebFetch", "WebSearch":
		return KindFetch
	}
	if hasChanges {
		return KindChange
	}
	return KindRead
}

func target(a Action, fields map[string]string, root string) string {
	switch a.Kind {
	case KindChange:
		for _, c := range a.Changes {
			if c.Path != "" {
				return c.Path
			}
		}
	case KindCommand:
		return a.Command
	case KindFetch:
		for _, k := range []string{"url", "query"} {
			if v := fields[k]; v != "" {
				return v
			}
		}
	case KindSearch:
		for _, k := range []string{"pattern", "path"} {
			if v := fields[k]; v != "" {
				return v
			}
		}
	}
	for _, k := range []string{"file_path", "notebook_path", "path"} {
		if v := fields[k]; v != "" {
			return rel(root, "", v)
		}
	}
	return ""
}

// toolFields reads the string fields of a tool input.
func toolFields(raw json.RawMessage) map[string]string {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	out := map[string]string{}
	for k, v := range m {
		s, _ := v.(string)
		out[k] = s
	}
	return out
}

// rel is p relative to root with forward slashes when it is inside root,
// the absolute path when outside, and "" when unknown.
func rel(root, canonical, given string) string {
	p := canonical
	if p == "" {
		p = given
	}
	if p == "" {
		return ""
	}
	if root != "" && filepath.IsAbs(p) {
		for _, r := range []string{root, constraints.Canonical(root)} {
			if r2, err := filepath.Rel(r, p); err == nil && r2 != ".." && !strings.HasPrefix(r2, ".."+string(filepath.Separator)) && r2 != "." {
				return filepath.ToSlash(r2)
			}
		}
	}
	return filepath.ToSlash(p)
}

// IsInRepo reports whether a change path is inside the repository.
func IsInRepo(path string) bool {
	return path != "" && !strings.HasPrefix(path, "/") && !filepath.IsAbs(filepath.FromSlash(path))
}

func lines(in []string) []string {
	if len(in) > MaxLines {
		in = in[:MaxLines]
	}
	out := make([]string, 0, len(in))
	for _, l := range in {
		out = append(out, capBytes(l, MaxLineBytes))
	}
	return out
}

func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
