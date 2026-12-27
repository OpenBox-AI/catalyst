package main

import (
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Health titles a finding with its summary: the provider and model alone. The
// reason is the detail and the next step is the fix.
func TestInferenceFindingsSeparateTheModelFromItsReason(t *testing.T) {
	for _, provider := range lms.CheckerProviders() {
		pair := lms.BuiltinPair(provider)
		pair.Model += "-with-a-long-dated-name-20260929"
		title := provider + " " + pair.Model + " (low)"
		unknown := "could not check whether " + provider + " is signed in: the check did not answer in time"
		for _, tc := range []struct {
			name         string
			status       lms.ProviderStatus
			detail, step string
			line         string
		}{
			{"available", lms.ProviderStatus{State: lms.StateAvailable}, "available", "", "available"},
			{"served", lms.ProviderStatus{State: lms.StateAvailable, Served: "served-model"},
				"available · served served-model", "", "available · served served-model"},
			{"signed out", lms.ProviderStatus{State: lms.CodeModelNotReady, SignIn: lms.SignedOut, Reason: "run the login"},
				"signed out", "run the login", "signed out (run the login)"},
			{"not ready", lms.ProviderStatus{State: lms.CodeModelNotReady, Reason: provider + ": sign in to the selected CLI"},
				"not ready", "sign in to the selected CLI", "not ready (sign in to the selected CLI)"},
			{"sign-in unknown", lms.ProviderStatus{State: lms.CodeModelNotReady, Reason: unknown},
				unknown, "", "not ready (" + unknown + ")"},
			{"rate limited without a message", lms.ProviderStatus{State: lms.CodeRateLimited, Reason: lms.CodeRateLimited},
				"temporarily unavailable", "quota or rate limit reached", "temporarily unavailable (quota or rate limit reached)"},
			{"failed without a message", lms.ProviderStatus{State: lms.CodeModelNotReady, Reason: lms.CodeModelNotReady},
				"not ready", "the last request to this model failed", "not ready (the last request to this model failed)"},
			{"another code", lms.ProviderStatus{State: lms.UnavailableProtocol, Reason: lms.UnavailableProtocol},
				"unavailable", "the last request to this model failed", "unavailable (the last request to this model failed)"},
		} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				tc.status.Selection = pair
				f := inferenceFindings([]lms.ProviderStatus{tc.status})[0]
				step := ""
				if f.Fix != nil {
					step = f.Fix.NeedsUser
				}
				if f.Summary != title || f.Detail != tc.detail || step != tc.step {
					t.Errorf("summary %q, detail %q, step %q", f.Summary, f.Detail, step)
				}
				if got := describeProvider(tc.status); got != title+": "+tc.line {
					t.Errorf("line = %q, want %q", got, title+": "+tc.line)
				}
			})
		}
	}
}

func TestUnreadableInferenceSettingsAreNamed(t *testing.T) {
	got := describeProvider(lms.ProviderStatus{State: lms.CodeModelNotReady, Reason: "inference.json is not valid JSON"})
	if got != "inference settings: not ready (inference.json is not valid JSON)" {
		t.Fatalf("line = %q", got)
	}
}

// Programs read the status document, so its codes stay as they are.
func TestProviderStatusJSONKeepsItsCodes(t *testing.T) {
	isolateHome(t)
	providerFixture(t, modelState(lms.Codex, lms.CodeModelNotReady, "run codex login"))
	a, out, _ := testApp(nil)
	if code := a.run([]string{"lms", "status", "--json"}); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	row := requireMachineLines(t, out.String())[0]["providers"].([]any)[0].(map[string]any)
	if row["state"] != lms.CodeModelNotReady || row["reason"] != "run codex login" {
		t.Fatalf("provider = %v", row)
	}
}

func TestDoctorNamesASuspendedScorerGPU(t *testing.T) {
	until := time.Date(2026, 12, 28, 14, 30, 0, 0, time.Local)
	for _, tc := range []struct {
		until     time.Time
		disagreed bool
		want      string
	}{
		{time.Time{}, false, ""},
		{until, false, "using the CPU: the GPU stopped answering; next GPU attempt after 2026-12-28 14:30"},
		{until, true, "using the CPU: the GPU gave different answers from the CPU; next GPU attempt after 2026-12-28 14:30"},
	} {
		a, out, _ := testApp(nil)
		a.reportJevGPU(tc.until, tc.disagreed)
		if !strings.Contains(out.String(), tc.want) || tc.want == "" && out.Len() != 0 {
			t.Errorf("got %q, want %q", out, tc.want)
		}
	}
}

func TestDoctorNamesInferenceProviders(t *testing.T) {
	providerFixture(t, modelState(lms.Claude, lms.CodeModelNotReady, "run claude auth login"), modelState(lms.Codex, lms.StateAvailable, ""))
	a, out, _ := testApp(nil)
	a.reportLMS()
	for _, want := range []string{"claude-sonnet-5-5 (low)", "run claude auth login", "gpt-6-luna"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}
