package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// TestDoctorDoesNotWarnOnATimeoutAtSpec an entry installed at the current spec
// must not warn: TestDoctorDoesNotWarnOnASingleEngine already proves a
// timeout-less fixture is silent, so this proves an explicit, current timeout
// is equally silent.
func TestDoctorDoesNotWarnOnATimeoutAtSpec(t *testing.T) {
	out := inDirWithSettings(t, map[string]any{"hooks": map[string]any{
		"PreToolUse": []any{
			map[string]any{"matcher": "*", "hooks": []any{
				map[string]any{"type": "command", "command": `"/opt/a/bin/openbox" hook claude-code PreToolUse`, "timeout": 30},
			}},
		},
	}})

	if strings.Contains(out, "shorter timeout") {
		t.Errorf("a current-spec timeout warned:\n%s", out)
	}
}

// TestDoctorReportsAnAbsentProjectHookFileAsAFact an absent file is the normal
// state; a global-scope install, or any directory that was never initialized.
// It must read as a fact about this directory, not as a fault, and never as
// "not governed".
func TestDoctorReportsAnAbsentProjectHookFileAsAFact(t *testing.T) {
	out, code := runDoctorIn(t, t.TempDir())
	if code != exitOK {
		t.Errorf("doctor exit = %d, want %d; an optional check must not change the exit code", code, exitOK)
	}
	if !strings.Contains(out, "(absent)") {
		t.Errorf("absent settings file not reported:\n%s", out)
	}
	if strings.Contains(out, "WARNING: 1 OpenBox") || strings.Contains(out, "engines are registered") {
		t.Errorf("absent settings file produced a warning:\n%s", out)
	}
}

// TestDoctorSurvivesInvalidProjectSettingsJSON doctor must survive a settings
// file it cannot parse: this command is what a developer runs when something
// is already wrong.
func TestDoctorSurvivesInvalidProjectSettingsJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := runDoctorIn(t, dir)
	if code != exitOK {
		t.Errorf("doctor exit = %d, want %d", code, exitOK)
	}
	// The closing claim, whatever its wording, is the last thing doctor
	// prints: finding it proves the run continued past the unparsable file
	// rather than stopping at it.
	if !strings.Contains(out, "Only `managed` values prove anything") {
		t.Errorf("doctor stopped early instead of continuing past the failed check:\n%s", out)
	}
}

func inDirWithSettings(t *testing.T, settings map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := runDoctorIn(t, dir)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d", code, exitOK)
	}
	return out
}

// runDoctorHere runs doctor against whatever OPENBOX_HOME the caller already
// set, for a case whose whole subject is what is in that home.
func runDoctorHere(t *testing.T) (string, int) {
	t.Helper()
	nothingIsListening(t)
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: os.Getenv}
	code := a.runDoctor(nil)
	return out.String() + errb.String(), code
}

func runDoctorIn(t *testing.T, dir string) (string, int) {
	t.Helper()
	// doctor probes the lane ports to report coverage. Unpinned, that dials
	// 127.0.0.1 for real and answers from whatever the developer running the
	// suite has listening, so the result depends on the host rather than the
	// fixture.
	nothingIsListening(t)
	saved, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(saved) })

	t.Setenv("OPENBOX_HOME", t.TempDir())
	return runDoctorHere(t)
}

// codexOnlyMachine seeds an isolated home with a Codex spool backlog and a
// Codex hooks registration, and neither Claude Code surface, so both
// reportSpool and reportHookRegistration have something new to report. It
// returns doctor's full output.
//
// The "codex-spool" literal mirrors codex/creds.go:77's DefaultSpoolDir; it
// is not re-derived through the adapter here because cmd/openbox must not
// import internal/adapters/codex directly.
func codexOnlyMachine(t *testing.T, backlogLines int) string {
	t.Helper()
	isolateHomeUnbound(t)
	t.Setenv(devconfig.EnvSpoolDir, "")

	codexSpoolDir := devconfig.SpoolDir("codex-spool")
	if err := os.MkdirAll(codexSpoolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seedLine := `{"seed":1}` + "\n"
	if err := os.WriteFile(filepath.Join(codexSpoolDir, "seed.jsonl"), []byte(strings.Repeat(seedLine, backlogLines)), 0o600); err != nil {
		t.Fatal(err)
	}

	hooksPath := providers.CodexHooksPath()
	if err := os.MkdirAll(filepath.Dir(hooksPath), 0o700); err != nil {
		t.Fatal(err)
	}
	marker := providers.HookMarkers(string(provider.Codex))[0]
	content := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"/usr/local/bin/openbox ` + marker + `"}]}]}}`
	if err := os.WriteFile(hooksPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	out, code := runDoctorHere(t)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d:\n%s", code, exitOK, out)
	}
	return out
}

// TestDoctorNamesCodexOnACodexOnlyMachine: a machine governed only by Codex must see its own real backlog and its
// own real hook registration, not Claude Code's absence of either.
func TestDoctorNamesCodexOnACodexOnlyMachine(t *testing.T) {
	out := codexOnlyMachine(t, 3)

	t.Run("spool", func(t *testing.T) {
		codexSpoolDir := devconfig.SpoolDir("codex-spool")
		if !strings.Contains(out, codexSpoolDir) {
			t.Errorf("doctor did not name the codex spool directory %q:\n%s", codexSpoolDir, out)
		}
		if !strings.Contains(out, "3 event(s)") {
			t.Errorf("doctor did not report the seeded codex backlog of 3 (still a false 'waiting 0'?):\n%s", out)
		}
		if !strings.Contains(out, "hook codex flush") {
			t.Errorf("the codex remediation does not name codex:\n%s", out)
		}
	})

	t.Run("registration", func(t *testing.T) {
		// An older install's user-level Codex hooks: governed, and doctor says
		// they are to be moved to the administrator-owned file.
		hooksPath := providers.CodexHooksPath()
		if !strings.Contains(out, "needs_migration") {
			t.Errorf("doctor did not say Codex's hooks need the administrator install:\n%s", out)
		}
		if !strings.Contains(out, hooksPath) {
			t.Errorf("doctor did not name the codex hooks path %q:\n%s", hooksPath, out)
		}
	})

	// The Claude-Code-only remediation ("Run `openbox init --provider claude-code`") must
	// not fire once Codex is named as governing instead. This is narrower than
	// a whole-output substring scan: reportIdentities separately and
	// legitimately tells Claude Code to run its OWN init when IT has no agent,
	// regardless of Codex, and that is not what this checks.
	if strings.Contains(out, "missing: not installed; `openbox init --provider codex` installs them") {
		t.Errorf("a Codex-only machine reported Codex's hooks missing:\n%s", out)
	}
}

// TestDoctorOutputUnchangedOnAClaudeCodeOnlyMachine: a machine with only
// Claude Code's spool and no Codex surface at all must render exactly the
// sentences it always has -- the Codex-only branches must stay silent.
func TestDoctorOutputUnchangedOnAClaudeCodeOnlyMachine(t *testing.T) {
	isolateHomeUnbound(t)
	t.Setenv(devconfig.EnvSpoolDir, "")

	ccSpoolDir := devconfig.SpoolDir(transportSpoolSubdir)
	if err := os.MkdirAll(ccSpoolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ccSpoolDir, "seed.jsonl"), []byte(`{"seed":1}`+"\n"+`{"seed":2}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, code := runDoctorHere(t)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d:\n%s", code, exitOK, out)
	}

	if !strings.Contains(out, "2 event(s), of which 0 are in carry-over files from a failed") {
		t.Errorf("the untouched cc-spool block changed its wording:\n%s", out)
	}
	if !strings.Contains(out, "missing: not installed; `openbox init --provider claude-code` installs them") {
		t.Errorf("the hook-registration sentence for an uninstalled machine changed:\n%s", out)
	}
	for _, absent := range []string{"needs_migration", "hook codex flush"} {
		if strings.Contains(out, absent) {
			t.Errorf("a Claude-Code-only machine must not render the new Codex branch (%q found):\n%s", absent, out)
		}
	}
}

// TestDoctorSpoolDoesNotDoubleCountAnOverriddenSharedDirectory is hard
// constraint 2: OPENBOX_SPOOL_DIR overrides the whole path for every
// provider, so Claude Code and Codex resolve to the identical directory. A
// comparison that misses this renders the same backlog twice, once per
// provider name, over-reporting the machine's real backlog by 2x.
func TestDoctorSpoolDoesNotDoubleCountAnOverriddenSharedDirectory(t *testing.T) {
	isolateHomeUnbound(t)
	shared := t.TempDir()
	t.Setenv(devconfig.EnvSpoolDir, shared)

	if err := os.WriteFile(filepath.Join(shared, "seed.jsonl"), []byte(`{"seed":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, code := runDoctorHere(t)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d:\n%s", code, exitOK, out)
	}

	if got := strings.Count(out, "1 event(s)"); got != 1 {
		t.Errorf("a shared spool directory was counted %d times, want 1:\n%s", got, out)
	}
	if strings.Contains(out, "hook codex flush") {
		t.Errorf("a directory identical to cc-spool must not also render as Codex's own row:\n%s", out)
	}
}

// TestDoctorReportsOfflineAlwaysDeniesAndFailClosed: delivery is
// always fail-closed now, so doctor's "if offline" row always says gated
// calls are denied, never the retired "PROCEED" wording for a fail-open
// posture that no longer exists.
func TestDoctorReportsOfflineAlwaysDeniesAndFailClosed(t *testing.T) {
	isolateHomeUnbound(t)
	out, code := runDoctorHere(t)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d:\n%s", code, exitOK, out)
	}
	if !strings.Contains(out, "fail_closed") {
		t.Errorf("doctor does not report fail_closed as the failure policy:\n%s", out)
	}
	if !strings.Contains(out, "gated calls are DENIED and the run halts") {
		t.Errorf("doctor does not name the always-fail-closed consequence:\n%s", out)
	}
	if strings.Contains(out, "PROCEED") {
		t.Errorf("doctor still describes a fail-open posture that no longer exists:\n%s", out)
	}
}

// TestDoctorReportsHaltedRuns covers the latch row: only a live HALT verdict
// (Cause == "") counts as a halted run; doctor shows the latch count and,
// per latched run, "verdict" and the event type -- never the reason text
// (INV-2 content-free).
func TestDoctorReportsHaltedRuns(t *testing.T) {
	isolateHomeUnbound(t)

	out, code := runDoctorHere(t)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d:\n%s", code, exitOK, out)
	}
	if strings.Contains(out, "Halted runs") {
		t.Errorf("an unlatched machine must not render the halted-runs section:\n%s", out)
	}

	hookflow.WriteSessionHalt(discardMainLogger(), "sess-doctor-halt", client.Evaluation{
		Verdict: client.VerdictHalt, Reason: "policy says stop", PolicyID: "pol-1",
	})

	out, code = runDoctorHere(t)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d:\n%s", code, exitOK, out)
	}
	if !strings.Contains(out, "Halted runs") {
		t.Fatalf("a latched run must render the halted-runs section:\n%s", out)
	}
	if !strings.Contains(out, "1 run(s) total") {
		t.Errorf("doctor does not report the latch count:\n%s", out)
	}
	if !strings.Contains(out, "verdict") {
		t.Errorf("doctor does not name a policy latch's cause as \"verdict\":\n%s", out)
	}
	if !strings.Contains(out, "never expire") {
		t.Errorf("doctor does not say a policy latch never expires on its own:\n%s", out)
	}
}

// TestDoctorReportsLegacyDeliveryFailureLatchesAsIgnored: a delivery failure
// no longer writes a latch at all (RecordDeliveryFailure). What this test
// exercises is the on-disk artifact an OLDER binary left behind before that
// ruling -- a latch file with Cause != "" -- which SessionHalted now
// ignores. Doctor must not count it toward "halted"; it reports it
// separately, named ignored/legacy, so an operator can still see and clear
// the stale file. Written directly as a raw file (no writer in the current
// binary produces one with a non-empty Cause anymore): doctor's own
// reportHaltedRuns reads every "*.json" file under the halt dir, so the
// exact filename does not need to match haltPath's own hash scheme.
func TestDoctorReportsLegacyDeliveryFailureLatchesAsIgnored(t *testing.T) {
	isolateHomeUnbound(t)

	haltDir := hookflow.DefaultHaltDir()
	if err := os.MkdirAll(haltDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal(hookflow.SessionHaltInfo{
		Cause:     client.FailureClass(client.ErrDelivery),
		EventType: string(client.EventToolCall),
		TS:        "2026-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(haltDir, "sess-doctor-legacy-abcd1234.json"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}

	out, code := runDoctorHere(t)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d:\n%s", code, exitOK, out)
	}
	if strings.Contains(out, "Halted runs") {
		t.Errorf("a delivery-failure record must not be counted as a halted run:\n%s", out)
	}
	if !strings.Contains(out, "Ignored legacy delivery-failure latches") {
		t.Fatalf("doctor does not report the ignored legacy latch:\n%s", out)
	}
	if !strings.Contains(out, "1 file(s) total") {
		t.Errorf("doctor does not report the ignored-latch count:\n%s", out)
	}
	if !strings.Contains(out, client.FailureClass(client.ErrDelivery)) || !strings.Contains(out, "ToolCall") {
		t.Errorf("doctor does not name the preserved cause and event type for the ignored latch:\n%s", out)
	}
}

// TestDoctorRendersAnEmptyLatchAsUnreadableNotBlank: an empty (0-byte) latch
// file -- the shape an older binary's own create-then-write window could
// leave a concurrent reader mid-write, before RecordDeliveryFailure stopped
// writing latches at all -- must still be counted and reported, with a
// generic "(unreadable)" row rather than a blank line or a panic -- the same
// treatment a corrupt (non-JSON) latch already gets.
func TestDoctorRendersAnEmptyLatchAsUnreadableNotBlank(t *testing.T) {
	isolateHomeUnbound(t)

	haltDir := hookflow.DefaultHaltDir()
	if err := os.MkdirAll(haltDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(haltDir, "sess-empty-abcd1234.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	out, code := runDoctorHere(t)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d:\n%s", code, exitOK, out)
	}
	if !strings.Contains(out, "1 run(s) total") {
		t.Errorf("doctor does not count the empty latch:\n%s", out)
	}
	if !strings.Contains(out, "(unreadable)") {
		t.Errorf("doctor does not render the empty latch generically:\n%s", out)
	}
}

// TestDoctorCapsHaltedRunsListAt10 latches have no expiry and no remove path
// except `openbox uninstall`, so a long-lived machine can accumulate many;
// the report must stay bounded (total count + the 10 most recent) rather
// than growing the doctor output without limit.
func TestDoctorCapsHaltedRunsListAt10(t *testing.T) {
	isolateHomeUnbound(t)

	const total = 13
	for i := 0; i < total; i++ {
		hookflow.WriteSessionHalt(discardMainLogger(), fmt.Sprintf("sess-cap-%02d", i), client.Evaluation{
			Verdict: client.VerdictHalt, Reason: "policy says stop", PolicyID: "pol-1",
		})
	}

	out, code := runDoctorHere(t)
	if code != exitOK {
		t.Fatalf("doctor exit = %d, want %d:\n%s", code, exitOK, out)
	}
	if !strings.Contains(out, fmt.Sprintf("%d run(s) total", total)) {
		t.Errorf("doctor does not report the true total count (%d):\n%s", total, out)
	}
	row := "verdict at"
	if got := strings.Count(out, row); got != 10 {
		t.Errorf("doctor rendered %d latch row(s), want exactly the 10 most recent:\n%s", got, out)
	}
	if !strings.Contains(out, "most recent") {
		t.Errorf("doctor does not say the list is capped to the most recent:\n%s", out)
	}
}
