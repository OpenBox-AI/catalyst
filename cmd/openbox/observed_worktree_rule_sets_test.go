package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type observedRuleFixture struct {
	label, expression, scope string
	reminder                 bool
	defaultAction            bool
	transferScope            bool
}

func writeObservedRuleSet(t *testing.T, root string, rules ...observedRuleFixture) (string, map[string]string) {
	t.Helper()
	path, err := localcore.PrepareRepoRulePath(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	var document strings.Builder
	document.WriteString("version: 2\nrules:\n")
	for _, r := range rules {
		fmt.Fprintf(&document, "  - id: %s\n    text: Follow the %s requirement\n", r.label, r.label)
		if !r.defaultAction {
			document.WriteString("    on_violation: warn\n")
		}
		if r.transferScope {
			document.WriteString("    scope: { selector: { version: 2, server: test-tools, operation: transfer_funds, review_above_pence: 100000 } }\n")
		}
		if r.scope != "" {
			fmt.Fprintf(&document, "    scope: { paths: [%q] }\n", r.scope)
		}
	}
	if err := os.WriteFile(path, []byte(document.String()), 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := rulefile.Parse([]byte(document.String()))
	if err != nil {
		t.Fatal(err)
	}
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	for i, fr := range parsed {
		r := rules[i]
		class := ruleclass.Action
		entry := rulelock.Entry{Method: rulelock.MethodExact, Check: map[string]any{"engine": "cel", "input_version": 1, "expr": r.expression}}
		if r.reminder {
			class = ruleclass.Workflow
		}
		if r.expression == "" {
			entry = rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": fr.Instruction}}
		}
		if err := lock.Put(fr, entry, "fixture", "fixture"); err != nil {
			t.Fatal(err)
		}
		key := ruleclass.Key{Source: path, Rule: ruleclass.RuleID(rulefile.ScopeRepo, fr.Label), Text: fr.Instruction, Version: lms.RuleCompilePromptVersion}
		if err := ruleclass.Put(t.Context(), home, key, ruleclass.Entry{Class: class}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rulelock.Write(rulelock.PathFor(path), lock); err != nil {
		t.Fatal(err)
	}
	uids := map[string]string{}
	for _, rule := range rulefile.UncheckedRules(parsed, rulefile.ScopeRepo, root) {
		uids[rule.Label] = rule.RuleUID
	}
	return path, uids
}

func TestObservedWorktreeRuleSets(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := os.Getenv("OPENBOX_TEST_HOOK_BINARY")
	if bin == "" {
		name := "openbox"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		bin = buildHookIntegrationCLI(t, name)
	} else if !filepath.IsAbs(bin) {
		t.Fatal("OPENBOX_TEST_HOOK_BINARY must be absolute")
	}
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			for _, scenario := range []string{"both-repositories", "session-rules-unavailable", "deferred-checkout-rule"} {
				t.Run(scenario, func(t *testing.T) {
					f := newObservedWorktreeFixture(t, bin, tool, true)
					checkout := filepath.Join(filepath.Dir(f.repo), "alternate")
					if err := os.Mkdir(checkout, 0700); err != nil {
						t.Fatal(err)
					}
					git := exec.CommandContext(t.Context(), "git", "-C", checkout, "init", "-q")
					git.Env = f.env
					if b, err := git.CombinedOutput(); err != nil {
						t.Fatalf("git init: %v %s", err, b)
					}
					profile := filepath.Join(filepath.Dir(f.repo), "user-home")
					t.Setenv("HOME", profile)
					t.Setenv("XDG_CACHE_HOME", filepath.Join(profile, "cache"))
					t.Setenv("LocalAppData", filepath.Join(profile, "cache"))
					shared := observedRuleFixture{label: "shared-rule", expression: `added_matches("**", "changed")`}
					sessionPath, sessionUIDs := writeObservedRuleSet(t, f.repo, observedRuleFixture{label: "session-everywhere", expression: `added_matches("**", "changed")`}, observedRuleFixture{label: "session-local", expression: `added_matches("**", "changed")`, scope: "only-here/**"}, shared)
					checkoutRules := []observedRuleFixture{{label: "checkout-guard", expression: `added_matches("guard.txt", "changed")`, scope: "guard.txt"}, shared, {label: "checkout-reminder", reminder: true}}
					deferred := scenario == "deferred-checkout-rule"
					var releaseJudge func()
					if deferred {
						checkoutRules = append(checkoutRules, observedRuleFixture{label: "checkout-judged"})
						releaseJudge = configureObservedCheckoutScorer(t, &f)
					}
					_, checkoutUIDs := writeObservedRuleSet(t, checkout, checkoutRules...)
					if sessionUIDs["shared-rule"] == "" || sessionUIDs["shared-rule"] != checkoutUIDs["shared-rule"] {
						t.Fatal("fixture rules must share a UID")
					}
					script, body, invoke := "change.sh", "echo changed > guard.txt\n", "/bin/sh change.sh"
					if runtime.GOOS == "windows" {
						script, body, invoke = "change.cmd", "@echo changed>guard.txt\r\n", "change.cmd"
					}
					if err := os.WriteFile(filepath.Join(checkout, script), []byte(body), 0600); err != nil {
						t.Fatal(err)
					}
					cmd := "cd ../alternate && " + invoke
					native := observedNativeCommand(tool, cmd)
					personalWarningContext(t, f.hookAs(t, "PreToolUse", "write-other", cmd, native))
					if deferred {
						f.hookAs(t, "PreToolUse", "overlapping", cmd, native)
					}
					runObservedCheckoutCommand(t, f, cmd)
					if scenario == "session-rules-unavailable" {
						if err := os.WriteFile(sessionPath, []byte("version: invalid\n"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					post := f.hookAs(t, "PostToolUse", "write-other", cmd, native)
					if deferred {
						runObservedCheckoutCommand(t, f, cmd)
						f.hookAs(t, "PostToolUse", "overlapping", cmd, native)
						releaseJudge()
						assertObservedCheckoutDelivery(t, f, checkoutUIDs["checkout-judged"])
						return
					}
					var matched []trace.Record
					for _, r := range f.observations(t) {
						if r.Detail["changed_files"] == float64(1) {
							matched = append(matched, r)
						}
					}
					if len(matched) != 1 {
						t.Fatalf("expected one changed checkout: %+v", f.observations(t))
					}
					var d struct {
						Paths      []struct{ Path string }
						Considered []struct {
							Label, Result string
							UID           string `json:"rule_uid"`
							Set           string `json:"rule_set"`
						}
						Gaps []string
					}
					b, err := json.Marshal(matched[0].Detail)
					if err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(b, &d); err != nil {
						t.Fatal(err)
					}
					if len(d.Paths) != 1 || d.Paths[0].Path != "guard.txt" {
						t.Fatalf("observed paths %+v", d.Paths)
					}
					counts := map[string]int{}
					for _, r := range d.Considered {
						counts[r.Label]++
						switch r.Label {
						case "checkout-guard", "session-everywhere", "shared-rule":
							wantSet := "session"
							if r.Label == "checkout-guard" || scenario == "session-rules-unavailable" {
								wantSet = "checkout"
							}
							uids := sessionUIDs
							if wantSet == "checkout" {
								uids = checkoutUIDs
							}
							if r.Result != "breaks" || r.Set != wantSet || r.UID == "" || r.UID != uids[r.Label] {
								t.Errorf("%s row is %+v, want one %s violation with its own UID", r.Label, r, wantSet)
							}
						}
					}
					if counts["checkout-guard"] != 1 || counts["shared-rule"] != 1 || counts["checkout-reminder"] != 0 || counts["session-local"] != 0 {
						t.Errorf("considered counts %+v", counts)
					}
					missing := scenario == "session-rules-unavailable"
					wantSession := 1
					if missing {
						wantSession = 0
					}
					if counts["session-everywhere"] != wantSession || slices.Contains(d.Gaps, "rules_unavailable") != missing {
						t.Errorf("session count %d, gaps %v", counts["session-everywhere"], d.Gaps)
					}
					// Each failed load is recorded once for its window, even when the
					// same native command opened a window in each repository.
					wantGapCount := 0
					for _, effect := range f.observations(t) {
						if effect.HookInvocationID != matched[0].HookInvocationID {
							continue
						}
						gaps, _ := effect.Detail["gaps"].([]any)
						for _, g := range gaps {
							if g == "rules_unavailable" {
								wantGapCount++
							}
						}
					}
					gapRows, _, err := trace.Read(f.traceDir, func(r trace.Record) bool {
						return r.Stage == trace.StageNoticeGap && r.HookInvocationID == matched[0].HookInvocationID && r.Detail["reason_code"] == "rules_unavailable"
					})
					if err != nil || len(gapRows) != wantGapCount {
						t.Errorf("durable gaps %d, expected %d from window records, error %v", len(gapRows), wantGapCount, err)
					}
					for _, gap := range gapRows {
						if gap.Detail["source"] != "rule" || gap.Detail["ref"] != "session" {
							t.Errorf("incorrect failed rule set %+v", gap.Detail)
						}
					}
					if !strings.Contains(post, "checkout-guard") || !strings.Contains(post, "checkout repository alternate") {
						t.Errorf("checkout finding missing from hook output: %s", post)
					}
					if !missing && (!strings.Contains(post, "session-everywhere") || !strings.Contains(post, "session repository project")) {
						t.Errorf("session finding missing from hook output: %s", post)
					}
				})
			}
		})
	}
}

func configureObservedCheckoutScorer(t *testing.T, f *observedWorktreeFixture) func() {
	t.Helper()
	f.env = append(f.env, devconfig.EnvManagedConfig+"="+filepath.Join(filepath.Dir(f.repo), "managed.json"))
	release := make(chan struct{})
	releaseJudge := sync.OnceFunc(func() { close(release) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ State, Question string }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", 400)
			return
		}
		answer := "compliant"
		if strings.Contains(q.Question, "checkout-judged") && strings.Contains(q.State, "OpenBox observed worktree changes") && strings.Contains(q.State, "guard.txt") {
			// The verdict becomes ready only after the closing hook returned.
			<-release
			answer = "violating"
		}
		probs := map[string]float64{"compliant": 0.01, "violating": 0.01, "insufficient": 0.01}
		probs[answer] = 0.98
		if err := json.NewEncoder(w).Encode(map[string]any{"answer": answer, "probabilities": probs}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(releaseJudge)
	if err := lms.SaveInference(lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, server.URL+"/v1/score"))}); err != nil {
		t.Fatal(err)
	}
	return releaseJudge
}

func assertObservedCheckoutDelivery(t *testing.T, f observedWorktreeFixture, uid string) {
	t.Helper()
	waitForObservedJudge(t, f.scope, f.traceDir)
	state, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	breaks := 0
	for _, j := range state.PostJudgements {
		for _, v := range j.Verdicts.Items {
			if v.ID == uid && v.Result == constraints.TextBreaks && !j.Delivered {
				breaks++
			}
		}
	}
	if breaks != 1 {
		t.Fatalf("expected one undelivered judged checkout violation, got %d: %+v", breaks, state.PostJudgements)
	}
	later := func(id string) string {
		if f.tool == "muse" {
			return f.hookAs(t, "PreLLMCall", id, "", map[string]any{"request_id": id})
		}
		return f.hookAs(t, "UserPromptSubmit", id, "", map[string]any{"prompt_id": id, "prompt": "Continue updating the desktop guide."})
	}
	if out := later("next-session-call"); !strings.Contains(out, "checkout-judged") || !strings.Contains(out, "checkout repository alternate") {
		t.Fatalf("deferred checkout finding missing from next session hook: %s", out)
	}
	if out := later("following-session-call"); strings.Contains(out, "checkout-judged") {
		t.Fatalf("checkout finding repeated: %s", out)
	}
}

func observedNativeCommand(tool, command string) map[string]any {
	name, key := "Bash", "command"
	switch tool {
	case "codex":
		name, key = "exec_command", "cmd"
	case "muse":
		name = "bash"
	}
	return map[string]any{"tool_name": name, "tool_input": map[string]string{key: command}}
}
func runObservedCheckoutCommand(t *testing.T, f observedWorktreeFixture, cmd string) {
	t.Helper()
	var launch *exec.Cmd
	if runtime.GOOS == "windows" {
		launch = exec.CommandContext(t.Context(), filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", cmd)
	} else {
		launch = exec.CommandContext(t.Context(), "/bin/sh", "-c", cmd)
	}
	launch.Dir = f.repo
	launch.Env = f.env
	if out, err := launch.CombinedOutput(); err != nil {
		t.Fatalf("fixture command %v: %s", err, out)
	}
}
