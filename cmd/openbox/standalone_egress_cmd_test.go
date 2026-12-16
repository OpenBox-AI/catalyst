package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
)

// TestTraceAgainstCoreRefusesInStandalone a standalone install has no server
// to reconcile against: the command refuses before any request.
func TestTraceAgainstCoreRefusesInStandalone(t *testing.T) {
	runStandaloneInit(t, "claude-code")
	a, _, errb := testApp(nil)
	code := a.runTrace([]string{"run-1", "--against-core", "--agent", "agent-1", "--backend", "http://192.0.2.1:9"})
	if code != traceExitError || !strings.Contains(errb.String(), "standalone install") {
		t.Fatalf("exit=%d stderr=%s", code, errb)
	}
}

func TestTraceAgainstCoreRefusesALocalAgent(t *testing.T) {
	isolateHomeUnbound(t)
	clearAgentEnv(t)
	a, _, errb := testApp(nil)
	code := a.runTrace([]string{"run-1", "--against-core", "--agent", "local-0b6f7c4e", "--backend", "http://192.0.2.1:9"})
	if code != traceExitError || !strings.Contains(errb.String(), "standalone install") {
		t.Fatalf("exit=%d stderr=%s", code, errb)
	}
}

// TestDoctorSkipsReachabilityForAStandaloneTool on a mixed machine the cloud
// tool is checked and the standalone tool is not: no client is built for it.
func TestDoctorSkipsReachabilityForAStandaloneTool(t *testing.T) {
	home := isolateHomeUnbound(t)
	clearAgentEnv(t)
	if err := devconfig.WriteConfig(filepath.Join(home, "codex", "dev.json"),
		devconfig.Update{Mode: devconfig.ModeStandalone, AgentID: "local-1"}); err != nil {
		t.Fatal(err)
	}
	client.OnNew = func() { t.Error("doctor built a server client for a standalone tool") }
	t.Cleanup(func() { client.OnNew = nil })
	a, out, _ := testApp(nil)
	a.reportStoreReachability("codex")
	if !strings.Contains(out.String(), "standalone mode never contacts an OpenBox server") {
		t.Fatalf("stdout = %s", out)
	}
}
