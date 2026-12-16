// Package scanner is the resident Safety check scanner: a same-user unix
// socket server that accepts content from the hooks, the transport relay and
// `openbox scan`, evaluates the ATR rules in Monitor off the request path,
// within a per-request backtracking budget, and writes content-free findings
// through internal/safety/store. Replies may include content-free coverage
// metadata. The wire shape is api/scanner-protocol.v1.schema.json.
package scanner

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ProtocolVersion is the protocol's x-protocol-version.
const ProtocolVersion = 1

// Ops.
const (
	OpEnqueue = "enqueue"
	OpStatus  = "status"
	OpDrain   = "drain"
)

// Limits from the protocol.
const (
	MaxLine      = 8 << 20 // one request line
	MaxBlockText = 4 << 20 // one block's text or file
	maxShort     = 128     // tool, tool_use_id, path
)

// Request is one client request.
type Request struct {
	V              int      `json:"v"`
	Op             string   `json:"op"`
	ID             string   `json:"id"`
	SessionRef     string   `json:"session_ref,omitempty"`
	Provider       string   `json:"provider,omitempty"`
	Checkpoint     string   `json:"checkpoint,omitempty"`
	Source         string   `json:"source,omitempty"`
	Tool           string   `json:"tool,omitempty"`
	ToolUseID      string   `json:"tool_use_id,omitempty"`
	Path           string   `json:"path,omitempty"`
	Blocks         []Block  `json:"blocks,omitempty"`
	SkipCategories []string `json:"skip_categories,omitempty"`
	DeadlineMS     int      `json:"deadline_ms,omitempty"`
	WantCoverage   bool     `json:"want_coverage,omitempty"`
	CoverageRef    string   `json:"coverage_ref,omitempty"`
}

// Block is one piece of content: inline text, or a file under the inbox the
// scanner reads and deletes.
type Block struct {
	Field     string `json:"field"`
	Text      string `json:"text,omitempty"`
	File      string `json:"file,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Reply never carries a finding record or matched content.
type Reply struct {
	V         int          `json:"v"`
	ID        string       `json:"id"`
	OK        bool         `json:"ok"`
	Queued    bool         `json:"queued,omitempty"`
	Duplicate bool         `json:"duplicate,omitempty"`
	Depth     *int         `json:"depth,omitempty"`
	Error     *ErrorBody   `json:"error,omitempty"`
	Status    *Status      `json:"status,omitempty"`
	Coverage  *ScanOutcome `json:"coverage,omitempty"`
}

type ScanState string

const (
	ScanPending     ScanState = "pending"
	ScanCompleted   ScanState = "completed"
	ScanPartial     ScanState = "partial"
	ScanFailed      ScanState = "failed"
	ScanDropped     ScanState = "dropped"
	ScanUnavailable ScanState = "unavailable"
)

// ScanOutcome describes one admission in the current scanner instance.
// RuleIDs names the rules that matched, including in a partial scan.
type ScanOutcome struct {
	Ref           string    `json:"ref,omitempty"`
	State         ScanState `json:"state"`
	RuleIDs       []string  `json:"rule_ids,omitempty"`
	CorpusVersion string    `json:"corpus_version,omitempty"`
}

// ErrorBody is a reply's error.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// Error codes.
const (
	CodeBadRequest = "bad_request"
	CodeTooLarge   = "too_large"
	CodeQueueFull  = "queue_full"
	CodeInternal   = "internal"
)

// Status is the scanner's state.
type Status struct {
	CorpusVersion       string      `json:"corpus_version,omitempty"`
	BinaryVersion       string      `json:"binary_version,omitempty"`
	Rules               int         `json:"rules"`
	Lanes               *LaneCounts `json:"lanes,omitempty"`
	CompileMS           int64       `json:"compile_ms"`
	QueueDepth          int         `json:"queue_depth"`
	DroppedTotal        int64       `json:"dropped_total"`
	BudgetExceededTotal int64       `json:"budget_exceeded_total"`
	FindingsWritten     int64       `json:"findings_written"`
	UptimeS             int64       `json:"uptime_s"`
}

// LaneCounts is the number of rules per engine lane.
type LaneCounts struct {
	RE2     int `json:"re2"`
	Regexp2 int `json:"regexp2"`
}

// Categories are the ATR rule families, as the protocol and posture name
// them.
var Categories = []string{"prompt-injection", "context-exfiltration", "tool-poisoning", "agent-manipulation",
	"privilege-escalation", "skill-compromise", "model-abuse", "excessive-autonomy", "data-poisoning", "model-security"}

var (
	idPattern          = regexp.MustCompile(`^[0-9a-f]{16}$`)
	coverageRefPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	sessionRefPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	inboxFilePattern   = regexp.MustCompile(`^(?:/.+/scanner/inbox/|[A-Za-z]:[\\/].+[\\/]scanner[\\/]inbox[\\/])[A-Za-z0-9._-]{1,128}$`)
	providers          = oneOf("claude-code", "codex", "muse", "other")
	checkpoints        = oneOf("ai_request", "tool_call", "tool_result", "inventory", "session")
	sources            = oneOf("hook", "proxy", "scan")
	fields             = oneOf("content", "user_input", "tool_args", "tool_response", "agent_output", "tool_name", "tool_description")
	categories         = oneOf(Categories...)
)

func oneOf(vals ...string) map[string]bool {
	m := map[string]bool{}
	for _, v := range vals {
		m[v] = true
	}
	return m
}

// NewRequestID returns a random 16-hex request id.
func NewRequestID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("scanner: no randomness: %v", err))
	}
	return hex.EncodeToString(b)
}

// ToolUseRef retains a whole call identity or leaves equivalence disabled.
func ToolUseRef(id string) string {
	if !utf8.ValidString(id) || utf8.RuneCountInString(id) > maxShort {
		return ""
	}
	return id
}

// Validate checks a request against the protocol schema.
func (r *Request) Validate() error {
	bad := func(format string, a ...any) error { return fmt.Errorf(format, a...) }
	if r.V != ProtocolVersion {
		return bad("v is %d", r.V)
	}
	if !idPattern.MatchString(r.ID) {
		return bad("id %q is not 16 hex", r.ID)
	}
	switch r.Op {
	case OpEnqueue, OpStatus, OpDrain:
	default:
		return bad("op %q", r.Op)
	}
	if r.Op == OpDrain {
		if r.DeadlineMS < 1 || r.DeadlineMS > 60000 {
			return bad("drain needs deadline_ms in 1..60000")
		}
	} else if r.DeadlineMS != 0 {
		return bad("deadline_ms is for drain only")
	}
	if r.WantCoverage && r.Op != OpEnqueue {
		return bad("want_coverage is for enqueue only")
	}
	if r.CoverageRef != "" && (r.Op != OpDrain || !coverageRefPattern.MatchString(r.CoverageRef) ||
		!sessionRefPattern.MatchString(r.SessionRef) || strings.Trim(r.SessionRef, ".") == "") {
		return bad("coverage_ref needs a valid drain reference and session")
	}
	if r.Op != OpEnqueue {
		if len(r.Blocks) > 0 {
			return bad("%s carries no blocks", r.Op)
		}
		return nil
	}
	switch {
	case !sessionRefPattern.MatchString(r.SessionRef) || strings.Trim(r.SessionRef, ".") == "":
		return bad("session_ref %q is not canonical", r.SessionRef)
	case !providers[r.Provider]:
		return bad("provider %q", r.Provider)
	case !checkpoints[r.Checkpoint]:
		return bad("checkpoint %q", r.Checkpoint)
	case !sources[r.Source]:
		return bad("source %q", r.Source)
	case len(r.Blocks) == 0:
		return bad("enqueue needs blocks")
	case len([]rune(r.Tool)) > maxShort || len([]rune(r.ToolUseID)) > maxShort || len([]rune(r.Path)) > maxShort:
		return bad("tool, tool_use_id or path over %d characters", maxShort)
	}
	seen := map[string]bool{}
	for _, c := range r.SkipCategories {
		if !categories[c] || seen[c] {
			return bad("skip_categories entry %q", c)
		}
		seen[c] = true
	}
	for i, b := range r.Blocks {
		if !fields[b.Field] {
			return bad("block %d field %q", i, b.Field)
		}
		if (b.Text == "") == (b.File == "") {
			return bad("block %d needs exactly one of text and file", i)
		}
		if len([]rune(b.Text)) > MaxBlockText {
			return bad("block %d text over %d characters", i, MaxBlockText)
		}
		if b.File != "" && (len(b.File) > 1024 || !inboxFilePattern.MatchString(b.File)) {
			return bad("block %d file %q is not an inbox path", i, b.File)
		}
	}
	return nil
}
