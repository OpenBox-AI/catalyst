package atr

import (
	"slices"
	"strings"
	"testing"
)

// The overlay stays a short list of block-eligible rules that back up
// specific vendored detections; it is not a second rule corpus.
func TestOverlayRulesStaySmallAndBlocking(t *testing.T) {
	overlay, err := LoadOverlay()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(overlay.Rules); n == 0 || n > 4 {
		t.Fatalf("%d overlay rules; the overlay backs up individual true positives and stays small", n)
	}
	runtime, err := LoadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range runtime.Rules {
		if strings.HasPrefix(rule.ID, OverlayIDPrefix) || rule.Source == OverlaySource {
			t.Fatalf("vendored rule %s carries the overlay marker", rule.ID)
		}
	}
	merged, err := LoadRuntimeWithOverlay()
	if err != nil {
		t.Fatal(err)
	}
	if len(merged.Rules) != len(runtime.Rules)+len(overlay.Rules) || merged.Tag != RuntimeTag {
		t.Fatalf("merged corpus has %d rules at %s, want %d at %s", len(merged.Rules), merged.Tag, len(runtime.Rules)+len(overlay.Rules), RuntimeTag)
	}
	engine := New(merged, Options{})
	for _, rule := range overlay.Rules {
		if !rule.BlockEligible() || rule.Severity != "critical" || !strings.HasPrefix(rule.ID, OverlayIDPrefix) || rule.Source != OverlaySource {
			t.Errorf("overlay rule %s: actions %v, severity %s, source %q", rule.ID, rule.ResponseActions, rule.Severity, rule.Source)
		}
		backed := runtime.Rule(rule.Tags["backs_up"])
		if backed == nil {
			backed = runtime.Rule(backsUp(t, rule))
		}
		if backed == nil || backed.BlockEligible() || backed.Severity != rule.Severity {
			t.Errorf("overlay rule %s must back up a demoted vendored rule of the same severity", rule.ID)
		}
		if _, gap, ok := engine.RuleLane(rule.ID); !ok || gap {
			t.Errorf("overlay rule %s does not compile cleanly", rule.ID)
		}
	}
}

func backsUp(t *testing.T, rule *Rule) string {
	t.Helper()
	raw, err := overlayFS.ReadFile(rule.File)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if id, ok := strings.CutPrefix(line, "backs_up: "); ok {
			return strings.TrimSpace(id)
		}
	}
	return ""
}

// Every declared case gives the expected result on the native hook's
// builtin surface, and a true positive is a DENY.
func TestOverlayTestCases(t *testing.T) {
	merged, err := LoadRuntimeWithOverlay()
	if err != nil {
		t.Fatal(err)
	}
	engine := New(merged, Options{})
	overlay, err := LoadOverlay()
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range overlay.Rules {
		positives, negatives := 0, 0
		for _, tc := range rule.TestCases {
			input := tc.Case.Get("input").Str()
			if input == "" {
				t.Fatalf("%s %s has no input", rule.ID, tc.ID)
			}
			scan := engine.ScanRuntimeCheckpoint(t.Context(), CheckpointToolCall, "command", []Block{{Field: "tool_args", Text: "command input: " + input}}, false, nil)
			fired := slices.ContainsFunc(scan.Matches, func(m Match) bool { return m.RuleID == rule.ID && !m.Unavailable })
			if fired != tc.Expected {
				t.Errorf("%s %s fired=%t, want %t: %q", rule.ID, tc.ID, fired, tc.Expected, input)
			}
			if tc.Expected {
				positives++
				if got := RuntimeVerdict(scan.Matches, engine.Rule, true, scan.Segmented); got != VerdictDeny {
					t.Errorf("%s %s verdict %s, want DENY", rule.ID, tc.ID, got)
				}
			} else {
				negatives++
			}
		}
		if positives == 0 || negatives == 0 {
			t.Errorf("%s needs true positives and benign negatives, has %d and %d", rule.ID, positives, negatives)
		}
	}
}
