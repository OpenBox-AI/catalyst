package secrets

import (
	"context"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// designKey is a design tool's file key as it appears in a share URL: 22
// random-looking characters, which gitleaks' generic rule reads as a
// credential when it is the value of a field whose name holds "key".
var designKey = "aZ3kP9mQ2" + "wR7tY5uB8nC1v"

func mcpCall(args map[string]string) check.Input {
	return tool("mcp__design__create_session", args)
}

// TestToolCallGenericMatchIsInferred: the generic rule's match on an MCP
// call is graded inferred, so the gate notes it and never blocks on it.
func TestToolCallGenericMatchIsInferred(t *testing.T) {
	got := (&ToolCallCheck{Fingerprint: fakeFP}).Evaluate(context.Background(),
		mcpCall(map[string]string{"fileKey": designKey, "description": "Review the onboarding frames"}))
	if len(got) == 0 {
		t.Fatal("the generic rule did not match the file key; this test asserts nothing")
	}
	for _, r := range got {
		if r.Grade != check.GradeInferred {
			t.Errorf("%s graded %s, want inferred", r.Rule, r.Grade)
		}
	}
}

// TestToolCallDropsAGenericMatchSeenInAURL: an inferred match whose value
// the session showed in a URL is not reported; one it did not is; a format
// match is reported whatever the session says, and is never asked about.
func TestToolCallDropsAGenericMatchSeenInAURL(t *testing.T) {
	var asked []string
	seenAll := WithURLSeen(context.Background(), func(v string) bool { asked = append(asked, v); return true })
	in := mcpCall(map[string]string{"fileKey": designKey})
	if got := (&ToolCallCheck{Fingerprint: fakeFP}).Evaluate(seenAll, in); len(got) != 0 {
		t.Errorf("a generic match of a value seen in a URL was reported: %+v", got)
	}
	if len(asked) == 0 || asked[0] != designKey {
		t.Errorf("the check asked about %q, want the matched value", asked)
	}

	seenNone := WithURLSeen(context.Background(), func(string) bool { return false })
	if got := (&ToolCallCheck{Fingerprint: fakeFP}).Evaluate(seenNone, in); len(got) == 0 {
		t.Error("a generic match whose value no URL showed was dropped")
	}

	asked = nil
	got := (&ToolCallCheck{Fingerprint: fakeFP}).Evaluate(seenAll, mcpCall(map[string]string{"text": "deploy with " + githubToken}))
	if len(got) != 1 || got[0].Grade != check.GradeProven || got[0].Rule != CheckToolCall+"/github_token" {
		t.Errorf("a format match was not reported as proven: %+v", got)
	}
	if len(asked) != 0 {
		t.Errorf("a format match asked whether its value was seen in a URL: %q", asked)
	}

	// The same holds for a shell command.
	if got := (&ToolCallCheck{Fingerprint: fakeFP}).Evaluate(seenAll, bash("curl -H 'Authorization: token "+githubToken+"' https://api.example.invalid")); len(got) == 0 {
		t.Error("a GitHub token on a shell command was not reported")
	}
}
