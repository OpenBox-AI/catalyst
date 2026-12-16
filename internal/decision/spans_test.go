package decision

import (
	"strings"
	"testing"
)

// Fixtures are built from fragments at run time, so no file in the repo
// holds a secret-shaped line for a local redactor to rewrite.
var (
	spanToken  = "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)
	spanAssign = "pass" + "word"
	spanValue  = "hunter2" + "hunter2"
)

func TestCategoryGrade(t *testing.T) {
	// Positional pairs: a keyed literal of a category ending in a credential
	// word reads to the local redactor as an assignment.
	for _, c := range []struct{ cat, want string }{
		{"secret_assignment", GradeInferred},
		{"entropy", GradeInferred},
		{"github" + "_token", GradeProven},
		{"private_key", GradeProven},
		{"aws_secret_key", GradeProven},
		{"generic-api" + "-key", GradeInferred},
		{"github" + "-pat", GradeProven},
		{"jwt", GradeProven},
	} {
		if got := CategoryGrade(c.cat); got != c.want {
			t.Errorf("CategoryGrade(%q) = %q, want %q", c.cat, got, c.want)
		}
	}
}

func TestSpansLocateEveryValue(t *testing.T) {
	text := "push with " + spanToken + "\n" + spanAssign + "=" + spanValue + "\n"
	red, cats, changed := NewRedactor().RedactText(text)
	if !changed {
		t.Fatal("nothing redacted")
	}
	spans := Spans(text, red, cats)
	got := map[string]Span{}
	for _, s := range spans {
		if !s.Located {
			t.Fatalf("unlocated span %+v", s)
		}
		got[s.Category] = s
	}
	if s := got["github_token"]; text[s.Start:s.End] != spanToken || s.Grade != GradeProven {
		t.Errorf("token span = %+v", s)
	}
	if s := got["secret_assignment"]; text[s.Start:s.End] != spanValue || s.Grade != GradeInferred {
		t.Errorf("assignment span = %+v", s)
	}
}

func TestRewriteKeepsOnlyAcceptedValues(t *testing.T) {
	text := "push with " + spanToken + "\n" + spanAssign + "=" + spanValue + "\n"
	red, cats, _ := NewRedactor().RedactText(text)
	proven := func(s Span) bool { return s.Grade == GradeProven }

	out := Rewrite(text, red, cats, proven)
	want := "push with " + Placeholder("github_token") + "\n" + spanAssign + "=" + spanValue + "\n"
	if out != want {
		t.Fatalf("Rewrite(proven) =\n%q\nwant\n%q", out, want)
	}
	if out := Rewrite(text, red, cats, func(Span) bool { return true }); out != red {
		t.Errorf("Rewrite(all) = %q, want the full redaction %q", out, red)
	}
	if out := Rewrite(text, red, cats, func(Span) bool { return false }); out != text {
		t.Errorf("Rewrite(none) = %q, want the original", out)
	}
	// Nothing proven: the original comes back byte for byte.
	only := spanAssign + "=" + spanValue
	red, cats, _ = NewRedactor().RedactText(only)
	if out := Rewrite(only, red, cats, proven); out != only {
		t.Errorf("an inferred-only body was rewritten: %q", out)
	}
}

// A redaction that does not align with the text (not its own pass) leaves
// the value it cannot locate, and everything after it, as redacted: the
// rewrite never guesses the original.
func TestRewriteNeverGuesses(t *testing.T) {
	ph := Placeholder("secret_assignment")
	redacted := "a " + ph + " b " + ph + " c"
	cats := []string{"secret_assignment"}
	if out := Rewrite("something else entirely", redacted, cats, func(Span) bool { return false }); out != redacted {
		t.Errorf("unaligned rewrite = %q, want the redaction unchanged", out)
	}
	spans := Spans("something else entirely", redacted, cats)
	if len(spans) != 1 || spans[0].Located || spans[0].Grade != GradeUnknown {
		t.Errorf("unaligned spans = %+v, want one unlocated unknown span", spans)
	}
	// A placeholder the original already held is text, not a value.
	text := "keep " + ph + " as is"
	if spans := Spans(text, text, cats); len(spans) != 0 {
		t.Errorf("a literal placeholder became a span: %+v", spans)
	}
	// The original ending before a value is unlocated, not a panic.
	if spans := Spans("a ", "a "+ph+" tail", cats); len(spans) != 1 || spans[0].Located {
		t.Errorf("short original spans = %+v", spans)
	}
}
