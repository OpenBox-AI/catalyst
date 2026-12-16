package hookflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

// Every block, rewrite and warning OpenBox makes on its own authority says
// what happened, the rule it hit (stable ID, plain name, whose rule), what
// matched as a category, and what the developer can do. These tests pin the
// exact texts, so a refusal that loses its rule fails here.

const homeFolderHelp = "Only the developer can acknowledge or change session constraints, from their own terminal."

// fakeValue is a credential-shaped value, and credKey the name that makes
// an assignment of it look like one. Both are built in code so that no
// literal assignment sits in this file for a redactor to rewrite.
func fakeValue() string {
	return base64.StdEncoding.EncodeToString([]byte("not a real credential, only test bytes 0123456789"))
}

var credKey = strings.Join([]string{"api", "key"}, "_")

func assign(v string) string { return credKey + "=" + v }

// provenCategory is a category the local rewrite replaces (a format the
// detector recognises), for fixtures that exercise a rewrite.
var provenCategory = "github" + "_token"

func TestLocalGateSelfProtectionNamesTheRule(t *testing.T) {
	root, scope := driftSession(t, "explain-self", devconfig.LocalActionBlock)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(root, filepath.Join(home, "claude-code", "sessions", "x.json"))
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"file_path": path, "content": "{}"})
		return b
	}
	for _, tc := range []struct {
		name, tool string
		input      json.RawMessage
		reason     string
		notice     string
	}{
		{"shell command naming the home", "Bash", bashInput(`cat "$HOME/.openbox/dev.json"`),
			"OpenBox blocked this Bash call. Rule: self-protection/home-folder (OpenBox home folder, built in). Why: the command names the OpenBox home directory. " + homeFolderHelp,
			"OpenBox blocked Bash: protects OpenBox's own settings (self-protection/home-folder)\nThe command names the OpenBox home directory. " + homeFolderHelp},
		// A relative path reaches the guard only once the call's working
		// directory resolves it, at the second site in the local gate.
		{"relative write into the session files", "Write", write(rel),
			"OpenBox blocked this Write call. Rule: self-protection/openbox-files (OpenBox session, config and helper files, built in). Why: the change edits OpenBox's own session, config or helper files. " + homeFolderHelp,
			"OpenBox blocked Write: protects OpenBox's own settings (self-protection/openbox-files)\nThe change edits OpenBox's own session, config or helper files. " + homeFolderHelp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			r := LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), siteContract(tc.tool), scope, root, tc.tool, tc.input, "explain-"+tc.tool)
			if !r.Handled {
				t.Fatalf("not refused: %q", out.String())
			}
			msg, got := oneNotice(t, out.String())
			if got["reason"] != tc.reason {
				t.Errorf("reason = %q\nwant %q", got["reason"], tc.reason)
			}
			if msg != tc.notice {
				t.Errorf("systemMessage = %q\nwant %q", msg, tc.notice)
			}
			if strings.Contains(out.String(), home) || strings.Contains(out.String(), rel) {
				t.Errorf("the refusal carries the call's path: %q", out.String())
			}
		})
	}
}

func TestSafetyGateSelfProtectionNamesTheRule(t *testing.T) {
	_, _, repo := safetyHome(t, devconfig.ModeStandalone)
	settingstest.LockAtBlock(t, builtin.CheckSelfProtection)
	in := toolCall(repo, "Bash", bashInput("openbox safety preset relaxed"))
	in.Contract = siteContract("Bash")
	var out bytes.Buffer
	if !SafetyGate(context.Background(), discard(), &out, in).Denied {
		t.Fatal("not denied")
	}
	const why = "the command runs `openbox session`, `openbox ack` or `openbox safety`"
	msg, got := oneNotice(t, out.String())
	if want := "OpenBox blocked this Bash call. Rule: self-protection/session-commands (OpenBox session commands, built in). Why: " + why + ". " + homeFolderHelp; got["reason"] != want {
		t.Errorf("reason = %q\nwant %q", got["reason"], want)
	}
	if want := "OpenBox blocked Bash: protects OpenBox's own settings (self-protection/session-commands)\nT" + why[1:] + ". " + homeFolderHelp; msg != want {
		t.Errorf("systemMessage = %q\nwant %q", msg, want)
	}
	if strings.Contains(out.String(), "relaxed") {
		t.Errorf("the refusal carries the command: %q", out.String())
	}
}

func summarize(t *testing.T, recs ...AdvisoryRecord) string {
	t.Helper()
	var buf bytes.Buffer
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(append(line, '\n'))
	}
	return summarizeFindings(buf.Bytes())
}

func TestSummarizeFindingsNamesThePolicyAndItsReason(t *testing.T) {
	halt := AdvisoryRecord{Verdict: "HALT", WouldBlock: true, PolicyID: "pol-prod", Reason: "no deploys\n  to prod"}
	approval := AdvisoryRecord{Verdict: "REQUIRE_APPROVAL", PolicyID: "pol-review", Reason: "needs a reviewer"}
	got := summarize(t, halt, approval, halt)
	want := "OpenBox governance; 3 finding(s) from recent activity: 2 would-block [HALT,REQUIRE_APPROVAL]; " +
		"HALT by policy pol-prod: no deploys to prod; REQUIRE_APPROVAL by policy pol-review: needs a reviewer. " +
		"Review detail in the OpenBox dashboard."
	if got != want {
		t.Fatalf("summary = %q\nwant %q", got, want)
	}
}

func TestSummarizeFindingsPolicyEntryShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		rec  AdvisoryRecord
		want string // the policy entry, or "" for none
	}{
		{"no policy id", AdvisoryRecord{Verdict: "BLOCK", WouldBlock: true, Reason: "r"}, "BLOCK by an unnamed policy: r"},
		{"no reason", AdvisoryRecord{Verdict: "BLOCK", WouldBlock: true, PolicyID: "p"}, "BLOCK by policy p"},
		{"neither", AdvisoryRecord{Verdict: "BLOCK", WouldBlock: true}, ""},
		{"an ALLOW is not listed", AdvisoryRecord{Verdict: "ALLOW", PolicyID: "p", Reason: "r", RiskScore: 0.9}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarize(t, tc.rec)
			if tc.want == "" {
				if strings.Contains(got, " by policy ") || strings.Contains(got, " by an unnamed policy") {
					t.Fatalf("summary lists a policy: %q", got)
				}
				return
			}
			if !strings.Contains(got, "; "+tc.want+". Review detail") {
				t.Fatalf("summary = %q, want the entry %q", got, tc.want)
			}
		})
	}
}

func TestSummarizeFindingsCapsThePolicyList(t *testing.T) {
	var recs []AdvisoryRecord
	for i := range maxPoliciesShown + 2 {
		recs = append(recs, AdvisoryRecord{Verdict: "BLOCK", WouldBlock: true, PolicyID: "p" + strconv.Itoa(i), Reason: "r"})
	}
	got := summarize(t, recs...)
	if !strings.Contains(got, "BLOCK by policy p2: r; +2 more. Review") || strings.Contains(got, "p3") {
		t.Fatalf("summary = %q, want %d policies then +2 more", got, maxPoliciesShown)
	}
}

func TestSummarizeFindingsReasonIsRedactedAndCapped(t *testing.T) {
	value := fakeValue()
	long := strings.Repeat("word ", 100)
	got := summarize(t,
		AdvisoryRecord{Verdict: "BLOCK", WouldBlock: true, PolicyID: "p-cred", Reason: "deploy blocked: " + assign(value)},
		AdvisoryRecord{Verdict: "BLOCK", WouldBlock: true, PolicyID: "p-long", Reason: long},
	)
	if strings.Contains(got, value) || !strings.Contains(got, "${OPENBOX_REDACTED_") {
		t.Errorf("the reason was not redacted: %q", got)
	}
	_, after, ok := strings.Cut(got, "BLOCK by policy p-long: ")
	reason, _, _ := strings.Cut(after, ". Review")
	if !ok || len(reason) > maxPolicyReasonBytes || !strings.HasPrefix(reason, "word word") {
		t.Errorf("long reason = %q (%d bytes), want at most %d", reason, len(reason), maxPolicyReasonBytes)
	}
}

func TestAdvisoryRecordKeepsThePolicyAndARedactedReason(t *testing.T) {
	path := filepath.Join(t.TempDir(), "advisories.jsonl")
	value := fakeValue()
	a := &Advisory{Path: path}
	a.Record(client.DevEvent{EventID: "e1"}, client.Evaluation{Verdict: client.VerdictBlock, PolicyID: "pol-1", Reason: "blocked\nbecause " + assign(value)})
	raw, err := ReadSegments(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(value)) {
		t.Fatalf("the advisory sink holds the value: %s", raw)
	}
	var rec AdvisoryRecord
	if err := json.Unmarshal(bytes.TrimSpace(raw), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.PolicyID != "pol-1" || !strings.HasPrefix(rec.Reason, "blocked because "+credKey+"=${OPENBOX_REDACTED_") {
		t.Fatalf("record = %+v", rec)
	}
	// A record with neither keeps the line as it was.
	a.Record(client.DevEvent{EventID: "e2"}, client.Evaluation{Verdict: client.VerdictConstrain})
	raw, _ = ReadSegments(path)
	if lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n")); len(lines) != 2 || bytes.Contains(lines[1], []byte("policy_id")) || bytes.Contains(lines[1], []byte(`"reason"`)) {
		t.Fatalf("second record = %s", raw)
	}
}

// rewriteContract renders a proceed with a rewrite the way a PreToolUse
// contract does: the rewritten input and the reason under
// hookSpecificOutput.
type rewriteContract struct{}

func (rewriteContract) ApprovalDecision() string   { return DecisionDeny }
func (rewriteContract) ContentFieldKeys() []string { return []string{"content"} }
func (rewriteContract) Render(d, reason string, updated json.RawMessage) ([]byte, string) {
	hso := map[string]any{"hookEventName": "PreToolUse"}
	switch {
	case d != "":
		hso["permissionDecision"], hso["permissionDecisionReason"] = d, reason
	case len(updated) > 0:
		hso["updatedInput"], hso["permissionDecisionReason"] = updated, reason
	default:
		return nil, ""
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": hso})
	return b, d
}

// contextFreeRewrite is rewriteContract for a provider that takes no
// context and no notice on a proceed.
type contextFreeRewrite struct{ rewriteContract }

func (contextFreeRewrite) ReasonBudget() int { return 1024 }

func rewriteSite(tool string) OutputContract {
	return WithNotice(noticed{OutputContract: rewriteContract{}, budget: siteBudget}, Notice{Tool: tool})
}

const rewriteHelp = "If the real value is needed, the developer must put it in place themselves, outside the governed session."

func applyRewrite(t *testing.T, c OutputContract, orig, redacted string, cats []string) map[string]any {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"file_path": "/repo/app.txt", "content": orig})
	dec := decision.Decision{FailOpen: true, RedactedContent: &client.Content{FileText: redacted}, RedactionCategories: cats}
	var out bytes.Buffer
	res := ApplyDecision(&out, dec, true, in, c)
	if !res.Redacted || !res.Emitted || res.Decision != "" {
		t.Fatalf("result = %+v, want a proceed with a rewrite", res)
	}
	var got map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &got); err != nil {
		t.Fatalf("%q: %v", out.String(), err)
	}
	return got
}

func TestRedactionRewriteExplainsTheRule(t *testing.T) {
	v1, v2, v3 := fakeValue(), fakeValue()+"x", fakeValue()+"y"
	ph := decision.Placeholder
	// Proven categories: the local rewrite replaces only those (an inferred
	// value stays as the agent wrote it, see ApplyInputRedaction).
	gh, aws := "github"+"_token", "aws"+"_key"
	for _, tc := range []struct {
		name, orig, redacted string
		cats                 []string
		why, detail          string
	}{
		{"one value", assign(v1), assign(ph(gh)), []string{gh},
			"1 value matched github_token and was replaced with ${OPENBOX_REDACTED_GITHUB_TOKEN}",
			"1 value matched github_token."},
		{"several categories, counted", "a " + v1 + "\nb " + v2 + "\nc " + v3,
			"a " + ph(gh) + "\nb " + ph(gh) + "\nc " + ph(aws), []string{aws, gh},
			"1 value matched aws_key and was replaced with ${OPENBOX_REDACTED_AWS_KEY}; 2 values matched github_token and were replaced with ${OPENBOX_REDACTED_GITHUB_TOKEN}",
			"1 value matched aws_key; 2 values matched github_token."},
		{"a placeholder already there is not counted", "old " + ph(gh) + "\nnew " + v1,
			"old " + ph(gh) + "\nnew " + ph(gh), []string{gh},
			"1 value matched github_token and was replaced with ${OPENBOX_REDACTED_GITHUB_TOKEN}",
			"1 value matched github_token."},
		{"no categories", assign(v1), assign(ph("secret_assignment")), nil,
			"a value matched local secret detection and was replaced with a placeholder",
			"A value matched local secret detection."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := applyRewrite(t, rewriteSite("Write"), tc.orig, tc.redacted, tc.cats)
			hso, _ := got["hookSpecificOutput"].(map[string]any)
			wantText := "OpenBox changed this call before it ran. Rule: secret-redaction (local secret detection, built in). Why: " + tc.why + ". " + rewriteHelp
			if hso["permissionDecisionReason"] != wantText || hso["additionalContext"] != wantText {
				t.Errorf("reason = %q\ncontext = %q\nwant %q", hso["permissionDecisionReason"], hso["additionalContext"], wantText)
			}
			wantNotice := "OpenBox warning on Write: replaced a secret with a placeholder (secret-redaction)\n" + tc.detail +
				" If the real value is needed, put it in place yourself, outside the governed session."
			if got["systemMessage"] != wantNotice {
				t.Errorf("systemMessage = %q\nwant %q", got["systemMessage"], wantNotice)
			}
			if _, ok := hso["permissionDecision"]; ok {
				t.Errorf("a rewrite must not carry a decision: %v", got)
			}
		})
	}
}

// On a provider that takes no context and no notice on a proceed, the
// rewrite is the only thing added: an answer it rejects would run the call
// with the original input.
func TestRedactionRewriteRespectsAContextFreeContract(t *testing.T) {
	got := applyRewrite(t, contextFreeRewrite{}, assign(fakeValue()), assign(decision.Placeholder(provenCategory)), []string{provenCategory})
	hso, _ := got["hookSpecificOutput"].(map[string]any)
	if _, ok := got["systemMessage"]; ok {
		t.Errorf("a notice on a provider without notice support: %v", got)
	}
	if _, ok := hso["additionalContext"]; ok {
		t.Errorf("context on a context-free provider: %v", got)
	}
}

// A warning a gate already named for the call is kept beside the rewrite's.
func TestRedactionRewriteJoinsAnEarlierWarning(t *testing.T) {
	c := WithNotice(rewriteSite("Write"), Notice{Kind: NoticeWarn, Cause: "may drift from your goal"})
	got := applyRewrite(t, c, assign(fakeValue()), assign(decision.Placeholder(provenCategory)), []string{provenCategory})
	msg, _ := got["systemMessage"].(string)
	if !strings.HasPrefix(msg, "OpenBox warning on Write: may drift from your goal; replaced a secret with a placeholder (secret-redaction)") {
		t.Fatalf("systemMessage = %q", msg)
	}
}

// The real detector end to end: no text the rewrite adds carries the value
// or the file it was in.
func TestRedactionRewriteNeverCarriesTheValue(t *testing.T) {
	// A value the detector proves by its format: the rewrite replaces only
	// proven values. Built from fragments so no file holds one.
	value := "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)
	body := "push with " + value + "\n"
	dec := decision.NewRedactor().Decide(context.Background(), decision.DecisionRequest{Content: &client.Content{FileText: body}})
	if dec.RedactedContent == nil {
		t.Fatal("the detector did not redact the fixture")
	}
	in, _ := json.Marshal(map[string]string{"file_path": "/repo/deploy-settings.txt", "content": body})
	var out bytes.Buffer
	if res := ApplyDecision(&out, dec, true, in, rewriteSite("Write")); !res.Redacted {
		t.Fatalf("not rewritten: %+v %q", res, out.String())
	}
	var got map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &got); err != nil {
		t.Fatal(err)
	}
	hso, _ := got["hookSpecificOutput"].(map[string]any)
	for name, text := range map[string]any{"reason": hso["permissionDecisionReason"], "context": hso["additionalContext"], "notice": got["systemMessage"]} {
		s, _ := text.(string)
		if s == "" || strings.Contains(s, value) || strings.Contains(s, "deploy-settings") || strings.Contains(s, value[:12]) {
			t.Errorf("%s = %q: empty or carrying call content", name, s)
		}
	}
}
