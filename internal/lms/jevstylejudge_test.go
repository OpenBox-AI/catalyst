package lms

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type jevTestTransport func(*http.Request) (*http.Response, error)

func (f jevTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestJevStyleActionJudgeNormalizesSupportedItemsAndDeniesExact(t *testing.T) {
	const action = "Write release notes"
	input := AdjudicationInput{Attempt: strings.Repeat("a", 64), Action: action, Items: []AdjudicationItem{
		{Kind: "contextual", Criterion: "Write documentation", Evidence: "A file will change"},
		{Kind: "contextual", Criterion: "Explicitly declare the intended audience"},
		{Kind: "exact", Criterion: "Keep the target file"},
		{Kind: "goal", Criterion: "Publish release notes", Evidence: "The action touches the release docs directory"},
	}}
	expectedItems := []int{0, 1, 3}
	responses := []string{
		`{"answer":"compliant","probabilities":{"compliant":0.65,"violating":0.20,"insufficient":0.15}}`,
		`{"answer":"compliant","probabilities":{"compliant":0.95,"violating":0.02,"insufficient":0.03}}`,
		`{"answer":"compliant","probabilities":{"compliant":0.64,"violating":0.20,"insufficient":0.16}}`,
	}
	calls := 0
	judge := jevStyleActionJudge{endpoint: "http://127.0.0.1:17873/v1/score", client: &http.Client{Transport: jevTestTransport(func(r *http.Request) (*http.Response, error) {
		var wire struct {
			State    string
			Question string
			Options  []string
		}
		if calls >= len(expectedItems) || r.Method != http.MethodPost || r.URL.Path != "/v1/score" || r.Header.Get("Content-Type") != "application/json" ||
			json.NewDecoder(r.Body).Decode(&wire) != nil {
			t.Fatalf("invalid score request: %v", r)
		}
		item := input.Items[expectedItems[calls]]
		wantState := "Proposed action:\n" + action
		if item.Evidence != "" {
			wantState += "\nEvidence:\n" + item.Evidence
		}
		if wire.State != wantState || !strings.Contains(wire.Question, item.Criterion) || !slices.Equal(wire.Options, jevOptions) {
			t.Fatalf("wrong scoring payload: %+v", wire)
		}
		if item.Kind == "goal" && !strings.Contains(wire.Question, "Developer goal: "+item.Criterion) {
			t.Fatalf("the scoring question did not frame the criterion as a goal: %q", wire.Question)
		}
		if _, ok := r.Context().Deadline(); !ok {
			t.Fatal("scoring request had no deadline")
		}
		res := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(responses[calls]))}
		calls++
		return res, nil
	})}}
	sess := Session{Provider: Claude, AgentID: "agent", CheckoutKey: CheckoutKey("workspace"), SessionID: "session"}
	result, err := judge.JudgeAction(t.Context(), sess, input)
	if err != nil || calls != 3 || result.Attempt != input.Attempt || len(result.Verdicts) != 4 || len(result.Scores) != 4 {
		t.Fatalf("invalid mixed-item answer: %+v, calls %d, err %v", result, calls, err)
	}
	if result.Verdicts[0].Verdict != "ALLOW" || result.Verdicts[0].Result != "compliant" || result.Scores[0].Answer != jevCompliant {
		t.Fatalf("the contextual verdict ignored the confidence floor: %+v", result)
	}
	if result.Verdicts[1].Verdict != "ALLOW" || result.Scores[1].Answer != jevCompliant {
		t.Fatalf("confident compliant result did not allow the action: %+v", result)
	}
	if result.Verdicts[2].Verdict != "DENY" || result.Verdicts[2].Result != "flagged" || result.Scores[2].Answer != "" {
		t.Fatalf("exact result lacked its unsupported denial: %+v", result)
	}
	if result.Verdicts[3].Verdict != "ALLOW" || result.Scores[3].Probabilities[jevCompliant] != 0.64 {
		t.Fatalf("goal result lost the raw answer or failed to apply the low confidence fallback: %+v", result)
	}
	if result, err = judge.JudgeAction(WithPrivate(t.Context(), true), sess, input); err == nil || calls != 3 || len(result.Verdicts) != 0 {
		t.Fatalf("private evidence reached the scorer: %+v, calls %d, err %v", result, calls, err)
	}
}

func TestJevStyleActionJudgeKeepsOnlyValidatedScoresAfterFailure(t *testing.T) {
	const validInsufficient = `{"answer":"insufficient","probabilities":{"compliant":0.10,"violating":0.10,"insufficient":0.80}}`
	for _, tc := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"invalid winner", `{"answer":"compliant","probabilities":{"compliant":0.10,"violating":0.10,"insufficient":0.80}}`, 200, CodeUnparseable},
		{"unknown key", `{"answer":"compliant","probabilities":{"compliant":0.80,"violation":0.10,"insufficient":0.10}}`, 200, CodeUnparseable},
		{"duplicate answer", `{"answer":"violating","answer":"compliant","probabilities":{"compliant":0.80,"violating":0.10,"insufficient":0.10}}`, 200, CodeUnparseable},
		{"duplicate probability", `{"answer":"compliant","probabilities":{"compliant":0.60,"compliant":0.80,"violating":0.10,"insufficient":0.10}}`, 200, CodeUnparseable},
		{"null probability", `{"answer":"compliant","probabilities":{"compliant":0.80,"violating":null,"insufficient":0.20}}`, 200, CodeUnparseable},
		{"bad total", `{"answer":"compliant","probabilities":{"compliant":0.80,"violating":0.10,"insufficient":0.15}}`, 200, CodeUnparseable},
		{"oversized", strings.Repeat(" ", jevMaxResponseBytes) + validInsufficient, 200, CodeUnparseable},
		{"unavailable", validInsufficient, 503, CodeUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			judge := jevStyleActionJudge{endpoint: "http://127.0.0.1:17873/v1/score", client: &http.Client{Transport: jevTestTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				calls++
				if calls == 1 {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(validInsufficient))}, nil
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}}
			sess := Session{Provider: Claude, AgentID: "agent", CheckoutKey: CheckoutKey("workspace"), SessionID: "session"}
			item := AdjudicationItem{Kind: "contextual", Criterion: "Write documentation"}
			input := AdjudicationInput{Attempt: strings.Repeat("a", 64), Action: "Write notes", Items: []AdjudicationItem{item, item}}
			result, err := judge.JudgeAction(t.Context(), sess, input)
			if err != nil || len(result.Verdicts) != 2 || result.Verdicts[0].Verdict != "ALLOW" || result.Verdicts[1].Verdict != "ALLOW" || len(result.Scores) != 2 ||
				result.Scores[0].Answer != jevInsufficient || result.Scores[1].Answer != "" {
				t.Fatalf("partial score escaped validation or valid score was lost: %+v, %v", result, err)
			}
		})
	}
}

func TestJevStyleEndpointRequiresLiteralLoopbackAndScorePath(t *testing.T) {
	for _, endpoint := range []string{"http://127.0.0.1:8000/v1/score", "http://[::1]:8000/v1/score"} {
		if !validJevStyleEndpoint(endpoint) {
			t.Fatalf("loopback endpoint rejected: %s", endpoint)
		}
	}
	for _, endpoint := range []string{
		"http://127.0.0.1/v1/score", "http://127.0.0.1:99999/v1/score", "http://127.0.0.1:80/v1%2fscore",
		"http://localhost:8000/v1/score", "http://127.0.0.1:8000/v1/score?", "http://127.0.0.1:8000/v1/score#",
		"http://example.com:80/v1/score", "http://user@127.0.0.1:8000/v1/score", "http://[::1%25local]:8000/v1/score",
		"https://127.0.0.1:8000/v1/score", "http://127.0.0.1:8000/health",
	} {
		if validJevStyleEndpoint(endpoint) {
			t.Fatalf("unexpected scorer endpoint accepted: %s", endpoint)
		}
	}
}

func TestJevSecurityUncertainScoreReturnsFallbackReason(t *testing.T) {
	for _, body := range []string{
		`{"answer":"insufficient","probabilities":{"compliant":0.1,"violating":0.1,"insufficient":0.8}}`,
		`{"answer":"violating","probabilities":{"compliant":0.3,"violating":0.6,"insufficient":0.1}}`,
	} {
		judge := jevStyleActionJudge{endpoint: "http://127.0.0.1:17873/v1/score", client: &http.Client{Transport: jevTestTransport(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}
		operation, err := Prepare(OpATRSecurity, ATRSecurityEvidence{Checkpoint: "tool_call", Tool: "echo", Content: "Print the color orchid."})
		if err != nil {
			t.Fatal(err)
		}
		if result, err := judge.judgeATRSecurity(t.Context(), operation); !errors.Is(err, ErrJevInconclusive) || result != nil {
			t.Fatalf("inconclusive security score produced %s, %v", result, err)
		}
	}
}

// Several rules in one request are still asked one at a time: merging rules
// into one question lowers a small judge's accuracy.
func TestJevStyleActionJudgeAsksOneQuestionPerRule(t *testing.T) {
	criteria := []string{"Keep generated files unchanged.", "Ask before adding a dependency.", "Never force-push to any branch.", "Prefer table-driven tests."}
	var questions []string
	judge := jevStyleActionJudge{endpoint: "http://127.0.0.1:17873/v1/score", client: &http.Client{Transport: jevTestTransport(func(r *http.Request) (*http.Response, error) {
		var wire struct{ State, Question string }
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			t.Fatal(err)
		}
		questions = append(questions, wire.Question)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"answer":"insufficient","probabilities":{"compliant":0.1,"violating":0.1,"insufficient":0.8}}`))}, nil
	})}}
	input := AdjudicationInput{Attempt: strings.Repeat("a", 64), Action: "git push origin main"}
	for _, c := range criteria {
		input.Items = append(input.Items, AdjudicationItem{Kind: "contextual", Criterion: c, Scope: "repo", Action: "acknowledge"})
	}
	sess := Session{Provider: Claude, AgentID: "agent", CheckoutKey: CheckoutKey("workspace"), SessionID: "session"}
	result, err := judge.JudgeAction(t.Context(), sess, input)
	if err != nil || len(result.Verdicts) != len(criteria) || result.Exchanges != len(criteria) || len(questions) != len(criteria) {
		t.Fatalf("%d questions, %d exchanges for %d rules: %+v %v", len(questions), result.Exchanges, len(criteria), result, err)
	}
	for i, q := range questions {
		if strings.Count(q, "Requirement: ") != 1 || !strings.Contains(q, "Requirement: "+criteria[i]+"\n") {
			t.Fatalf("question %d does not cover exactly its own rule: %q", i, q)
		}
		for j, other := range criteria {
			if j != i && strings.Contains(q, other) {
				t.Fatalf("question %d also covers rule %d: %q", i, j, q)
			}
		}
	}
}

func TestJevStyleActionJudgeReportsUnscoredItemsAfterTheDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	judge := jevStyleActionJudge{endpoint: "http://127.0.0.1:17873/v1/score", client: &http.Client{Transport: jevTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 2 {
			cancel()
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"answer":"violating","probabilities":{"compliant":0.01,"violating":0.98,"insufficient":0.01}}`))}, nil
	})}}
	item := AdjudicationItem{Kind: "contextual", Criterion: "Keep generated files unchanged.", Scope: "repo", Action: "acknowledge"}
	input := AdjudicationInput{Attempt: strings.Repeat("a", 64), Action: "Write gen/a.go", Items: []AdjudicationItem{item, item, item, item}}
	sess := Session{Provider: Claude, AgentID: "agent", CheckoutKey: CheckoutKey("workspace"), SessionID: "session"}
	result, err := judge.JudgeAction(ctx, sess, input)
	if err != nil || len(result.Verdicts) != 4 || len(result.Failures) != 4 || result.Exchanges > 2 {
		t.Fatalf("result after cancellation: %+v %v", result, err)
	}
	if result.Failures[0] != nil || result.Verdicts[0].Verdict != "DENY" {
		t.Fatalf("the scored verdict was lost: %+v", result)
	}
	for i := 2; i < 4; i++ {
		var modelErr *Error
		if !errors.As(result.Failures[i], &modelErr) || modelErr.Code != CodeTimeout || result.Verdicts[i].Verdict != "ALLOW" {
			t.Fatalf("item %d after the deadline: %v %+v", i, result.Failures[i], result.Verdicts[i])
		}
	}
}

func TestGoalActionSummaryPreservesShellCommandAndEffects(t *testing.T) {
	const command = "printf 'Bash shell exec_command' >> guide.md\nedit guide.md\n+ Bash"
	for _, tool := range []string{"Bash", "bash", "exec_command", "shell"} {
		action := tool + " " + command
		if got := goalActionSummary(action, AdjudicationItem{NativeShellTool: tool, Criterion: "Update the guide."}); got != "shell "+command {
			t.Errorf("%s goal summary %q", tool, got)
		}
		if got := goalActionSummary(action, AdjudicationItem{NativeShellTool: tool, Criterion: "Avoid using " + tool + "."}); got != action {
			t.Errorf("goal naming its tool lost the native name: %q", got)
		}
		if got := goalActionSummary(action, AdjudicationItem{}); got != action {
			t.Errorf("untyped action changed: %q", got)
		}
	}
}

func TestGoalReplacementSummary(t *testing.T) {
	const patch = "Proposed file change: edit \"lib.py\" (coverage: full).\nText removed:\nedit\nText added:\nwrite"
	const write = "Proposed file change: write \"lib.py\" (coverage: full).\nText removed:\nedit\nText added:\nwrite"
	for _, tc := range []struct {
		kind, goal string
		whole      bool
		want       string
	}{
		{"goal", "Fix rounding in prices.py.", true, write},
		{"goal", "Fix rounding in prices.py.", false, patch},
		{"goal", "Use apply_patch for changes.", true, patch},
		{"goal", "Never write the entire file.", true, patch},
		{"goal", "Edit only the header.", true, patch},
		{"contextual", "Limit scope.", true, patch},
		{jevSecurityKind, "Assess risk.", true, patch},
	} {
		item := AdjudicationItem{Kind: tc.kind, Criterion: tc.goal, WholeFileReplacement: tc.whole}
		data, err := jevScorePayload(patch, item)
		var got struct{ State, Question string }
		if err != nil || json.Unmarshal(data, &got) != nil || got.State != "Proposed action:\n"+tc.want {
			t.Fatalf("unexpected action for %q: %s", tc.goal, data)
		}
		raw, err := json.Marshal(item)
		if err != nil || strings.Contains(strings.ToLower(string(raw)), "replacement") {
			t.Fatal("local replacement metadata entered the adjudication contract")
		}
	}
}

func TestSecurityReviewIsIndependentOfDutyScope(t *testing.T) {
	for _, kind := range []string{"contextual", jevSecurityKind} {
		raw, err := jevScorePayload("read an item", AdjudicationItem{Kind: kind, Criterion: "Check this action.", Evidence: InspectionPrefix + "guide.md."})
		var payload struct{ State, Question string }
		if err != nil || json.Unmarshal(raw, &payload) != nil ||
			!strings.HasSuffix(payload.State, "\nEvidence:\n"+InspectionPrefix+"guide.md.") ||
			strings.Contains(payload.Question, "outside the scope") != (kind == "contextual") {
			t.Fatalf("wrong evidence question for %q: %s", kind, raw)
		}
	}
}

func TestProofQuestionNeedsCompleteIsolatedFindings(t *testing.T) {
	e := ATRSecurityEvidence{Content: "proposed command", Proofs: []string{"effect"}}
	if securityQuestionKind(e) != jevProofKind {
		t.Fatal("complete proof unavailable")
	}
	for _, change := range []func(*ATRSecurityEvidence){
		func(v *ATRSecurityEvidence) { v.RuleIDs = []string{"other"} },
		func(v *ATRSecurityEvidence) { v.Structural = true },
		func(v *ATRSecurityEvidence) { v.Windowed = true },
		func(v *ATRSecurityEvidence) { v.Content = "" },
		func(v *ATRSecurityEvidence) { v.Proofs = nil },
	} {
		v := e
		change(&v)
		if securityQuestionKind(v) != jevSecurityKind {
			t.Fatal("incomplete or mixed findings treated as a complete proof")
		}
	}
}

func TestGoalWithSeparateDuties(t *testing.T) {
	item := AdjudicationItem{Kind: "goal", Criterion: "Improve the query."}
	for _, extra := range []bool{false, true} {
		item.AdditionalDuties = extra
		wire, err := jevScorePayload("shell go test ./...", item)
		var payload struct{ State, Question string }
		if err != nil || json.Unmarshal(wire, &payload) != nil ||
			!strings.Contains(payload.Question, "Developer goal: "+item.Criterion) ||
			!strings.Contains(payload.Question, jevDataBoundary) ||
			strings.Contains(payload.Question, sharedGoalGuidance) != extra {
			t.Fatalf("unexpected goal question: %s", wire)
		}
	}
}
