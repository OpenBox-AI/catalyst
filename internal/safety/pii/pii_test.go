package pii

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

func fakeFP(kind, match string) (string, string, error) { return kind + "|" + match, "k", nil }

func prompt(s string) check.Input {
	return check.Input{Checkpoint: check.CheckpointAIRequest, Prompt: s}
}

func TestPII_Detectors(t *testing.T) {
	c := &Check{Fingerprint: fakeFP}
	rows := []struct {
		rule, positive, negative string
		grade                    check.Grade
	}{
		{"personal_data/email", "mail alice.smith@company.io today", "mail bob@example.com or noreply@company.io or git@github.com:org/repo.git", check.GradeInferred},
		{"personal_data/phone", "call +14155552671 or later", "order 4155552671 shipped", check.GradeInferred},
		{"personal_data/us-ssn", "ssn 123-45-6789 on file", "ids 000-12-3456 666-12-3456 912-12-3456 123-00-4567 123-45-0000", check.GradeInferred},
		{"personal_data/iban", "pay GB82 WEST 1234 5698 7654 32 now", "ref GB82WEST12345698765433 bad checksum", check.GradeProven},
		{"personal_data/card-number", "card 4111 1111 1111 1111 exp", "num 4111111111111112 and 1234567812345670", check.GradeProven},
	}
	for _, row := range rows {
		t.Run(row.rule+"/positive", func(t *testing.T) {
			got := c.Evaluate(context.Background(), prompt(row.positive))
			if len(got) != 1 || got[0].Rule != row.rule || got[0].Grade != row.grade || got[0].Severity != check.SeverityMedium || got[0].Path != "prompt" {
				t.Fatalf("got %+v", got)
			}
		})
		t.Run(row.rule+"/negative", func(t *testing.T) {
			if got := c.Evaluate(context.Background(), prompt(row.negative)); len(got) != 0 {
				t.Fatalf("got %+v", got)
			}
		})
	}
	// Tool-call string values are read too; the NANP form needs separators.
	raw, _ := json.Marshal(map[string]any{"to": "(415) 555-2671", "body": strings.Repeat("x", 10)})
	got := c.Evaluate(context.Background(), check.Input{Checkpoint: check.CheckpointToolCall, Tool: "mcp__sms__send", Kind: check.KindMCP, Input: raw})
	if len(got) != 1 || got[0].Rule != "personal_data/phone" || got[0].Path != "tool_input.to" {
		t.Fatalf("tool call: %+v", got)
	}
}

func TestLuhn_Vectors(t *testing.T) {
	for _, n := range []string{"4111111111111111", "5555555555554444", "378282246310005", "6011111111111117", "2221000000000009", "79927398713"} {
		if !luhn(n) {
			t.Errorf("%s should pass", n)
		}
	}
	for _, n := range []string{"4111111111111112", "79927398710", "1234567812345678", ""} {
		if luhn(n) {
			t.Errorf("%s should fail", n)
		}
	}
	for n, want := range map[string]bool{"4111111111111111": true, "5555555555554444": true, "2221000000000009": true, "378282246310005": true,
		"6011111111111117": true, "6500000000000002": true, "1234567812345670": false, "7000000000000000": false} {
		if got := cardIIN(n); got != want {
			t.Errorf("IIN %s: got %v", n, got)
		}
	}
}

func TestIBAN_Vectors(t *testing.T) {
	for _, s := range []string{"GB82WEST12345698765432", "DE89370400440532013000", "FR1420041010050500013M02606", "NL91ABNA0417164300", "CH9300762011623852957"} {
		if !validIBAN(s) {
			t.Errorf("%s should be valid", s)
		}
	}
	for _, s := range []string{"GB82WEST12345698765433", "DE8937040044053201300", "XX82WEST12345698765432", "GB82WEST1234569876543!", ""} {
		if validIBAN(s) {
			t.Errorf("%s should be invalid", s)
		}
	}
}

// Redact replaces exactly the values Evaluate reports and keeps the text
// around them; values Evaluate rejects are kept.
func TestRedactReplacesOnlyTheMatchedValues(t *testing.T) {
	const marker = "[redacted personal data]"
	for _, row := range []struct{ in, want string }{
		{"mail alice.smith@company.io today", "mail " + marker + " today"},
		{"alice.smith@company.io", marker},
		{"call +14155552671 or (415) 555-2671", "call " + marker + " or " + marker},
		{"ssn 123-45-6789 on file", "ssn " + marker + " on file"},
		{"pay GB82 WEST 1234 5698 7654 32 now", "pay " + marker + " now"},
		{"card 4111 1111 1111 1111 exp", "card " + marker + " exp"},
		{"mail bob@example.com and git@github.com:org/repo.git", "mail bob@example.com and git@github.com:org/repo.git"},
	} {
		got, changed := Redact(row.in, marker)
		if got != row.want || changed != (row.in != row.want) {
			t.Errorf("Redact(%q) = %q, %v; want %q", row.in, got, changed, row.want)
		}
		if changed && len((&Check{Fingerprint: fakeFP}).Evaluate(context.Background(), prompt(got))) != 0 {
			t.Errorf("Redact(%q) left personal data in %q", row.in, got)
		}
	}
}
