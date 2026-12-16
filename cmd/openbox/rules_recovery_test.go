package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

func recoveryWrite(t *testing.T, file string, rules ...rulefile.V2Rule) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, rulefile.MarshalV2(rules), 0600); err != nil {
		t.Fatal(err)
	}
}

func recoveryRule() rulefile.V2Rule {
	return rulefile.V2Rule{ID: "guard", Text: "Keep changes out of example-backend", ScopePaths: []string{"src/**"}, Status: "active", Owner: "team", OnViolation: "approve", Reference: "team-policy"}
}

func recoveryPreview(t *testing.T, root string, personal bool) *ruleCandidate {
	t.Helper()
	a, out, errs := testApp(nil)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if code := a.previewRecompile(t.Context(), root, home, compileRequest{Rule: &compileReference{ID: "guard", Personal: personal}}, false); code != exitOK {
		t.Fatalf("preview: %d %s", code, errs.String())
	}
	var view compileView
	if err := json.Unmarshal(out.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Candidate == nil {
		t.Fatal("preview omitted candidate")
	}
	return view.Candidate
}

func recoveryJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestRulesRecoveryPreviewApplyPreservesSourceWithoutInference(t *testing.T) {
	for _, personal := range []bool{false, true} {
		name := "repository"
		if personal {
			name = "personal"
		}
		t.Run(name, func(t *testing.T) {
			root, calls := rulesFixture(t)
			file := filepath.Join(root, localcore.RepoRuleFile)
			if personal {
				home, _ := devconfig.Home()
				file = filepath.Join(home, localcore.UserRuleFile)
			}
			recoveryWrite(t, file, recoveryRule())
			source := mustRead(t, file)
			c := recoveryPreview(t, root, personal)
			if *calls != 1 || c.Rule.Owner != "team" || c.Rule.Status != "active" || c.Rule.OnViolation != "approve" || !reflect.DeepEqual(c.Rule.Paths, []string{"src/**"}) {
				t.Fatalf("candidate %+v, calls %d", c, *calls)
			}
			if _, err := os.Stat(rulelock.PathFor(file)); !os.IsNotExist(err) {
				t.Fatalf("preview wrote lock: %v", err)
			}
			input := recoveryJSON(t, setRequest{ID: c.ID, Recompile: c})
			reasons := fakeConfirm(t, nil)
			args := []string{"set", "--json", "--repo", root}
			if personal {
				args = append(args, "--personal")
			}
			if _, code, errs := runRulesJSON(t, input, append(args, "--dry-run")...); code != exitOK {
				t.Fatalf("dry run: %d %s", code, errs)
			}
			if len(*reasons) != 0 {
				t.Fatal("dry run requested confirmation")
			}
			if _, err := os.Stat(rulelock.PathFor(file)); !os.IsNotExist(err) {
				t.Fatalf("dry run wrote lock: %v", err)
			}
			if _, code, errs := runRulesJSON(t, input, args...); code != exitOK {
				t.Fatalf("apply: %d %s", code, errs)
			}
			if *calls != 1 || len(*reasons) != 1 || !bytes.Equal(source, mustRead(t, file)) {
				t.Fatalf("apply changed source or inferred: calls %d, confirmations %d", *calls, len(*reasons))
			}
			lock, err := rulelock.Read(rulelock.PathFor(file))
			if err != nil || len(lock.Entries) != 1 {
				t.Fatalf("lock %+v %v", lock, err)
			}
			if lock.Entries[0].Method != c.Compiled.Method || lock.Entries[0].Model != c.Compiled.Model {
				t.Fatalf("saved candidate mismatch: %+v", lock.Entries[0])
			}
			c2 := recoveryPreview(t, root, personal)
			if *calls != 2 || c2.Current == nil || c2.Current.CheckRevisionUID != lock.Entries[0].CheckRevisionUID {
				t.Fatalf("force preview skipped fresh check: calls %d, candidate %+v", *calls, c2)
			}
		})
	}
}

func TestRulesRecoveryRejectsChangedSourceOrCheck(t *testing.T) {
	for _, change := range []string{"text", "scope", "owner", "policy", "reference", "disabled", "deleted", "check"} {
		t.Run(change, func(t *testing.T) {
			root, calls := rulesFixture(t)
			file := filepath.Join(root, localcore.RepoRuleFile)
			r := recoveryRule()
			recoveryWrite(t, file, r)
			c := recoveryPreview(t, root, false)
			switch change {
			case "text":
				r.Text += " during review"
			case "scope":
				r.ScopePaths = []string{"lib/**"}
			case "owner":
				r.Owner = "another-team"
			case "policy":
				r.OnViolation = "block"
			case "reference":
				r.Reference = "new-policy"
			case "disabled":
				r.Status = "disabled"
			case "deleted":
				recoveryWrite(t, file)
			case "check":
				fr, err := readCompileRule(file, rulefile.Options{}, r.ID)
				if err != nil {
					t.Fatal(err)
				}
				err = rulelock.Update(rulelock.PathFor(file), func(f *rulelock.File) error {
					return f.Put(fr, rulelock.Entry{Method: "judged", Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": r.Text}}, "different-model", "different-prompt")
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if change != "deleted" && change != "check" {
				recoveryWrite(t, file, r)
			}
			before, _ := os.ReadFile(rulelock.PathFor(file))
			a, _, _ := testApp(nil)
			if _, err := a.applyRecompile(file, rulefile.Options{}, setRequest{ID: c.ID, Recompile: c}, false); err == nil {
				t.Fatal("stale candidate applied")
			}
			after, _ := os.ReadFile(rulelock.PathFor(file))
			if *calls != 1 || !bytes.Equal(before, after) {
				t.Fatalf("rejected apply changed lock or inferred: %d calls", *calls)
			}
		})
	}
}

func TestRulesRecoveryRejectsMalformedCandidates(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, localcore.RepoRuleFile)
	recoveryWrite(t, file, recoveryRule())
	original := recoveryPreview(t, root, false)
	for _, kind := range []string{"id", "revision", "nested", "method", "expression", "examples", "preview examples", "applicability", "judged criterion"} {
		t.Run(kind, func(t *testing.T) {
			var c ruleCandidate
			if err := json.Unmarshal([]byte(recoveryJSON(t, original)), &c); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "id":
				c.ID = "other"
			case "revision":
				c.Revision = "stale"
			case "nested":
				c.Compiled.Candidate = &ruleCandidate{}
			case "method":
				c.Compiled.Method = "unknown"
			case "expression":
				c.Compiled.Check["expr"] = "false"
			case "examples":
				c.Compiled.Check["examples"] = []any{map[string]any{"action": "Edit example-backend/src/app.ts", "expect": "allow"}}
			case "preview examples":
				c.Compiled.Examples = nil
			case "applicability":
				c.Compiled.Check["applies_to"] = map[string]any{"kinds": []any{"edit"}, "paths": []any{"elsewhere/**"}}
			case "judged criterion":
				c.Compiled.Method = "judged"
				c.Compiled.Check = map[string]any{"engine": "judge", "family": "text-criterion", "criterion": "other rule"}
			}
			a, _, _ := testApp(nil)
			if _, err := a.applyRecompile(file, rulefile.Options{}, setRequest{ID: original.ID, Recompile: &c}, false); err == nil {
				t.Fatal("invalid candidate applied")
			}
			if _, err := os.Stat(rulelock.PathFor(file)); !os.IsNotExist(err) {
				t.Fatalf("invalid candidate wrote lock: %v", err)
			}
		})
	}
}

func TestRulesRecoveryBatchSavesPriorSuccessAndRejectsLateResult(t *testing.T) {
	root, _ := rulesFixture(t)
	home, _ := devconfig.Home()
	file := filepath.Join(root, localcore.RepoRuleFile)
	recoveryWrite(t, file, rulefile.V2Rule{ID: "first", Text: "First review rule"}, rulefile.V2Rule{ID: "second", Text: "Second review rule"}, rulefile.V2Rule{ID: "third", Text: "Third review rule"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	rulesCompiler = func(*app, string) celcheck.Proposer {
		return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
			calls++
			if calls == 2 {
				cancel()
			}
			return celcheck.Proposal{CannotExpress: true}, nil
		}
	}
	a, out, errs := testApp(nil)
	if code := a.compileAllContext(ctx, root, home, false); code != exitError {
		t.Fatalf("batch code %d: %s", code, errs.String())
	}
	lock, err := rulelock.Read(rulelock.PathFor(file))
	if err != nil || len(lock.Entries) != 1 || lock.Entries[0].ID != "first" || calls != 2 {
		t.Fatalf("partial lock %+v, error %v, calls %d", lock, err, calls)
	}
	var files []compileFileResult
	if err := json.Unmarshal(out.Bytes(), &files); err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || !reflect.DeepEqual(files[0].Compiled, []string{"first"}) || !reflect.DeepEqual(files[0].Cancelled, []string{"second", "third"}) || files[0].Remaining != 2 {
		t.Fatalf("batch result %+v", files)
	}
}

func TestRulesRecoveryBatchSkipsFreshAndDisabledRules(t *testing.T) {
	root, calls := rulesFixture(t)
	home, _ := devconfig.Home()
	file := filepath.Join(root, localcore.RepoRuleFile)
	recoveryWrite(t, file, rulefile.V2Rule{ID: "fresh", Text: "Fresh review rule"}, rulefile.V2Rule{ID: "disabled", Text: "Disabled review rule", Status: "disabled"}, rulefile.V2Rule{ID: "unchecked", Text: "Unchecked review rule"})
	fr, err := readCompileRule(file, rulefile.Options{}, "fresh")
	if err != nil {
		t.Fatal(err)
	}
	if err := rulelock.Update(rulelock.PathFor(file), func(f *rulelock.File) error {
		return f.Put(fr, rulelock.Entry{Method: "judged", Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": fr.Instruction}}, "model", "prompt")
	}); err != nil {
		t.Fatal(err)
	}
	// The fresh rule is already classified, so the batch asks nothing of it.
	if err := storeRuleClass(t.Context(), home, file, rulefile.ScopeRepo, fr, celcheck.Outcome{Applicability: ruleclass.Unclear}); err != nil {
		t.Fatal(err)
	}
	a, out, errs := testApp(nil)
	if code := a.compileAll(root, home); code != exitOK {
		t.Fatalf("batch %d %s", code, errs.String())
	}
	var files []compileFileResult
	if err := json.Unmarshal(out.Bytes(), &files); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 || len(files) != 1 || !reflect.DeepEqual(files[0].Skipped, []string{"fresh", "disabled"}) || !reflect.DeepEqual(files[0].Compiled, []string{"unchecked"}) || files[0].Remaining != 0 {
		t.Fatalf("calls %d, results %+v", *calls, files)
	}
}

func TestRulesRecoveryBatchDetectsConcurrentChanges(t *testing.T) {
	for _, change := range []string{"text", "disabled", "deleted", "check"} {
		t.Run(change, func(t *testing.T) {
			root, _ := rulesFixture(t)
			home, _ := devconfig.Home()
			file := filepath.Join(root, localcore.RepoRuleFile)
			r := recoveryRule()
			recoveryWrite(t, file, r)
			var expectedLock []byte
			rulesCompiler = func(*app, string) celcheck.Proposer {
				return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
					switch change {
					case "text":
						r.Text += " after editing"
						recoveryWrite(t, file, r)
					case "disabled":
						r.Status = "disabled"
						recoveryWrite(t, file, r)
					case "deleted":
						recoveryWrite(t, file)
					case "check":
						fr, err := readCompileRule(file, rulefile.Options{}, r.ID)
						if err != nil {
							t.Fatal(err)
						}
						if err := rulelock.Update(rulelock.PathFor(file), func(f *rulelock.File) error {
							return f.Put(fr, rulelock.Entry{Method: "judged", Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": r.Text}}, "other-model", "other-prompt")
						}); err != nil {
							t.Fatal(err)
						}
						expectedLock = mustRead(t, rulelock.PathFor(file))
					}
					return celcheck.Proposal{CannotExpress: true}, nil
				}
			}
			a, out, _ := testApp(nil)
			if code := a.compileAll(root, home); code != exitError {
				t.Fatalf("batch accepted concurrent %s", change)
			}
			var files []compileFileResult
			if err := json.Unmarshal(out.Bytes(), &files); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(rulelock.PathFor(file))
			if len(files) != 1 || len(files[0].Conflicts) != 1 || len(files[0].Compiled) != 0 || !bytes.Equal(got, expectedLock) {
				t.Fatalf("conflict result %+v, saved %s", files, got)
			}
		})
	}
}

func TestRulesRecoveryCompilationLeaseIsSharedByPersonalSources(t *testing.T) {
	root, calls := rulesFixture(t)
	home, _ := devconfig.Home()
	personal := filepath.Join(home, localcore.UserRuleFile)
	recoveryWrite(t, personal, rulefile.V2Rule{ID: "guard", Text: "Shared personal review rule"})
	release, err := compilationLease(personal)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if again, err := compilationLease(personal); err == nil {
		again()
		t.Fatal("duplicate source lease accepted")
	}
	for _, repo := range []string{root, t.TempDir()} {
		a, out, _ := testApp(nil)
		if code := a.compileAll(repo, home); code != exitError {
			t.Fatal("personal source compiled under another lease")
		}
		var files []compileFileResult
		if err := json.Unmarshal(out.Bytes(), &files); err != nil {
			t.Fatal(err)
		}
		if len(files) != 1 || !strings.Contains(files[0].Note, "another compilation") || files[0].Remaining != 1 || *calls != 0 {
			t.Fatalf("lease result %+v, calls %d", files, *calls)
		}
	}
	release()
	a, _, errs := testApp(nil)
	if code := a.compileAll(root, home); code != exitOK || *calls != 1 {
		t.Fatalf("released lease: %d %s, calls %d", code, errs.String(), *calls)
	}
}

func TestRulesRecoveryAgentRestrictionAndNativeConfirmation(t *testing.T) {
	root, calls := rulesFixture(t)
	file := filepath.Join(root, localcore.RepoRuleFile)
	recoveryWrite(t, file, recoveryRule())
	t.Setenv("CLAUDECODE", "1")
	if _, code, errs := runRulesJSON(t, "", "compile", "--all"); code == exitOK || !strings.Contains(errs, "governed agent session") || *calls != 0 {
		t.Fatalf("agent batch: %d %s, calls %d", code, errs, *calls)
	}
	c := recoveryPreview(t, root, false)
	input := recoveryJSON(t, setRequest{ID: c.ID, Recompile: c})
	reasons := fakeConfirm(t, nil)
	if _, code, errs := runRulesJSON(t, input, "set", "--json"); code == exitOK || !strings.Contains(errs, "governed agent session") {
		t.Fatalf("agent Apply: %d %s", code, errs)
	}
	if len(*reasons) != 0 {
		t.Fatal("agent Apply opened confirmation")
	}
	if _, code, errs := runRulesJSON(t, input, "set", "--json", "--dry-run"); code != exitOK {
		t.Fatalf("agent dry run: %d %s", code, errs)
	}
	t.Setenv("CLAUDECODE", "")
	declined := fakeConfirm(t, errNotConfirmed)
	if _, code, _ := runRulesJSON(t, input, "set", "--json"); code == exitOK {
		t.Fatal("declined Apply succeeded")
	}
	if len(*declined) != 1 {
		t.Fatalf("confirmation count %d", len(*declined))
	}
	if _, err := os.Stat(rulelock.PathFor(file)); !os.IsNotExist(err) {
		t.Fatalf("declined Apply wrote lock: %v", err)
	}
	accepted := fakeConfirm(t, nil)
	if _, code, errs := runRulesJSON(t, input, "set", "--json"); code != exitOK || len(*accepted) != 1 || *calls != 1 {
		t.Fatalf("confirmed Apply: %d %s, prompts %d, calls %d", code, errs, len(*accepted), *calls)
	}
}

func TestRulesRecoveryBatchContinuesAfterRuleFailureButStopsUnavailableModel(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		name := "rule failure"
		if unavailable {
			name = "model unavailable"
		}
		t.Run(name, func(t *testing.T) {
			root, _ := rulesFixture(t)
			home, _ := devconfig.Home()
			file := filepath.Join(root, localcore.RepoRuleFile)
			recoveryWrite(t, file, rulefile.V2Rule{ID: "first", Text: "First rule"}, rulefile.V2Rule{ID: "second", Text: "Second rule"})
			calls := 0
			rulesCompiler = func(*app, string) celcheck.Proposer {
				return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
					calls++
					if calls == 1 {
						if unavailable {
							return celcheck.Proposal{}, &lms.Error{Code: lms.CodeModelNotReady}
						}
						return celcheck.Proposal{}, errors.New("invalid provider response")
					}
					return celcheck.Proposal{CannotExpress: true}, nil
				}
			}
			a, out, _ := testApp(nil)
			if code := a.compileAll(root, home); code != exitError {
				t.Fatal("failed batch returned success")
			}
			var files []compileFileResult
			if err := json.Unmarshal(out.Bytes(), &files); err != nil {
				t.Fatal(err)
			}
			if len(files) != 1 || len(files[0].Failed) != 1 {
				t.Fatalf("batch result %+v", files)
			}
			if unavailable {
				if calls != 1 || len(files[0].Skipped) != 1 || files[0].Remaining != 2 {
					t.Fatalf("unavailable: calls %d, result %+v", calls, files)
				}
			} else {
				if calls != 2 || !reflect.DeepEqual(files[0].Compiled, []string{"second"}) || files[0].Remaining != 1 {
					t.Fatalf("rule failure: calls %d, result %+v", calls, files)
				}
			}
		})
	}
}

func TestRulesRecoveryStorageCancellationDoesNotWrite(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, localcore.RepoRuleFile)
	recoveryWrite(t, file, recoveryRule())
	fr, err := readCompileRule(file, rulefile.Options{}, "guard")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = rulelock.UpdateContext(ctx, rulelock.PathFor(file), func(f *rulelock.File) error {
		if err := f.Put(fr, rulelock.Entry{Method: "judged", Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": fr.Instruction}}, "model", "prompt"); err != nil {
			return err
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("storage cancellation: %v", err)
	}
	if _, err := os.Stat(rulelock.PathFor(file)); !os.IsNotExist(err) {
		t.Fatalf("cancelled storage wrote lock: %v", err)
	}
}

func recoveryGoldenDocument(t *testing.T, name, output, root, home string) {
	t.Helper()
	requireMachineLines(t, output)
	lines := strings.Split(strings.TrimSpace(output), "\n")
	normalized := strings.NewReplacer(root, "/fixture/repo", home, "/fixture/home").Replace(lines[len(lines)-1])
	var doc map[string]any
	if err := json.Unmarshal([]byte(normalized), &doc); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	todayGolden(t, "rules-recovery/"+name+".json.golden", string(raw)+"\n")
}

func TestRulesRecoveryBatchMachineContract(t *testing.T) {
	for _, state := range []string{"success", "partial", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			root, _ := rulesFixture(t)
			home, _ := devconfig.Home()
			file := filepath.Join(root, localcore.RepoRuleFile)
			recoveryWrite(t, file, rulefile.V2Rule{ID: "first", Text: "Review the first change"}, rulefile.V2Rule{ID: "second", Text: "Review the second change"}, rulefile.V2Rule{ID: "disabled", Text: "Review the disabled change", Status: "disabled"})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			rulesCompiler = func(*app, string) celcheck.Proposer {
				return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
					calls++
					if calls == 2 {
						if state == "cancelled" {
							cancel()
						}
						if state == "partial" {
							return celcheck.Proposal{}, errors.New("invalid provider response")
						}
					}
					return celcheck.Proposal{CannotExpress: true}, nil
				}
			}
			a, out, errs := testApp(nil)
			wantCode := exitError
			if state == "success" {
				wantCode = exitOK
			}
			if code := a.compileAllContext(ctx, root, home, true); code != wantCode {
				t.Fatalf("batch exit %d, want %d: %s", code, wantCode, errs.String())
			}
			recoveryGoldenDocument(t, "batch-"+state, out.String(), root, home)
		})
	}
}

func TestRulesRecoverySelectedPreviewMachineContract(t *testing.T) {
	root, _ := rulesFixture(t)
	home, _ := devconfig.Home()
	file := filepath.Join(root, localcore.RepoRuleFile)
	r := recoveryRule()
	recoveryWrite(t, file, r)
	fr, err := readCompileRule(file, rulefile.Options{}, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := rulelock.Update(rulelock.PathFor(file), func(f *rulelock.File) error {
		return f.Put(fr, rulelock.Entry{Method: "judged", Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": r.Text}, Explanation: "The existing check asks the selected model."}, "previous-model", "previous-prompt")
	}); err != nil {
		t.Fatal(err)
	}
	a, out, errs := testApp(nil)
	if code := a.previewRecompile(t.Context(), root, home, compileRequest{Rule: &compileReference{ID: r.ID}}, true); code != exitOK {
		t.Fatalf("preview: %d %s", code, errs.String())
	}
	recoveryGoldenDocument(t, "selected-preview", out.String(), root, home)
}

func TestRulesRecoveryPreviewDefaultMetadata(t *testing.T) {
	for _, action := range []string{"", "acknowledge"} {
		name := "implicit policy"
		if action != "" {
			name = "explicit acknowledge"
		}
		t.Run(name, func(t *testing.T) {
			root, _ := rulesFixture(t)
			file := filepath.Join(root, localcore.RepoRuleFile)
			recoveryWrite(t, file, rulefile.V2Rule{ID: "guard", Text: "Keep changes out of example-backend", OnViolation: action})
			c := recoveryPreview(t, root, false)
			if c.Rule.Status != "active" || c.Rule.Owner != rulefile.DefaultRepoOwner || !reflect.DeepEqual(c.Rule.Paths, []string{"**"}) || c.Rule.OnViolation != action {
				t.Fatalf("preview defaults: %+v", c.Rule)
			}
		})
	}
}

func TestRulesRecoveryUnavailableModelStopsAcrossSources(t *testing.T) {
	for _, code := range []string{lms.CodeModelNotReady, lms.CodeIntelligenceDisabled, lms.CodeDeviceNotEligible} {
		t.Run(code, func(t *testing.T) {
			root, _ := rulesFixture(t)
			home, _ := devconfig.Home()
			repository := filepath.Join(root, localcore.RepoRuleFile)
			personal := filepath.Join(home, localcore.UserRuleFile)
			recoveryWrite(t, repository, rulefile.V2Rule{ID: "repo-first", Text: "First repository rule"}, rulefile.V2Rule{ID: "repo-second", Text: "Second repository rule"})
			recoveryWrite(t, personal, rulefile.V2Rule{ID: "personal-first", Text: "First personal rule"}, rulefile.V2Rule{ID: "personal-second", Text: "Second personal rule"})
			calls := 0
			rulesCompiler = func(*app, string) celcheck.Proposer {
				return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
					calls++
					return celcheck.Proposal{}, &lms.Error{Code: code}
				}
			}
			a, out, _ := testApp(nil)
			if exit := a.compileAll(root, home); exit != exitError {
				t.Fatal("unavailable model batch reported success")
			}
			var files []compileFileResult
			if err := json.Unmarshal(out.Bytes(), &files); err != nil {
				t.Fatal(err)
			}
			if calls != 1 || len(files) != 2 || len(files[0].Failed) != 1 || len(files[0].Skipped) != 1 {
				t.Fatalf("calls %d, files %+v", calls, files)
			}
			if files[1].File != personal || !reflect.DeepEqual(files[1].Skipped, []string{"personal-first: selected model unavailable", "personal-second: selected model unavailable"}) || len(files[1].Compiled) != 0 || len(files[1].Failed) != 0 {
				t.Fatalf("personal source was attempted: %+v", files[1])
			}
			for _, file := range files {
				if file.Remaining != 2 || file.RemainingUnknown {
					t.Fatalf("unavailable model lost known count: %+v", file)
				}
				if _, err := os.Stat(rulelock.PathFor(file.File)); !os.IsNotExist(err) {
					t.Fatalf("unavailable source wrote check: %v", err)
				}
			}
		})
	}
}

func TestRulesRecoveryUnknownRemainingCountOnSourceFailure(t *testing.T) {
	for _, failure := range []string{"initial read", "initial parse", "recount read", "recount parse", "recount lock"} {
		t.Run(failure, func(t *testing.T) {
			root, _ := rulesFixture(t)
			home, _ := devconfig.Home()
			file := filepath.Join(root, localcore.RepoRuleFile)
			recoveryWrite(t, file, recoveryRule())
			corrupt := func() {
				switch failure {
				case "initial read":
					if err := os.Remove(file); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(file, 0700); err != nil {
						t.Fatal(err)
					}
				case "initial parse", "recount parse":
					if err := os.WriteFile(file, []byte("version: 2\nrules: ["), 0600); err != nil {
						t.Fatal(err)
					}
				case "recount read":
					if err := os.Remove(file); err != nil {
						t.Fatal(err)
					}
				case "recount lock":
					if err := os.WriteFile(rulelock.PathFor(file), []byte("version: 1\nentries: ["), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			calls := 0
			rulesCompiler = func(*app, string) celcheck.Proposer {
				return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
					calls++
					corrupt()
					return celcheck.Proposal{CannotExpress: true}, nil
				}
			}
			initial := strings.HasPrefix(failure, "initial")
			if initial {
				corrupt()
			}
			a, out, _ := testApp(nil)
			if code := a.compileAllContext(t.Context(), root, home, true); code != exitError {
				t.Fatal("source failure reported success")
			}
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			var result struct {
				Event string              `json:"event"`
				OK    bool                `json:"ok"`
				Files []compileFileResult `json:"files"`
			}
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &result); err != nil {
				t.Fatal(err)
			}
			if result.Event != "result" || result.OK || len(result.Files) != 1 || !result.Files[0].RemainingUnknown || result.Files[0].Note == "" {
				t.Fatalf("unknown remaining count missing: %+v", result)
			}
			wantCalls := 1
			if initial {
				wantCalls = 0
			}
			if calls != wantCalls {
				t.Fatalf("calls %d, want %d", calls, wantCalls)
			}
			if !initial {
				found := false
				for _, line := range lines {
					var event struct {
						Event string          `json:"event"`
						File  json.RawMessage `json:"file"`
					}
					if err := json.Unmarshal([]byte(line), &event); err != nil {
						t.Fatal(err)
					}
					if event.Event != "compilation_file" {
						continue
					}
					var progress compileFileResult
					if err := json.Unmarshal(event.File, &progress); err != nil {
						t.Fatal(err)
					}
					if !progress.RemainingUnknown {
						t.Fatalf("progress represented failed recount as known: %+v", progress)
					}
					found = true
				}
				if !found {
					t.Fatal("missing post-save progress after recount failure")
				}
			}
		})
	}
}

func TestRulesRecoveryProgressRecountsAfterEachSave(t *testing.T) {
	root, _ := rulesFixture(t)
	home, _ := devconfig.Home()
	file := filepath.Join(root, localcore.RepoRuleFile)
	recoveryWrite(t, file, rulefile.V2Rule{ID: "first", Text: "First review"}, rulefile.V2Rule{ID: "second", Text: "Second review"}, rulefile.V2Rule{ID: "third", Text: "Third review"}, rulefile.V2Rule{ID: "disabled", Text: "Disabled review", Status: "disabled"})
	a, out, errs := testApp(nil)
	if code := a.compileAllContext(t.Context(), root, home, true); code != exitOK {
		t.Fatalf("batch %d: %s", code, errs.String())
	}
	var remaining, compiled []int
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var event struct {
			Event string          `json:"event"`
			File  json.RawMessage `json:"file"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.Event != "compilation_file" {
			continue
		}
		var progress compileFileResult
		if err := json.Unmarshal(event.File, &progress); err != nil {
			t.Fatal(err)
		}
		if progress.File != file || progress.RemainingUnknown {
			t.Fatalf("invalid source progress: %+v", progress)
		}
		remaining = append(remaining, progress.Remaining)
		compiled = append(compiled, len(progress.Compiled))
	}
	if !reflect.DeepEqual(remaining, []int{2, 1, 0}) || !reflect.DeepEqual(compiled, []int{1, 2, 3}) {
		t.Fatalf("progress remaining %v, compiled %v", remaining, compiled)
	}
}
