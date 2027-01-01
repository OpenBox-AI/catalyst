// Package check defines the one interface every built-in safety detector
// implements, the result it returns and the seams it is given: a fingerprint
// function and a source of file changes.
//
// A result never carries the text that matched. The match is kept in an
// unexported field for the life of the process and only a keyed fingerprint of
// it is exposed, so a result can be logged, marshalled or sent without
// carrying a credential or a command line.
package check

import (
	"context"
	"encoding/json"
	"strings"
)

// Checkpoints a built-in check runs at.
const (
	CheckpointToolCall  = "tool_call"
	CheckpointAIRequest = "ai_request"
	// CheckpointInventory and CheckpointSession are where the tool and
	// skill drift check and the session rules report: they run on a tool
	// call but judge the inventory or the session, not the call's text.
	CheckpointInventory = "inventory"
	CheckpointSession   = "session"
)

// Kinds of tool call, independent of the agent that made it.
const (
	KindShell      = "shell" // Shell tools read with the POSIX parser.
	KindPowerShell = "powershell"
	KindFile       = "file"
	KindFileWrite  = "file_write"
	KindMCP        = "mcp"
	KindOther      = "other"
)

// Severities, lowest to highest.
const (
	SeverityLow      = "low"
	SeverityMedium   = "medium"
	SeverityHigh     = "high"
	SeverityCritical = "critical"
)

// ReasonFingerprintUnavailable is the reason a result carries when the
// fingerprint function failed, so the match could not be keyed.
const ReasonFingerprintUnavailable = "fingerprint key unavailable"

// Input is one thing to check: a tool call (Tool, Kind, Input) or a typed
// prompt (Prompt), with the directory it runs in and the developer's home.
type Input struct {
	Checkpoint string // CheckpointToolCall or CheckpointAIRequest
	// Tool is the name the agent called ("Bash", "Read", "mcp__fs__read_file").
	Tool string
	// ToolName is the function part of Tool: the MCP tool after its server
	// prefix, otherwise Tool itself.
	ToolName string
	Kind     string // KindShell, KindPowerShell, KindFile, KindFileWrite, KindMCP or KindOther
	Input    json.RawMessage
	Prompt   string
	Cwd      string
	Home     string
}

// Result is one finding, or one check that could not tell (GradeUnknown).
type Result struct {
	Check       string `json:"check"`
	Rule        string `json:"rule"`
	Title       string `json:"title"`
	Severity    string `json:"severity"`
	Fingerprint string `json:"fingerprint,omitempty"`
	KeyID       string `json:"key_id,omitempty"`
	// Path is structural: a file path or the input field that matched, never
	// the matched text.
	Path string `json:"path,omitempty"`
	// Grade is the strength of the finding's evidence, set by the producer:
	// what the finding does is Act's choice from it.
	Grade           Grade  `json:"grade"`
	Reason          string `json:"reason,omitempty"`
	SafeAlternative string `json:"safe_alternative,omitempty"`
	Truncated       bool   `json:"truncated,omitempty"`
	// Outcome is left empty by detectors; the gate fills it.
	Outcome string `json:"outcome,omitempty"`

	match string
}

// Display is the developer-facing line for a result: the rule title and its
// structural path. A secret shows its category only.
func (r Result) Display() string {
	if strings.HasPrefix(r.Check, "secret_in_") {
		if _, cat, ok := strings.Cut(r.Rule, "/"); ok && cat != "" {
			return r.Title + " (" + cat + ")"
		}
		return r.Title
	}
	if r.Path == "" {
		return r.Title
	}
	return r.Title + " at " + r.Path
}

// maxFragment caps the matched text a result shows.
const maxFragment = 120

// Fragment is the text the result matched, for the developer and the
// agent who wrote it, cut to maxFragment runes: never for a secret check,
// whose match is the secret, and only for a match found at a place in the
// call (Path): a result about the session or a tool's description keys a
// summary, not text anyone wrote. The caller redacts it before it is shown.
func (r Result) Fragment() string {
	if strings.HasPrefix(r.Check, "secret_in_") || r.match == "" || r.Path == "" {
		return ""
	}
	f := strings.Join(strings.Fields(r.match), " ")
	if rs := []rune(f); len(rs) > maxFragment {
		f = string(rs[:maxFragment-1]) + "…"
	}
	return f
}

// Fingerprinter keys a match: it returns the fingerprint of (kind, match) and
// the id of the key used. The device key and the HMAC live with the caller;
// this package computes none.
type Fingerprinter func(kind, match string) (fp, keyID string, err error)

// Check is one built-in detector.
type Check interface {
	ID() string
	Evaluate(ctx context.Context, in Input) []Result
}

// Labels describe a tool call for the session rules: Destructive (deletes or
// discards work), Powerful (changes privilege, persistence or runs fetched
// code) and Network (reaches the network).
type Labels struct {
	Powerful    bool
	Destructive bool
	Network     bool
}

// Hit completes r with the fingerprint of (kind, match) and keeps match in
// process. A missing or failing fingerprinter makes the result GradeUnknown,
// because a match that cannot be keyed cannot be allowed or reported.
func Hit(fp Fingerprinter, r Result, kind, match string) Result {
	r.match = match
	if fp == nil {
		r.Grade, r.Reason = GradeUnknown, ReasonFingerprintUnavailable
		return r
	}
	f, keyID, err := fp(kind, match)
	if err != nil || f == "" {
		r.Grade, r.Reason = GradeUnknown, ReasonFingerprintUnavailable
		return r
	}
	r.Fingerprint, r.KeyID = f, keyID
	return r
}

// Unavailable completes r as a check that could not tell (GradeUnknown),
// with the reason it could not. The fingerprint keys (kind, match) when it
// can, so a retry of the same call maps to the same finding.
func Unavailable(fp Fingerprinter, r Result, reason, kind, match string) Result {
	r = Hit(fp, r, kind, match)
	r.Grade, r.Reason = GradeUnknown, reason
	return r
}

// maxPathLen bounds Result.Path, matching the wire schema.
const maxPathLen = 128

// StructuralPath returns p collapsed to "~/" under home and tail-kept to 128
// characters with a leading ellipsis.
func StructuralPath(p, home string) string {
	if home != "" && home != "/" {
		if p == home {
			p = "~"
		} else if rest, ok := strings.CutPrefix(p, strings.TrimRight(home, "/")+"/"); ok {
			p = "~/" + rest
		}
	}
	r := []rune(p)
	if len(r) <= maxPathLen {
		return p
	}
	return "…" + string(r[len(r)-(maxPathLen-1):])
}

// KindOf classifies a tool name the way the adapters do: shell tools, file
// reads, file writes, MCP tools and everything else.
func KindOf(tool string) string {
	if strings.EqualFold(tool, "PowerShell") || strings.EqualFold(tool, "pwsh") {
		return KindPowerShell
	}
	switch tool {
	// "bash" is Muse's own spelling of its shell tool.
	case "Bash", "bash", "shell", "exec_command", "local_shell":
		return KindShell
	case "Read", "NotebookRead", "Grep", "Glob", "LS":
		return KindFile
	case "Write", "Edit", "MultiEdit", "NotebookEdit", "apply_patch":
		return KindFileWrite
	}
	if _, _, ok := SplitMCP(tool); ok {
		return KindMCP
	}
	return KindOther
}

// CallName names a call's tool for a message: an MCP tool with its server.
func CallName(tool string) string {
	if server, name, ok := SplitMCP(tool); ok {
		return name + " (MCP server " + server + ")"
	}
	return tool
}

// SplitMCP splits "mcp__<server>__<tool>" into its server and tool.
func SplitMCP(name string) (server, tool string, ok bool) {
	rest, found := strings.CutPrefix(name, "mcp__")
	if !found {
		return "", "", false
	}
	server, tool, found = strings.Cut(rest, "__")
	if !found || server == "" || tool == "" {
		return "", "", false
	}
	return server, tool, true
}
