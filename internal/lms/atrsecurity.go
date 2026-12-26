package lms

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

const (
	ATRSecurityAllow = "ALLOW"
	ATRSecurityDeny  = "DENY"
	atrEvidenceLimit = 8192
	atrScanLimit     = 512 << 10
)

// ATRSecurityEvidence carries the action and any deterministic findings for Jev.
type ATRSecurityEvidence struct {
	Checkpoint string   `json:"checkpoint"`
	Tool       string   `json:"tool,omitempty"`
	Content    string   `json:"content"`
	RuleIDs    []string `json:"rule_ids"`
	Proofs     []string `json:"proofs,omitempty"`
	Structural bool     `json:"structural,omitempty"`
	Windowed   bool     `json:"windowed,omitempty"`
	// Local byte offsets are consumed before the request is serialized.
	MatchOffsets []int `json:"-"`
}

type securityObservationKey struct{}

// WithSecurityObservation collects the local security scorer's answer and
// band for the synchronous check, including an inconclusive score.
func WithSecurityObservation(ctx context.Context, observation *JudgeObservation) context.Context {
	return context.WithValue(ctx, securityObservationKey{}, observation)
}

type atrSecurityResult struct {
	Verdict string `json:"verdict"`
}

func (c *Client) DecideATRSecurity(ctx context.Context, sess Session, evidence ATRSecurityEvidence) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if evidence.RuleIDs == nil {
		evidence.RuleIDs = []string{}
	}
	if evidence.Structural {
		evidence.Content = ""
		evidence.Windowed = false
		evidence.Tool = structuralTool(evidence.Tool)
	} else if len(evidence.Content) > atrEvidenceLimit && evidence.MatchOffsets != nil {
		// Redact before slicing so a boundary cannot leak a prefix of a secret.
		// Any replacement also invalidates source offsets, so use structure only.
		if len(evidence.Content) > atrScanLimit {
			evidence.Structural = true
		} else if clean, _, changed := decision.NewRedactor().RedactText(evidence.Content); changed {
			evidence.Structural = true
		} else {
			evidence.Content = securityWindows(clean, evidence.MatchOffsets)
			evidence.Windowed = true
		}
		if evidence.Structural {
			evidence.Content = ""
			evidence.Tool = structuralTool(evidence.Tool)
		}
	}
	raw, err := c.Do(ctx, sess, OpATRSecurity, evidence)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	answer, err := parseATRSecurityResult(raw)
	return answer.Verdict, err
}

func structuralTool(tool string) string {
	switch tool {
	case "Bash", "bash", "exec_command", "shell", "shell_command", "command", "PowerShell", "Read", "Edit", "Write", "apply_patch", "MultiEdit", "WebFetch", "WebSearch":
		return tool
	}
	return "tool"
}

// Include the beginning and end even when the matcher has no span. Keep
// distinct byte windows around contributors and mark every omitted interval.
func securityWindows(text string, offsets []int) string {
	if len(text) <= atrEvidenceLimit {
		return text
	}
	points := []int{0}
	for _, n := range offsets {
		if n > 0 && n < len(text) && len(points) < 7 {
			points = append(points, n)
		}
	}
	points = append(points, len(text))
	const separator = "\n[...]\n"
	width := atrEvidenceLimit/len(points) - len(separator)
	var parts []string
	for _, n := range points {
		start := min(max(0, n-width/2), len(text)-width)
		end := start + width
		for start < end && !utf8.RuneStart(text[start]) {
			start++
		}
		for end > start && end < len(text) && !utf8.RuneStart(text[end]) {
			end--
		}
		parts = append(parts, text[start:end])
	}
	return strings.Join(parts, separator)
}

var proofRuleID = regexp.MustCompile(`^proof[.][a-z][a-z0-9_.]*/[a-z][a-z0-9_-]+$`)
var atrRuleID = regexp.MustCompile(`^ATR-[0-9]{4}-[0-9]{5}$`)

func (b *Operation) prepareATRSecurity(raw []byte) error {
	var evidence ATRSecurityEvidence
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&evidence) != nil || len(evidence.Content) > atrScanLimit || len(evidence.Tool) > 1024 || (len(evidence.RuleIDs) == 0 && evidence.Checkpoint != "tool_call") {
		return badRequest("invalid ATR security evidence")
	}
	if len(evidence.Proofs) > 24 || evidence.Structural && (evidence.Content != "" || evidence.Windowed || structuralTool(evidence.Tool) != evidence.Tool) {
		return badRequest("invalid structural evidence")
	}
	for _, id := range evidence.Proofs {
		if len(id) > 64 || !proofRuleID.MatchString(id) {
			return badRequest("invalid Proof rule identifier")
		}
	}
	switch evidence.Checkpoint {
	case "ai_request", "tool_call", "tool_result", "inventory":
	default:
		return badRequest("invalid ATR security checkpoint")
	}
	evidence.RuleIDs = evidence.RuleIDs[:min(len(evidence.RuleIDs), 24)]
	for _, id := range evidence.RuleIDs {
		if !atrRuleID.MatchString(id) {
			return badRequest("invalid ATR rule identifier")
		}
	}
	// Redact before bounding the evidence. A checker cannot approve a
	// partial action when the redacted body exceeds the request limit.
	redactor := decision.NewRedactor()
	evidence.Content, _, _ = redactor.RedactText(evidence.Content)
	evidence.Tool, _, _ = redactor.RedactText(evidence.Tool)
	if len(evidence.Content) > atrEvidenceLimit {
		return &Error{Code: CodeTooLarge}
	}
	evidence.Tool = truncateUTF8(evidence.Tool, 128)
	input, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	b.Name, b.schemaName = OpATRSecurity, OpATRSecurity
	b.Instructions = string(resource("atr_security.txt"))
	b.Schema = resource("atr_security.json")
	b.Input = string(input)
	return nil
}

func parseATRSecurityResult(raw []byte) (atrSecurityResult, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, startErr := decoder.Token()
	key, keyErr := decoder.Token()
	value, valueErr := decoder.Token()
	end, endErr := decoder.Token()
	_, restErr := decoder.Token()
	verdict, _ := value.(string)
	if startErr != nil || keyErr != nil || valueErr != nil || endErr != nil || restErr != io.EOF ||
		start != json.Delim('{') || key != "verdict" || end != json.Delim('}') ||
		(verdict != ATRSecurityAllow && verdict != ATRSecurityDeny) {
		return atrSecurityResult{}, invalidOutput("expected an ATR security verdict")
	}
	return atrSecurityResult{Verdict: verdict}, nil
}
