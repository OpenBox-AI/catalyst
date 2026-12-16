package hookflow

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
)

// Advisory is the local sink for the Advisory governance tier: it records what
// OpenBox would enforce for a dev-runtime event; the verdict, a would_block
// label, and the trust/risk/guardrail/constraint signals; without ever
// blocking, delaying, or erroring the tool call (INV-3).
type Advisory struct {
	// Path is the configured jsonl sink; records are appended to its dated
	// segments beside it (AppendSegment).
	Path string
	// Log emits one terse, secret-free (INV-1) summary line per record to stderr.
	// Nil ⇒ silent. *log.Logger satisfies it.
	Log advisoryLogger
}

type advisoryLogger interface {
	Printf(format string, args ...any)
}

// AdvisoryRecord is one line in the advisories sink; all categories/ids/
// scores, no tool content (INV-2). The one text is the reason a policy's
// author wrote for its verdict, redacted and capped as policyReason makes it.
type AdvisoryRecord struct {
	EventID    string `json:"event_id"`
	SessionID  string `json:"session_id"`
	EventType  string `json:"event_type"`
	Verdict    string `json:"verdict"`
	WouldBlock bool   `json:"would_block"`
	// PolicyID and Reason are the org policy behind the verdict and the
	// reason its author wrote for it: the text GovReason shows on a deny,
	// passed through the redactor, on one line, capped. Never guardrail free
	// text.
	PolicyID         string                   `json:"policy_id,omitempty"`
	Reason           string                   `json:"reason,omitempty"`
	TrustTier        string                   `json:"trust_tier,omitempty"`
	RiskScore        float64                  `json:"risk_score,omitempty"`
	Constraints      []map[string]any         `json:"constraints,omitempty"`
	GuardrailReasons []client.GuardrailReason `json:"guardrail_reasons,omitempty"`
	// DriftDetected / DriftViolations are the content-free goal-drift signals:
	// whether the AGE classifier saw goal drift and how many behavioral
	// violations; a boolean + a count, never the violation free text (INV-2).
	DriftDetected   bool   `json:"drift_detected,omitempty"`
	DriftViolations int    `json:"drift_violations,omitempty"`
	Timestamp       string `json:"ts,omitempty"`
}

// DefaultAdvisoryPath is the configured advisory sink when no explicit path is
// set. Records go to its dated segments (SegmentPath), never to this path.
func DefaultAdvisoryPath() string {
	if p := os.Getenv("OPENBOX_ADVISORY_FILE"); p != "" {
		return p
	}
	return filepath.Join(openboxConfigDir(), "advisories.jsonl")
}

// Record writes an advisory for one evaluated event when it is worth recording
// (Evaluation.IsAdvisory: a non-ALLOW verdict, guardrail hit, constraint, or
// non-trivial risk) and emits one stderr summary. Best-effort: any failure is
// logged and swallowed, never returned (INV-3).
func (a *Advisory) Record(ev client.DevEvent, eval client.Evaluation) {
	if a == nil || !eval.IsAdvisory() {
		return
	}
	rec := AdvisoryRecord{
		EventID:     ev.EventID,
		SessionID:   ev.SessionID,
		EventType:   string(ev.EventType),
		Verdict:     string(eval.Verdict),
		WouldBlock:  eval.WouldBlock(),
		PolicyID:    eval.PolicyID,
		Reason:      policyReason(nil, eval.Reason),
		TrustTier:   eval.TrustTier,
		RiskScore:   eval.RiskScore,
		Constraints: eval.Constraints,
		Timestamp:   ev.Timestamp,
	}
	if eval.Guardrail != nil {
		rec.GuardrailReasons = eval.Guardrail.Reasons
	}
	if eval.Drift.Detected() {
		rec.DriftDetected = true
		rec.DriftViolations = eval.Drift.ViolationsCount
	}
	a.write(rec)
	a.summary(rec)
}

func (a *Advisory) write(rec AdvisoryRecord) {
	line, err := json.Marshal(rec)
	if err != nil {
		a.logf("advisory marshal failed for %s: %v", rec.EventID, err)
		return
	}
	path := a.Path
	if path == "" {
		path = DefaultAdvisoryPath()
	}
	if err := AppendSegment(path, line); err != nil {
		a.logf("advisory write failed for %s: %v", rec.EventID, err)
	}
}

// AppendJSONL appends one JSON line to a same-machine, owner-only jsonl sink,
// creating the directory (0700) and file (0600) as needed. The directory is
// created only when the open finds it missing, so an append to an existing
// sink costs one open.
func AppendJSONL(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		f, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	}
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// summary logs one line describing the recorded advisory.
func (a *Advisory) summary(rec AdvisoryRecord) {
	verdict := rec.Verdict
	if verdict == "" {
		verdict = string(client.VerdictUnknown)
	}
	a.logf("advisory recorded: event=%s type=%s verdict=%s would_block=%t risk=%.2f trust_tier=%s guardrails=%s constraints=%d drift=%t violations=%d",
		rec.EventID, rec.EventType, verdict, rec.WouldBlock, rec.RiskScore,
		OrDash(rec.TrustTier), ReasonTypes(rec.GuardrailReasons), len(rec.Constraints),
		rec.DriftDetected, rec.DriftViolations)
}

func (a *Advisory) logf(format string, args ...any) {
	if a != nil && a.Log != nil {
		a.Log.Printf(format, args...)
	}
}

// ReasonTypeCategories returns the guardrail reason category types (the `type`
// field, e.g. "pii", "validation"); never the reason free text or field name,
// which can describe detected content (INV-2).
func ReasonTypeCategories(reasons []client.GuardrailReason) []string {
	if len(reasons) == 0 {
		return nil
	}
	types := make([]string, 0, len(reasons))
	for _, r := range reasons {
		t := r.Type
		if t == "" {
			t = "?"
		}
		types = append(types, t)
	}
	return types
}

// ReasonTypes renders the guardrail reason categories as "[pii,validation]"
// for a one-line diagnostic; never the reason free text.
func ReasonTypes(reasons []client.GuardrailReason) string {
	cats := ReasonTypeCategories(reasons)
	if len(cats) == 0 {
		return "[]"
	}
	return "[" + strings.Join(cats, ",") + "]"
}

func OrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
