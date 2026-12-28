package hookflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func relevanceGoal(text string) adjudicationItem {
	return adjudicationItem{rule: constraints.ActiveRule{UID: constraints.GoalItemID, Source: "goal"}, input: lms.AdjudicationItem{Criterion: text, Kind: "goal"}}
}

func TestQuestionOrder(t *testing.T) {
	scoped := scriptedItems("Write short comments.", "Leave these files alone.")
	scoped[1].rule.Scope = []string{"services/billing/**"}
	for name, tc := range map[string]struct {
		action string
		effect *alwaysAskItem
		items  []adjudicationItem
		want   []int
	}{
		"no items":                     {"Bash ls", nil, nil, []int{}},
		"the goal is first":            {"Bash rm notes.md", nil, append(scriptedItems("Never remove notes."), relevanceGoal("Write the report.")), []int{1, 0}},
		"the goal without a match":     {"", nil, append(scriptedItems("a", "b"), relevanceGoal("")), []int{2, 0, 1}},
		"ties keep the order":          {"Bash make lint", nil, scriptedItems("Use tabs.", "Prefer short names.", "Keep it simple."), []int{0, 1, 2}},
		"the closest rule":             {"Bash npm install dayjs", nil, scriptedItems("Use tabs.", "Never use npm here.", "Ask before you install npm packages."), []int{2, 1, 0}},
		"word endings":                 {"Bash delete fixtures", nil, scriptedItems("Use tabs.", "Avoid deleting a fixture."), []int{1, 0}},
		"parts of a name":              {"Edit orderTotal", nil, scriptedItems("Use tabs.", "The order_total column is frozen."), []int{1, 0}},
		"the paths of a rule":          {"Edit services/billing/total.go", nil, scoped, []int{1, 0}},
		"the words of the effect":      {"Bash npm publish", publishes, scriptedItems("Use tabs.", "Never deploy on a Friday."), []int{1, 0}},
		"no effect, no shared word":    {"Bash npm publish", nil, scriptedItems("Use tabs.", "Never deploy on a Friday."), []int{0, 1}},
		"text in another language":     {"Bash xóa thư mục báo cáo", nil, scriptedItems("Use tabs.", "Không xóa báo cáo.", "ファイルを削除しないでください"), []int{1, 0, 2}},
		"empty rules":                  {"Bash rm notes.md", nil, scriptedItems("", "", "Keep my notes."), []int{2, 0, 1}},
		"a long action":                {strings.Repeat("word ", 20000) + "notes", nil, scriptedItems("Use tabs.", "Keep my notes."), []int{1, 0}},
		"invalid text":                 {"Bash \xff\xfe notes", nil, scriptedItems("\xff", "Keep my notes."), []int{1, 0}},
		"common words are no reason":   {"Bash you do not want this", nil, scriptedItems("Use tabs.", "Do not do this when you can."), []int{0, 1}},
		"a rare word beats a frequent": {"Bash test parser", nil, scriptedItems("Run the test.", "A test is short.", "Leave the parser."), []int{2, 0, 1}},
	} {
		if got := questionOrder(tc.action, tc.effect, tc.items); !slices.Equal(got, tc.want) {
			t.Errorf("%s: order %v, want %v", name, got, tc.want)
		}
	}
}

// Every item is asked exactly once, whatever its score, and the same input
// always gives the same order.
func TestQuestionOrderKeepsEveryItem(t *testing.T) {
	var criteria []string
	for i := range 40 {
		criteria = append(criteria, fmt.Sprintf("Do not change file%d in the reports folder, ask first about part %d.", i%7, i))
	}
	items := append(scriptedItems(criteria...), relevanceGoal("Fix the reports."))
	first := questionOrder("Edit report/file3.go", cannotBeUndone, items)
	seen := slices.Sorted(slices.Values(first))
	for i := range items {
		if len(seen) != len(items) || seen[i] != i {
			t.Fatalf("the order does not hold each item once: %v", first)
		}
	}
	for range 20 {
		if again := questionOrder("Edit report/file3.go", cannotBeUndone, items); !slices.Equal(first, again) {
			t.Fatalf("the order changed: %v then %v", first, again)
		}
	}
}

func BenchmarkQuestionOrder(b *testing.B) {
	var criteria []string
	for i := range 40 {
		criteria = append(criteria, fmt.Sprintf("Ask me before you change the public interface of service %d, delete its test fixtures or publish a package from it, because other teams use them.", i))
	}
	items := append(scriptedItems(criteria...), relevanceGoal("Fix the flaky retry test."))
	action := "Proposed file change: edit \"services/orders/retry.go\" (coverage: full).\nText added:\n" + strings.Repeat("if err := publishOrder(ctx, item); err != nil { return fmt.Errorf(\"retry: %w\", err) }\n", 70)
	b.ReportAllocs()
	for b.Loop() {
		questionOrder(action, publishes, items)
	}
}
