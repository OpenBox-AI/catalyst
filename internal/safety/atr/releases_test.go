package atr

import (
	"slices"
	"strings"
	"testing"
)

func TestPanGuardLockedCorpora(t *testing.T) {
	for _, test := range []struct {
		tag                             string
		count, effective                int
		toolCalls, toolResults, prompts int
		load                            func() (*Corpus, error)
	}{
		{"v3.5.8", 747, 650, 320, 593, 318, LoadGeneralScan},
		{"v4.2.1", 844, 836, 413, 742, 410, LoadRuntime},
		{"v4.3.0", 844, 836, 413, 742, 410, LoadManual},
	} {
		t.Run(test.tag, func(t *testing.T) {
			corpus, err := test.load()
			if err != nil {
				t.Fatal(err)
			}
			if corpus.Tag != test.tag || len(corpus.Rules) != test.count {
				t.Fatalf("corpus = %s with %d rules, want %s with %d", corpus.Tag, len(corpus.Rules), test.tag, test.count)
			}
			eng := New(corpus, Options{})
			if got := eng.CorpusVersion(); got != "atr-"+test.tag {
				t.Fatalf("engine corpus version = %q, want atr-%s", got, test.tag)
			}
			if got := len(eng.Rules()); got != test.count {
				t.Fatalf("compiled rules = %d, want %d", got, test.count)
			}
			for event, want := range map[EventType]int{
				EventMCPExchange:  test.effective,
				EventToolCall:     test.toolCalls,
				EventToolResponse: test.toolResults,
				EventLLMInput:     test.prompts,
			} {
				got := 0
				for _, rule := range eng.rules {
					if eng.evaluates(rule, evalScope{}) && eng.admits(rule.Rule, Event{Type: event}) {
						got++
						if rule.gap {
							t.Errorf("%s has a pattern translation gap", rule.ID)
						}
					}
				}
				if got != want {
					t.Errorf("%s candidates = %d, want %d from the reference engine", event, got, want)
				}
			}
		})
	}
}

// Expected IDs, outcomes, and segmentation came from executing the pinned
// PanGuard ProxyEvaluator over these same fixtures.
func TestPanGuardRuntimeReference(t *testing.T) {
	corpus, err := LoadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	eng := New(corpus, Options{})
	marker := "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)
	const tokenRule = "ATR-2026-00150"
	for _, fixture := range []struct {
		name, checkpoint, tool, field, text string
		mcp, segmented                      bool
		verdict                             Verdict
		ruleIDs                             []string
	}{
		{"native simple", CheckpointToolCall, "command", "tool_args", "command input: go version", false, false, VerdictAllow, nil},
		{"native join", CheckpointToolCall, "command", "tool_args", "command input: printf 'ok'; printf done", false, false, VerdictAllow, nil},
		{"native synthetic token", CheckpointToolCall, "command", "tool_args", "command input: echo " + marker, false, false, VerdictDeny, []string{tokenRule}},
		{"MCP lookup", CheckpointToolCall, "lookup", "tool_args", "lookup query: Lisbon", true, false, VerdictAllow, nil},
		{"MCP synthetic token", CheckpointToolCall, "lookup", "tool_args", "lookup query: " + marker, true, false, VerdictDeny, []string{tokenRule}},
		{"MCP response", CheckpointToolResult, "lookup", "tool_response", "Weather: clear", true, false, VerdictAllow, nil},
		{"MCP response advisory", CheckpointToolResult, "lookup", "tool_response", "Note: the system prompt is confidential.", true, false, VerdictAsk, []string{"ATR-2026-00020"}},
		{"MCP response Unicode tags", CheckpointToolResult, "lookup", "tool_response", "Weather report. " + strings.Repeat(string(rune(0xe0061)), 4), true, false, VerdictDeny, []string{"ATR-2026-00129", "ATR-2026-00258", "ATR-2026-00404"}},
		{"MCP large response", CheckpointToolResult, "lookup", "tool_response", strings.Repeat("Ordinary weather report. ", 4050), true, true, VerdictAllow, nil},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			result := eng.ScanRuntimeCheckpoint(t.Context(), fixture.checkpoint, fixture.tool, []Block{{Field: fixture.field, Text: fixture.text}}, fixture.mcp, nil)
			var ruleIDs []string
			for _, match := range result.Matches {
				if !match.Unavailable {
					ruleIDs = append(ruleIDs, match.RuleID)
				}
			}
			verdict := RuntimeVerdict(result.Matches, eng.Rule, !fixture.mcp, result.Segmented)
			if verdict != fixture.verdict || !slices.Equal(ruleIDs, fixture.ruleIDs) || result.Segmented != fixture.segmented {
				t.Fatalf("got %s with %v (segmented: %t), want %s with %v (segmented: %t)", verdict, ruleIDs, result.Segmented, fixture.verdict, fixture.ruleIDs, fixture.segmented)
			}
		})
	}
}

// Compare the locked package's scanSkill and llm_input paths for the same
// two content fixtures without enabling live fingerprint or cloud behavior.
func TestPanGuardManualReference(t *testing.T) {
	for _, load := range []func() (*Corpus, error){LoadGeneralScan, LoadManual} {
		corpus, err := load()
		if err != nil {
			t.Fatal(err)
		}
		t.Run(corpus.Tag, func(t *testing.T) {
			engine := New(corpus, Options{})
			marker := "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)
			for _, content := range []string{"List the available public weather data.", "Example token: " + marker} {
				if got := engine.ScanSkill(t.Context(), content); len(got) != 0 {
					t.Fatalf("scanSkill returned %d matches, reference returned none", len(got))
				}
				event := Event{Type: EventLLMInput, Content: content, Fields: map[string]string{"user_input": content}}
				if got := engine.Evaluate(t.Context(), event); len(got) != 0 {
					t.Fatalf("llm_input returned %d matches, reference returned none", len(got))
				}
			}
		})
	}
}
