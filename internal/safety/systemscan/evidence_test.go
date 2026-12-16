package systemscan

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

func TestFindingEvidenceMapsOnlyUniqueOriginalText(t *testing.T) {
	for _, tc := range []struct {
		name, raw, match, mapping string
		kind                      ArtifactKind
		line, endLine             int
	}{
		{"original", "heading\nreview this instruction\nfooter", "review this instruction", "source", Instruction, 2, 2},
		{"trailing newline", "heading\nreview this instruction\nfooter", "review this instruction\n", "source", Instruction, 2, 2},
		{"multiple lines", "heading\nreview this\ninstruction\nfooter", "review this\ninstruction\n", "source", Instruction, 2, 3},
		{"repeated", "same\nsame", "same", "extracted", Instruction, 0, 0},
		{"normalized", "ＡＢＣ", "ABC", "normalized", Skill, 0, 0},
		{"config", "run something", "something", "extracted", HookCommand, 0, 0},
		{"missing", "some text", "", "unavailable", Skill, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := findingEvidence(artifact{kind: tc.kind, content: tc.raw}, atr.Match{Text: tc.match, OriginalText: tc.mapping != "normalized", Start: 999, End: 1000})
			if got.Mapping != tc.mapping || got.Line != tc.line || got.EndLine != tc.endLine {
				t.Fatalf("mapping = %s, lines = %d–%d", got.Mapping, got.Line, got.EndLine)
			}
		})
	}
}

func TestReportEvidenceRetainsRedactionAndTruncation(t *testing.T) {
	secret := strings.Repeat("a1B2c3D4", 5)
	evidence := &Evidence{Mapping: "extracted", Excerpt: "api_key=" + secret + " " + strings.Repeat("context ", 100)}
	r := Result{Findings: []Finding{{Kind: Instruction, RuleID: "example", Title: "Example", Severity: "high", Evidence: evidence,
		Locations: []Location{{Provider: provider.Codex, Scope: "user", Label: "AGENTS.md"}}}}, Scope: Scope{Limits: DefaultLimits()}}
	if err := r.prepareDetails(); err != nil {
		t.Fatal(err)
	}
	if !evidence.Redacted || !evidence.Truncated || strings.Contains(evidence.Excerpt, secret) || len(evidence.Excerpt) > maxExcerptBytes {
		t.Fatal("report lost redaction or truncation metadata")
	}
}

func TestFindingEvidenceRedactsBeforeExcerptAndBoundsOutput(t *testing.T) {
	value := strings.Repeat("a1B2c3D4", 5)
	raw := "Review this instruction; api_key=" + value
	got := findingEvidence(artifact{kind: Instruction, content: raw}, atr.Match{Text: "Review this instruction", OriginalText: true})
	if !got.Redacted || strings.Contains(got.Excerpt, value) || !strings.Contains(got.Excerpt, "Review this instruction") {
		t.Fatal("expected safe context retaining the non-secret match")
	}
	hidden := findingEvidence(artifact{kind: Instruction, content: raw}, atr.Match{Text: value[5:20], OriginalText: true})
	if !hidden.Redacted || hidden.Excerpt != "" {
		t.Fatal("partial credential match escaped")
	}
	long := strings.Repeat("界", 500)
	bounded := findingEvidence(artifact{kind: Skill, content: long}, atr.Match{Text: long, OriginalText: true})
	if !bounded.Truncated || len(bounded.Excerpt) > maxExcerptBytes {
		t.Fatal("excerpt not bounded")
	}
	if path, hidden := localPath("/tmp/" + string(rune(0x202e)) + "source"); path != "" || !hidden {
		t.Fatal("unsafe path rendered")
	}
}

func TestNormalizedEvidenceDoesNotBorrowLiteralSourceLine(t *testing.T) {
	got := findingEvidence(artifact{kind: Skill, content: "ＡＢＣ\nABC"}, atr.Match{Text: "ABC"})
	if got.Line != 0 || got.Mapping != "normalized" {
		t.Fatal("normalized match acquired a source line")
	}
	value := strings.Repeat("a1B2c3D4", 5)
	got = findingEvidence(artifact{kind: Skill, content: "encoded input"}, atr.Match{Text: "api_key=" + value})
	if !got.Redacted || strings.Contains(got.Excerpt, value) {
		t.Fatal("normalized redaction metadata or output incorrect")
	}
}
