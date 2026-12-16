package lms

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"time"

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

var atrRuleID = regexp.MustCompile(`^ATR-[0-9]{4}-[0-9]{5}$`)

func (b *Operation) prepareATRSecurity(raw []byte) error {
	var evidence ATRSecurityEvidence
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&evidence) != nil || len(evidence.Content) > atrScanLimit || len(evidence.Tool) > 1024 || (len(evidence.RuleIDs) == 0 && evidence.Checkpoint != "tool_call") {
		return badRequest("invalid ATR security evidence")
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
