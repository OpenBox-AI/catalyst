package claudecode

import (
	"bytes"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// crashingStdin panics on the first read: a real crash inside the real
// RunHook, at the point every event reaches once it has an identity.
type crashingStdin struct{}

func (crashingStdin) Read([]byte) (int, error) { panic("forced crash") }

// oversizedPayload is a well-formed payload one byte past the hook's read
// bound, so the bounded read cuts it and it does not parse.
func oversizedPayload(event string) string {
	head := `{"session_id":"s-fault","hook_event_name":"` + event + `","pad":"`
	return head + strings.Repeat("a", hookflow.MaxHookPayload-len(head)+1) + `"}`
}

// runFaultHook runs the real RunHook and reports what it wrote and the panic
// that reached its caller (`openbox hook`, which turns it into the exit code).
func runFaultHook(event string, stdin io.Reader) (stdout, stderr string, panicked any) {
	var out, errb bytes.Buffer
	func() {
		defer func() { panicked = recover() }()
		RunHook(event, stdin, &out, log.New(&errb, "openbox hook: ", 0))
	}()
	return out.String(), errb.String(), panicked
}

// A gated hook that crashes or cannot read its payload refuses the call: the
// exact deny on stdout, the reason on stderr, and a panic that makes `openbox
// hook` exit with FaultExitCode, which Claude Code reads as a block. An event
// that gates nothing writes nothing and exits 0.
func TestHookFaultConformanceRefusesGatedCalls(t *testing.T) {
	isolateConfig(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	url, _ := serveEvaluate(t, `{"verdict":"allow"}`, 200, 0)
	evalCreds(t, url)

	// A tool-call refusal also carries the developer notice; a prompt shows none.
	notice := `"systemMessage":"OpenBox blocked this call: the hook could not evaluate it\nRetry it; if this keeps happening, run ` + "`openbox doctor`" + `."`
	deny := map[HookName]string{
		HookPreToolUse:       `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"` + hookflow.FaultText + `"},` + notice + `}` + "\n",
		HookUserPromptSubmit: `{"decision":"block","reason":"` + hookflow.FaultText + `"}` + "\n",
		HookConfigChange:     `{"decision":"block","reason":"` + hookflow.FaultText + `"}` + "\n",
	}
	faults := []struct {
		name  string
		stdin func(event string) io.Reader
		crash bool
	}{
		{"forced panic", func(string) io.Reader { return crashingStdin{} }, true},
		{"malformed stdin", func(string) io.Reader { return strings.NewReader("{bad") }, false},
		{"stdin over 32 MiB", func(e string) io.Reader { return strings.NewReader(oversizedPayload(e)) }, false},
	}
	for _, f := range faults {
		for hook, want := range deny {
			t.Run(f.name+"/"+string(hook), func(t *testing.T) {
				stdout, stderr, panicked := runFaultHook(string(hook), f.stdin(string(hook)))
				if stdout != want {
					t.Errorf("stdout = %q\nwant     %q", stdout, want)
				}
				if !strings.Contains(stderr, hookflow.FaultText) {
					t.Errorf("stderr does not carry the reason: %q", stderr)
				}
				switch p := panicked.(type) {
				case nil:
					t.Fatal("the fault did not reach the caller, so `openbox hook` would exit 0")
				case hookflow.Fault:
					if f.crash {
						t.Errorf("a crash reached the caller as %v, want the original panic", p)
					}
				default:
					if !f.crash || p != "forced crash" {
						t.Errorf("panic = %v", p)
					}
				}
				if got := (Engine{}).FaultExitCode(string(hook)); got != 2 {
					t.Errorf("FaultExitCode(%s) = %d, want 2", hook, got)
				}
			})
		}
		t.Run(f.name+"/PostToolUse", func(t *testing.T) {
			stdout, _, panicked := runFaultHook(string(HookPostToolUse), f.stdin(string(HookPostToolUse)))
			if stdout != "" || panicked != nil {
				t.Errorf("a fault on an event that gates nothing: stdout=%q panic=%v", stdout, panicked)
			}
			if got := (Engine{}).FaultExitCode(string(HookPostToolUse)); got != 0 {
				t.Errorf("FaultExitCode(PostToolUse) = %d, want 0", got)
			}
		})
	}
}
