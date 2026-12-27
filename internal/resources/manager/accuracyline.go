package manager

import (
	"fmt"
	"sort"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

// AccuracyLine is the ledger in one line, for status and the receipt.
func AccuracyLine(acc map[string]*model.Accuracy) string {
	var parts []string
	for key, a := range acc {
		if a == nil || a.N == 0 {
			continue
		}
		switch {
		case strings.HasPrefix(key, "charge:") && a.Actual > 0:
			parts = append(parts, fmt.Sprintf("%s charged %.1fx what it used (n=%d, %d over)",
				strings.TrimPrefix(key, "charge:"), a.Predicted/a.Actual, a.N, a.Over))
		case strings.HasPrefix(key, "return:") && a.Predicted > 0:
			parts = append(parts, fmt.Sprintf("%s stops gave back %.0f%% of what was counted (n=%d)",
				strings.TrimPrefix(key, "return:"), 100*a.Actual/a.Predicted, a.N))
		case strings.HasPrefix(key, "predict:"):
			parts = append(parts, fmt.Sprintf("%s predicted ahead came %d/%d (%.0f%%)",
				strings.TrimPrefix(key, "predict:"), int(a.Actual), a.N, 100*a.Actual/float64(a.N)))
		case key == "admission":
			parts = append(parts, fmt.Sprintf("grants followed by heavy swapping %d/%d", a.Under, a.N))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, " · ")
}
