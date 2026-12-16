package hookflow

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/pii"
)

// Cite a known file touched by the action. Command text, content, and matched
// fragments may contain sensitive data and do not belong in a rule explanation.
func actionFile(f perCallFrame) string {
	// CEL and Jev can match any change in a multi-file call.
	if len(f.shape.Paths) == 1 {
		return f.shape.Paths[0]
	}
	return ""
}

func (e CatalystActionEvaluation) denialDetail(reason, criterion, path string) string {
	if !e.describe {
		return reason
	}
	if text := safeDenialExcerpt(criterion, 240); text != "" {
		reason += " Requirement: " + strconv.Quote(text) + "."
	}
	if filepath.IsAbs(path) {
		if rel, err := filepath.Rel(e.checkout, path); err == nil && filepath.IsLocal(rel) {
			path = filepath.ToSlash(rel)
		} else {
			path = filepath.Base(path)
		}
	}
	if text := safeDenialExcerpt(path, 200); text != "" {
		reason += " Affected file: " + strconv.Quote(text) + "."
	}
	return reason
}

func safeDenialExcerpt(text string, limit int) string {
	if text == "" || len((&pii.Check{}).Evaluate(context.Background(), check.Input{Prompt: text})) != 0 {
		return ""
	}
	return TruncateBytes(strings.Join(strings.Fields(redact(text)), " "), limit)
}
