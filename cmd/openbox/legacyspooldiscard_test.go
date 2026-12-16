package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devinit"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
)

// seedLegacyStore writes a pre-v3 (DID + Ed25519 seed) store for tool -- the
// shape LegacyStoreFor recognizes -- mirroring TestReuseGatesAgree's "legacy
// file" row.
func seedLegacyStore(t *testing.T, home, tool string) {
	t.Helper()
	envPath, err := devconfig.EnvFilePathFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(envPath, map[string]string{
		devconfig.EnvAPIKeyDirect:    "obx_legacy",
		devconfig.EnvAgentPrivateKey: testSeedB64,
	}); err != nil {
		t.Fatal(err)
	}
	if err := devconfigtest.SetLegacyDID(filepath.Join(home, tool, "dev.json"), "did:aip:legacy"); err != nil {
		t.Fatal(err)
	}
}

func legacySpoolEvent(session, id string) client.DevEvent {
	return client.DevEvent{
		SchemaVersion: client.SchemaVersion,
		EventID:       id,
		EventType:     client.EventToolCall,
		SessionID:     session,
		DeveloperDID:  "did:aip:legacy",
		Timestamp:     "2026-07-08T12:00:00Z",
		Tool:          client.Tool{Name: "Bash", Kind: client.ToolShell},
	}
}

// TestInitDiscardsEventsQueuedUnderLegacyIdentity: a tool with a legacy
// store and a spooled backlog gets that backlog discarded -- never delivered,
// since the write that follows replaces the very identity that authenticated
// it -- the moment init writes the v3 identity over it, counted and recorded
// in the discard ledger, and announced on stdout. A second init, now against
// the fresh v3 store, has nothing left to discard and says nothing.
func TestInitDiscardsEventsQueuedUnderLegacyIdentity(t *testing.T) {
	home := isolateHomeOnly(t)
	clearAgentEnv(t)
	seedLegacyStore(t, home, "claude-code")

	spoolDir := providers.SpoolDirFor("claude-code")
	sp := hookflow.Spool{Dir: spoolDir}
	for i, id := range []string{"e1", "e2", "e3"} {
		if err := sp.Append(legacySpoolEvent("sess", id)); err != nil {
			t.Fatalf("seed spool event %d: %v", i, err)
		}
	}
	if got := sp.BacklogCount(); got != 3 {
		t.Fatalf("backlog before init = %d, want 3", got)
	}

	seedStoredLogin(t)
	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if reg.creates != 1 {
		t.Fatalf("Create called %d times, want 1 (a legacy store must not reuse)", reg.creates)
	}
	if !strings.Contains(out.String(), "discarded 3 events queued under the previous identity") {
		t.Errorf("stdout missing the discard line:\n%s", out.String())
	}
	if got := sp.BacklogCount(); got != 0 {
		t.Errorf("backlog after init = %d, want 0", got)
	}
	if got := sp.DiscardedCount(); got != 3 {
		t.Errorf("discard ledger count = %d, want 3", got)
	}

	// Second init reuses the freshly written v3 store; the legacy identity is
	// already gone, so there is nothing left to discard and no line to print.
	b, out2, errb2 := testApp(nil)
	b.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	b.newPrompt = panicPrompt(t)
	if code := b.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("second init exit = %d; stderr=%q", code, errb2.String())
	}
	if strings.Contains(out2.String(), "discarded") {
		t.Errorf("second init printed a discard line:\n%s", out2.String())
	}
}

// TestANewAgentDiscardsTheBacklogOfThePreviousIdentity once init registers a
// NEW agent for a tool -- here after its store was lost, so nothing is legacy
// about it -- every record still queued for that tool was written under a
// different identity (its developer_did attributes it to the agent that
// recorded it). Delivering it with the new agent's credentials would put the
// old agent's events in the new one's record, so it is discarded at that
// point, counted in the discard ledger and announced. A registration with
// nothing queued says nothing.
func TestANewAgentDiscardsTheBacklogOfThePreviousIdentity(t *testing.T) {
	isolateHomeOnly(t)
	clearAgentEnv(t)

	spoolDir := providers.SpoolDirFor("claude-code")
	sp := hookflow.Spool{Dir: spoolDir}
	for _, id := range []string{"e1", "e2"} {
		if err := sp.Append(legacySpoolEvent("sess", id)); err != nil {
			t.Fatal(err)
		}
	}

	seedStoredLogin(t)
	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if reg.creates != 1 {
		t.Fatalf("Create called %d times, want 1 (a new agent)", reg.creates)
	}
	if got := sp.BacklogCount(); got != 0 {
		t.Errorf("backlog after registering a new agent = %d, want 0 (discarded)", got)
	}
	if got := sp.DiscardedCount(); got != 2 {
		t.Errorf("DiscardedCount = %d, want 2 (recorded in the ledger)", got)
	}
	if !strings.Contains(out.String(), "discarded 2 events queued under the previous identity") {
		t.Errorf("the discard was not announced:\n%s", out.String())
	}

	// A second tool registering with nothing queued says nothing about it.
	bindProviderForTest(t, "codex")
	b, bout, berr := testApp(nil)
	b.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	b.newPrompt = declineAdopt(t)
	if code := b.run([]string{"init", "--provider", "codex"}); code != exitOK {
		t.Fatalf("codex init exit = %d; stderr=%q", code, berr.String())
	}
	if strings.Contains(bout.String(), "discarded") {
		t.Errorf("a registration with nothing queued printed a discard line:\n%s", bout.String())
	}
}

// TestDiscardIsSkippedWhenTheWriteFails proves the gate is write SUCCESS, not
// merely having seen a legacy store: wasLegacy is captured before
// WriteWorkloadIdentity runs, so if that write then fails, the discard must
// never fire, and whatever was spooled stays exactly as it was.
func TestDiscardIsSkippedWhenTheWriteFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not deny writes on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root: mode bits do not deny writes")
	}
	home := isolateHomeOnly(t)
	clearAgentEnv(t)
	seedLegacyStore(t, home, "claude-code")

	// WriteWorkloadIdentity writes dev.json first, and both it and the
	// credential file are written temp-then-rename: a read-only tool directory
	// fails that first write outright.
	toolDir := filepath.Join(home, "claude-code")
	if err := os.Chmod(toolDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(toolDir, 0o700) })

	spoolDir := providers.SpoolDirFor("claude-code")
	sp := hookflow.Spool{Dir: spoolDir}
	if err := sp.Append(legacySpoolEvent("sess", "e1")); err != nil {
		t.Fatal(err)
	}

	seedStoredLogin(t)
	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code == exitOK {
		t.Fatalf("init succeeded despite an unwritable dev.json; stdout=%q stderr=%q", out.String(), errb.String())
	}
	if strings.Contains(out.String(), "discarded") {
		t.Errorf("a failed identity write still printed a discard line:\n%s", out.String())
	}
	if got := sp.BacklogCount(); got != 1 {
		t.Errorf("backlog after a failed write = %d, want 1 (untouched)", got)
	}
}

// TestASharedSpoolIsNotDiscardedWholesale with OPENBOX_SPOOL_DIR every tool
// queues into one directory, so a new agent for one tool cannot discard the
// directory without dropping another tool's deliverable backlog: the
// registration says why it left the queue alone.
func TestASharedSpoolIsNotDiscardedWholesale(t *testing.T) {
	isolateHomeOnly(t)
	clearAgentEnv(t)
	shared := t.TempDir()
	t.Setenv(devconfig.EnvSpoolDir, shared)
	sp := hookflow.Spool{Dir: shared}
	if err := sp.Append(legacySpoolEvent("other-tools-session", "e1")); err != nil {
		t.Fatal(err)
	}

	seedStoredLogin(t)
	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar {
		return &countingReg{byName: map[string]*backend.AgentSummary{}}
	}
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if got := sp.BacklogCount(); got != 1 {
		t.Errorf("shared backlog = %d, want 1 (left alone)", got)
	}
	if !strings.Contains(out.String(), devconfig.EnvSpoolDir) {
		t.Errorf("the registration did not say why it kept the shared queue:\n%s", out.String())
	}
}
