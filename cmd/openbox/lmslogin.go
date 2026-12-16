package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
)

// `openbox lms login --provider <tool>` signs a coding tool's own CLI in, the
// one OpenBox lists models and runs checks through, by running that tool's
// sign-in (`claude auth login`, `codex login`, `muse login`). With --json the
// page and code to show leave as the same open_url and device_code events
// `openbox auth` sends. Bundled Claude Code can also offer paste_code, which
// accepts a single line on stdin. Closing stdin remains cancellation.

// lmsLogin and lmsSignInStatus are seams for tests.
var (
	lmsLogin         = lms.Login
	lmsLoginWithCode = lms.LoginWithCode
	lmsSignInStatus  = func(ctx context.Context, tool string, within time.Duration) lms.ProviderStatus {
		cfg, err := lms.LoadInference()
		if err != nil {
			return lms.ProviderStatus{Reason: err.Error()}
		}
		ctx, cancel := context.WithTimeout(ctx, within)
		defer cancel()
		return lms.StatusOf(ctx, cfg, tool)
	}
	lmsLoginRelay = os.Executable
	relayBrowser  = lms.RelayBrowser
)

func (a *app) runLMSLogin(args []string) int {
	fs := a.newFlagSet("openbox lms login")
	tool := fs.String("provider", "", "the coding tool to sign in: "+strings.Join(lms.CheckerProviders(), ", "))
	requireBundled := fs.Bool("require-bundled", false, "require the verified OpenBox Desktop runtime")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	switch {
	case fs.NArg() > 0:
		return a.errorf("`openbox lms login` takes no arguments")
	case !lms.IsCheckerProvider(*tool):
		return a.errorf("--provider must be one of: %s", strings.Join(lms.CheckerProviders(), ", "))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var codes chan string
	var pasteReady chan struct{}
	if a.machine && a.stdin != nil {
		if *tool == lms.Claude && *requireBundled {
			codes = make(chan string, 1)
			pasteReady = make(chan struct{})
		}
		go func() {
			if codes != nil {
				readLMSLoginCode(a.stdin, pasteReady, codes)
			} else {
				_, _ = io.Copy(io.Discard, a.stdin)
			}
			cancel()
		}()
	}

	// Only a tool that says it is signed out has its sign-in started:
	// starting one can drop the credential the tool has (a `codex login`
	// stopped part way leaves Codex signed out), so a tool already signed
	// in, or one whose state could not be read, is left alone.
	if *requireBundled && devconfig.HasBundledProviderRuntimes() {
		// Connecting is a user action: it records the install it connects,
		// so workers and sessions run that same file.
		_, _ = devconfig.SelectInstalledProvider(providerruntime.Binary(*tool))
	}
	before := lmsSignInStatus(ctx, *tool, signInCheckTimeout)
	switch {
	case ctx.Err() != nil:
		return a.errorf("%v", lms.ErrLoginCanceled)
	case *requireBundled && !devconfig.PinnedSource(before.RuntimeSource):
		return a.errorf("%s", firstNonEmptyStr(before.Reason, "this action requires a verified runtime bundled with OpenBox Desktop"))
	case *requireBundled && before.AuthMode == lms.AuthAPIKey:
		return a.errorf("%s", before.Reason)
	case before.SignIn == lms.SignedIn:
		return a.signedIn(*tool, before)
	case before.SignIn != lms.SignedOut:
		return a.errorf("%s's sign-in was not started: %s", *tool, firstNonEmptyStr(before.Reason, "its sign-in state could not be read"))
	}

	relay, err := lmsLoginRelay()
	if err != nil {
		relay = ""
	}
	deadline := time.Now().Add(lms.LoginTimeout)
	if codes != nil {
		var shown lms.LoginPrompt
		err = lmsLoginWithCode(ctx, *tool, relay, func(p lms.LoginPrompt) {
			if p.URL != shown.URL || p.Code != shown.Code {
				a.showLoginPrompt(p, deadline)
			}
			if p.ManualURL != "" && shown.ManualURL == "" {
				close(pasteReady)
				a.event("paste_code", map[string]any{"url": p.ManualURL})
			}
			shown = p
		}, codes)
	} else {
		err = lmsLogin(ctx, *tool, relay, func(p lms.LoginPrompt) { a.showLoginPrompt(p, deadline) })
	}
	// The sign-in changed what the provider reports, whatever its outcome.
	forgetRecentModelProviders()
	if err != nil {
		return a.errorf("%v", err)
	}
	// The provider may still be writing its credential: check twice.
	st := lmsSignInStatus(ctx, *tool, signInCheckTimeout)
	if st.SignIn != lms.SignedIn {
		st = lmsSignInStatus(ctx, *tool, signInCheckTimeout)
	}
	if st.SignIn != lms.SignedIn || *requireBundled && (st.RuntimeSource != before.RuntimeSource || st.RuntimeVersion != before.RuntimeVersion) {
		return a.errorf("the sign-in finished, but %s does not report that it is signed in: %s", *tool, firstNonEmptyStr(st.Reason, "its sign-in state could not be read"))
	}
	if *requireBundled && st.AuthMode == lms.AuthAPIKey {
		return a.errorf("%s", st.Reason)
	}
	return a.signedIn(*tool, st)
}

// readLMSLoginCode accepts one visible ASCII line after the provider prompts.
// Keep reading afterward so closing stdin can still cancel an exchange.
func readLMSLoginCode(input io.Reader, pasteReady <-chan struct{}, codes chan<- string) {
	const limit = 4096
	r := bufio.NewReaderSize(input, limit+2)
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			break
		}
		line = line[:len(line)-1]
		if len(line) == 0 || len(line) > limit {
			continue
		}
		valid := true
		for _, b := range line {
			if b < '!' || b > '~' {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		select {
		case <-pasteReady:
			codes <- string(line)
		default:
			continue
		}
		break
	}
	_, _ = io.Copy(io.Discard, r)
}

// signInCheckTimeout bounds one sign-in check around a login: longer than a
// status read's two seconds, because a wrong answer here refuses or fails a
// sign-in.
const signInCheckTimeout = 10 * time.Second

// signedIn ends a sign-in run with the tool's sign-in state.
func (a *app) signedIn(tool string, st lms.ProviderStatus) int {
	a.setResult("provider", tool)
	a.setResult("sign_in", st.SignIn)
	if st.RuntimeSource != "" {
		a.setResult("runtime_source", st.RuntimeSource)
		a.setResult("runtime_version", st.RuntimeVersion)
		a.setResult("auth_mode", st.AuthMode)
	}
	if !a.machine {
		fmt.Fprintf(a.stdout, "%s is signed in.\n", tool)
	}
	return exitOK
}

// showLoginPrompt shows the page and code a sign-in waits on: events in
// machine mode, lines at a terminal.
func (a *app) showLoginPrompt(p lms.LoginPrompt, deadline time.Time) {
	expires := max(int(time.Until(deadline).Seconds()), 0)
	if a.machine {
		if p.Code != "" {
			a.event("device_code", map[string]any{"verification_uri": p.URL, "user_code": p.Code, "expires_in": expires})
		} else if p.URL != "" {
			a.event("open_url", map[string]any{"url": p.URL, "expires_in": expires})
		}
		return
	}
	if p.URL != "" {
		fmt.Fprintf(a.stdout, "  Open: %s\n", p.URL)
	}
	if p.Code != "" {
		fmt.Fprintf(a.stdout, "  Code: %s\n", p.Code)
	}
}
