package muse

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
)

// TestGradeConformanceOverSizeCommandAsToday pins what an over-size shell
// command gets on Muse, asserted on the real RunHook stdout bytes. Muse's
// hooks do not run the safety gate (only Claude Code's and Codex's do), so
// the secret scan's unknown result (an over-size command, fail_closed on the
// other two providers) never reaches a Muse answer: the call is answered by
// core's verdict, as it was before the grade replaced EnforceEligible and
// Unavailable.
func TestGradeConformanceOverSizeCommandAsToday(t *testing.T) {
	command := "echo " + strings.Repeat("x", 9000)
	for _, tc := range []struct {
		verdict string
		deny    bool
	}{{"allow", false}, {"block", true}} {
		t.Run(tc.verdict, func(t *testing.T) {
			setHookEnv(t)
			serveCore(t, fakecore.Script{Default: verdictJSON(tc.verdict, "because")})
			stdout, _ := runHook(t, "PreToolUse", strings.ReplaceAll(fixture(t, "pre-tool-use-bash", "s-oversize-"+tc.verdict), "go test ./...", command))
			if strings.Contains(stdout, "OpenBox safety") || strings.Contains(stdout, "secret_in_tool_call") {
				t.Fatalf("a safety answer on Muse: %q", stdout)
			}
			if got := strings.Contains(stdout, `"deny"`); got != tc.deny {
				t.Fatalf("core %s: denied = %v, want %v (stdout=%q)", tc.verdict, got, tc.deny, stdout)
			}
			if tc.verdict == "allow" && strings.TrimSpace(stdout) != "" {
				t.Fatalf("an allow must write nothing, got %q", stdout)
			}
		})
	}
}
