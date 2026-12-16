package hookflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

// catalystTraceRecord is one Catalyst per-call record: its raw line and the
// detail the report reads.
type catalystTraceRecord struct {
	line   string
	detail struct {
		Considered []Considered `json:"considered"`
		Digest     string       `json:"action_digest"`
	}
}

// catalystTraceRecords reads the Catalyst per-call records in dir.
func catalystTraceRecords(t *testing.T, dir string) []catalystTraceRecord {
	t.Helper()
	var out []catalystTraceRecord
	for _, line := range strings.Split(strings.TrimSpace(readTraceFiles(t, dir)), "\n") {
		var r struct {
			Stage   string          `json:"stage"`
			Outcome string          `json:"outcome"`
			Detail  json.RawMessage `json:"detail"`
		}
		if json.Unmarshal([]byte(line), &r) != nil || r.Outcome != "catalyst" {
			continue
		}
		got := catalystTraceRecord{line: line}
		if err := json.Unmarshal(r.Detail, &got.detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, got)
	}
	return out
}

// The evaluation record names the revision each rule was checked at, and
// marks a finding the agent was not told as quiet: an undecided answer on a
// rule that only warns.
func TestCatalystTraceRecordsRevisionAndQuiet(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	dir := withTraceDir(t)
	catalystJevAnswers(t, func(string) string { return "insufficient" })
	r := rule("warn-rule", "plan-first", map[string]any{"engine": "judge", "criterion": "Plan the work first"})
	r.OnViolation = "warn"
	in := PerCallInput{Scope: f.scope, Activity: NewTraceActivity(f.scope.Provider, "PreToolUse"), Cwd: f.root, Tool: "Write",
		Input: f.edit(t, "notes.go", "package notes"), Rules: []orgconstraints.Rule{r}}
	EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	recs := catalystTraceRecords(t, dir)
	if len(recs) != 1 {
		t.Fatalf("%d Catalyst records", len(recs))
	}
	i := slices.IndexFunc(recs[0].detail.Considered, func(c Considered) bool { return c.RuleUID == "warn-rule" })
	if i < 0 {
		t.Fatalf("rule not considered: %+v", recs[0].detail.Considered)
	}
	if c := recs[0].detail.Considered[i]; c.RevisionUID != "warn-rule-rev" || !c.Quiet || c.Result != "advisory" {
		t.Fatalf("considered row = %+v", c)
	}
	// A check the agent was told about is not quiet.
	for _, c := range recs[0].detail.Considered {
		if c.Quiet && c.RuleUID != "warn-rule" {
			t.Fatalf("unexpected quiet row %+v", c)
		}
	}
}

// The action digest is keyed by each session's own secret salt: the same
// command gives one digest within a session and unrelated digests in two
// sessions, and the record carries neither the command nor the hash a
// guess could be checked against.
func TestCatalystActionDigestIsContentFree(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvContentCapture, "0")
	dir := withTraceDir(t)
	const sentinel = "SENTINEL_DIGEST_COMMAND"
	input, _ := json.Marshal(map[string]string{"command": "echo " + sentinel})
	other := testScope(t, "sess-percall-other", f.root)
	for _, scope := range []constraints.Scope{f.scope, other} {
		if _, err := constraints.Update(scope, func(s *constraints.State) error { s.PromptRevision = 1; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	evaluate := func(scope constraints.Scope) {
		in := PerCallInput{Scope: scope, Activity: NewTraceActivity(scope.Provider, "PreToolUse"), Cwd: f.root, Tool: "Bash", Input: input}
		EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	}
	evaluate(f.scope)
	evaluate(f.scope)
	evaluate(other)
	recs := catalystTraceRecords(t, dir)
	if len(recs) != 3 {
		t.Fatalf("%d Catalyst records", len(recs))
	}
	a1, a2, b := recs[0].detail.Digest, recs[1].detail.Digest, recs[2].detail.Digest
	if a1 == "" || a1 != a2 || a1 == b {
		t.Fatalf("digests %q, %q, %q: want one per action within a session and different across sessions", a1, a2, b)
	}
	hash := catalystChatAction("Bash", f.root, input)
	state, err := constraints.Load(f.scope)
	if err != nil || state.ActionSalt == "" {
		t.Fatalf("salt not kept in the session state: %v", err)
	}
	for _, r := range recs {
		for _, leaked := range []string{sentinel, hash, hash[:32], state.ActionSalt} {
			if strings.Contains(r.line, leaked) {
				t.Fatalf("the record carries %q: %s", leaked, r.line)
			}
		}
	}
}

// The organization's threat-rule block list is part of the security check:
// its denial is a security row naming the threat rule, and no row of its own
// is written. Rules the organization pushes to this machine (organization or
// group scope) are checked by the organization gate, not by this pass, so
// the record has no row for them and never their text.
func TestCatalystTraceRecordsOrganizationBlockListAsSecurity(t *testing.T) {
	f := newPerCall(t)
	dir := withTraceDir(t)
	const orgText = "Never touch the payments backend, says the organization"
	check := map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("example-backend/**")`,
		"applies_to": map[string]any{"kinds": []any{"change"}, "paths": []any{"**"}}}
	org := rule("org-backend", "org-no-backend", check)
	org.ScopeType, org.Instruction = constraints.SourceOrg, orgText
	group := rule("group-backend", "group-no-backend", check)
	group.ScopeType, group.Instruction = constraints.SourceGroup, orgText
	in := PerCallInput{Scope: f.scope, Activity: NewTraceActivity(f.scope.Provider, "PreToolUse"), Cwd: f.root, Tool: "Write",
		Input: f.edit(t, "example-backend/app.go", "package app"), Rules: []orgconstraints.Rule{org, group}}
	EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictDeny, Source: "organization_atr",
		DecidingRule: "ATR-2026-00042", NonOverridable: true})
	recs := catalystTraceRecords(t, dir)
	if len(recs) != 2 {
		t.Fatalf("%d Catalyst records", len(recs))
	}
	rowOf := func(rec catalystTraceRecord, source, uid string) (Considered, bool) {
		j := slices.IndexFunc(rec.detail.Considered, func(c Considered) bool { return c.Source == source && c.RuleUID == uid })
		if j < 0 {
			return Considered{}, false
		}
		return rec.detail.Considered[j], true
	}
	for i, rec := range recs {
		if slices.ContainsFunc(rec.detail.Considered, func(c Considered) bool { return c.RuleUID == org.RuleUID || c.RuleUID == group.RuleUID }) {
			t.Fatalf("record %d has a row for an organization rule: %+v", i, rec.detail.Considered)
		}
		if slices.ContainsFunc(rec.detail.Considered, func(c Considered) bool { return c.Source == "organization" || c.Method == "block_list" }) {
			t.Fatalf("record %d has a block-list row: %+v", i, rec.detail.Considered)
		}
		if strings.Contains(rec.line, orgText) {
			t.Fatalf("record %d carries the organization rule's text: %s", i, rec.line)
		}
	}
	if c, ok := rowOf(recs[1], "security", "ATR-2026-00042"); !ok || c.Result != "breaks" {
		t.Fatalf("the organization threat-rule denial is not a security row: %+v", recs[1].detail.Considered)
	}
}
