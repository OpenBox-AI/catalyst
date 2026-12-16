package timeline

import "testing"

// A call that went on having broken a warn rule is shown as warned, with the
// rule's warning as its reason, even though the policy gate allowed it.
func TestTimelineWarnRuleShowsTheCallAsWarned(t *testing.T) {
	const reason = `Rule "no-secrets" was broken: secrets/key.txt`
	a := projectForTest(t,
		toolRecord("claude-code", "call", "pre", "succeeded"),
		governanceRecord("call", "pre", "per_call", "warn", reason, 1),
		governanceRecord("call", "pre", "evaluate", "ALLOW", "", 2),
	)
	if len(a) != 1 {
		t.Fatalf("got %d activities, want one", len(a))
	}
	if got := a[0].Item.Status; got != "warning" {
		t.Fatalf("status %q, want warning", got)
	}
	if v := a[0].Content["reason"].Value; v == nil || *v != reason {
		t.Fatalf("reason %v, want %q", a[0].Content["reason"], reason)
	}
}
