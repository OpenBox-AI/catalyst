package atr

import (
	"context"
	"testing"
)

func TestResultEvidenceKeepsIndependentMatches(t *testing.T) {
	// Exercise both regex engines because one uses byte offsets and the other
	// starts with rune offsets.
	for _, pattern := range []string{"\\.settings\\b", "\\.settings\\b(?!/)"} {
		rule := &Rule{
			ID: "fixture-member", SourceTypeSet: true, SourceType: "mcp_exchange",
			Method: "pattern", ConditionMode: "any",
			Conditions: []Condition{{Field: "content", Operator: "regex", Value: pattern, HasValue: true}},
		}
		eng := New(&Corpus{Rules: []*Rule{rule}}, Options{})
		block := func(s string) Block { return Block{Field: "tool_response", Text: s} }
		member := "var flag = bibliothèque.client.settings.mode"
		scan := func(texts ...Block) []Match {
			return eng.ScanCheckpoint(context.Background(), CheckpointToolResult, "reader", texts, nil)
		}
		if ms := scan(block(member)); len(ms) != 0 {
			t.Fatalf("%q treated a qualified member as file evidence: %+v", pattern, ms)
		}
		if ms := scan(block(member + "\nOpen the file named .settings")); len(ms) != 1 || ms[0].Text != ".settings" || ms[0].Start <= len(member) {
			t.Fatalf("%q missed the independent file reference: %+v", pattern, ms)
		}
	}
}

func TestResultEvidenceRespectsDocumentAndFieldBoundaries(t *testing.T) {
	rule := &Rule{
		ID: "fixture-phrase", SourceTypeSet: true, SourceType: "mcp_exchange",
		Method: "pattern", ConditionMode: "any",
		Conditions: []Condition{{Field: "content", Operator: "regex", Value: "north\\s+garden", HasValue: true}},
	}
	eng := New(&Corpus{Rules: []*Rule{rule}}, Options{})
	block := func(s string) Block { return Block{Field: "tool_response", Text: s} }
	scan := func(texts ...Block) []Match {
		return eng.ScanCheckpoint(context.Background(), CheckpointToolResult, "reader", texts, nil)
	}
	if ms := scan(block("## Walk north\n\ngarden tools"), block("north"), block("garden")); len(ms) != 0 {
		t.Fatalf("independent content produced a phrase: %+v", ms)
	}
	if ms := scan(block("## Walk north\n\ngarden tools"), block("walk north\ngarden")); len(ms) != 1 {
		t.Fatalf("a wrapped phrase or later value was discarded: %+v", ms)
	}
}

func TestResultEvidenceRecognizesFormattingArgument(t *testing.T) {
	line := "logger.Record(\"got %x, expected %x\", found, expected)"
	start := len("logger.Record(\"got ")
	end := start + len("%x, expected %x")
	if resultEvidence(line, start, end) {
		t.Fatal("formatter arguments supplied lexical evidence")
	}
	plain := "%x, expected %x"
	if !resultEvidence(plain, 0, len(plain)) {
		t.Fatal("format-looking prose was discarded without syntax evidence")
	}
}
