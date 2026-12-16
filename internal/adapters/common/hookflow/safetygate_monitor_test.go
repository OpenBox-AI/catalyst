package hookflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
)

// A privacy check's history of interruptions left unmarked neither raises the
// check nor changes the ATR evaluation of an unrelated call.
func TestRuntimeATRDoesNotUseMeasuredPrivacyModes(t *testing.T) {
	_, dir, repo := safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	const rule = "personal_data/card-number"
	old := time.Now().AddDate(0, 0, -10)
	for i := range 250 {
		if _, err := settings.RecordInterruption(dir, rule, fmt.Sprintf("old-%03d", i), old, old); err != nil {
			t.Fatal(err)
		}
	}
	cur, err := settings.Resolve(dir)
	if err != nil || cur.CheckSources["personal_data"] == settings.SourceMeasured || cur.Mode("personal_data") != settings.Monitor {
		t.Fatalf("unmarked interruptions moved the privacy check: %+v %v", cur, err)
	}
	call := toolCall(repo, "Bash", bashInput("git stash clear"))
	if res, out := runSafetyResult(t, call); res.Denied || res.Outcome != nil || out != "" {
		t.Fatalf("the privacy history changed the ATR evaluation: %+v %q", res, out)
	}
}

// A hit that would not have blocked at enforce (unproven evidence, or a
// check that is off) is not counted.
