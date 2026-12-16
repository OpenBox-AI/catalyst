package rulefile

import "testing"

func TestInvalidMCPSelectorRejected(t *testing.T) {
	for _, selector := range []string{
		"null", "[]", "{}",
		"{version: 2, server: fixture, operation: read}",
		"{version: 1, server: fixture}",
		"{version: 1, server: fixture, operation: '*'}",
		"{version: 1, server: bad__name, operation: read}",
		"{version: 1, server: fixture, operation: read, annotation: true}",
	} {
		raw := "version: 2\nrules:\n  - id: explicit\n    text: Check operation\n    scope: { selector: " + selector + " }\n"
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("accepted %s", selector)
		}
	}
}

func TestTypedReviewRequiresCompatibleResponse(t *testing.T) {
	for _, action := range []string{"warn", "approve", "block", "acknowledge"} {
		raw := "version: 2\nrules:\n  - id: payment\n    text: Review transfers\n    on_violation: " + action + "\n    scope: { selector: { version: 2, server: fixture, operation: transfer_funds, review_above_pence: 100000 } }\n"
		_, err := Parse([]byte(raw))
		if (err == nil) != (action == "acknowledge") {
			t.Errorf("response %s: %v", action, err)
		}
	}
}

func TestTransferHasNoFileScope(t *testing.T) {
	const raw = "version: 2\nrules:\n  - id: payment\n    text: Review transfers\n    scope: { paths: [private], selector: { version: 2, server: fixture, operation: transfer_funds, review_above_pence: 100000 } }\n"
	if _, err := Parse([]byte(raw)); err == nil {
		t.Fatal("accepted a file filter for a transfer")
	}
}
