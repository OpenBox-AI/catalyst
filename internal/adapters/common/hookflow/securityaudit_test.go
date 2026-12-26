package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func TestSecurityAuditWithheldBeforeSubmission(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	in := decision.Input{Lane: "catalyst"}
	record := decision.NewRecord(in, decision.Evaluate(in))
	dir := store.Dir(home)
	if err := decision.WriteRecord(dir, record); err != nil {
		t.Fatal(err)
	}
	auditSecurityDecision(t.Context(), home, in, record.Verdict, record.ID, "synthetic action", true)
	if _, err := os.Stat(filepath.Join(dir, decision.AuditFile)); !os.IsNotExist(err) {
		t.Fatal("private evidence triggered submission")
	}
}

func TestSecurityAuditWaitsForTheReply(t *testing.T) {
	_, dir, repo := safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	path := filepath.Join(dir, decision.AuditFile)
	audited := func() bool {
		_, err := os.Stat(path)
		return err == nil
	}
	var after AfterReply
	in := toolCall(repo, "Bash", bashInput("echo color-code-green"))
	in.DeferCatalystVerdict, in.AfterReply = true, after.Add
	runSafetyResult(t, in)
	if audited() {
		t.Fatal("the hook's reply waited for the audit")
	}
	if _, err := os.Stat(filepath.Join(dir, decision.FileName)); err != nil {
		t.Fatalf("the decision itself was not recorded: %v", err)
	}
	after.Run()
	if !audited() {
		t.Fatal("the audit was lost after the reply")
	}
}

func TestPresetSelectsProofTier(t *testing.T) {
	for preset, tier := range map[string]string{"relaxed": "permissive", "recommended": "default", "lockdown": "strict"} {
		pass := newSecurityDecision("catalyst", nil)
		pass.configure("", settings.Settings{Preset: preset}, true)
		if pass.input.Tier != tier {
			t.Errorf("%s selected tier %q, want %q", preset, pass.input.Tier, tier)
		}
	}
}

func TestSecurityAuditSinkKeepsVerdictAndRejectsFreeText(t *testing.T) {
	home := t.TempDir()
	dir := store.Dir(home)
	in := decision.Input{Lane: "catalyst", Findings: []decision.Finding{{
		Source: "atr", Check: "threat_in_tool_call", RuleID: "ATR-2026-00403", Class: "blocking", Certainty: "known",
	}}}
	record := decision.NewRecord(in, decision.Evaluate(in))
	if err := decision.WriteRecord(dir, record); err != nil {
		t.Fatal(err)
	}
	target, ok := decision.AuditFor(in, record.Verdict, record.ID, "")
	if !ok || !record.Action.Stops() {
		t.Fatalf("unexpected interruption %+v", record.Verdict)
	}
	ref, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	withContent := append(append([]byte(nil), ref[:len(ref)-1]...), []byte(`,"content":"synthetic raw action"}`)...)
	RecordSecurityAudit(home, withContent, "", "safe")
	if _, err := os.Stat(filepath.Join(dir, decision.AuditFile)); !os.IsNotExist(err) {
		t.Fatal("untrusted metadata persisted")
	}
	RecordSecurityAudit(home, ref, "", "safe")
	summary, err := decision.ReadAuditSummary(dir)
	if err != nil || summary.TotalItems != 1 || summary.Items[0].DecisionID != record.ID {
		t.Fatalf("unlinked disagreement %+v %v", summary, err)
	}
	if decision.Evaluate(in) != record.Verdict {
		t.Fatal("worker result affected the live decision")
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		switch file.Name() {
		case decision.FileName, decision.FileName + ".lock", decision.AuditFile, decision.AuditFile + ".lock":
		default:
			t.Fatalf("unexpected delivery artifact %s", file.Name())
		}
	}
}
