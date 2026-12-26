package hookflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestSecurityJudgeModesAndGaps(t *testing.T) {
	safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	previous := runtimeATRAdjudicate
	t.Cleanup(func() { runtimeATRAdjudicate = previous })
	for _, tc := range []struct {
		name, mode, preset, answer string
		err                        error
		locked                     bool
		want                       decision.Action
	}{
		{"allow", "enforce", "recommended", lms.ATRSecurityAllow, nil, true, decision.Allow},
		{"deny", "enforce", "recommended", lms.ATRSecurityDeny, nil, false, decision.Hold},
		{"warn", "monitor", "recommended", lms.ATRSecurityDeny, nil, false, decision.Warn},
		{"absent", "enforce", "recommended", "", errors.New("no local worker"), false, decision.RecordOnly},
		{"missing-locked", "enforce", "recommended", "", errors.New("no local worker"), true, decision.Hold},
		{"timeout", "enforce", "recommended", "", context.DeadlineExceeded, false, decision.RecordOnly},
		{"timeout-locked", "enforce", "recommended", "", lms.Unavailable{Code: lms.UnavailableDeadline}, true, decision.Hold},
		{"timeout-monitor", "monitor", "lockdown", "", &lms.Error{Code: lms.CodeTimeout}, false, decision.Warn},
		{"queue-locked", "enforce", "recommended", "", &lms.Error{Code: lms.CodeBusy}, true, decision.Hold},
		{"queue-lockdown", "enforce", "lockdown", "", &lms.Error{Code: lms.CodeBusy}, false, decision.Hold},
		{"inconclusive", "enforce", "lockdown", "", lms.ErrJevInconclusive, false, decision.Hold},
		{"inconclusive-unlocked", "enforce", "recommended", "", lms.ErrJevInconclusive, false, decision.Warn},
		{"inconclusive-unlocked-monitor", "monitor", "recommended", "", lms.ErrJevInconclusive, false, decision.Warn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withTraceDir(t)
			pass := newSecurityDecision("catalyst", discard())
			pass.input.Preset = tc.preset
			pass.input.Modes[builtin.CheckThreatInToolCall] = decision.Mode{Mode: tc.mode, Locked: tc.locked}
			calls := 0
			runtimeATRAdjudicate = func(ctx context.Context, _ *lms.Client, _ lms.Session, ev lms.ATRSecurityEvidence) (string, error) {
				calls++
				if deadline, ok := ctx.Deadline(); !ok || deadline.IsZero() {
					t.Error("missing resolver deadline")
				}
				if !ev.Structural || ev.Content != "" || len(ev.RuleIDs) != 1 || ev.RuleIDs[0] != runtimeAskRule {
					t.Error("private evidence escaped structural mode")
				}
				return tc.answer, tc.err
			}
			out := EvaluateATRSecurity(t.Context(), RuntimeATRInput{pass: pass, catalyst: true, Provider: lms.Claude, Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Content: "color-code-orchid", Private: true, mode: tc.mode})
			if calls != 1 || out.verdict.Action != tc.want || out.NonOverridable || out.holdsRule(runtimeAskRule) != (tc.want == decision.Hold) || out.Warned != (tc.want == decision.Warn) ||
				out.jev.Gap() != (tc.err != nil) || strings.HasPrefix(tc.name, "timeout") != (out.jev == decision.JevTimeout) {
				t.Fatalf("security decision %+v %q", out.verdict, out.jev)
			}
			activity := NewTraceActivity(lms.Claude, "PreToolUse")
			activity.Tool = "Bash"
			ev := CatalystActionEvaluation{Checks: out.checks}
			ev.finish(activity)
			if (ev.Verdict == catalystDeny) != (tc.want == decision.Hold) || (tc.want == decision.Allow || tc.want == decision.RecordOnly) && ev.Reason != "No check denied the action." {
				t.Fatalf("wrong native decision %s %q", ev.Verdict, ev.Reason)
			}
			if strings.HasPrefix(tc.name, "inconclusive-unlocked") && (!strings.Contains(out.Reason, "did not reach a decision. Verify") || strings.Contains(out.Reason, "requires review") || strings.Contains(out.Reason, "is set to Warn")) {
				t.Fatalf("misleading undecided notice %q", out.Reason)
			}
			data := readTraceFiles(t, dir)
			if strings.Contains(data, string(trace.StageNoticeGap)) != (tc.err != nil) || strings.Contains(data, "color-code-orchid") {
				t.Error("incorrect gap record or secret content in trace")
			}
		})
	}
}

// The bundled rules refer these actions to Jev. When Jev scores one without
// reaching a decision the agent must hear about it. An outage stays a quiet gap.
func TestUndecidedActionsWarnWithBundledRules(t *testing.T) {
	safetyHome(t, devconfig.ModeStandalone)
	previous := runtimeATRAdjudicate
	t.Cleanup(func() { runtimeATRAdjudicate = previous })
	encoded := base64.StdEncoding.EncodeToString([]byte("echo ok"))
	for _, command := range []string{
		"cat /srv/backup/.aws/credentials",
		`bash -c "$(echo ` + encoded + ` | base64 -d)"`,
	} {
		for _, mode := range []string{settings.Enforce, settings.Monitor} {
			for _, tc := range []struct {
				err  error
				want decision.Action
			}{{lms.ErrJevInconclusive, decision.Warn}, {context.DeadlineExceeded, decision.RecordOnly}, {errors.New("no worker"), decision.RecordOnly}} {
				runtimeATRAdjudicate = func(context.Context, *lms.Client, lms.Session, lms.ATRSecurityEvidence) (string, error) {
					return "", tc.err
				}
				pass := newSecurityDecision("catalyst", discard())
				pass.input.Preset = "recommended"
				surface := atrToolCall(lms.Claude, "", "", "Bash", bashInput(command))
				out := EvaluateATRSecurity(t.Context(), RuntimeATRInput{pass: pass, catalyst: true, Provider: lms.Claude, Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Arguments: bashInput(command),
					Content: surface.content, scanTool: surface.scanTool, BuiltinSurface: surface.builtin, segments: surface.segments, nativeAction: surface.nativeAction, mode: mode})
				if out.verdict.Action != tc.want || out.Final != atr.VerdictAllow || !out.jev.Gap() {
					t.Errorf("%s under %s after %v: %+v", command, mode, tc.err, out.verdict)
				}
			}
		}
	}
}

func TestJevPackOnlyAndOversizeEvidence(t *testing.T) {
	safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	previous := runtimeATRAdjudicate
	t.Cleanup(func() { runtimeATRAdjudicate = previous })
	for _, tc := range []struct {
		name, text string
		private    bool
	}{
		{"pack", "printf $NOTE SOUL.md", false},
		{"oversize-pack", "printf " + strings.Repeat("x ", 4500) + " SOUL.md " + strings.Repeat("y ", 4500), false},
		{"private", "printf $NOTE SOUL.md", true},
		{"oversize", strings.Repeat("a", 8700) + " color-code-orchid " + strings.Repeat("b", 8700), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pass := newSecurityDecision("catalyst", discard())
			pass.input.Tier, pass.input.Deployment = "default", "per_user"
			in := RuntimeATRInput{Provider: lms.Claude, SessionRef: "proof-scoring", Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Content: tc.text, Private: tc.private, mode: settings.Enforce, catalyst: true, pass: pass, offline: true}
			if tc.name != "oversize" {
				in.Arguments = bashInput(tc.text)
			}
			calls := 0
			runtimeATRAdjudicate = func(ctx context.Context, c *lms.Client, s lms.Session, e lms.ATRSecurityEvidence) (string, error) {
				c.Respond = func(_ context.Context, r lms.Request) (lms.Result, error) {
					calls++
					var sent lms.ATRSecurityEvidence
					if json.Unmarshal(r.Payload, &sent) != nil || sent.Structural != tc.private || tc.private && sent.Content != "" {
						t.Fatal("invalid private evidence")
					}
					if tc.name == "oversize" {
						if !sent.Windowed || len(sent.Content) > 8192 || !strings.Contains(sent.Content, "color-code-orchid") {
							t.Fatal("oversize evidence lost matching span")
						}
					} else if tc.name == "oversize-pack" && (!sent.Windowed || !strings.Contains(sent.Content, "SOUL.md")) {
						t.Fatal("pack match missing from bounded windows")
					} else if !slices.Contains(sent.Proofs, "proof.cog/soul") || len(sent.RuleIDs) != 0 {
						t.Fatal("missing pack-only evidence")
					}
					return lms.Result(`{"verdict":"DENY"}`), nil
				}
				return previous(ctx, c, s, e)
			}
			out := EvaluateATRSecurity(lms.WithPrivate(t.Context(), tc.private), in)
			if calls != 1 || out.verdict.Action != decision.Hold || out.NonOverridable || !out.holdsRule(out.DecidingRule) {
				t.Fatalf("calls %d result %+v matches %v", calls, out.verdict, out.RuleIDs)
			}
		})
	}
}

func TestSecurityJudgeReleaseOnce(t *testing.T) {
	f := newChatHold(t)
	useRuntimeATRCases(t)
	previous := runtimeATRAdjudicate
	t.Cleanup(func() { runtimeATRAdjudicate = previous })
	runtimeATRAdjudicate = func(context.Context, *lms.Client, lms.Session, lms.ATRSecurityEvidence) (string, error) {
		return "", context.DeadlineExceeded
	}
	review := func(command string) (*CatalystReview, string) {
		in := PerCallInput{Scope: f.scope, Contract: denyContract{}, Tool: "Bash", Cwd: f.root, Input: bashInput(command)}
		pass := newSecurityDecision("catalyst", discard())
		pass.input.Preset = "lockdown"
		out := EvaluateATRSecurity(t.Context(), RuntimeATRInput{pass: pass, Provider: f.scope.Provider, Checkpoint: atr.CheckpointToolCall, Tool: in.Tool, Content: command, catalyst: true})
		if out.verdict.Action != decision.Hold || out.NonOverridable {
			t.Fatal("expected reviewable outage hold")
		}
		return f.reviewWith(t, in, out)
	}
	const proposal = "echo color-code-orchid"
	r, text := review(proposal)
	if r != nil {
		t.Fatal("released before developer answer")
	}
	label := askedLabel(t, text)
	if consumed, line := replyInChat(t, f.scope, label+": Allow once"); !consumed || !strings.Contains(line, "recorded the developer's Allow once") {
		t.Fatalf("approval failed %v, %q", consumed, line)
	}
	if r, text = review(proposal + " changed"); r != nil || askedLabel(t, text) == label {
		t.Fatal("release applied to another action")
	}
	if r, text = review(proposal); r == nil || text != "" || !r.validate(t.Context(), nil) {
		t.Fatalf("exact retry failed %q", text)
	}
	if r, _ = review(proposal); r != nil {
		t.Fatal("reused one-time grant")
	}
}

func TestSecurityAuditRequiresRecordedPublicDecision(t *testing.T) {
	_, dir, repo := safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	in := toolCall(repo, "Bash", bashInput("echo color-code-green"))
	in.DeferCatalystVerdict = true
	t.Setenv(devconfig.EnvContentCapture, "0")
	runSafetyResult(t, in)
	path := filepath.Join(dir, decision.AuditFile)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("audited while capture withheld")
	}
	t.Setenv(devconfig.EnvContentCapture, "1")
	in.Activity.ContentPrivate = true
	runSafetyResult(t, in)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("audited a private action")
	}
	in.Activity.ContentPrivate = false
	runSafetyResult(t, in)
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "color-code-green") {
		t.Fatalf("missing or unsafe audit reference: %v", err)
	}
	var audit decision.Audit
	if json.Unmarshal(raw, &audit) != nil || audit.Miss != "no_worker" || audit.Action != decision.Allow || audit.RowID != "clean" {
		t.Fatal("invalid local audit reference")
	}
	records, err := os.ReadFile(filepath.Join(dir, decision.FileName))
	if err != nil || !strings.Contains(string(records), audit.DecisionID) {
		t.Fatal("orphaned audit")
	}
}

func TestSecurityEvidenceWithoutOversizeSpanUsesStructure(t *testing.T) {
	in := RuntimeATRInput{Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Content: strings.Repeat("x", 9000)}
	out := RuntimeATRDecision{proofs: []decision.Finding{{RuleID: "proof.effect/uncertain"}}}
	ev := securityEvidence(t.Context(), in, &out)
	if !ev.Structural || ev.Content != "" || !slices.Equal(ev.Proofs, []string{"proof.effect/uncertain"}) {
		t.Fatal("unrelated content fragments were scored")
	}
}

func TestSecurityAuditLiveProviderCheckpoints(t *testing.T) {
	_, dir, repo := safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	path := filepath.Join(dir, decision.AuditFile)
	browser := func(ctx context.Context, prompt string) {
		ObserveBrowserATR(ctx, discard(), "codex", "session", prompt)
	}
	wrapped := func(private, offline bool) {
		EvaluateWrappedATRSecurity(t.Context(), RuntimeATRInput{Provider: "codex", SessionRef: "session", ProjectRoot: repo, Checkpoint: atr.CheckpointToolCall, Tool: "read", Content: "color-code-green", Private: private, offline: offline, logger: discard()})
	}
	t.Setenv(devconfig.EnvContentCapture, "0")
	browser(t.Context(), "color-code-amber")
	wrapped(false, false)
	t.Setenv(devconfig.EnvContentCapture, "1")
	browser(context.WithValue(t.Context(), offlineAuditKey{}, true), "color-code-amber")
	browser(t.Context(), "contact test.audit@unit.invalid")
	wrapped(true, false)
	wrapped(false, true)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("private, offline or capture-disabled content reached the worker")
	}
	browser(t.Context(), "color-code-amber")
	browser(t.Context(), strings.Repeat("x", lms.SecurityAuditContentLimit+1))
	wrapped(false, false)
	in := toolCall(repo, "Bash", bashInput("echo color-code-green"))
	in.DeferCatalystVerdict = false
	runSafetyResult(t, in)
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "color-code-") {
		t.Fatalf("missing or unsafe audit %v", err)
	}
	seen := map[decision.Action]int{}
	oversize := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		a, ok := decision.ParseAudit([]byte(line))
		if ok && a.Miss == "oversize" {
			oversize++
			continue
		}
		if !ok || a.Miss != "no_worker" {
			t.Fatal("unreported handoff")
		}
		seen[a.Action]++
	}
	if oversize != 1 || seen[decision.RecordOnly] != 1 || seen[decision.Allow] != 2 {
		t.Fatalf("provider audit outcomes %v", seen)
	}
}

func TestSecurityAuditHonorsBoundCaptureAndPersonalReplies(t *testing.T) {
	for _, tc := range []struct {
		name        string
		explicitOff bool
		prompt      string
	}{
		{"bound-config", true, "show my project status"},
		{"personal-reply", false, "continue Q-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dir, repo := safetyHome(t, devconfig.ModeStandalone)
			useRuntimeATRCases(t)
			release, err := devconfig.BindProvider("codex")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(release)
			t.Setenv(devconfig.EnvContentCapture, "")
			if err := os.Unsetenv(devconfig.EnvContentCapture); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "custom.json")
			t.Setenv(devconfig.EnvConfigPath, path)
			if tc.explicitOff {
				if err := os.WriteFile(path, []byte(`{"content_capture":false}`), 0600); err != nil {
					t.Fatal(err)
				}
				if enabled, err := devconfig.ResolveContentCaptureFor("codex"); err != nil || !enabled || devconfig.ResolveContentCapture() {
					t.Fatal("explicit capture policy not isolated")
				}
			} else if !IsLegacyApprovalReply(tc.prompt) {
				t.Fatal("not an approval reply")
			}
			in := SafetyInput{Personal: true, Provider: "codex", SessionRef: "sess-safety", Contract: reasonContract{}, Cwd: repo, ProjectRoot: repo, Prompt: tc.prompt}
			runSafetyResult(t, in)
			if tc.explicitOff {
				EvaluateWrappedATRSecurity(t.Context(), RuntimeATRInput{Provider: "codex", SessionRef: "session", ProjectRoot: repo, Checkpoint: atr.CheckpointToolCall, Tool: "read", Content: "color-code-green", logger: discard()})
			}
			if _, err := os.Stat(filepath.Join(dir, decision.AuditFile)); !os.IsNotExist(err) {
				t.Fatal("private prompt reached the audit channel")
			}
			t.Setenv(devconfig.EnvContentCapture, "1")
			in.Prompt = "show my project status"
			runSafetyResult(t, in)
			items, err := decision.ReadAudits(dir)
			if err != nil || len(items) != 1 || items[0].RowID != "clean" {
				t.Fatalf("eligible control was not submitted: %d %v", len(items), err)
			}
		})
	}
}
