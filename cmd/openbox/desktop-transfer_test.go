package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/protectionpause"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/datatransfer"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func privateDesktopTransferTestStage(t *testing.T) string {
	t.Helper()
	stage, err := datatransfer.TempPrivateDir(t.TempDir(), "preview-")
	if err != nil {
		t.Fatal(err)
	}
	return stage
}

func transferTestCLI(t *testing.T, input map[string]any, args ...string) (int, string) {
	t.Helper()
	a, out, stderr := testApp(nil)
	a.getenv = os.Getenv
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	a.stdin = bytes.NewReader(raw)
	code := a.run(append([]string{"desktop-transfer"}, args...))
	if stderr.Len() > 0 || !json.Valid(out.Bytes()) {
		t.Fatalf("unexpected CLI output: %d %s %s", code, out, stderr)
	}
	return code, out.String()
}

func TestDesktopTransferThroughProtectionPause(t *testing.T) {
	if !protectionSupported() {
		t.Skip("desktop protection")
	}
	source := isolateHome(t)
	h := newLaneHarness(t)
	t.Setenv("HOME", h.home)
	t.Setenv("USERPROFILE", h.home)
	seedDemoSession(t, "snapshot-before-pause")
	refs := sessionRefPrefix + goalScopeOf(t, "snapshot-before-pause").Key()
	db, ready, _, err := readindex.OpenForRead(source, indexSources(source), timelineNow(), readindex.ForceIngest)
	if err != nil || !ready {
		t.Fatalf("commit session catalog: ready=%v: %v", ready, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "fixture.zip")
	const passphrase = "a reproducible paused restore test"
	if err := writeDesktopTransfer(t.Context(), source, archive, passphrase, "", "", nil); err != nil {
		t.Fatal(err)
	}

	destination := t.TempDir()
	t.Setenv(devconfig.EnvHome, destination)
	t.Setenv(devconfig.EnvConfigPath, "")
	doctorWrite(t, filepath.Join(destination, "claude-code", "dev.json"), `{"mode":"standalone"}`)
	if err := devconfig.SetRetentionDays(11); err != nil {
		t.Fatal(err)
	}
	path := claudeSettingsPath(h.home)
	doctorWrite(t, path, `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"}}`)
	if _, err := activation.Activate(h.home, path, activation.LaneGateway, map[string]string{
		"ANTHROPIC_BASE_URL": "http://127.0.0.1:8788",
	}); err != nil {
		t.Fatal(err)
	}

	stage := privateDesktopTransferTestStage(t)
	code, status := transferTestCLI(t, map[string]any{"passphrase": passphrase}, "preview", "--archive", archive, "--stage", stage)
	if code != exitOK || !strings.Contains(status, `"sessions":1`) {
		t.Fatalf("preview before pause: %d %s", code, status)
	}
	apply := func() (int, string) {
		return transferTestCLI(t, map[string]any{"keepRetention": true}, "apply", "--stage", stage)
	}

	unlock, err := lockProtection(destination)
	if err != nil {
		t.Fatal(err)
	}
	code, status = apply()
	unlock()
	if code == exitOK || !strings.Contains(status, "protection_transition") {
		t.Fatalf("apply while protection lock is held: %d %s", code, status)
	}

	pause, err := beginProtection(destination)
	if err != nil {
		t.Fatal(err)
	}
	approvalsigtest.Confirmed(t, false)
	if pause.PauseSeal, err = protectionpause.Seal(destination, pause.Transaction); err != nil {
		t.Fatal(err)
	}
	app, _, stderr := testApp(nil)
	app.getenv = os.Getenv
	if err := app.detachProtectionFiles(h.home, destination, pause); err != nil {
		t.Fatal(err)
	}
	pause.InventorySaved, pause.FilesDetached = true, true
	for _, phase := range []string{"pausing", "resuming", "paused"} {
		pause.Phase = phase
		// A reported pause without the detached-files checkpoint is incomplete.
		pause.FilesDetached = phase != "paused"
		if err := pause.save(destination); err != nil {
			t.Fatal(err)
		}
		if code, status := apply(); code == exitOK || !strings.Contains(status, "protection_transition") {
			t.Fatalf("apply during incomplete %s: %d %s", phase, code, status)
		}
		if _, err := os.Stat(filepath.Join(stage, "preview.json")); err != nil || devconfig.RetentionDays() != 11 {
			t.Fatalf("incomplete %s changed the destination or consumed the preview: %v", phase, err)
		}
	}
	pause.FilesDetached = true
	if err := pause.save(destination); err != nil {
		t.Fatal(err)
	}
	pausedRecord, err := os.ReadFile(protectionStatePath(destination))
	if err != nil {
		t.Fatal(err)
	}
	if code, status := apply(); code != exitOK {
		t.Fatalf("apply after verified pause: %d %s", code, status)
	}
	if after, err := os.ReadFile(protectionStatePath(destination)); err != nil || !bytes.Equal(after, pausedRecord) {
		t.Fatalf("restore changed the protection record: %v", err)
	}
	if got := activation.CurrentEnv(path)["ANTHROPIC_BASE_URL"]; got != "https://example.invalid" {
		t.Fatalf("restore reactivated provider routing: %q", got)
	}
	restored, out, stderrRead := testApp(nil)
	if code := restored.run([]string{"session", "show", "--json", "--session-ref", refs}); code != exitOK || !strings.Contains(out.String(), `"archived":true`) {
		t.Fatalf("restored session: %d %s %s", code, out, stderrRead)
	}
	if code := app.resumeProtection(destination, h.home, pause); code != exitOK {
		t.Fatalf("explicit resume after restore: %d %s", code, stderr)
	}
	if state, err := readProtection(destination); err != nil || state != nil {
		t.Fatalf("resume did not clear the pause: %v %v", state, err)
	}
	if got := activation.CurrentEnv(path)["ANTHROPIC_BASE_URL"]; got != "http://127.0.0.1:8788" {
		t.Fatalf("resume did not recover provider routing: %q", got)
	}
}

func TestDesktopTransferSeparateHomeRoundTrip(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "transfer-source-session")
	home, _ := devconfig.Home()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	codex := sessionstate.Scope{Provider: "codex", AgentID: "fixture-agent", Checkout: root, SessionID: "transfer-codex-session"}
	rev, err := constraints.QueuePrompt(codex, "Review local replay results")
	if err != nil || !constraints.ApplyExtraction(codex, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "review local replay results"}) {
		t.Fatalf("seed Codex session: %v", err)
	}

	refs := sessionRefPrefix + goalScopeOf(t, "transfer-source-session").Key()
	passphrase := map[string]any{"passphrase": "a reproducible backup test"}
	t.Setenv("OPENBOX_TRACE_DIR", filepath.Join(t.TempDir(), "source-trace"))
	if err := devconfig.SetRetentionDays(23); err != nil {
		t.Fatal(err)
	}
	sourceStore, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceStore.Ensure(); err != nil {
		t.Fatal(err)
	}
	sourceStatus, err := sourceStore.Status()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	committedUsage := finops.Observation{
		ID: "fixture", Epoch: sourceStatus.Epoch, Provider: "claude-code", Project: "snapshot-test", SessionID: "transfer-source-session",
		SourceID: "native", CanonicalID: "fixture", Lane: "hook", Granularity: "call", Purpose: "coding", SourceTime: now, ObservedAt: now,
		Raw: finops.Tokens{Input: finops.Ptr(8), Output: finops.Ptr(2)}, CacheSemantics: "separate",
	}
	if err := sourceStore.Record(committedUsage); err != nil {
		t.Fatal(err)
	}
	if err := sourceStore.EnqueueCollection(finops.CollectionRequest{
		ID: "uncollected", Epoch: sourceStatus.Epoch, Provider: "claude-code", SessionID: "transfer-source-session",
		Kind: "observation", Observation: &committedUsage, ObservedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := sourceStore.Compact(now); err != nil {
		t.Fatal(err)
	}

	db, ready, _, err := readindex.OpenForRead(home, indexSources(home), timelineNow(), readindex.ForceIngest)
	if err != nil || !ready {
		t.Fatalf("commit session catalog: ready=%v: %v", ready, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	pendingScope := goalScope(t, "pending-session", root)
	if _, err := constraints.QueuePrompt(pendingScope, "This session is still in a file"); err != nil {
		t.Fatal(err)
	}
	pending := committedUsage
	pending.ID, pending.CanonicalID = "pending", "pending"
	if err := sourceStore.Record(pending); err != nil {
		t.Fatal(err)
	}
	if summary, err := sourceStore.Summary(finops.Query{}); err != nil || summary.Inclusive.Units != 2 {
		t.Fatalf("seed a projection with pending usage: %+v: %v", summary.Inclusive, err)
	}
	dispatcher, acquired, err := sourceStore.TryWorkerLease("dispatcher")
	if err != nil || !acquired {
		t.Fatalf("hold active dispatcher: %v", err)
	}
	defer dispatcher()
	readLease, err := lockDesktopTransfer(t.Context(), home, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { readLease() }()
	liveDB, err := sql.Open("sqlite", readindex.Path(home))
	if err != nil {
		t.Fatal(err)
	}
	defer liveDB.Close()
	// A partially ingested source may already have committed rows. The
	// staged snapshot must seal those rows without requiring a new ingest.
	if _, err := liveDB.Exec("INSERT OR REPLACE INTO meta(key, value) VALUES ('timeline_trace_truncated', '1')"); err != nil {
		t.Fatal(err)
	}
	writer, err := liveDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.Exec("INSERT INTO meta(key, value) VALUES ('after_snapshot', 'late data')"); err != nil {
		t.Fatal(err)
	}
	writeLegacyTransferInventory(t, home)
	journal := filepath.Join(home, "finops", "journal.jsonl")
	journalBefore, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceStore.Close(); err != nil {
		t.Fatal(err)
	}

	base := t.TempDir()
	output := filepath.Join(base, "snapshot.zip")
	stage := privateDesktopTransferTestStage(t)
	outgoing := filepath.Join(base, "private")
	if err := datatransfer.MkdirPrivate(outgoing); err != nil {
		t.Fatal(err)
	}
	outgoing = filepath.Join(outgoing, "archive")
	code, status := transferTestCLI(t, passphrase, "export", "--output", outgoing, "--destination", output)
	if code != exitOK {
		t.Fatalf("export: %s", status)
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	readLease()
	readLease = func() {}
	after, err := os.ReadFile(journal)
	if err != nil || !bytes.Equal(after, journalBefore) {
		t.Fatalf("export changed live journal: %v", err)
	}
	var liveTruncated, liveLate string
	if err := liveDB.QueryRow("SELECT value FROM meta WHERE key='timeline_trace_truncated'").Scan(&liveTruncated); err != nil || liveTruncated != "1" {
		t.Fatalf("export changed live ingest metadata: %q %v", liveTruncated, err)
	}
	if err := liveDB.QueryRow("SELECT value FROM meta WHERE key='after_snapshot'").Scan(&liveLate); err != nil || liveLate != "late data" {
		t.Fatalf("export prevented writer commit: %q %v", liveLate, err)
	}
	if err := os.Rename(outgoing, output); err != nil {
		t.Fatal(err)
	}
	var liveSessions, archivedSessions int
	if err := liveDB.QueryRow("SELECT COUNT(*), COUNT(NULLIF(backup_id, '')) FROM sessions").Scan(&liveSessions, &archivedSessions); err != nil || liveSessions != 2 || archivedSessions != 0 {
		t.Fatalf("export changed live session catalog: %d live, %d archived: %v", liveSessions, archivedSessions, err)
	}
	clean := filepath.Join(t.TempDir(), "clean-home")
	t.Setenv(devconfig.EnvHome, clean)
	t.Setenv("OPENBOX_TRACE_DIR", filepath.Join(t.TempDir(), "destination-trace"))
	cleanStage := privateDesktopTransferTestStage(t)
	if code, status := transferTestCLI(t, passphrase, "preview", "--archive", output, "--stage", cleanStage); code != exitOK || !strings.Contains(status, `"populated":false`) {
		t.Fatalf("clean preview: %d %s", code, status)
	}
	stagedData := filepath.Join(cleanStage, "data")
	if _, err := os.Stat(filepath.Join(stagedData, transferRepositoryEntry)); !os.IsNotExist(err) {
		t.Fatalf("normal export included legacy repository inventory: %v", err)
	}
	snapshot, err := sql.Open("sqlite", readindex.Path(stagedData))
	if err != nil {
		t.Fatal(err)
	}
	var late int
	err = snapshot.QueryRow("SELECT COUNT(*) FROM meta WHERE key='after_snapshot'").Scan(&late)
	snapshot.Close()
	if err != nil || late != 0 {
		t.Fatalf("export included uncommitted data: count=%d: %v", late, err)
	}
	if _, err := os.Stat(clean); !os.IsNotExist(err) {
		t.Fatalf("preview touched a clean destination: %v", err)
	}
	if code, status := transferTestCLI(t, map[string]any{"keepRetention": true}, "apply", "--stage", cleanStage); code != exitOK {
		t.Fatalf("clean apply: %d %s", code, status)
	}
	if got := devconfig.RetentionDays(); got != 23 {
		t.Fatalf("clean destination retention was %d want 23", got)
	}

	destination := filepath.Join(t.TempDir(), "new-openbox-home")
	t.Setenv(devconfig.EnvHome, destination)
	t.Setenv("OPENBOX_TRACE_DIR", filepath.Join(t.TempDir(), "destination-trace"))
	if err := os.Mkdir(destination, 0o700); err != nil {
		t.Fatal(err)
	}
	prev := filepath.Join(destination, "rules.yaml")
	if err := os.WriteFile(prev, []byte("version: 2\nrules: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeLegacyTransferInventory(t, destination)
	if err := devconfig.SetRetentionDays(11); err != nil {
		t.Fatal(err)
	}
	desktop := desktopDataDirs(os.Getenv("HOME"), runtime.GOOS, os.Getenv)[0]
	receipt := filepath.Join(desktop, "setup-complete.json")
	const localReceipt = `{"schema_version":1,"complete":true,"mode":"standalone"}`
	writeReconnectTestFile(t, desktop, "setup-complete.json", localReceipt)
	wrong := map[string]any{"passphrase": "a different passphrase"}
	preview := []string{"preview", "--archive", output, "--stage", stage, "--desktop-state", desktop}
	if code, status := transferTestCLI(t, wrong, preview...); code == exitOK || !strings.Contains(status, "invalid_backup") {
		t.Fatalf("wrong passphrase: %d %s", code, status)
	}
	if content, err := os.ReadFile(prev); err != nil || string(content) != "version: 2\nrules: []\n" {
		t.Fatalf("invalid preview changed destination: %v", err)
	}
	if code, status := transferTestCLI(t, passphrase, preview...); code != exitOK || !strings.Contains(status, `"sessions":2`) || !strings.Contains(status, `"populated":true`) {
		_, err := previewDesktopTransfer(t.Context(), destination, transferArgs{"--stage": stage, "--archive": output, "--desktop-state": desktop}, passphrase["passphrase"].(string))
		t.Fatalf("preview: %d %s: %v", code, status, err)
	}
	if err := devconfig.SetRetentionDays(14); err != nil {
		t.Fatal(err)
	}
	if code, status := transferTestCLI(t, map[string]any{}, "apply", "--stage", stage, "--desktop-state", desktop); code == exitOK || !strings.Contains(status, "preview_changed") {
		t.Fatalf("apply after retention changed: %d %s", code, status)
	}
	if _, err := os.Stat(prev); err != nil {
		t.Fatalf("stale preview replaced data: %v", err)
	}
	stage = privateDesktopTransferTestStage(t)
	if code, status := transferTestCLI(t, passphrase, "preview", "--archive", output, "--stage", stage, "--desktop-state", desktop); code != exitOK {
		t.Fatalf("preview after retention change: %d %s", code, status)
	}
	traceDir := os.Getenv("OPENBOX_TRACE_DIR")
	if err := os.MkdirAll(traceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	traceFile := filepath.Join(traceDir, "writer-shutdown.jsonl")
	if err := os.WriteFile(traceFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, status := transferTestCLI(t, map[string]any{}, "apply", "--stage", stage, "--desktop-state", desktop); code != exitOK {
		t.Fatalf("apply to populated home: %d %s", code, status)
	}
	if raw, err := os.ReadFile(receipt); err != nil || string(raw) != localReceipt {
		t.Fatalf("restore replaced device-local setup receipt: %s, %v", raw, err)
	}
	if got := devconfig.RetentionDays(); got != 23 {
		t.Fatalf("retention was %d want 23", got)
	}
	restoredStore, err := finops.Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	restoredStatus, err := restoredStore.Status()
	if err != nil || restoredStatus.Epoch != sourceStatus.Epoch || restoredStatus.Observations != 1 {
		t.Fatalf("restored FinOps status: %+v, %v", restoredStatus, err)
	}
	if pending, err := restoredStore.PendingCollections(restoredStatus.Epoch, 0); err != nil || len(pending) != 0 {
		t.Fatalf("snapshot restored source collection requests: %v, %v", pending, err)
	}
	if err := restoredStore.Close(); err != nil {
		t.Fatal(err)
	}

	a, out, stderr := testApp(nil)
	code = a.run([]string{"session", "show", "--json", "--session-ref", refs})
	if code != exitOK || !strings.Contains(out.String(), `"archived":true`) {
		t.Fatalf("restored read: %d %s %s", code, out, stderr)
	}
	a, out, stderr = testApp(nil)
	code = a.run([]string{"session", "show", "--json", "--session-ref", sessionRefPrefix + codex.Key()})
	if code != exitOK || !strings.Contains(out.String(), "review local replay results") {
		t.Fatalf("restored Codex read: %d %s %s", code, out, stderr)
	}

	a, out, _ = testApp(nil)
	if code := a.run([]string{"session", "show", "--json", "--session-ref", sessionRefPrefix + pendingScope.Key()}); code == exitOK {
		t.Fatalf("pending source session appeared after restore: %s", out)
	}

	if code, status := transferTestCLI(t, nil, "recover"); code != exitOK || !strings.Contains(status, "true") {
		t.Fatalf("recover: %d %s", code, status)
	}
	if _, err := os.Stat(prev); !os.IsNotExist(err) {
		t.Fatalf("previous destination rules survived replacement: %v", err)
	}
	if _, err := os.Stat(traceFile); !os.IsNotExist(err) {
		t.Fatalf("destination journal survived replacement: %v", err)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".zip" && entry.Name() != filepath.Base(output) {
			t.Fatalf("restore created an unexpected ZIP: %s", entry.Name())
		}
	}
}

func TestDesktopTransferNamesTheGovernedSessionRefusal(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	for _, args := range [][]string{
		{"recover"},
		{"recover", "--desktop-state", t.TempDir()},
		{"export", "--output", filepath.Join(t.TempDir(), "backup.zip")},
		{"unknown-verb"},
	} {
		a, out, stderr := testApp(map[string]string{"CLAUDECODE": "1"})
		a.stdin = strings.NewReader(`{"passphrase":"a governed session passphrase"}`)
		code := a.run(append([]string{"desktop-transfer"}, args...))
		var got map[string]string
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("%v: output is not one JSON object: %q", args, out)
		}
		if code != exitError || got["error"] != "governed_session" || stderr.Len() != 0 {
			t.Fatalf("%v: got exit %d %v %q, want governed_session", args, code, got, stderr)
		}
		if msg := got["message"]; !strings.Contains(msg, "governed agent session (CLAUDECODE is set)") ||
			!strings.HasPrefix(msg, "`openbox desktop-transfer`: ") {
			t.Fatalf("%v: message %q does not carry the refusal", args, msg)
		}
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("the refusal touched the OpenBox home: %v %v", entries, err)
	}
}

func TestPortableRestoreRejectsMachineRelayState(t *testing.T) {
	for _, name := range []string{
		"transport-ca.pem", "transport-ca.key", "activation.json",
		"relay/authority.json", "relay/root.pem", "relay/transaction.json", "relay/retired.pem",
		"authority.json", "transaction.json", "admin/plan.json",
	} {
		if transferAllowEntry(datatransfer.Entry{Path: name, Size: 512}) {
			t.Errorf("accepted machine state %q from a portable archive", name)
		}
	}
}
