package lms

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

const (
	OpFinops          = "finops_classify"
	FinopsVersion     = 3 // the classify prompt and schema; 3: no "mixed" activity, the model picks the dominant one
	FinopsInputBytes  = 8 << 10
	FinopsOutputBytes = 1 << 10
	FinopsMaxAttempts = 2
)

// FinopsPayload contains only permitted, recent summaries. The caller must
// exclude private/capture-disabled evidence and select same-project candidates.
// No source files or transcripts are loaded by this operation.
type FinopsPayload struct {
	Context      string            `json:"context"`
	CurrentTitle string            `json:"current_title"`
	Candidates   []FinopsCandidate `json:"candidates"`
	EvidenceIDs  []string          `json:"evidence_ids"`
}

type FinopsCandidate struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type FinopsResult struct {
	Title          string   `json:"title"`
	Type           string   `json:"type"`
	Activity       string   `json:"activity"`
	ContinuationID string   `json:"continuation_id"`
	Confidence     string   `json:"confidence"`
	Reason         string   `json:"reason"`
	EvidenceIDs    []string `json:"evidence_ids"`
}

func (p FinopsPayload) MarshalJSON() ([]byte, error) {
	type wire FinopsPayload
	w := wire(p)
	w.Candidates, w.EvidenceIDs = nonNil(w.Candidates), nonNil(w.EvidenceIDs)
	return json.Marshal(w)
}

func (c *Client) ClassifyFinops(ctx context.Context, sess Session, p FinopsPayload) (FinopsResult, error) {
	var out FinopsResult
	r, err := c.Do(ctx, sess, OpFinops, p)
	if err != nil {
		return out, err
	}
	err = r.Decode(&out)
	return out, err
}

var finopsRedactor = sync.OnceValue(decision.NewRedactor)
var finopsID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

func redactFinops(s string) string {
	r, _, _ := finopsRedactor().RedactText(s)
	return r
}

func (b *Operation) prepareFinops(raw []byte) error {
	if len(raw) > FinopsInputBytes {
		return &Error{Code: CodeTooLarge}
	}
	p := &b.finops
	if json.Unmarshal(raw, p) != nil || strings.TrimSpace(p.Context) == "" || len(p.Candidates) > 20 || len(p.EvidenceIDs) > 32 || len(p.CurrentTitle) > 160 {
		return badRequest("invalid FinOps input")
	}
	seen := map[string]bool{}
	for _, id := range p.EvidenceIDs {
		if !finopsID.MatchString(id) || seen[id] {
			return badRequest("invalid FinOps evidence ID")
		}
		seen[id] = true
	}
	seen = map[string]bool{}
	p.Candidates = slices.Clone(p.Candidates)
	for i, candidate := range p.Candidates {
		if !finopsID.MatchString(candidate.ID) || seen[candidate.ID] || strings.TrimSpace(candidate.Title) == "" || len(candidate.Title) > 160 {
			return badRequest("invalid FinOps candidate")
		}
		seen[candidate.ID] = true
		p.Candidates[i].Title = redactFinops(candidate.Title)
	}
	p.Context, p.CurrentTitle = redactFinops(p.Context), redactFinops(p.CurrentTitle)
	redacted, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(redacted) > FinopsInputBytes {
		return &Error{Code: CodeTooLarge}
	}
	b.Name, b.schemaName = OpFinops, OpFinops
	b.Instructions = string(resource("finops_classify.txt"))
	b.Schema = resource("finops_classify.json")
	b.Input = string(redacted)
	return nil
}

func (b *Operation) normalizeFinops(raw []byte) (FinopsResult, error) {
	var r FinopsResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, err
	}
	if r.ContinuationID != "" && !slices.ContainsFunc(b.finops.Candidates, func(c FinopsCandidate) bool { return c.ID == r.ContinuationID }) {
		return r, invalidOutput("unknown FinOps continuation candidate")
	}
	for _, id := range r.EvidenceIDs {
		if !slices.Contains(b.finops.EvidenceIDs, id) {
			return r, invalidOutput("unknown FinOps evidence ID")
		}
	}
	if (r.Type != "unknown" && (strings.TrimSpace(r.Title) == "" || len(r.EvidenceIDs) == 0)) || (r.Type == "unknown" && r.ContinuationID != "") {
		return r, invalidOutput("unsupported FinOps attribution")
	}
	r.Title, r.Reason = redactFinops(r.Title), redactFinops(r.Reason)
	encoded, _ := json.Marshal(r)
	if len(encoded) > FinopsOutputBytes {
		return r, &Error{Code: CodeTooLarge}
	}
	if err := b.validateJSON(encoded); err != nil {
		return r, err
	}
	return r, nil
}

// Codex accepts a narrower schema than the local validator. Keep length and
// uniqueness checks in Operation.Schema; omit them only from the provider copy.
func finopsCodexSchema(raw json.RawMessage) (json.RawMessage, error) {
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, err
	}
	var trim func(map[string]any)
	trim = func(node map[string]any) {
		delete(node, "maxLength")
		delete(node, "uniqueItems")
		if properties, ok := node["properties"].(map[string]any); ok {
			for _, value := range properties {
				if child, ok := value.(map[string]any); ok {
					trim(child)
				}
			}
		}
		if items, ok := node["items"].(map[string]any); ok {
			trim(items)
		}
	}
	trim(schema)
	return json.Marshal(schema)
}
