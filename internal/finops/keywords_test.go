package finops

import "testing"

func TestKeywordType(t *testing.T) {
	for _, tc := range []struct {
		label, text, want string
	}{
		{"", "Fix login crash", "bugfix"},
		{"", "the app CRASHES on start", "bugfix"},
		{"", "Add tests for the crash", "bugfix"}, // a specific type beats generic verbs
		{"", "Add a search box", "feature"},
		{"", "implement export support", "feature"},
		{"", "update the README", "docs"},
		{"", "explain how sessions bind", "docs"},
		{"", "raise test coverage", "test"},
		{"", "rename the store package", "refactor"},
		{"", "clean up the worker", "refactor"},
		{"", "clean-up the worker", "refactor"},
		{"", "format the css", "style"},
		{"", "prefix the keys", ""}, // whole words only
		{"", "the login page", ""},
		{"", "", ""},
		{"test-harness", "test-harness work, Nov 21, 3:04 PM", ""}, // project words are not keywords
		{"test-harness", "Add a flag to test-harness", "feature"},
	} {
		if got := keywordType(tc.label, tc.text); got != tc.want {
			t.Errorf("keywordType(%q, %q) = %q, want %q", tc.label, tc.text, got, tc.want)
		}
	}
}

func TestKeywordActivity(t *testing.T) {
	for _, tc := range []struct {
		text, want string
	}{
		{"why does the login fail", "investigate"},
		{"look into the slow query", "investigate"},
		{"debug the worker", "investigate"},
		{"run the tests", "test"},
		{"write the readme", "document"},
		{"review the diff", "review"},
		{"revert the last change", "rework"},
		{"try it again but debug first", "rework"}, // redoing work is named first
		{"Fix login crash", ""},
		{"lookinto nothing", ""},
	} {
		if got := keywordActivity("", tc.text); got != tc.want {
			t.Errorf("keywordActivity(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
	if got := keywordActivity("", "nothing here", "why is it slow"); got != "investigate" {
		t.Errorf("second text ignored: %q", got)
	}
}

func TestTypeActivityAndLabelSets(t *testing.T) {
	for typ, want := range map[string]string{"feature": "implement", "bugfix": "implement", "refactor": "implement", "style": "implement", "docs": "document", "test": "test", "other": "", "unknown": "", "": ""} {
		if got := typeActivity(typ); got != want {
			t.Errorf("typeActivity(%q) = %q, want %q", typ, got, want)
		}
	}
	for _, a := range []string{"unknown", "mixed", AggregatedGroup, ""} {
		if labelledActivity(a) {
			t.Errorf("%q counted as labelled", a)
		}
	}
	for _, typ := range []string{"other", "unknown", ""} {
		if labelledType(typ) {
			t.Errorf("%q counted as a type", typ)
		}
	}
}

// Keyword labelling reads a job's prompt only when capture permitted it.
func TestGatedPromptReadsOnlyCapturePermittedText(t *testing.T) {
	if got := gatedPrompt(Job{Context: "fix it", EvidencePolicy: "capture_permitted_nonprivate"}); got != "fix it" {
		t.Fatalf("permitted prompt %q", got)
	}
	for _, policy := range []string{"", "metadata_only", "capture_permitted_private"} {
		if got := gatedPrompt(Job{Context: "fix it", EvidencePolicy: policy}); got != "" {
			t.Fatalf("policy %q read %q", policy, got)
		}
	}
}
