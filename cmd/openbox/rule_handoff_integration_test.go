package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

func compileHandoffRules(t *testing.T, f observedWorktreeFixture, rules string) {
	t.Helper()
	for _, key := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME"} {
		t.Setenv(key, t.TempDir())
	}
	prevStore, prevCompiler := keyStoreFn, rulesCompiler
	keyStoreFn = testFileStore
	t.Cleanup(func() { keyStoreFn = prevStore; rulesCompiler = prevCompiler })
	if err := provisionLocal(testFileStore(), testLocalPin()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(approvalsig.SetSigner(storeSigner(testLocalPin().Read)))
	rulesLocalWrite(t, filepath.Join(f.repo, localcore.RepoRuleFile), "version: 2\nrules:\n"+rules)
	// Supply the fixture's workflow classification without contacting a
	// model. Delivery, file measurement and handoff use the real CLI.
	rulesCompiler = func(*app, string) celcheck.Proposer {
		return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
			return celcheck.Proposal{CannotExpress: true, Explanation: "This is a workflow rule.", Applicability: ruleclass.Workflow}, nil
		}
	}
	a, _, errs := testApp(nil)
	if code := a.run([]string{"rules", "compile", "--all", "--repo", f.repo}); code != 0 {
		t.Fatal(errs)
	}
}

func TestNativeExplanationHandoff(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, name := range provider.Supported() {
		t.Run(name, func(t *testing.T) {
			f := newObservedWorktreeFixture(t, bin, name, false)
			if _, err := constraints.Update(f.scope, constraints.ReleaseGoal); err != nil {
				t.Fatal(err)
			}
			compileHandoffRules(t, f, `  - id: design
    text: All UI work must follow the design system
  - id: platform
    text: All implementation must support macOS and Windows
  - id: planning
    text: When planning a new feature or bug fix get approval
  - id: branch
    text: When working on a new feature or bug fix start from develop
  - id: parity
    text: Check that every feature works with all integrated coding agent providers
  - id: debug
    text: Debug all bugs before proposing fixes
  - id: review
    text: Start a sub-session from the planning session for implementation
  - id: scout
    text: Scout the codebase before implementing new features
  - id: accessibility
    text: All UI changes must follow accessibility guidance
  - id: pull-request
    text: After working on a new feature or bug fix ask about a pull request
`)
			notice := f.hookAs(t, "SessionStart", "", "", map[string]any{"source": "startup"})
			if !strings.Contains(notice, "design system") || strings.Contains(notice, "[R-") {
				t.Fatalf("expected a readable workflow notice: %q", notice)
			}
			if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
				constraints.SetGoal(s, "Explain why handoff displays hashes")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			read := observedNativeCommand(name, "git status --short")
			f.hookAs(t, "PreToolUse", "", "", read, map[string]any{"tool_use_id": "read-status"})
			f.hookAs(t, "PostToolUse", "", "", read, map[string]any{"tool_use_id": "read-status"})
			for range 2 {
				out := f.hookAs(t, "Stop", "", "", map[string]any{"last_assistant_message": "The identifiers track rules.\n" + hookflow.HandoffMarker})
				s, err := constraints.Load(f.scope)
				if err != nil || out != "" || s.FollowThrough.Pending != "" || s.FollowThrough.PendingRepair != "" || len(constraints.OutstandingObligations(s)) != 0 {
					t.Fatalf("unrelated review after explanation: %q, %v, %+v", out, err, s.FollowThrough.Items)
				}
			}
			// Keep the same session and rules, then start a real backend feature.
			if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
				constraints.SetGoal(s, "Add support for CSV exports")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			edit := observedNativeCommand(name, "echo export > export.go")
			if out := f.hookAs(t, "PreToolUse", "", "", edit, map[string]any{"tool_use_id": "export"}); strings.Contains(out, "deny") {
				t.Fatal(out)
			}
			if err := os.WriteFile(filepath.Join(f.repo, "export.go"), []byte("package export\n"), 0600); err != nil {
				t.Fatal(err)
			}
			f.hookAs(t, "PostToolUse", "", "", edit, map[string]any{"tool_use_id": "export"})
			out := f.hookAs(t, "Stop", "", "", map[string]any{"last_assistant_message": "Finished."})
			var response struct{ Decision, Reason string }
			if err := json.Unmarshal([]byte(out), &response); err != nil || response.Decision != "block" || !strings.Contains(response.Reason, "macOS and Windows") {
				t.Fatalf("missing platform check for new implementation: %q", out)
			}
			for _, unrelated := range []string{"design —", "accessibility —", "debug —", "[R-"} {
				if strings.Contains(response.Reason, unrelated) {
					t.Fatalf("unrelated check in feature review: %s", response.Reason)
				}
			}

		})
	}
}

func TestNativeRuleHandoffFileCorrection(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, name := range provider.Supported() {
		t.Run(name, func(t *testing.T) {
			f := newObservedWorktreeFixture(t, bin, name, false)
			const duty = "File `receipt.md` must exist at handoff."
			compileHandoffRules(t, f, "  - id: receipt\n    text: "+duty+"\n")
			notice := f.hookAs(t, "SessionStart", "", "", map[string]any{"source": "startup"})
			if !strings.Contains(notice, duty) {
				t.Fatalf("missing file duty in notice: %q", notice)
			}
			stop := func(active bool) string {
				t.Helper()
				return f.hookAs(t, "Stop", "", "", map[string]any{"last_assistant_message": "Finished.\n" + hookflow.HandoffMarker, "stop_hook_active": active})
			}
			out := stop(false)
			var repair struct{ Decision, Reason string }
			if err := json.Unmarshal([]byte(out), &repair); err != nil || repair.Decision != "block" {
				t.Fatalf("expected repair on missing file: %q (%v)", out, err)
			}
			load := func() constraints.State {
				t.Helper()
				s, err := constraints.Load(f.scope)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			s := load()
			var ref string
			for _, o := range constraints.OutstandingObligations(s) {
				if o.Mode == "reminder" && o.Delivered && !o.Acknowledged && !strings.Contains(repair.Reason, o.Ref) && !strings.Contains(repair.Reason, o.RuleUID) && strings.Contains(repair.Reason, "required file") {
					ref = o.Ref
				}
			}
			if ref == "" {
				t.Fatalf("unacknowledged file duty absent from repair: %q", repair.Reason)
			}
			t.Logf("Missing file feedback: %s", repair.Reason)
			file := filepath.Join(f.repo, "receipt.md")
			if err := os.WriteFile(file, []byte("ready\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if out := stop(true); out != "" {
				t.Fatalf("corrected handoff emitted %q", out)
			}
			s = load()
			if gaps := constraints.OutstandingObligations(s); len(gaps) == 0 || s.FollowThrough.PendingRepair != "" || s.FollowThrough.Pending != "" {
				t.Fatalf("handoff did not clear or saved metadata was accepted as current proof: %+v", gaps)
			}
			found := false
			for _, o := range s.FollowThrough.Items {
				if o.Ref == ref && !o.Acknowledged && o.Outcome == constraints.ObligationSatisfied {
					found = true
				}
			}
			if !found {
				t.Fatal("no satisfied observation for the original duty")
			}
			t.Logf("measured receipt.md and accepted handoff without acknowledgment or human exception")
			// A previous positive receipt must not survive an incomplete scan.
			asset := filepath.Join(f.repo, "private-asset.bin")
			if err := os.WriteFile(asset, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(asset, 257<<20); err != nil {
				t.Fatal(err)
			}
			out = stop(false)
			if err := json.Unmarshal([]byte(out), &repair); err != nil || repair.Decision != "block" ||
				!strings.Contains(repair.Reason, "256 MiB") || strings.Contains(repair.Reason, filepath.Base(asset)) ||
				load().FollowThrough.Snapshot != "" {
				t.Fatalf("expected a path-free measurement failure: %q", out)
			}
			if err := os.Truncate(asset, 60<<20); err != nil {
				t.Fatal(err)
			}
			if out := stop(true); out != "" || load().FollowThrough.Snapshot == "" || load().FollowThrough.PendingRepair != "" {
				t.Fatalf("large checkout did not recover with fresh evidence: %q", out)
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			out = stop(false)
			if err := json.Unmarshal([]byte(out), &repair); err != nil || repair.Decision != "block" || strings.Contains(repair.Reason, ref) || !strings.Contains(repair.Reason, "required file") {
				t.Fatalf("lost file failed to reopen the same rule: %q", out)
			}
			gaps := constraints.OutstandingObligations(load())
			if len(gaps) != 1 || gaps[0].Ref != ref {
				t.Fatalf("reopened the wrong obligation: %+v", gaps)
			}
			t.Log("removing receipt.md reopened the original rule")
		})
	}
}

// Rehearse backing up and restoring session envelopes across an upgrade.
// Both the install and uninstall run with the isolated supervisor fixture.
// The legacy state has no follow_through field; no older executable runs.
func TestRuleHandoffUpgradeRollbackPurge(t *testing.T) {
	home, _, _ := uninstallStandaloneMachine(t)
	scope := constraints.Scope{Provider: "claude-code", AgentID: "fixture-agent", Checkout: t.TempDir(), SessionID: "upgrade-example"}
	dir, err := constraints.SessionsDir(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if rel, e := filepath.Rel(home, dir); e != nil || !filepath.IsLocal(rel) {
		t.Fatalf("session directory outside disposable install: %q", dir)
	}
	path := filepath.Join(dir, scope.Key()+".json")
	archive := t.TempDir()
	copyFile := func(src, dst string) []byte {
		t.Helper()
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(dst, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	check := func(pending string) {
		t.Helper()
		s, err := constraints.Load(scope)
		if err != nil || s.Recovery != nil || len(s.Run.Flagged) != 1 || s.FollowThrough.Pending != pending || s.FollowThrough.Grant != nil {
			t.Fatalf("failed to recover expected review: pending=%q flags=%d err=%v", s.FollowThrough.Pending, len(s.Run.Flagged), err)
		}
		if pending != "" && len(constraints.OutstandingObligations(s)) != 1 {
			t.Fatal("pending obligation was lost")
		}
	}
	if _, err = constraints.Update(scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Review the guide")
		constraints.FlagChange(s, constraints.FlaggedChange{Path: "guide.md", Kind: constraints.SignalOutsideArea, Reason: "check scope"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(archive, "before-upgrade.json")
	if raw := copyFile(path, legacy); bytes.Contains(raw, []byte(`"follow_through"`)) {
		t.Fatal("legacy envelope already includes the new ledger")
	}
	check("")
	var binding string
	if _, err = constraints.Update(scope, func(s *constraints.State) error {
		constraints.TrackObligation(s, constraints.ActiveRule{UID: "guide-review", RevisionUID: "rev1", Source: constraints.SourceRepo, Text: "Review the guide"}, scope.Checkout, "reminder")
		s.FollowThrough.Snapshot = constraints.TextHash("synthetic checkout")
		binding = constraints.HandoffBinding(*s)
		if binding == "" {
			return errors.New("fixture produced no handoff binding")
		}
		s.FollowThrough.Pending = binding
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(binding)
	beforeRollback := filepath.Join(archive, "pending-before-rollback.json")
	pendingBytes := copyFile(path, beforeRollback)
	copyFile(legacy, path)
	check("")
	copyFile(beforeRollback, path)
	check(binding)
	uninstallStandaloneRun(t, "--purge-home")
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disposable installation survived purge: %v", err)
	}
	raw, err := os.ReadFile(beforeRollback)
	if err != nil || !bytes.Equal(raw, pendingBytes) {
		t.Fatalf("backup outside disposable install did not survive purge: %v", err)
	}
}

// Run hook and session commands in independent processes sharing a disposable
// checkout. Provider input is synthesized, so client receipt is unobserved.
func TestNativeRuleHandoff(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	ruleRef := regexp.MustCompile("R-[0-9a-f]{32}")
	for _, name := range provider.Supported() {
		t.Run(name, func(t *testing.T) {
			f := newObservedWorktreeFixture(t, bin, name, false)
			for _, key := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME"} {
				t.Setenv(key, t.TempDir())
			}
			previousStore := keyStoreFn
			keyStoreFn = testFileStore
			t.Cleanup(func() { keyStoreFn = previousStore })
			if err := provisionLocal(testFileStore(), testLocalPin()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(approvalsig.SetSigner(storeSigner(testLocalPin().Read)))
			approvalsigtest.Confirmed(t, false)
			instruction := hookflowtest.FirstChange(t, f.scope)
			edit := observedNativeCommand(name, "echo changed > docs/guide.md")
			result := f.hookAs(t, "PreToolUse", "", "", edit, map[string]any{"tool_use_id": "first-edit"})
			var output struct {
				HookSpecificOutput struct{ PermissionDecision, PermissionDecisionReason string }
			}
			if err := json.Unmarshal([]byte(result), &output); err != nil || output.HookSpecificOutput.PermissionDecision != "deny" || !strings.Contains(output.HookSpecificOutput.PermissionDecisionReason, instruction) {
				t.Fatalf("first change: %q (%v)", result, err)
			}
			if ruleRef.MatchString(output.HookSpecificOutput.PermissionDecisionReason) {
				t.Fatalf("reminder exposed reference: %s", result)
			}
			state := func() constraints.State {
				t.Helper()
				s, err := constraints.Load(f.scope)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			var ref string
			for _, item := range state().FollowThrough.Items {
				if item.Source == constraints.SourcePersonal && item.Mode == "reminder" && item.Delivered {
					if ref != "" {
						t.Fatal("duplicate first-change reminder")
					}
					ref = item.Ref
				}
			}
			if !ruleRef.MatchString(ref) {
				t.Fatal("missing machine-readable reminder receipt")
			}
			checkReceipt := func(ack bool) {
				t.Helper()
				for _, o := range state().FollowThrough.Items {
					if o.Ref == ref {
						if !o.Delivered || o.Acknowledged != ack || o.Outcome != constraints.ObligationUnverified {
							t.Fatalf("unexpected receipt %+v", o)
						}
						return
					}
				}
				t.Fatalf("missing obligation %s", ref)
			}
			checkReceipt(false)
			for range 2 {
				cmd := exec.CommandContext(t.Context(), bin, "session", "ack-rule", sessionRefPrefix+f.scope.Key(), ref)
				cmd.Dir = f.repo
				cmd.Env = append([]string{}, f.env...)
				if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "Evidence status is unchanged") {
					t.Fatalf("acknowledgment: %s (%v)", out, err)
				}
				checkReceipt(true)
			}
			stop := func(msg string, active bool) string {
				t.Helper()
				return f.hookAs(t, "Stop", "", "", map[string]any{"last_assistant_message": msg, "stop_hook_active": active})
			}
			for _, msg := range []string{"Which guide should I update?", "I am still checking the guide.",
				"Do you approve this plan? Once approved, I’ll implement it.\n" + hookflow.HandoffMarker,
				"Please provide feedback on this draft.\n" + hookflow.HandoffMarker,
				"Which section should I edit?\n" + hookflow.HandoffMarker,
			} {
				if out := stop(msg, false); out != "" {
					t.Fatalf("ordinary Stop unexpectedly wrote %q", out)
				}
				if ledger := state().FollowThrough; ledger.Pending != "" || ledger.PendingRepair != "" {
					t.Fatal("ordinary Stop opened a handoff")
				}
			}
			proposed := "I finished the guide.\n" + hookflow.HandoffMarker
			result = stop("I finished the guide.", false)
			var repair struct{ Decision, Reason string }
			if err := json.Unmarshal([]byte(result), &repair); err != nil || repair.Decision != "block" || strings.Contains(repair.Reason, ref) || !strings.Contains(strings.ToLower(repair.Reason), "evidence") {
				t.Fatalf("expected repair request for %s: %q (%v)", ref, result, err)
			}
			if !strings.Contains(repair.Reason, "scout") || ruleRef.MatchString(repair.Reason) {
				t.Fatalf("expected a readable reminder: %q", repair.Reason)
			}
			t.Logf("First-change feedback: %s", repair.Reason)
			if ledger := state().FollowThrough; ledger.PendingRepair == "" || ledger.Pending != "" {
				t.Fatalf("repair request did not leave the handoff open for correction: %s", repair.Reason)
			}
			if out := stop("Which section needs correction?\n"+hookflow.HandoffMarker, true); out != "" {
				t.Fatalf("clarification after repair produced another hook response: %q", out)
			}
			if ledger := state().FollowThrough; ledger.PendingRepair == "" || ledger.Pending != "" {
				t.Fatalf("clarification consumed the repair opportunity: repair=%q pending=%q reason=%q", ledger.PendingRepair, ledger.Pending, repair.Reason)
			}
			// Exercise the native Stop hook and Desktop retry on a checkout
			// larger than the ordinary tool observation budget.
			asset := filepath.Join(f.repo, "asset.bin")
			if err := os.WriteFile(asset, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(asset, 49<<20); err != nil {
				t.Fatal(err)
			}
			var pending string
			for range 2 {
				if out := stop(proposed, true); out != "" {
					t.Fatalf("duplicate repair output: %q", out)
				}
				ledger := state().FollowThrough
				if ledger.Pending == "" || ledger.Pending == "unverified" || (pending != "" && ledger.Pending != pending) {
					t.Fatalf("invalid developer decision binding %q (previous %q); repair reason=%q", ledger.Pending, pending, repair.Reason)
				}
				pending = ledger.Pending
				checkReceipt(true)
			}
			// The exact decision binding remains machine-readable. Human text
			// resolves the rule from disk after each native process exits.
			session := sessionRef{tool: name, state: state()}
			waiting, _ := sessionDecisions(session)
			found := false
			for _, item := range waiting {
				if item.Kind != "handoff" {
					continue
				}
				if found || item.QuestionID != pending || item.Action.QuestionID != pending ||
					!strings.Contains(strings.ToLower(item.Reason), "scout") || ruleRef.MatchString(item.Reason) ||
					strings.Contains(item.Reason, pending) || len(item.RuleReviews) == 0 {
					t.Fatalf("invalid handoff decision: %+v", item)
				}
				found = true
			}
			if !found {
				t.Fatal("missing handoff in Decisions")
			}
			show := exec.CommandContext(t.Context(), bin, "session", "show", "--session-ref", session.token())
			show.Dir, show.Env = f.repo, f.env
			if out, err := show.CombinedOutput(); err != nil || !bytes.Contains(bytes.ToLower(out), []byte("scout")) ||
				ruleRef.Match(out) || bytes.Contains(out, []byte(pending)) {
				t.Fatalf("unreadable session review: %s (%v)", out, err)
			}
			// A subsequent proposal cannot be measured, leaving a recoverable row.
			if err := os.Truncate(asset, 257<<20); err != nil {
				t.Fatal(err)
			}
			if out := stop(proposed, true); out != "" || state().FollowThrough.Pending != "unverified" {
				t.Fatalf("expected an unverified handoff: %q", out)
			}
			retry := func(size int64) string {
				t.Helper()
				if err := os.Truncate(asset, size); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), bin, "session", "review-handoff", "--json", sessionRefPrefix+f.scope.Key())
				cmd.Dir, cmd.Env = f.repo, f.env
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err != nil {
					t.Fatalf("retry: %v %s", err, stderr.String())
				}
				events := requireMachineLines(t, stdout.String())
				last := events[len(events)-1]
				session, ok := last["session"].(map[string]any)
				if last["event"] != "result" || last["ok"] != true || !ok || session["pending_handoff"] != state().FollowThrough.Pending {
					t.Fatalf("missing retry result: %v", last)
				}
				checkReceipt(true)
				return state().FollowThrough.Pending
			}
			if got := retry(257 << 20); got != "unverified" {
				t.Fatalf("incomplete retry: %q", got)
			}
			if got := retry(49 << 20); got != pending {
				t.Fatalf("retry failed to restore decision for same bytes: %q", got)
			}
			for _, verb := range []string{"authorize-handoff", "return-handoff"} {
				cmd := exec.CommandContext(t.Context(), bin, "session", verb, "--json", sessionRefPrefix+f.scope.Key(), pending)
				cmd.Dir = f.repo
				marker := map[string]string{"codex": "CODEX_THREAD_ID", "claude-code": "CLAUDECODE", "muse": "MUSE_TOOL_USE_ID"}[name]
				cmd.Env = append(append([]string{}, f.env...), marker+"=1")
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err == nil {
					t.Fatalf("governed session could execute %s", verb)
				}
				events := requireMachineLines(t, stdout.String())
				last := events[len(events)-1]
				if last["event"] != "error" || last["code"] != "governed_session" || state().FollowThrough.Pending != pending {
					t.Fatalf("unsafe %s refusal: %v, %s", verb, last, stderr.String())
				}
			}
		})
	}
}

func TestHandoffNativeConfirmationReason(t *testing.T) {
	isolateHome(t)
	scope := goalScope(t, "native-confirmation", t.TempDir())
	state, err := constraints.Update(scope, func(s *constraints.State) error {
		for i := 0; i < 6; i++ {
			uid := fmt.Sprintf("rule-%d-%s", i, strings.Repeat("界", 50))
			constraints.TrackObligation(s, constraints.ActiveRule{UID: uid, RevisionUID: "rev", Source: constraints.SourceRepo, Text: "Check handoff"}, scope.Checkout, "enforced")
		}
		s.FollowThrough.Pending = "unverified"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	details := hookflow.HandoffGapSummary(state)
	if utf8.RuneCountInString(details) <= 300 || !strings.Contains(details, "\n") {
		t.Fatalf("expected long multiline fixture: %q", details)
	}
	for _, verb := range []string{"authorize-handoff", "return-handoff"} {
		t.Run(verb, func(t *testing.T) {
			oldConfirm, oldOS := confirmOutOfBand, lmsGOOS
			t.Cleanup(func() { confirmOutOfBand, lmsGOOS = oldConfirm, oldOS })
			lmsGOOS = "darwin"
			a, _, stderr := testApp(nil)
			called := false
			confirmOutOfBand = func(_ io.Writer, reason string) error {
				called = true
				if !strings.Contains(reason, verb) || utf8.RuneCountInString(reason) > 300 || strings.IndexFunc(reason, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
					t.Errorf("invalid native reason: %q", reason)
				}
				if !strings.Contains(stderr.String(), details) {
					t.Error("full rule details missing before native confirmation")
				}
				return errors.New("cancelled")
			}
			if code := a.runRuleFollowThrough([]string{verb, sessionRefPrefix + scope.Key(), "unverified"}); code == exitOK || !called {
				t.Fatalf("confirmation: exit=%d called=%v stderr=%s", code, called, stderr)
			}
		})
	}
}

func TestReturnUnverifiedHandoffKeepsRulesOpen(t *testing.T) {
	isolateHome(t)
	scope := goalScope(t, "return-unverified", t.TempDir())
	_, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.TrackObligation(s, constraints.ActiveRule{UID: "review", RevisionUID: "revision", Source: constraints.SourceRepo, Text: "Review the work"}, scope.Checkout, "enforced")
		s.FollowThrough.Pending = "unverified"
		s.FollowThrough.PendingRepair = "unverified"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	oldConfirm, oldOS := confirmOutOfBand, lmsGOOS
	t.Cleanup(func() { confirmOutOfBand, lmsGOOS = oldConfirm, oldOS })
	lmsGOOS = "darwin"
	confirmed := false
	confirmOutOfBand = func(_ io.Writer, reason string) error {
		confirmed = strings.Contains(reason, "return-handoff")
		return nil
	}
	ref := sessionRefPrefix + scope.Key()
	a, stdout, stderr := testApp(nil)
	a.enterMachineMode()
	if code := a.finishMachine(a.runRuleFollowThrough([]string{"return-handoff", ref, "unverified"})); code != exitOK || !confirmed {
		t.Fatalf("return failed: %d %s", code, stderr)
	}
	events := requireMachineLines(t, stdout.String())
	if events[len(events)-1]["ok"] != true {
		t.Fatal("missing return confirmation")
	}
	if code := a.runRuleFollowThrough([]string{"review-handoff", ref}); code == exitOK {
		t.Fatal("stale retry reopened the decision")
	}
	s, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	waiting, _ := sessionDecisions(sessionRef{tool: scope.Provider, state: s})
	if len(waiting) != 0 || s.FollowThrough.PendingRepair != "" || s.FollowThrough.Grant != nil || len(constraints.OutstandingObligations(s)) != 1 {
		t.Fatal("return must remove the question without granting or satisfying the rule")
	}
}
