package lms

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
)

// LoginTimeout bounds one provider sign-in, like a device code's own five
// minutes.
const LoginTimeout = 5 * time.Minute

// BrowserRelayEnv names the file a provider's request to open a browser is
// written to. Login sets it, with BROWSER pointing at the relay executable,
// to report the page the provider would open in its browser.
const BrowserRelayEnv = "OPENBOX_LOGIN_BROWSER_RELAY"

var (
	ErrLoginTimedOut = errors.New("the sign-in did not finish within 5 minutes")
	ErrLoginCanceled = errors.New("the sign-in was canceled")
)

// LoginPrompt contains the browser page, an optional device code to display,
// and an optional Claude Code authorization page for pasting a code back.
type LoginPrompt struct {
	URL       string
	Code      string
	ManualURL string
}

// loginPollInterval is how often Login looks for a relayed browser request;
// loginTimeout is LoginTimeout, a seam for tests.
var (
	loginPollInterval = 100 * time.Millisecond
	loginTimeout      = LoginTimeout
)

var (
	pageURL    = regexp.MustCompile(`https://[^\s"'<>]+`)
	deviceCode = regexp.MustCompile(`^[A-Z0-9]{4,}(?:-[A-Z0-9]{4,})+$`)
)

// Login runs provider's own sign-in command with the developer's real
// environment, so the credential lands where the provider reads it. prompt is
// called each time the page or code to show changes. relay is the executable
// a provider that opens its page through $BROWSER runs instead (see
// RelayBrowser); empty leaves the provider's browser alone. Canceling ctx, or
// LoginTimeout passing, ends the provider's whole process tree.
func Login(ctx context.Context, provider, relay string, prompt func(LoginPrompt)) error {
	return login(ctx, provider, relay, prompt, nil)
}

// LoginWithCode runs the same native sign-in and accepts one Claude Code
// authorization code after the native command offers its manual sign-in page.
func LoginWithCode(ctx context.Context, provider, relay string, prompt func(LoginPrompt), codes <-chan string) error {
	if provider != Claude {
		return errors.New("manual sign-in codes are only supported for Claude Code")
	}
	return login(ctx, provider, relay, prompt, codes)
}

func login(ctx context.Context, provider, relay string, prompt func(LoginPrompt), codes <-chan string) error {
	args, ok := loginArgs[provider]
	if !ok {
		return fmt.Errorf("unknown provider %q", provider)
	}
	rt, err := providerRuntime(provider)
	if err != nil {
		return err
	}
	// One sign-in per provider at a time: a second `codex login` cannot bind
	// Codex's callback port, and two `claude auth login` race for one
	// credential.
	unlock, err := lockLogin(provider)
	if err != nil {
		return err
	}
	defer unlock()
	dir, err := os.MkdirTemp("", loginDirPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	relayed := filepath.Join(dir, relayFile)

	runCtx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	if rt.Pinned() {
		if !filepath.IsAbs(nativeProfile(provider)) {
			return errors.New("the provider account profile must be an absolute path")
		}
		if provider == Codex {
			config, _, err := bundledCodexConfig()
			if err != nil {
				return err
			}
			args = append(config, args...)
		}
	}
	cmd := exec.CommandContext(runCtx, rt.Path, args...)
	prepareProcess(cmd)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = os.TempDir()
	cmd.Env = os.Environ()
	if rt.Pinned() {
		cmd.Env = nativeProfileEnv(provider)
		// The relay checks that its destination is inside the current temp
		// directory. The provider and relay must share the parent's temp root.
		cmd.Env = append(cmd.Env, environment("TMPDIR", "TMP", "TEMP")...)
	}
	if relay != "" {
		cmd.Env = append(cmd.Env, "BROWSER="+relay, BrowserRelayEnv+"="+relayed)
	}
	var codeInput io.WriteCloser
	pasteReady := make(chan struct{})
	if codes != nil {
		codeInput, err = cmd.StdinPipe()
		if err != nil {
			return fmt.Errorf("could not open Claude Code sign-in input: %w", err)
		}
		defer codeInput.Close()
	}
	out, w := io.Pipe()
	cmd.Stdout, cmd.Stderr = w, w

	var mu sync.Mutex
	var shown LoginPrompt
	fromRelay := false
	show := func(update func(*LoginPrompt)) {
		mu.Lock()
		defer mu.Unlock()
		next := shown
		update(&next)
		if next != shown {
			shown = next
			prompt(next)
		}
	}

	var last string
	read := make(chan struct{})
	go func() {
		defer close(read)
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			show(func(p *LoginPrompt) {
				// Once the provider can read a code, never surface subsequent
				// output, which could include text entered during sign-in.
				if p.ManualURL != "" {
					return
				}
				u := strings.TrimRight(pageURL.FindString(line), ".,;)")
				if codeInput != nil && claudeManualPage(u) {
					p.ManualURL = u
					close(pasteReady)
				}
				if u != "" && !fromRelay && p.Code == "" && (p.URL == "" || signInPage(u) || !signInPage(p.URL)) {
					p.URL = u
				} else if deviceCode.MatchString(line) {
					p.Code = line
				} else if u == "" {
					last = line
				}
			})
		}
		_, _ = io.Copy(io.Discard, out)
	}()

	if ctx.Err() != nil {
		w.Close()
		<-read
		return ErrLoginCanceled
	}
	if err := cmd.Start(); err != nil {
		w.Close()
		<-read
		return fmt.Errorf("could not start %s: %w", binaryNames[provider], err)
	}
	if codeInput != nil {
		go func() {
			select {
			case <-runCtx.Done():
				return
			case <-pasteReady:
			}
			select {
			case <-runCtx.Done():
			case code, ok := <-codes:
				if ok {
					_, _ = io.WriteString(codeInput, code+"\n")
				}
			}
		}()
	}
	stopRelay := make(chan struct{})
	relayDone := make(chan struct{})
	go func() {
		defer close(relayDone)
		t := time.NewTicker(loginPollInterval)
		defer t.Stop()
		for {
			select {
			case <-stopRelay:
				return
			case <-t.C:
			}
			raw, err := os.ReadFile(relayed)
			// The relay ends its one write with a newline: until then the
			// page may be partly written.
			if err != nil || !strings.HasSuffix(string(raw), "\n") {
				continue
			}
			if u := strings.TrimSpace(string(raw)); isPage(u) {
				// The page the provider opened outranks its printed page.
				show(func(p *LoginPrompt) {
					fromRelay = true
					p.URL = u
				})
				return
			}
		}
	}()
	waitErr := cmd.Wait()
	cancel()
	close(stopRelay)
	<-relayDone
	w.Close()
	<-read

	switch {
	case ctx.Err() != nil:
		return ErrLoginCanceled
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return ErrLoginTimedOut
	}
	if waitErr != nil {
		reason := fmt.Sprintf("%s did not finish signing in (%v)", binaryNames[provider], waitErr)
		if last != "" && !rt.Pinned() && codeInput == nil {
			reason += ": " + last
		}
		return errors.New(reason)
	}
	// A check that failed while the provider was signed out must not outlive
	// the sign-in.
	RecordProviderAvailability(Selection{Provider: provider}, nil)
	return nil
}

func claudeManualPage(raw string) bool {
	if !isPage(raw) {
		return false
	}
	page, _ := url.Parse(raw)
	if page.User != nil || page.Port() != "" {
		return false
	}
	switch page.Hostname() {
	case "claude.com", "claude.ai", "platform.claude.com", "console.anthropic.com":
	default:
		return false
	}
	query := page.Query()
	redirect, err := url.Parse(query.Get("redirect_uri"))
	if err != nil || redirect.Scheme != "https" || redirect.Path != "/oauth/code/callback" ||
		redirect.User != nil || redirect.Port() != "" {
		return false
	}
	return query.Get("code") == "true" && (redirect.Hostname() == "platform.claude.com" || redirect.Hostname() == "console.anthropic.com")
}

func isPage(u string) bool {
	p, err := url.Parse(u)
	return err == nil && p.Scheme == "https" && p.Host != "" && !strings.ContainsAny(u, " \t\r\n")
}

// signInPage reports whether u reads as a sign-in page rather than, say, an
// update notice or documentation link a CLI prints first.
func signInPage(u string) bool {
	l := strings.ToLower(u)
	for _, w := range []string{"oauth", "authorize", "login", "device", "signin", "sign-in", "auth."} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

// loginDirPrefix names the temporary folder Login keeps the relay's file in;
// RelayBrowser writes nowhere else.
const loginDirPrefix = "openbox-login-"

// relayFile is the one file the relay writes in that folder.
const relayFile = "browser-url"

// ErrLoginRunning is a second sign-in to a provider while one runs.
var ErrLoginRunning = errors.New("a sign-in is already running")

// LoginLocksDir is where the sign-in locks live: <user cache dir>/openbox/
// login-locks, like the rule locks, so a sign-in before setup never creates
// the OpenBox home. "" when there is no cache directory.
func LoginLocksDir() string {
	cache, err := os.UserCacheDir()
	if err != nil || cache == "" || !filepath.IsAbs(cache) {
		return ""
	}
	return filepath.Join(cache, "openbox", "login-locks")
}

// lockLogin holds the provider's sign-in lock, or fails at once when another
// sign-in holds it.
func lockLogin(provider string) (func(), error) {
	unlock, err := lockProviderAuth(provider)
	if errors.Is(err, errProviderAuthBusy) {
		return nil, fmt.Errorf("%w for %s", ErrLoginRunning, binaryNames[provider])
	}
	return unlock, err
}

var errProviderAuthBusy = errors.New("provider sign-in or model verification is already running")

func lockProviderAuth(provider string) (func(), error) {
	dir := LoginLocksDir()
	if dir == "" {
		return nil, errors.New("no cache directory for the sign-in lock")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(dir, provider+".lock"))
	ok, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errProviderAuthBusy
	}
	return func() { _ = lock.Unlock() }, nil
}

// RelayBrowser is the BROWSER Login gives a provider: it records page in the
// file BrowserRelayEnv names, for Login to show, then opens it as the provider
// asked. It refuses anything but one https page, and writes only a new file
// directly inside one of Login's own temporary folders.
func RelayBrowser(page string) error {
	sink := os.Getenv(BrowserRelayEnv)
	if sink == "" || !isPage(page) {
		return errors.New("not a sign-in page")
	}
	dir := filepath.Dir(filepath.Clean(sink))
	temp, err1 := filepath.EvalSymlinks(os.TempDir())
	parent, err2 := filepath.EvalSymlinks(filepath.Dir(dir))
	fi, err3 := os.Lstat(dir)
	if err1 != nil || err2 != nil || err3 != nil || parent != temp || filepath.Base(sink) != relayFile ||
		!strings.HasPrefix(filepath.Base(dir), loginDirPrefix) || !ownPrivateDir(fi) {
		return errors.New("not a sign-in relay")
	}
	f, err := os.OpenFile(sink, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(page + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return openPage(page)
}

// openPage opens page in the default browser.
var openPage = func(page string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("/usr/bin/open", page)
	case "windows":
		cmd = exec.Command(filepath.Join(os.Getenv("SYSTEMROOT"), "System32", "rundll32.exe"), "url.dll,FileProtocolHandler", page)
	default:
		cmd = exec.Command("xdg-open", page)
	}
	return cmd.Run()
}
