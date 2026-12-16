package hookflow

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/session"
)

// Earlier installs can retain per-session download state. An ATR-clean action
// does not start an approval because of that historical state.
func TestRuntimeATRIgnoresHistoricalDownloadState(t *testing.T) {
	_, dir, repo := safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	path := filepath.Join(repo, "fixture.sh")
	if err := os.WriteFile(path, []byte("printf 'local fixture\n'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in := toolCall(repo, "Bash", bashInput("bash ./fixture.sh"))
	if err := os.MkdirAll(filepath.Dir(session.Path(dir, in.SessionRef)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(session.Path(dir, in.SessionRef), []byte(`{"version":1,"session_ref":"sess-safety","next_seq":1,"downloads":["fixture"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, out := runSafetyResult(t, in); res.Denied || res.Outcome != nil || out != "" {
		t.Fatalf("retired download state affected the ATR verdict: %+v %q", res, out)
	}
}
