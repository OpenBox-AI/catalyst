package codex

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestATRFindsLateCredentialAndReportsIncompleteCoverage(t *testing.T) {
	standaloneHookEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	armEgressTripwire(t)
	traceDir := t.TempDir()
	defer trace.SetDefault(&trace.Writer{Dir: traceDir})()
	const sid = "0195c7e4-4444-7000-8000-000000000001"
	token := atrFixtureCredential()
	cwd := t.TempDir()
	out, _ := runHook(t, "PreToolUse", safetyBash(sid, cwd, "echo "+strings.Repeat("x", 9000)+" "+token, "call_1"))
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "ATR-") || strings.Contains(out, token) {
		t.Fatalf("a synthetic credential past 8 KiB did not produce a content-free denial: %q", out)
	}
	runHook(t, "PreToolUse", codexToolCall(sid, cwd, "mcp__fixture__lookup", "call_2", "default",
		map[string]string{"q": strings.Repeat("x", (256<<10)+1)}))
	records, _, err := trace.Read(traceDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if record.SessionID == sid && record.Stage == "safety.atr.coverage" && record.Outcome == "incomplete" {
			return
		}
	}
	t.Fatal("the capped MCP payload did not record incomplete coverage")
}
