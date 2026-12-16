package secrets

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// Catalogue ids of the two secret checks.
const (
	CheckPrompt   = "secret_in_prompt"
	CheckToolCall = "secret_in_tool_call"
)

// ReasonPrompt is what a held prompt tells the developer.
const ReasonPrompt = "Remove it and send again"

// maxScan is the largest input scanned: a prompt, a shell command, MCP
// arguments or a file body. Every input up to it is scanned whole
// (scanWindows); one over it is far beyond any real call and is recorded as
// a check that could not decide (unscanned), which never interrupts.
const maxScan = 1 << 20

// overScan is the reason an input over maxScan was not scanned.
const overScan = "over 1 MiB"

const reasonSpan = "secret span not recovered"

// Redaction is a scanner pass over one text: internal/decision's
// RedactText, or a caller's memo of it.
type Redaction func(text string) (redacted string, categories []string, changed bool)

type redactionKey struct{}

// WithRedaction makes the secret checks evaluated under ctx use r instead of
// a pass of their own, so the hook's egress redaction and the safety finding
// share one scan of the same body.
func WithRedaction(ctx context.Context, r Redaction) context.Context {
	return context.WithValue(ctx, redactionKey{}, r)
}

// detect scans text whole, window by window (scanWindows).
func detect(ctx context.Context, text string) []Hit {
	r, _ := ctx.Value(redactionKey{}).(Redaction)
	return scanWindows(text, func(w string) []Hit {
		if r == nil {
			return Detect(w)
		}
		redacted, cats, changed := r(w)
		if !changed {
			return nil
		}
		return DetectRedacted(w, redacted, cats)
	})
}

// URLSeen reports whether value was seen earlier in the session as a path
// segment or a query value of a URL: an identifier the developer already
// exposed, such as a design file's key.
type URLSeen func(value string) bool

type urlSeenKey struct{}

// WithURLSeen makes the tool-call check evaluated under ctx drop an inferred
// match whose value seen reports: a generic detector's guess that an
// identifier the session showed in a URL is a credential. A match of a
// format is reported whatever any URL says.
func WithURLSeen(ctx context.Context, seen URLSeen) context.Context {
	return context.WithValue(ctx, urlSeenKey{}, seen)
}

// PromptCheck finds secrets in the prompt the developer typed.
type PromptCheck struct{ Fingerprint check.Fingerprinter }

// ID implements check.Check.
func (p *PromptCheck) ID() string { return CheckPrompt }

// Evaluate implements check.Check.
func (p *PromptCheck) Evaluate(ctx context.Context, in check.Input) []check.Result {
	if in.Prompt == "" {
		return nil
	}
	if len(in.Prompt) > maxScan {
		return []check.Result{unscanned(p.Fingerprint, CheckPrompt, "prompt", "prompt "+overScan, in.Prompt)}
	}
	var out []check.Result
	for _, h := range detect(ctx, in.Prompt) {
		r := result(p.Fingerprint, CheckPrompt, "Secret in prompt", "prompt", h)
		r.Reason = ReasonPrompt
		if r.Grade == check.GradeUnknown {
			r.Reason = reasonSpan
		}
		out = append(out, r)
	}
	return out
}

// ToolCallCheck finds secrets in a tool call: a shell command, MCP
// arguments, or the bodies a file tool writes.
type ToolCallCheck struct {
	Fingerprint check.Fingerprinter
	// FileChanges lists file bodies; nil means check.DirectPaths.
	FileChanges check.FileChanges
}

// ID implements check.Check.
func (t *ToolCallCheck) ID() string { return CheckToolCall }

// Evaluate implements check.Check.
func (t *ToolCallCheck) Evaluate(ctx context.Context, in check.Input) []check.Result {
	if in.Checkpoint == check.CheckpointAIRequest {
		return nil
	}
	switch in.Kind {
	case check.KindShell:
		cmd := command(in.Input)
		if len(cmd) > maxScan {
			return []check.Result{unscanned(t.Fingerprint, CheckToolCall, "tool_input.command", "command "+overScan, cmd)}
		}
		return t.scan(ctx, cmd, "tool_input.command", nil)
	case check.KindMCP:
		canon, err := canonicalJSON(in.Input)
		if err != nil {
			return nil
		}
		if len(canon) > maxScan {
			return []check.Result{unscanned(t.Fingerprint, CheckToolCall, "tool_input", "arguments "+overScan, canon)}
		}
		return t.scan(ctx, canon, "tool_input", nil)
	}
	fc := t.FileChanges
	if fc == nil {
		fc = check.DirectPaths{Home: in.Home}
	}
	changes, err := fc.Changes(in.Tool, in.ToolName, in.Input, in.Cwd)
	if err != nil {
		return nil
	}
	old := oldStrings(in)
	var out []check.Result
	for _, c := range changes {
		if c.Body == "" {
			continue
		}
		path := check.StructuralPath(c.Path, in.Home)
		if len(c.Body) > maxScan {
			out = append(out, unscanned(t.Fingerprint, CheckToolCall, path, "file body "+overScan, c.Body))
			continue
		}
		out = append(out, t.scan(ctx, c.Body, path, old)...)
	}
	return out
}

func (t *ToolCallCheck) scan(ctx context.Context, text, path string, old []string) []check.Result {
	seen, _ := ctx.Value(urlSeenKey{}).(URLSeen)
	var out []check.Result
	for _, h := range detect(ctx, text) {
		if h.Span != "" && inAny(old, h.Span) {
			continue
		}
		if h.Span != "" && seen != nil && Grade(h.Category) == check.GradeInferred && seen(h.Span) {
			continue
		}
		r := result(t.Fingerprint, CheckToolCall, "Secret in tool call", path, h)
		if r.Grade == check.GradeUnknown && r.Reason == "" {
			r.Reason = reasonSpan
		}
		out = append(out, r)
	}
	return out
}

func result(fp check.Fingerprinter, checkID, title, path string, h Hit) check.Result {
	r := check.Result{
		Check:    checkID,
		Rule:     checkID + "/" + RuleName(h.Category),
		Title:    title,
		Severity: check.SeverityHigh,
		Path:     path,
		Grade:    Grade(h.Category),
	}
	if h.Span == "" {
		return check.Unavailable(fp, r, reasonSpan, "secret:"+h.Category, path)
	}
	return check.Hit(fp, r, "secret:"+h.Category, h.Span)
}

// unscanned is an input over maxScan: a check that could not decide. Its
// rule declares a silent note whatever its check's on_unknown (the
// catalogue's unscanned rule), so it is recorded with its reason and never
// blocks or asks.
func unscanned(fp check.Fingerprinter, checkID, path, reason, body string) check.Result {
	r := check.Result{Check: checkID, Rule: checkID + "/unscanned", Title: "Input too large to scan for secrets", Severity: check.SeverityHigh, Path: path, Grade: check.GradeUnknown, Truncated: true}
	return check.Unavailable(fp, r, reason, checkID+"/unscanned", body)
}

func inAny(hay []string, s string) bool {
	for _, h := range hay {
		if strings.Contains(h, s) {
			return true
		}
	}
	return false
}

// oldStrings are the texts an Edit or MultiEdit replaces: a secret already
// there is not new.
func oldStrings(in check.Input) []string {
	var args struct {
		OldString string `json:"old_string"`
		Edits     []struct {
			OldString string `json:"old_string"`
		} `json:"edits"`
	}
	if in.Tool != "Edit" && in.Tool != "MultiEdit" {
		return nil
	}
	if err := json.Unmarshal(in.Input, &args); err != nil {
		return nil
	}
	out := []string{args.OldString}
	for _, e := range args.Edits {
		out = append(out, e.OldString)
	}
	return out
}

// command reads a shell tool's command.
func command(input json.RawMessage) string {
	s, _ := shellcmd.FromToolInput(input)
	return s
}

// canonicalJSON re-encodes the arguments with sorted keys.
func canonicalJSON(raw json.RawMessage) (string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	return string(b), err
}
