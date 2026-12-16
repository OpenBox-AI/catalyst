//go:build darwin || linux

package lms

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// loginFixture puts fake claude, codex and muse CLIs alone on PATH, in a home
// with no credentials of any kind, and returns their directory.
func loginFixture(t *testing.T, scripts map[string]string) string {
	t.Helper()
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	dir := t.TempDir()
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CODEX_API_KEY", "OPENAI_API_KEY", "META_API_KEY", "XDG_CONFIG_HOME"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", dir)
	t.Setenv("OPENBOX_HOME", filepath.Join(dir, ".openbox"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, ".cache"))
	t.Setenv("CODEX_HOME", filepath.Join(dir, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, ".claude"))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Signed out is exactly the state `<tool> login` fixes: no credential at all,
// or the provider's own status saying so. Not installed is no state.
func TestProviderSignInState(t *testing.T) {
	for _, tc := range []struct {
		name, provider, script string
		setup                  func(home string)
		want                   string
	}{
		{name: "claude without any configuration", provider: Claude, script: "exit 0", want: SignedOut},
		// The real CLI exits 1 signed out (checked against an empty CLAUDE_CONFIG_DIR).
		{name: "claude reports logged out", provider: Claude, script: `echo '{"loggedIn":false}'; exit 1`, setup: mkdir(".claude"), want: SignedOut},
		{name: "claude reports logged out with exit 0", provider: Claude, script: `echo '{"loggedIn":false}'`, setup: mkdir(".claude"), want: SignedOut},
		{name: "claude exit 1 without an answer", provider: Claude, script: `echo "Error: config unreadable"; exit 1`, setup: mkdir(".claude"), want: ""},
		{name: "claude says logged in but exits 1", provider: Claude, script: `echo '{"loggedIn":true}'; exit 1`, setup: mkdir(".claude"), want: ""},
		{name: "claude exits 2", provider: Claude, script: `echo '{"loggedIn":false}'; exit 2`, setup: mkdir(".claude"), want: ""},
		{name: "claude reports logged in", provider: Claude, script: `echo '{"loggedIn":true}'`, setup: mkdir(".claude"), want: SignedIn},
		{name: "codex without a home", provider: Codex, script: "exit 0", want: SignedOut},
		{name: "codex says it is not logged in", provider: Codex, script: `echo "Not logged in" >&2; exit 1`, setup: mkdir(".codex"), want: SignedOut},
		{name: "codex check fails some other way", provider: Codex, script: "exit 1", setup: mkdir(".codex"), want: ""},
		{name: "codex cannot run its interpreter", provider: Codex, script: `echo "env: node: No such file or directory" >&2; exit 127`, setup: mkdir(".codex"), want: ""},
		{name: "claude check times out", provider: Claude, script: `sleep 5; echo '{"loggedIn":false}'`, setup: mkdir(".claude"), want: ""},
		{name: "claude prints no answer", provider: Claude, script: `echo "Error: something broke"`, setup: mkdir(".claude"), want: ""},
		{name: "claude on bedrock", provider: Claude, script: `echo '{"loggedIn":false}'; exit 1`, setup: env("CLAUDE_CODE_USE_BEDROCK", "1"), want: SignedIn},
		{name: "claude with bedrock turned off", provider: Claude, script: `echo '{"loggedIn":false}'; exit 1`, setup: both(mkdir(".claude"), env("CLAUDE_CODE_USE_BEDROCK", "0")), want: SignedOut},
		{name: "codex login status succeeds", provider: Codex, script: "exit 0", setup: mkdir(".codex"), want: SignedIn},
		{name: "muse without auth.json", provider: Muse, script: "exit 0", want: SignedOut},
		{name: "muse signed in through the keychain", provider: Muse, script: "exit 0", setup: museAuth(`{"providers":{"meta":{"storage":"keychain"}}}`), want: SignedIn},
		{name: "muse with an unreadable sign-in file", provider: Muse, script: "exit 0", setup: museAuth(`not json`), want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := loginFixture(t, map[string]string{binaryNames[tc.provider]: tc.script})
			if tc.setup != nil {
				tc.setup(home)
			}
			st := StatusOf(t.Context(), InferenceConfig{}, tc.provider)
			if st.NotInstalled || st.SignIn != tc.want {
				t.Fatalf("sign_in = %q, want %q (%+v)", st.SignIn, tc.want, st)
			}
			if tc.want == SignedOut && st.Reason != signInReason(tc.provider) {
				t.Fatalf("reason = %q, want %q", st.Reason, signInReason(tc.provider))
			}
			// An unknown state never asks for a sign-in it cannot know is needed.
			if tc.want == "" && (st.Reason == signInReason(tc.provider) || st.Reason == "" || st.State == StateAvailable) {
				t.Fatalf("unknown state must keep a truthful reason: %+v", st)
			}
		})
	}
	t.Run("not installed", func(t *testing.T) {
		home := loginFixture(t, nil)
		for provider, override := range map[string]string{Claude: "CLAUDE_BIN", Codex: "CODEX_BIN"} {
			t.Setenv(override, filepath.Join(home, binaryNames[provider]))
			pair := BuiltinPair(provider)
			recordServed(pair, "previous-model")
			if st := StatusOf(t.Context(), InferenceConfig{Default: pair}, provider); !st.NotInstalled || st.SignIn != "" || st.Served != "" || st.State == StateAvailable {
				t.Fatalf("absent %s reported readiness: %+v", provider, st)
			}
		}
	})
}

// env sets one variable for a case. loginFixture has already t.Setenv'd every
// key env is used with, so the test's cleanup restores it.
func env(key, value string) func(string) {
	return func(string) { _ = os.Setenv(key, value) }
}

func both(a, b func(string)) func(string) {
	return func(home string) { a(home); b(home) }
}

func mkdir(rel string) func(string) {
	return func(home string) {
		_ = os.MkdirAll(filepath.Join(home, rel), 0o700)
	}
}

func museAuth(body string) func(string) {
	return func(home string) {
		dir := filepath.Join(home, ".config", "muse")
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, "auth.json"), []byte(body), 0o600)
	}
}

func TestSignInReasonNamesEachLoginCommand(t *testing.T) {
	want := map[string]string{Claude: "run claude auth login", Codex: "run codex login", Muse: "run muse login"}
	for p, w := range want {
		if got := signInReason(p); got != w {
			t.Fatalf("%s: %q, want %q", p, got, w)
		}
	}
}

// shownPrompts collects what Login asks the person to do.
type shownPrompts struct {
	mu  sync.Mutex
	got []LoginPrompt
}

func (p *shownPrompts) add(lp LoginPrompt) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, lp)
}

func (p *shownPrompts) last() LoginPrompt {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.got) == 0 {
		return LoginPrompt{}
	}
	return p.got[len(p.got)-1]
}

// relayScript stands in for openbox as BROWSER: it only records the page.
const relayScript = `printf '%s\n' "$1" > "$OPENBOX_LOGIN_BROWSER_RELAY"`

// The page the provider hands its browser wins over the printed one, which
// without a terminal asks for a code to be pasted back.
func TestLoginShowsTheRelayedPage(t *testing.T) {
	dir := loginFixture(t, map[string]string{
		"claude": `[ "$1 $2" = "auth login" ] || exit 9
echo "Opening browser to sign in…"
echo "If the browser didn't open, visit: https://example.test/manual?code=true"
"$BROWSER" "https://example.test/auto?redirect_uri=http%3A%2F%2Flocalhost%3A1%2Fcallback"
sleep 1
echo "Login successful."`,
		"relay": relayScript,
	})
	var p shownPrompts
	if err := Login(t.Context(), Claude, filepath.Join(dir, "relay"), p.add); err != nil {
		t.Fatal(err)
	}
	if got := p.last().URL; !strings.HasPrefix(got, "https://example.test/auto") {
		t.Fatalf("last page = %q; all: %+v", got, p.got)
	}
}

func TestClaudeLoginAcceptsManualCodeWithoutReplacingBrowserPage(t *testing.T) {
	const manual = "https://claude.com/cai/oauth/authorize?code=true&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback"
	const browser = "https://claude.com/cai/oauth/authorize?code=true&redirect_uri=http%3A%2F%2Flocalhost%3A1234%2Fcallback"
	const code = "synthetic-code#state"
	dir := loginFixture(t, map[string]string{
		"claude": `"$BROWSER" "` + browser + `"
echo "If the browser didn't open, visit: ` + manual + `"
IFS= read -r entered || exit 8
[ "$entered" = "` + code + `" ] || exit 9
printf 'https://echo.example.test/%s\n' "$entered"
sleep 1`,
		"relay": relayScript,
	})
	codes := make(chan string, 1)
	var shown shownPrompts
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	sent := false
	if err := LoginWithCode(ctx, Claude, filepath.Join(dir, "relay"), func(p LoginPrompt) {
		shown.add(p)
		if p.ManualURL == manual && !sent {
			sent = true
			codes <- code
		}
	}, codes); err != nil {
		t.Fatal(err)
	}
	if !sent || shown.last() != (LoginPrompt{URL: browser, ManualURL: manual}) {
		t.Fatalf("unexpected final prompt: %+v", shown.last())
	}
	for _, p := range shown.got {
		if strings.Contains(p.URL+p.Code+p.ManualURL, code) {
			t.Fatal("provider output leaked the pasted code")
		}
	}
}

func TestClaudeLoginCanFinishViaBrowserWithoutPasting(t *testing.T) {
	const manual = "https://claude.com/cai/oauth/authorize?code=true&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback"
	dir := loginFixture(t, map[string]string{
		"claude": `"$BROWSER" https://claude.com/cai/oauth/authorize
echo "` + manual + `"
sleep 1`,
		"relay": relayScript,
	})
	var shown shownPrompts
	if err := LoginWithCode(t.Context(), Claude, filepath.Join(dir, "relay"), shown.add, make(chan string)); err != nil {
		t.Fatal(err)
	}
	if shown.last() != (LoginPrompt{URL: "https://claude.com/cai/oauth/authorize", ManualURL: manual}) {
		t.Fatalf("unexpected final prompt: %+v", shown.last())
	}
}

func TestClaudeManualPageRequiresOfficialCodeCallback(t *testing.T) {
	const callback = "https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback"
	for _, page := range []string{
		"https://claude.com.example.test/oauth/authorize?code=true&redirect_uri=" + callback,
		"https://claude.com/oauth/authorize?code=false&redirect_uri=" + callback,
		"https://claude.com/oauth/authorize?code=true&redirect_uri=http%3A%2F%2Flocalhost%3A1234%2Fcallback",
	} {
		if claudeManualPage(page) {
			t.Fatalf("untrusted manual code page: %s", page)
		}
	}
}

// Without a relay the printed page is shown, and a device code is shown with
// it.
func TestLoginShowsThePrintedPageAndCode(t *testing.T) {
	loginFixture(t, map[string]string{"muse": `[ "$1" = "login" ] || exit 9
echo "Open this page to sign in:"
echo "  https://auth.example.test/device/?code=LTRP-PDFR"
echo "confirm this code matches:"
echo "  LTRP-PDFR"
echo "Waiting for approval…"`})
	var p shownPrompts
	if err := Login(t.Context(), Muse, "", p.add); err != nil {
		t.Fatal(err)
	}
	want := LoginPrompt{URL: "https://auth.example.test/device/?code=LTRP-PDFR", Code: "LTRP-PDFR"}
	if p.last() != want {
		t.Fatalf("prompt = %+v, want %+v", p.last(), want)
	}
}

// http:// addresses, such as Codex's own loopback listener, are never a page
// to open.
func TestLoginIgnoresLoopbackAddresses(t *testing.T) {
	loginFixture(t, map[string]string{"codex": `echo "Starting local login server on http://localhost:1455." >&2
echo "https://auth.example.test/authorize?x=1" >&2`})
	var p shownPrompts
	if err := Login(t.Context(), Codex, "", p.add); err != nil {
		t.Fatal(err)
	}
	if got := p.last().URL; got != "https://auth.example.test/authorize?x=1" {
		t.Fatalf("page = %q", got)
	}
}

func TestLoginFailureSaysWhy(t *testing.T) {
	loginFixture(t, map[string]string{"codex": `echo "Error: the sign-in was denied" >&2; exit 1`})
	err := Login(t.Context(), Codex, "", func(LoginPrompt) {})
	if err == nil || !strings.Contains(err.Error(), "the sign-in was denied") {
		t.Fatalf("err = %v", err)
	}
}

// hangingLogin prints a page, starts a grandchild, and waits forever; the
// grandchild's pid lands in the returned file.
func hangingLogin(t *testing.T) string {
	t.Helper()
	dir := loginFixture(t, map[string]string{"codex": `sleep 300 &
echo $! > "$HOME/grandchild"
echo "https://auth.example.test/authorize" >&2
wait`})
	return filepath.Join(dir, "grandchild")
}

func assertTreeGone(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the login's child %d is still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLoginCancelEndsTheWholeTree(t *testing.T) {
	pidFile := hangingLogin(t)
	ctx, cancel := context.WithCancel(t.Context())
	shown := make(chan struct{}, 1)
	go func() {
		<-shown
		cancel()
	}()
	err := Login(ctx, Codex, "", func(LoginPrompt) {
		select {
		case shown <- struct{}{}:
		default:
		}
	})
	if !errors.Is(err, ErrLoginCanceled) {
		t.Fatalf("err = %v", err)
	}
	assertTreeGone(t, pidFile)
}

func TestLoginTimesOut(t *testing.T) {
	pidFile := hangingLogin(t)
	prev := loginTimeout
	loginTimeout = 500 * time.Millisecond
	t.Cleanup(func() { loginTimeout = prev })
	if err := Login(t.Context(), Codex, "", func(LoginPrompt) {}); !errors.Is(err, ErrLoginTimedOut) {
		t.Fatalf("err = %v", err)
	}
	assertTreeGone(t, pidFile)
}

// A check that failed while signed out is forgotten once the sign-in
// succeeds.
func TestLoginSuccessForgetsAFailedCheck(t *testing.T) {
	loginFixture(t, map[string]string{"codex": "exit 0"})
	RecordProviderAvailability(BuiltinPair(Codex), &Error{Code: CodeModelNotReady, Message: "signed out"})
	if recentAvailability(Codex).Code == "" {
		t.Fatal("fixture: no availability record written")
	}
	if err := Login(t.Context(), Codex, "", func(LoginPrompt) {}); err != nil {
		t.Fatal(err)
	}
	if r := recentAvailability(Codex); r.Code != "" {
		t.Fatalf("availability record survived the sign-in: %+v", r)
	}
}

func TestLoginRefusesAnUnknownProvider(t *testing.T) {
	if err := Login(t.Context(), "cursor", "", func(LoginPrompt) {}); err == nil {
		t.Fatal("an unknown provider must be refused")
	}
}

// loginDir is a temporary folder like the one Login keeps the relay's file in.
func loginDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", loginDirPrefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestRelayBrowserRecordsAndOpensOnlyAPage(t *testing.T) {
	sink := filepath.Join(loginDir(t), "browser-url")
	t.Setenv(BrowserRelayEnv, sink)
	var opened []string
	prev := openPage
	openPage = func(p string) error { opened = append(opened, p); return nil }
	t.Cleanup(func() { openPage = prev })
	for _, bad := range []string{"http://example.test/", "file:///etc/passwd", "https://example.test/a b", "--help"} {
		if RelayBrowser(bad) == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
	page := "https://example.test/auto"
	if err := RelayBrowser(page); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(sink); string(raw) != page+"\n" || len(opened) != 1 || opened[0] != page {
		t.Fatalf("recorded %q, opened %v", raw, opened)
	}
	if RelayBrowser(page) == nil {
		t.Fatal("the relay must never replace a file that exists")
	}
	t.Setenv(BrowserRelayEnv, "")
	if RelayBrowser(page) == nil {
		t.Fatal("without Login's sink the relay must refuse")
	}
}

// The relay writes only a new file directly inside one of Login's own
// temporary folders, never anywhere a caller names.
func TestRelayBrowserRefusesASinkOutsideALoginFolder(t *testing.T) {
	prev := openPage
	openPage = func(string) error { t.Fatal("a refused relay must not open the page"); return nil }
	t.Cleanup(func() { openPage = prev })
	victim := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(loginDir(t), "deeper")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	// A login-named folder that is a link to somewhere else, and a file other
	// than browser-url inside a real login folder.
	elsewhere := t.TempDir()
	link := filepath.Join(os.TempDir(), loginDirPrefix+"linked-"+filepath.Base(elsewhere))
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(link) })
	open := loginDir(t)
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, sink := range []string{victim, filepath.Join(nested, relayFile), filepath.Join(os.TempDir(), relayFile),
		filepath.Join(link, relayFile), filepath.Join(loginDir(t), "notes.txt"), filepath.Join(open, relayFile)} {
		t.Setenv(BrowserRelayEnv, sink)
		if RelayBrowser("https://example.test/auto") == nil {
			t.Fatalf("sink %s must be refused", sink)
		}
	}
	if raw, _ := os.ReadFile(victim); string(raw) != "keep" {
		t.Fatalf("the relay changed a file outside its folder: %q", raw)
	}
}

// A second sign-in to the same provider while one runs fails at once.
func TestLoginRefusesASecondSignInToTheSameProvider(t *testing.T) {
	loginFixture(t, map[string]string{"codex": "exit 0", "claude": "exit 0"})
	unlock, err := lockLogin(Codex)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	started := time.Now()
	if err := Login(t.Context(), Codex, "", func(LoginPrompt) {}); !errors.Is(err, ErrLoginRunning) {
		t.Fatalf("err = %v, want a sign-in already running", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("a second sign-in must fail fast, not wait")
	}
	if err := Login(t.Context(), Claude, "", func(LoginPrompt) {}); err != nil {
		t.Fatalf("another provider's sign-in is independent: %v", err)
	}
	// The lock lives in the cache directory: a sign-in before setup never
	// creates the OpenBox home.
	if _, err := os.Stat(os.Getenv("OPENBOX_HOME")); !os.IsNotExist(err) {
		t.Fatalf("a sign-in created the OpenBox home: %v", err)
	}
}

// With CLAUDE_CONFIG_DIR set, Claude Code's account record there is a
// credential file too.
func TestProviderCheckFilesFollowClaudeInstallationAndConfigDir(t *testing.T) {
	dir := loginFixture(t, map[string]string{"claude": "exit 0"})
	exe := filepath.Join(dir, "claude")
	t.Setenv("CLAUDE_BIN", exe)
	account := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json")
	if files := ProviderCheckFiles(); !slices.Contains(files, exe) || !slices.Contains(files, account) {
		t.Fatalf("installed Claude check files = %v", files)
	}
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	if files := ProviderCheckFiles(); slices.Contains(files, exe) || slices.Contains(files, account) {
		t.Fatalf("absent Claude check files = %v", files)
	}
}

// A notice printed before the sign-in page does not become the page to open.
func TestLoginPrefersTheSignInPageOverAnEarlierNotice(t *testing.T) {
	loginFixture(t, map[string]string{"codex": `echo "A new version is out: https://example.test/releases/latest" >&2
echo "https://auth.example.test/oauth/authorize?x=1" >&2
echo "Docs: https://example.test/docs" >&2`})
	var p shownPrompts
	if err := Login(t.Context(), Codex, "", p.add); err != nil {
		t.Fatal(err)
	}
	if got := p.last().URL; got != "https://auth.example.test/oauth/authorize?x=1" {
		t.Fatalf("page = %q", got)
	}
}

func TestLoginCanceledBeforeItStartsIsACancel(t *testing.T) {
	loginFixture(t, map[string]string{"codex": "exit 0"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Login(ctx, Codex, "", func(LoginPrompt) {}); !errors.Is(err, ErrLoginCanceled) {
		t.Fatalf("err = %v", err)
	}
}
