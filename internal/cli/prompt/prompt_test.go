package prompt

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pipeStdin(t *testing.T, body string) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestLine(t *testing.T) {
	for _, tc := range []struct {
		name, input, current, want string
	}{
		{name: "typed value wins", input: "acme\n", current: "local", want: "acme"},
		{name: "blank keeps current", input: "\n", current: "local", want: "local"},
		{name: "blank with no current is empty", input: "\n", current: "", want: ""},
		{name: "CRLF is trimmed", input: "acme\r\n", current: "local", want: "acme"},
		{name: "final line without a newline still reads", input: "acme", current: "local", want: "acme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			p := New(pipeStdin(t, tc.input), &out)
			got, err := p.Line(KeyOrganization, "Organization", tc.current)
			if err != nil {
				t.Fatalf("Line: %v", err)
			}
			if got != tc.want {
				t.Errorf("Line = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestLineShowsCurrentValue the current value is shown so a re-run tells the
// user what pressing Enter will keep.
func TestLineShowsCurrentValue(t *testing.T) {
	var out bytes.Buffer
	p := New(pipeStdin(t, "\n"), &out)
	if _, err := p.Line(KeyOrganization, "Organization", "acme"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "[acme]") {
		t.Errorf("prompt should show the current value, got %q", out.String())
	}
}

// TestSecretReadsPipedInputAndNeverEchoesIt a non-terminal stdin reads
// plainly: there is no echo to suppress, and refusing here would break the
// documented --*-stdin automation path.
func TestSecretReadsPipedInputAndNeverEchoesIt(t *testing.T) {
	var out bytes.Buffer
	p := New(pipeStdin(t, "obx_SENTINEL_SECRET\n"), &out)
	got, err := p.Secret(KeyAPIKey, "API key", false)
	if err != nil {
		t.Fatalf("Secret: %v", err)
	}
	if got != "obx_SENTINEL_SECRET" {
		t.Errorf("Secret = %q", got)
	}
	if strings.Contains(out.String(), "SENTINEL") {
		t.Errorf("the secret was echoed to the writer: %q", out.String())
	}
}

func TestSecretTrimsCRLF(t *testing.T) {
	var out bytes.Buffer
	p := New(pipeStdin(t, "YmFzZTY0\r\n"), &out)
	got, err := p.Secret(KeyAPIKey, "Private key", false)
	if err != nil {
		t.Fatal(err)
	}
	if got != "YmFzZTY0" {
		t.Errorf("Secret = %q, want no trailing carriage return", got)
	}
}

func TestSecretOffersToKeepAnExistingValue(t *testing.T) {
	var out bytes.Buffer
	p := New(pipeStdin(t, "\n"), &out)
	if _, err := p.Secret(KeyAPIKey, "API key", true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "keep current") {
		t.Errorf("prompt should offer to keep the current secret, got %q", out.String())
	}
}

func TestConfirm(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		defaultYes  bool
		want        bool
	}{
		{name: "y", input: "y\n", want: true},
		{name: "yes", input: "yes\n", want: true},
		{name: "Y uppercase", input: "Y\n", want: true},
		{name: "n", input: "n\n", defaultYes: true, want: false},
		{name: "blank takes the default (no)", input: "\n", defaultYes: false, want: false},
		{name: "blank takes the default (yes)", input: "\n", defaultYes: true, want: true},
		{name: "garbage is not consent", input: "maybe\n", defaultYes: true, want: false},
		{name: "whitespace around yes", input: "  y  \n", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			p := New(pipeStdin(t, tc.input), &out)
			got, err := p.Confirm(KeyConfirm, "Register a new agent?", tc.defaultYes)
			if err != nil {
				t.Fatalf("Confirm: %v", err)
			}
			if got != tc.want {
				t.Errorf("Confirm = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestConfirmHintShowsTheDefault anything irreversible must default to No, so
// the hint has to show it.
func TestConfirmHintShowsTheDefault(t *testing.T) {
	for _, tc := range []struct {
		defaultYes bool
		want       string
	}{{false, "[y/N]"}, {true, "[Y/n]"}} {
		var out bytes.Buffer
		p := New(pipeStdin(t, "\n"), &out)
		if _, err := p.Confirm(KeyConfirm, "Rotate credentials?", tc.defaultYes); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("defaultYes=%v hint = %q, want %q", tc.defaultYes, out.String(), tc.want)
		}
	}
}

// TestRequireTerminalFailsFastOnAPipe fail fast, never hang.
func TestRequireTerminalFailsFastOnAPipe(t *testing.T) {
	err := RequireTerminal(pipeStdin(t, ""))
	if err == nil {
		t.Fatal("RequireTerminal accepted a non-terminal stdin")
	}
	if !errors.Is(err, ErrNotATerminal) {
		t.Errorf("error should wrap ErrNotATerminal, got %v", err)
	}
	// The remediation names the routes that survive, including the per-tool
	// stores, and must not hand `auth` a flag: it takes none, so a message
	// pointing at one sends the reader to a parse error. `init --provider` is a
	// different command and its flag is required, so the check is on the auth
	// line rather than on the whole text.
	for _, want := range []string{"OPENBOX_API_KEY", "OPENBOX_WORKLOAD_PRIVATE_KEY", "OPENBOX_AGENT_ID",
		".openbox/<tool>/.env", "dev.json", "OPENBOX_HOME", "without a terminal"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("remediation missing %q:\n%s", want, err)
		}
	}
	// The organization key is retired from the CLI; the help must not offer it.
	if strings.Contains(err.Error(), "OPENBOX_CONTROL_TOKEN") {
		t.Errorf("remediation still offers the retired organization key:\n%s", err)
	}
	for _, line := range strings.Split(err.Error(), "\n") {
		if strings.Contains(line, "openbox auth") && strings.Contains(line, "--") {
			t.Errorf("the remediation gives `auth` a flag; it accepts none:\n%s", line)
		}
	}
}

func TestRequireTerminalRejectsNilStdin(t *testing.T) {
	if err := RequireTerminal(nil); err == nil {
		t.Fatal("RequireTerminal(nil) should not report a usable terminal")
	}
}

// TestExhaustedInputErrors running out of input is an explicit error, not an
// empty string that would be read as "the user pressed Enter" and silently
// keep a stale credential.
func TestExhaustedInputErrors(t *testing.T) {
	var out bytes.Buffer
	p := New(pipeStdin(t, ""), &out)
	if _, err := p.Line(KeyOrganization, "Organization", "local"); err == nil {
		t.Fatal("expected an error when stdin is empty")
	}
}

func TestScriptedAnswersInOrderAndRecordsPrompts(t *testing.T) {
	s := &Scripted{Answers: []string{"acme", "", "obx_k", "y"}}

	if got, _ := s.Line(KeyOrganization, "Organization", "local"); got != "acme" {
		t.Errorf("Line = %q", got)
	}
	if got, _ := s.Line(KeyOrganization, "Backend URL", "https://api.openbox.ai"); got != "https://api.openbox.ai" {
		t.Errorf("blank should keep the current value, got %q", got)
	}
	if got, _ := s.Secret(KeyAPIKey, "API key", false); got != "obx_k" {
		t.Errorf("Secret = %q", got)
	}
	if ok, _ := s.Confirm(KeyConfirm, "Proceed?", false); !ok {
		t.Error("Confirm should be true for y")
	}
	if s.Remaining() != 0 {
		t.Errorf("Remaining = %d, want 0", s.Remaining())
	}
	want := []string{"Organization", "Backend URL", "API key", "Proceed?"}
	if len(s.Prompts) != len(want) {
		t.Fatalf("Prompts = %v, want %v", s.Prompts, want)
	}
	for i := range want {
		if s.Prompts[i] != want[i] {
			t.Errorf("Prompts[%d] = %q, want %q", i, s.Prompts[i], want[i])
		}
	}
}

// TestScriptedExhaustionIsAnError a test whose prompt count drifted from the
// implementation must fail loudly rather than quietly exercise "the user
// pressed Enter" for the rest.
func TestScriptedExhaustionIsAnError(t *testing.T) {
	s := &Scripted{Answers: []string{"one"}}
	if _, err := s.Line(KeyOrganization, "First", ""); err != nil {
		t.Fatal(err)
	}
	_, err := s.Line(KeyOrganization, "Second", "")
	if err == nil {
		t.Fatal("expected an error once the script ran out")
	}
	if !strings.Contains(err.Error(), "Second") {
		t.Errorf("error should name the unanswered prompt, got %v", err)
	}
}

// TestScriptedRemainingDetectsAShortCircuit remaining is how a test proves a
// short-circuit happened (a blank agent id skipping the credential prompts)
// rather than assuming it did.
func TestScriptedRemainingDetectsAShortCircuit(t *testing.T) {
	s := &Scripted{Answers: []string{"a", "b", "c"}}
	if _, err := s.Line(KeyOrganization, "only one asked", ""); err != nil {
		t.Fatal(err)
	}
	if s.Remaining() != 2 {
		t.Errorf("Remaining = %d, want 2", s.Remaining())
	}
}

// TestNoSecretIsEverWrittenToTheWriter no implementation may write a secret to
// its own writer.
func TestNoSecretIsEverWrittenToTheWriter(t *testing.T) {
	const sentinel = "obx_NEVER_PRINT_ME"
	s := &Scripted{Answers: []string{sentinel}}
	if _, err := s.Secret(KeyAPIKey, "API key", false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.Out.String(), sentinel) {
		t.Errorf("scripted prompter echoed a secret: %q", s.Out.String())
	}
}
