package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// fakeLogin replaces the provider sign-in and the status reads around it: the
// tool is signed out before, and `after` once the sign-in has run.
func fakeLogin(t *testing.T, login func(ctx context.Context, provider, relay string, prompt func(lms.LoginPrompt)) error, after string) {
	t.Helper()
	prevLogin, prevStatus, prevRelay := lmsLogin, lmsSignInStatus, lmsLoginRelay
	t.Cleanup(func() { lmsLogin, lmsSignInStatus, lmsLoginRelay = prevLogin, prevStatus, prevRelay })
	ran := false
	lmsLogin = func(ctx context.Context, provider, relay string, prompt func(lms.LoginPrompt)) error {
		ran = true
		return login(ctx, provider, relay, prompt)
	}
	lmsSignInStatus = func(_ context.Context, tool string, _ time.Duration) lms.ProviderStatus {
		if !ran {
			return lms.ProviderStatus{Selection: lms.BuiltinPair(tool), SignIn: lms.SignedOut}
		}
		return lms.ProviderStatus{Selection: lms.BuiltinPair(tool), SignIn: after}
	}
	lmsLoginRelay = func() (string, error) { return "/opt/openbox/openbox", nil }
}

// heldStdin is the desktop's open stdin: it never ends on its own.
func heldStdin(t *testing.T) io.Reader {
	r, w := io.Pipe()
	t.Cleanup(func() { w.Close() })
	return r
}

func TestLMSLoginSendsThePageCodeAndResult(t *testing.T) {
	isolateHome(t)
	var relay string
	fakeLogin(t, func(_ context.Context, provider, r string, prompt func(lms.LoginPrompt)) error {
		relay = r
		prompt(lms.LoginPrompt{URL: "https://auth.example.test/device"})
		prompt(lms.LoginPrompt{URL: "https://auth.example.test/device", Code: "LTRP-PDFR"})
		return nil
	}, lms.SignedIn)
	a, out, errb := testApp(nil)
	a.stdin = heldStdin(t)
	if code := a.run([]string{"lms", "login", "--provider", "muse", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	docs := requireMachineLines(t, out.String())
	if open := eventsNamed(docs, "open_url"); len(open) != 1 || open[0]["url"] != "https://auth.example.test/device" || open[0]["expires_in"].(float64) <= 0 {
		t.Fatalf("open_url = %v", open)
	}
	if dc := eventsNamed(docs, "device_code"); len(dc) != 1 || dc[0]["user_code"] != "LTRP-PDFR" || dc[0]["verification_uri"] != "https://auth.example.test/device" {
		t.Fatalf("device_code = %v", dc)
	}
	res := terminalEvent(t, docs)
	if res["event"] != "result" || res["ok"] != true || res["provider"] != "muse" || res["sign_in"] != lms.SignedIn {
		t.Fatalf("result = %v", res)
	}
	if relay != "/opt/openbox/openbox" {
		t.Fatalf("relay = %q, want this executable", relay)
	}
}

func TestLMSLoginFailureIsOneErrorWithTheReason(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		after string
		want  string
	}{
		{name: "timeout", err: lms.ErrLoginTimedOut, after: lms.SignedOut, want: "5 minutes"},
		{name: "provider failed", err: errorString("codex did not finish signing in: denied"), after: lms.SignedOut, want: "denied"},
		{name: "still signed out", after: lms.SignedOut, want: "does not report that it is signed in"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateHome(t)
			fakeLogin(t, func(context.Context, string, string, func(lms.LoginPrompt)) error { return tc.err }, tc.after)
			a, out, _ := testApp(nil)
			a.stdin = heldStdin(t)
			if code := a.run([]string{"lms", "login", "--provider", "codex", "--json"}); code == exitOK {
				t.Fatal("a failed sign-in must not exit 0")
			}
			res := terminalEvent(t, requireMachineLines(t, out.String()))
			if res["event"] != "error" || !strings.Contains(res["message"].(string), tc.want) {
				t.Fatalf("terminal = %v", res)
			}
		})
	}
}

func TestLMSLoginOffersBundledClaudeCodeEntryAndForwardsOneLine(t *testing.T) {
	isolateHome(t)
	const manual = "https://claude.com/cai/oauth/authorize?code=true"
	const browser = "https://claude.com/cai/oauth/authorize?loopback=true"
	const code = "synthetic-code#state"
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	previousLogin, previousStatus := lmsLoginWithCode, lmsSignInStatus
	t.Cleanup(func() { lmsLoginWithCode, lmsSignInStatus = previousLogin, previousStatus })
	signIn := lms.SignedOut
	lmsSignInStatus = func(context.Context, string, time.Duration) lms.ProviderStatus {
		return lms.ProviderStatus{SignIn: signIn, RuntimeSource: devconfig.RuntimeBundled, RuntimeVersion: "2.1.326"}
	}
	lmsLoginWithCode = func(ctx context.Context, provider, _ string, prompt func(lms.LoginPrompt), codes <-chan string) error {
		if provider != lms.Claude {
			t.Fatalf("provider = %s", provider)
		}
		prompt(lms.LoginPrompt{URL: manual, ManualURL: manual})
		prompt(lms.LoginPrompt{URL: browser, ManualURL: manual})
		if _, err := io.WriteString(writer, "bad code\n"+code+"\n"); err != nil {
			return err
		}
		select {
		case got := <-codes:
			if got != code {
				t.Fatal("incorrect code forwarded")
			}
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
			t.Fatal("no code was forwarded")
		}
		signIn = lms.SignedIn
		return nil
	}
	a, out, errb := testApp(nil)
	a.stdin = reader
	if exit := a.run([]string{"lms", "login", "--provider", lms.Claude, "--require-bundled", "--json"}); exit != exitOK {
		t.Fatalf("exit = %d: %s", exit, errb)
	}
	docs := requireMachineLines(t, out.String())
	if paste := eventsNamed(docs, "paste_code"); len(paste) != 1 || paste[0]["url"] != manual {
		t.Fatalf("paste_code = %v", paste)
	}
	if open := eventsNamed(docs, "open_url"); len(open) != 2 || open[1]["url"] != browser {
		t.Fatalf("open_url = %v", open)
	}
	if strings.Contains(out.String()+errb.String(), code) {
		t.Fatal("authorization code leaked")
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }

// Closing stdin is the desktop's cancel on every OS.
func TestLMSLoginStdinCloseCancels(t *testing.T) {
	isolateHome(t)
	canceled := make(chan struct{})
	fakeLogin(t, func(ctx context.Context, _, _ string, _ func(lms.LoginPrompt)) error {
		select {
		case <-ctx.Done():
			close(canceled)
			return lms.ErrLoginCanceled
		case <-time.After(5 * time.Second):
			return nil
		}
	}, lms.SignedIn)
	a, out, _ := testApp(nil)
	a.stdin = strings.NewReader("")
	if code := a.run([]string{"lms", "login", "--provider", "claude-code", "--json"}); code == exitOK {
		t.Fatal("a canceled sign-in must not exit 0")
	}
	select {
	case <-canceled:
	default:
		t.Fatal("the sign-in was not canceled")
	}
	if res := terminalEvent(t, requireMachineLines(t, out.String())); !strings.Contains(res["message"].(string), "canceled") {
		t.Fatalf("terminal = %v", res)
	}
}

// A tool already signed in never has its sign-in started: a sign-in stopped
// part way can drop the credential the tool has.
func TestLMSLoginLeavesASignedInToolAlone(t *testing.T) {
	isolateHome(t)
	prevLogin, prevStatus := lmsLogin, lmsSignInStatus
	t.Cleanup(func() { lmsLogin, lmsSignInStatus = prevLogin, prevStatus })
	lmsLogin = func(context.Context, string, string, func(lms.LoginPrompt)) error {
		t.Fatal("a signed-in tool's sign-in must not start")
		return nil
	}
	lmsSignInStatus = func(_ context.Context, tool string, _ time.Duration) lms.ProviderStatus {
		return lms.ProviderStatus{Selection: lms.BuiltinPair(tool), SignIn: lms.SignedIn}
	}
	a, out, errb := testApp(nil)
	a.stdin = heldStdin(t)
	if code := a.run([]string{"lms", "login", "--provider", "codex", "--json"}); code != exitOK {
		t.Fatalf("exit = %d: %s", code, errb)
	}
	docs := requireMachineLines(t, out.String())
	if res := terminalEvent(t, docs); res["ok"] != true || res["sign_in"] != lms.SignedIn || len(docs) != 1 {
		t.Fatalf("docs = %v", docs)
	}
}

// A tool whose sign-in could not be read (a check that timed out or failed to
// start) never has its sign-in started: only a definite signed-out answer does.
func TestLMSLoginRefusesWhenTheSignInStateIsUnknown(t *testing.T) {
	isolateHome(t)
	prevLogin, prevStatus := lmsLogin, lmsSignInStatus
	t.Cleanup(func() { lmsLogin, lmsSignInStatus = prevLogin, prevStatus })
	lmsLogin = func(context.Context, string, string, func(lms.LoginPrompt)) error {
		t.Fatal("a sign-in must not start while the state is unknown")
		return nil
	}
	lmsSignInStatus = func(_ context.Context, tool string, _ time.Duration) lms.ProviderStatus {
		return lms.ProviderStatus{Selection: lms.BuiltinPair(tool), Reason: "could not check whether codex is signed in: the check did not answer in time"}
	}
	a, out, _ := testApp(nil)
	a.stdin = heldStdin(t)
	if code := a.run([]string{"lms", "login", "--provider", "codex", "--json"}); code == exitOK {
		t.Fatal("an unknown sign-in state must refuse")
	}
	res := terminalEvent(t, requireMachineLines(t, out.String()))
	if msg, _ := res["message"].(string); res["event"] != "error" || !strings.Contains(msg, "was not started") || !strings.Contains(msg, "did not answer in time") {
		t.Fatalf("terminal = %v", res)
	}
}

// A cancel that lands during the check before a sign-in is a cancel.
func TestLMSLoginCancelDuringThePreCheckIsACancel(t *testing.T) {
	isolateHome(t)
	prevLogin, prevStatus := lmsLogin, lmsSignInStatus
	t.Cleanup(func() { lmsLogin, lmsSignInStatus = prevLogin, prevStatus })
	lmsLogin = func(context.Context, string, string, func(lms.LoginPrompt)) error {
		t.Fatal("a canceled run must not start a sign-in")
		return nil
	}
	// The check gets the run's context, so stdin closing ends it at once
	// rather than after the provider answers.
	lmsSignInStatus = func(ctx context.Context, tool string, _ time.Duration) lms.ProviderStatus {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Error("the check before a sign-in did not see the cancel")
		}
		return lms.ProviderStatus{Selection: lms.BuiltinPair(tool), Reason: "could not check whether codex is signed in: canceled"}
	}
	a, out, _ := testApp(nil)
	a.stdin = strings.NewReader("")
	if code := a.run([]string{"lms", "login", "--provider", "codex", "--json"}); code == exitOK {
		t.Fatal("a canceled run must not exit 0")
	}
	if res := terminalEvent(t, requireMachineLines(t, out.String())); !strings.Contains(res["message"].(string), "canceled") {
		t.Fatalf("terminal = %v", res)
	}
}

func TestLMSLoginRefusesAnUnknownProvider(t *testing.T) {
	isolateHome(t)
	fakeLogin(t, func(context.Context, string, string, func(lms.LoginPrompt)) error {
		t.Fatal("no sign-in may start for an unknown provider")
		return nil
	}, lms.SignedIn)
	a, _, _ := testApp(nil)
	if code := a.run([]string{"lms", "login", "--provider", "cursor", "--json"}); code == exitOK {
		t.Fatal("an unknown provider must be refused")
	}
}

// A sign-in forgets the reused provider answer, so the next status read
// checks again.
func TestLMSLoginForgetsTheRecentProviderCheck(t *testing.T) {
	isolateHome(t)
	calls := countingProviders(t)
	recentModelProviders()
	fakeLogin(t, func(context.Context, string, string, func(lms.LoginPrompt)) error { return nil }, lms.SignedIn)
	a, _, errb := testApp(nil)
	a.stdin = heldStdin(t)
	if code := a.run([]string{"lms", "login", "--provider", "claude-code", "--json"}); code != exitOK {
		t.Fatalf("exit = %d: %s", code, errb)
	}
	recentModelProviders()
	if *calls != 2 {
		t.Fatalf("checked %d times, want a fresh check after the sign-in", *calls)
	}
}

// openbox is the provider's BROWSER only while Login's relay is set.
func TestBrowserRelayEntryPoint(t *testing.T) {
	isolateHome(t)
	var relayed []string
	prev := relayBrowser
	relayBrowser = func(p string) error { relayed = append(relayed, p); return nil }
	t.Cleanup(func() { relayBrowser = prev })

	a, _, _ := testApp(nil)
	if code := a.run([]string{"https://example.test/auth"}); code == exitOK || len(relayed) != 0 {
		t.Fatalf("without the relay a page is an unknown command: exit %d, relayed %v", code, relayed)
	}
	t.Setenv(lms.BrowserRelayEnv, t.TempDir()+"/browser-url")
	a, _, _ = testApp(nil)
	if code := a.run([]string{"https://example.test/auth"}); code != exitOK || len(relayed) != 1 || relayed[0] != "https://example.test/auth" {
		t.Fatalf("relay: exit %d, relayed %v", code, relayed)
	}
}

func signInProviders(t *testing.T, states map[string]string) {
	t.Helper()
	prev := modelProviders
	t.Cleanup(func() { modelProviders = prev })
	modelProviders = func() []lms.ProviderStatus {
		var out []lms.ProviderStatus
		for _, p := range lms.CheckerProviders() {
			st := lms.ProviderStatus{Selection: lms.BuiltinPair(p), State: lms.CodeModelNotReady, SignIn: states[p]}
			switch states[p] {
			case lms.SignedIn:
				st.State, st.Configured = lms.StateAvailable, true
			case lms.SignedOut:
				st.Reason = "run " + p + " login"
			default:
				st.NotInstalled = true
				st.Reason = "install " + p
			}
			out = append(out, st)
		}
		return out
	}
}

func TestDoctorOffersSignInOnlyForASignedOutProvider(t *testing.T) {
	signInProviders(t, map[string]string{lms.Claude: lms.SignedOut, lms.Codex: lms.SignedIn})
	byID := map[string]finding{}
	a, _, _ := testApp(nil)
	for _, f := range inferenceFindings(a.providers(true)) {
		byID[f.ID] = f
	}
	if f := byID["inference.claude-code.unavailable"]; f.Fix == nil || f.Fix.SignIn != lms.Claude || f.Fix.NeedsUser == "" {
		t.Fatalf("signed-out finding = %+v", f.Fix)
	}
	if f, ok := byID["inference.muse.unavailable"]; ok {
		t.Fatalf("absent Muse produced a finding: %+v", f)
	}
	if _, ok := byID["inference.codex.ready"]; !ok {
		t.Fatalf("findings = %v", byID)
	}
}

func TestStatusSummaryWarnsOnlyForInstalledInferenceProviders(t *testing.T) {
	for _, provider := range lms.CheckerProviders() {
		t.Run(provider, func(t *testing.T) {
			isolateHomeUnbound(t)
			statusSeams(t)
			signInProviders(t, map[string]string{provider: lms.SignedOut})
			var codes []string
			for _, raw := range statusSummaryDoc(t)["health_reasons"].([]any) {
				code := raw.(map[string]any)["code"].(string)
				if strings.HasPrefix(code, "inference.") {
					codes = append(codes, code)
				}
			}
			if !slices.Equal(codes, []string{"inference." + provider + ".unavailable"}) {
				t.Fatalf("only %s is installed and signed out, got warnings %v", provider, codes)
			}
		})
	}
}

// A check that gave no answer is reported as what happened, in the detail,
// never as an instruction.
func TestDoctorReportsAnUnknownSignInAsDetail(t *testing.T) {
	reason := "could not check whether codex is signed in: the check did not answer in time"
	f := inferenceFindings([]lms.ProviderStatus{{Selection: lms.BuiltinPair(lms.Codex), State: lms.CodeModelNotReady, Reason: reason}})[0]
	if f.Fix != nil || f.Detail != reason {
		t.Fatalf("finding = %+v", f)
	}
}

func TestCheckerOptionsListSignedOutProviders(t *testing.T) {
	isolateHome(t)
	fakeCheckers(t)
	signInProviders(t, map[string]string{lms.Claude: lms.SignedOut, lms.Codex: lms.SignedIn})
	opts := map[string]map[string]any{}
	for _, raw := range configDoc(t, "--checker-options")["checker_options"].([]any) {
		o := raw.(map[string]any)
		opts[o["provider"].(string)] = o
	}
	if o := opts[lms.Claude]; o == nil || o["available"] != false || o["sign_in"] != lms.SignedOut {
		t.Fatalf("signed-out claude-code option = %v", o)
	}
	if o := opts[lms.Codex]; o == nil || o["available"] != true || o["sign_in"] != lms.SignedIn {
		t.Fatalf("codex option = %v", o)
	}
	// A provider whose CLI is missing is listed with why, and no sign-in.
	if o := opts[lms.Muse]; o == nil || o["available"] != false || o["reason"] == nil || o["sign_in"] != nil {
		t.Fatalf("missing muse option = %v", o)
	}
}

func TestStatusToolsCarryTheirSignIn(t *testing.T) {
	isolateHomeUnbound(t)
	statusSeams(t)
	signInProviders(t, map[string]string{lms.Claude: lms.SignedOut, lms.Codex: lms.SignedIn})
	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	got := map[string]any{}
	for _, raw := range requireMachineLines(t, out.String())[0]["tools"].([]any) {
		tool := raw.(map[string]any)
		got[tool["provider"].(string)] = tool["sign_in"]
	}
	want := map[string]any{"claude-code": lms.SignedOut, "codex": lms.SignedIn, "muse": nil}
	for tool, w := range want {
		if got[tool] != w {
			t.Errorf("%s sign_in = %v, want %v", tool, got[tool], w)
		}
	}
}

// An older CLI could cache a warning for a missing provider.
func TestRecentModelProvidersRecheckAnOlderCLIsAnswer(t *testing.T) {
	isolateHome(t)
	calls := countingProviders(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	pinCheckClock(t, &now)
	writeCheckCache(modelProvidersCache, providerCheck{Schema: 2, At: now, Settings: inferenceSettingsKey() + "|" + providerFilesKey(),
		Providers: []lms.ProviderStatus{modelState(lms.Muse, lms.CodeModelNotReady, "install muse and add it to PATH")}})
	providers := recentModelProviders()
	if *calls != 1 || len(providers) != 1 || providers[0].Selection.Provider != lms.Claude {
		t.Fatalf("an older CLI's cached answer was reused (%d checks): %v", *calls, providers)
	}
	recentModelProviders()
	if *calls != 1 {
		t.Fatalf("this CLI's own answer was not reused (%d checks)", *calls)
	}
}

// A signed-out answer is reused like any other, until a provider's
// credential file changes: a sign-in done in a terminal shows on the next
// read.
func TestRecentModelProvidersRecheckWhenACredentialFileChanges(t *testing.T) {
	home := isolateHome(t)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_BIN", exe) // presence only; the readiness check below is stubbed
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	pinCheckClock(t, &now)
	calls := 0
	prev := modelProviders
	t.Cleanup(func() { modelProviders = prev })
	modelProviders = func() []lms.ProviderStatus {
		calls++
		return []lms.ProviderStatus{{Selection: lms.BuiltinPair(lms.Codex), SignIn: lms.SignedOut}}
	}
	recentModelProviders()
	recentModelProviders()
	if calls != 1 {
		t.Fatalf("checked %d times, want a signed-out answer reused while nothing changed", calls)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	recentModelProviders()
	if calls != 2 {
		t.Fatalf("checked %d times, want a fresh check after Codex's credential file changed", calls)
	}
}

// One status document runs the provider checks once, however many parts of
// it (each tool's sign_in, the health reasons) read them.
func TestStatusChecksProvidersOncePerDocument(t *testing.T) {
	isolateHomeUnbound(t)
	statusSeams(t)
	calls := 0
	modelProviders = func() []lms.ProviderStatus {
		calls++
		return []lms.ProviderStatus{{Selection: lms.BuiltinPair(lms.Codex), State: lms.CodeModelNotReady, SignIn: lms.SignedOut, Reason: "run codex login"}}
	}
	// Nothing is reused across runs: each status reads the providers afresh.
	t.Setenv("CODEX_HOME", t.TempDir())
	forgetRecentModelProviders()
	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	if calls != 1 {
		t.Fatalf("one status document checked the providers %d times", calls)
	}
	doc := requireMachineLines(t, out.String())[0]
	var codexSignIn any
	for _, raw := range doc["tools"].([]any) {
		if tool := raw.(map[string]any); tool["provider"] == "codex" {
			codexSignIn = tool["sign_in"]
		}
	}
	reasons, _ := json.Marshal(doc["health_reasons"])
	if codexSignIn != lms.SignedOut || !strings.Contains(string(reasons), "inference.codex.unavailable") {
		t.Fatalf("sign_in %v and health reasons %s must come from the same check", codexSignIn, reasons)
	}
}

// Doctor's report rows and its findings share one fresh check.
func TestDoctorChecksProvidersOnce(t *testing.T) {
	isolateHome(t)
	calls := countingProviders(t)
	// Doctor always checks fresh, so only the run's memo can make this one:
	// its report rows and its findings both read the providers.
	findings := doctorJSON(t)
	if *calls != 1 {
		t.Fatalf("one doctor run checked the providers %d times", *calls)
	}
	if findingByID(findings, "inference.claude-code.ready") == nil {
		t.Fatalf("doctor reported no provider finding: %v", findings)
	}
}
