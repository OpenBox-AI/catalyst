package lms

import (
	"encoding/json"
	"slices"
	"strings"
)

// DriftReplyPayload contains only the redacted developer reply and the
// current questions. Tool output and assistant messages are never replies.
type DriftReplyPayload struct {
	Goal      string               `json:"goal"`
	Reply     string               `json:"reply"`
	Questions []DriftReplyQuestion `json:"questions"`
}

type DriftReplyQuestion struct {
	ID       string   `json:"id"`
	Question string   `json:"question"`
	Paths    []string `json:"paths"`
}

// Scope is a normalized, bounded scope clause, revalidated by constraints
// before any goal mutation. The model cannot write state or grant access.
type DriftReplyResult struct {
	Decision   string `json:"decision"`
	QuestionID string `json:"question_id"`
	Scope      string `json:"scope"`
}

func (b *Operation) prepareDriftReply(raw []byte) error {
	p := &b.driftReply
	if json.Unmarshal(raw, p) != nil || strings.TrimSpace(p.Reply) == "" || len(p.Reply) > 4096 || len(p.Questions) == 0 || len(p.Questions) > 16 {
		return badRequest("invalid drift reply input")
	}
	b.Name, b.schemaName = OpDriftReply, OpDriftReply
	b.Instructions = string(resource("drift_reply.txt"))
	b.Schema = resource("drift_reply.json")
	b.Input = string(raw)
	if !fitsContext(b.Instructions, b.Input) {
		return &Error{Code: CodeContextOverflow}
	}
	return nil
}

func (b *Operation) normalizeDriftReply(raw []byte) (DriftReplyResult, error) {
	var r DriftReplyResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, err
	}
	if r.Decision == "ambiguous" || r.Decision == "unrelated" {
		// An unresolved decision grants nothing. Discard any incidental
		// target/scope instead of turning uncertainty into an approval.
		r.QuestionID, r.Scope = "", ""
		return r, nil
	}
	if !slices.ContainsFunc(b.driftReply.Questions, func(q DriftReplyQuestion) bool { return q.ID == r.QuestionID }) {
		return r, invalidOutput("unknown drift question")
	}
	if (r.Decision == "task") != (strings.TrimSpace(r.Scope) != "") {
		return r, invalidOutput("scope must accompany only a goal change")
	}
	return r, nil
}
