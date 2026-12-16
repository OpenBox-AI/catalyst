package lms

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	OpFinopsTitle = "finops_title"
	// FinopsTitleInputBytes bounds the prompt opening the model describes.
	// There are no candidates, so the input always fits the context.
	FinopsTitleInputBytes = 2 << 10
	FinopsTitleMaxRunes   = 60
)

// FinopsTitlePayload is the redacted opening of one developer prompt.
type FinopsTitlePayload struct {
	Context string `json:"context"`
}

// FinopsTitleResult is a short task description; empty when the prompt
// states no task.
type FinopsTitleResult struct {
	Title string `json:"title"`
}

// finopsOp reports the operations that share the FinOps envelope: a hard
// per-call cap, a bounded attempt count, redacted replay input, and no
// prompt-derived detail in the trace.
func finopsOp(op string) bool { return op == OpFinops || op == OpFinopsTitle }

func (c *Client) TitleFinops(ctx context.Context, sess Session, p FinopsTitlePayload) (FinopsTitleResult, error) {
	var out FinopsTitleResult
	r, err := c.Do(ctx, sess, OpFinopsTitle, p)
	if err != nil {
		return out, err
	}
	err = r.Decode(&out)
	return out, err
}

func (b *Operation) prepareFinopsTitle(raw []byte) error {
	var p FinopsTitlePayload
	if json.Unmarshal(raw, &p) != nil || strings.TrimSpace(p.Context) == "" || len(p.Context) > FinopsInputBytes {
		return badRequest("invalid FinOps title input")
	}
	// Redact before cutting, so a secret straddling the cut is still seen whole.
	p.Context = strings.TrimSpace(truncateUTF8(redactFinops(p.Context), FinopsTitleInputBytes))
	input, err := json.Marshal(p)
	if err != nil {
		return err
	}
	b.Name, b.schemaName = OpFinopsTitle, OpFinopsTitle
	b.Instructions = string(resource("finops_title.txt"))
	b.Schema = resource("finops_title.json")
	b.Input = string(input)
	return nil
}

func (b *Operation) normalizeFinopsTitle(raw []byte) (FinopsTitleResult, error) {
	var r FinopsTitleResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, err
	}
	title, ok := CleanFinopsTitle(r.Title)
	if !ok {
		return r, invalidOutput("unsupported FinOps title")
	}
	r.Title = title
	return r, nil
}

// CleanFinopsTitle trims quotes and a trailing period from a model-written
// work title and redacts it. It reports false for a title longer than
// FinopsTitleMaxRunes, or one holding code or control characters.
func CleanFinopsTitle(s string) (string, bool) {
	title := strings.TrimSpace(s)
	title = strings.TrimSpace(strings.Trim(title, `"'“”‘’`))
	title = strings.TrimRight(title, ". ")
	if utf8.RuneCountInString(title) > FinopsTitleMaxRunes || strings.Contains(title, "```") || strings.IndexFunc(title, unicode.IsControl) >= 0 {
		return "", false
	}
	return redactFinops(title), true
}
