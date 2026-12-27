package constraints

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// PromptOrigins is an Extractor that can also ask the provider's own session
// record who wrote a prompt. Delivered reports positive evidence that it was
// not the developer: the app wrote it, or another agent or session sent it. A
// prompt hook cannot always tell (the brief that opens a side session has no
// tag), and the provider saves that record only after the hook returned, so it
// is asked before a prompt's goal and rules are applied. It never vouches for
// a prompt: without evidence, what the hook decided stands. One turn can hold
// messages of several authors, so a prompt is named by its turn id and its
// text, as it waits for extraction (redacted, SelectedPlanPreamble and a plan
// after it when it selected one).
type PromptOrigins interface {
	Extractor
	Delivered(ctx context.Context, session, id, text string) bool
}

// promptIDs are the ids of the pending prompts, aligned with Prompts.
func (p *Pending) promptIDs() []string {
	if len(p.Prompts) == 0 {
		return nil
	}
	ids := append(slices.Clone(p.EarlierIDs), p.PromptID)
	if missing := len(p.Prompts) - len(ids); missing > 0 {
		ids = append(make([]string, missing), ids...)
	}
	return ids[len(ids)-len(p.Prompts):]
}

// dropDelivered removes from the pending extraction every prompt the
// developer did not write, and reports whether it removed any.
func dropDelivered(ctx context.Context, x Extractor, scope Scope) bool {
	origins, ok := x.(PromptOrigins)
	if !ok {
		return false
	}
	s, err := Load(scope)
	if err != nil || s.PendingExtraction == nil {
		return false
	}
	type prompt struct{ id, text string }
	var delivered []prompt
	for i, id := range s.PendingExtraction.promptIDs() {
		text := s.PendingExtraction.Prompts[i]
		if id != "" && origins.Delivered(ctx, scope.SessionID, id, text) {
			delivered = append(delivered, prompt{id, text})
		}
	}
	if len(delivered) == 0 {
		return false
	}
	_, err = Update(scope, func(s *State) error {
		p := s.PendingExtraction
		if p == nil {
			return errStale
		}
		var prompts, ids []string
		for i, id := range p.promptIDs() {
			if !slices.Contains(delivered, prompt{id, p.Prompts[i]}) {
				prompts, ids = append(prompts, p.Prompts[i]), append(ids, id)
			} else if s.FirstPrompt == truncateBytes(strings.TrimSpace(p.Prompts[i]), MaxFirstPromptBytes) {
				s.FirstPrompt = ""
			}
		}
		if len(prompts) == len(p.Prompts) {
			return errStale
		}
		if len(prompts) == 0 {
			s.PendingExtraction = nil
			if s.IntentCapture != nil {
				s.IntentCapture.Status = ""
			}
			return nil
		}
		last := len(ids) - 1
		p.Prompts, p.EarlierIDs, p.PromptID = prompts, ids[:last], ids[last]
		return nil
	})
	if err != nil && !errors.Is(err, errStale) {
		logf("drop a delivered prompt: %v", err)
	}
	return err == nil
}
