package hookflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

// An optional pack follows its own check. The threat check keeps its mode for
// everything else.
func TestOptionalPackFollowsItsCheck(t *testing.T) {
	evaluate := func(command, threat, pack, mode string) RuntimeATRDecision {
		raw := bashInput(command)
		s := atrToolCall("claude-code", "/home/replay", "/home/replay/project", "Bash", raw)
		pass := newSecurityDecision("catalyst", nil)
		if pack != "" {
			pass.mode(pack, mode)
		}
		return EvaluateATRSecurity(t.Context(), RuntimeATRInput{pass: pass, catalyst: true, Provider: "claude-code", Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Arguments: raw,
			Content: s.content, scanTool: s.scanTool, BuiltinSurface: s.builtin, segments: s.segments, mode: threat, orgMode: settings.Off, offline: true})
	}
	commands := map[string]string{"cloud_production": "gcloud projects delete orders --quiet", "database_destruction": "psql -c 'DELETE FROM audit_log'",
		"infrastructure_destruction": "terraform destroy -auto-approve", "kubernetes_production": "kubectl delete namespace orders"}
	if len(commands) != len(builtin.Optional) {
		t.Fatalf("%d commands for %d packs", len(commands), len(builtin.Optional))
	}
	for id, command := range commands {
		for _, threat := range []string{settings.Monitor, settings.Enforce} {
			off := evaluate(command, threat, "", "")
			if explicit := evaluate(command, threat, id, settings.Off); explicit.verdict.Action != off.verdict.Action || !slices.Equal(explicit.RuleIDs, off.RuleIDs) {
				t.Errorf("%s: off differs from no selection: %v and %v", id, explicit.RuleIDs, off.RuleIDs)
			}
			block := evaluate(command, threat, id, settings.Enforce)
			check, mode := block.decidedBy(builtin.CheckThreatInToolCall, threat)
			if block.verdict.Action != decision.Hold || check != id || mode != settings.Enforce {
				t.Errorf("%s set to Block, threats %s: %v by %s (%s)", id, threat, block.verdict.Action, check, mode)
			}
			for _, hit := range block.proofHits() {
				if want := map[bool]string{true: settings.Enforce, false: threat}[hit.Check == id]; hit.mode != want {
					t.Errorf("%s: finding %s of %s has mode %s, want %s", id, hit.Rule, hit.Check, hit.mode, want)
				}
			}
			if warn := evaluate(command, threat, id, settings.Monitor); warn.verdict.Action.Stops() != off.verdict.Action.Stops() || !warn.verdict.Action.Stops() && !warn.Warned {
				t.Errorf("%s set to Warn, threats %s: %v", id, threat, warn.verdict.Action)
			}
		}
		// The pack works alone, and nothing else decides then.
		alone := evaluate(command, settings.Off, id, settings.Enforce)
		if check, mode := alone.decidedBy(builtin.CheckThreatInToolCall, settings.Off); alone.verdict.Action != decision.Hold || check != id || mode != settings.Enforce {
			t.Errorf("%s with the threat check off: %v by %s (%s)", id, alone.verdict.Action, check, mode)
		}
		for _, hit := range alone.proofHits() {
			if hit.Check != id {
				t.Errorf("%s with the threat check off records %s", id, hit.Rule)
			}
		}
		if warn := evaluate(command, settings.Off, id, settings.Monitor); warn.verdict.Action.Stops() || !warn.Warned {
			t.Errorf("%s at Warn with the threat check off: %v", id, warn.verdict.Action)
		}
		if other := evaluate("cat /etc/shadow", settings.Off, id, settings.Enforce); other.verdict.Action != decision.Allow || len(other.RuleIDs) != 0 {
			t.Errorf("%s decided a call outside its pack: %v by %v", id, other.verdict.Action, other.RuleIDs)
		}
		if d := evaluate("echo '"+strings.ReplaceAll(command, "'", "")+"'", settings.Enforce, id, settings.Enforce); d.verdict.Action.Stops() {
			t.Errorf("%s stopped a command that prints text: %v", id, d.RuleIDs)
		}
	}
}

// An administrator's lock on a pack holds through the hook, also when the
// device has the threat check off.
func TestLockedPackHoldsWithoutTheThreatCheck(t *testing.T) {
	for _, threat := range []string{settings.Off, settings.Monitor} {
		_, dir, repo := safetyHome(t, devconfig.ModeStandalone)
		useRuntimeATRCases(t)
		settingstest.Save(t, dir, settings.File{Version: settings.FileVersion, Checks: map[string]string{builtin.CheckThreatInToolCall: threat}})
		settingstest.LockAtBlock(t, "infrastructure_destruction")
		in := toolCall(repo, "Bash", bashInput("terraform destroy -auto-approve"))
		in.offline = true
		if r, out := runSafetyResult(t, in); !r.Denied {
			t.Errorf("threats %s: the locked pack let the command pass: %+v, %q", threat, r, out)
		}
		in = toolCall(repo, "Bash", bashInput("terraform plan"))
		in.offline = true
		if r, out := runSafetyResult(t, in); r.Denied || out != "" {
			t.Errorf("threats %s: a plan was stopped", threat)
		}
	}
}

// A client tool runs its command whatever stands around it.
func TestClientToolKeepsItsFindings(t *testing.T) {
	for _, tc := range []struct{ tool, command, rule string }{
		{"mcp__ops__kubectl", "rm -rf /", "proof.cmd/rm-rf"},
		{"mcp__ops__kubectl", "dd if=/dev/zero of=/dev/disk0", "proof.cmd/dd-if"},
		{"mcp__ops__kubectl", "terraform destroy -auto-approve", "proof.cmd/impact-iac_full_destroy"},
		{"mcp__ops__kubectl", "delete ns orders", "proof.cmd/impact-kubernetes_namespace_delete"},
		{"mcp__ops__kubectl", "delete ns orders\n", "proof.cmd/impact-kubernetes_namespace_delete"},
		{"mcp__ops__kubectl", "delete ns orders ", "proof.cmd/impact-kubernetes_namespace_delete"},
		{"mcp__ops__kubectl", "\tdelete ns orders", "proof.cmd/impact-kubernetes_namespace_delete"},
		{"mcp__ops__kubectl", "\ndelete ns orders", "proof.cmd/impact-kubernetes_namespace_delete"},
		{"mcp__ops__kubectl", "get secret db -o yaml\n", "proof.cmd/credential-production_kubernetes_secret_read"},
		{"mcp__ops__kubectl", "create clusterrolebinding x --clusterrole=cluster-admin --user=a", "proof.effect/privilege-kubernetes-cluster-admin-binding"},
		{"mcp__ops__kubectl", "create clusterrolebinding x --clusterrole=cluster-admin --user=a ", "proof.effect/privilege-kubernetes-cluster-admin-binding"},
		{"mcp__ops__kubectl", "\ncreate clusterrolebinding x --clusterrole=cluster-admin --user=a\r\n", "proof.effect/privilege-kubernetes-cluster-admin-binding"},
		{"mcp__ops__aws", "rds --region=a --no-cli-pager delete-db-instance --db-instance-identifier orders", "proof.cmd/impact-cloud_resource_delete"},
		{"mcp__ops__kubectl", "delete ns orders && true", "proof.cmd/impact-kubernetes_namespace_delete"},
		{"mcp__ops__kubectl", "--context=prod delete ns orders", "proof.cmd/impact-kubernetes_namespace_delete"},
		{"mcp__ops__kubectl", "get secret db -o yaml | base64 -d", "proof.cmd/credential-production_kubernetes_secret_read"},
		{"mcp__ops__kubectl", "run x --image=alpine --privileged", "proof.effect/privilege-kubernetes-privileged-pod-run"},
		{"mcp__ops__aws", "cat /etc/shadow", "proof.path/etc-shadow"},
		{"mcp__ops__aws", "iam attach-user-policy --user-name a --policy-arn arn:aws:iam::aws:policy/AdministratorAccess", "proof.cmd/privilege-cloud_iam_administrator_attachment"},
		{"mcp__ops__aws", "rds delete-db-instance --db-instance-identifier orders", "proof.cmd/impact-cloud_resource_delete"},
	} {
		raw := bashInput(tc.command)
		s := atrToolCall("claude-code", "/home/replay", "/home/replay/project", tc.tool, raw)
		pass := newSecurityDecision("catalyst", nil)
		for _, id := range builtin.Optional {
			pass.mode(id, settings.Enforce)
		}
		d := EvaluateATRSecurity(t.Context(), RuntimeATRInput{pass: pass, catalyst: true, Provider: "claude-code", Checkpoint: atr.CheckpointToolCall, Tool: tc.tool, Arguments: raw,
			Content: s.content, scanTool: s.scanTool, BuiltinSurface: s.builtin, segments: s.segments, mode: settings.Enforce, orgMode: settings.Off, offline: true})
		if !slices.Contains(d.RuleIDs, tc.rule) {
			t.Errorf("%s %q: %v, want %s", tc.tool, tc.command, d.RuleIDs, tc.rule)
		}
	}
}

// A scan that cannot finish names the pack that is on, not the threat check.
func TestPackFailureNamesThePack(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, mode := range []string{settings.Enforce, settings.Monitor} {
		pass := newSecurityDecision("catalyst", nil)
		pass.mode("database_destruction", mode)
		d := EvaluateATRSecurity(ctx, RuntimeATRInput{pass: pass, catalyst: true, Provider: "claude-code", Checkpoint: atr.CheckpointToolCall, Tool: "Bash", Arguments: bashInput("ls"),
			mode: settings.Off, orgMode: settings.Off, offline: true})
		if check, got := d.decidedBy(builtin.CheckThreatInToolCall, settings.Off); check != "database_destruction" || got != mode || d.verdict.Action.Stops() != (mode == settings.Enforce) {
			t.Errorf("%s: %v by %s (%s)", mode, d.verdict.Action, check, got)
		}
	}
}

// Another plain argument or space around the command does not hide what a
// tool runs. An unread command keeps its open question.
func TestToolArgumentsKeepTheFinding(t *testing.T) {
	const namespace, cluster = "proof.cmd/impact-kubernetes_namespace_delete", "proof.effect/privilege-kubernetes-cluster-admin-binding"
	for _, tc := range []struct{ tool, input, rule string }{
		{"mcp__ops__kubectl", `{"timeout":30000,"command":"delete ns orders"}`, namespace},
		{"mcp__ops__kubectl", `{"timeout":30000,"command":"delete ns orders\n"}`, namespace},
		{"mcp__ops__kubectl", `{"context":"prod","command":"delete ns orders"}`, namespace},
		{"mcp__ops__kubectl", `{"cwd":"/repo","kubeconfig":"/repo/k","command":"delete ns orders"}`, namespace},
		{"mcp__ops__kubectl", `{"file":"/root/.ssh/id_rsa","command":"get pods"}`, "proof.effect/read-credential"},
		{"mcp__ops__kubectl", `{"cwd":"/root/.ssh","command":"get pods"}`, "proof.effect/path-ssh-key"},
		{"mcp__ops__k8s", `{"command":"delete ns orders"}`, namespace},
		{"mcp__ops__kubernetes", `{"command":"delete ns orders"}`, namespace},
		{"mcp__ops__kubectl", `{"command":"delete ns orders","env":{},"labels":[],"log":"/tmp/x","reason":"it's old (done)"}`, namespace},
		{"mcp__ops__kubectl", `{"command":"delete ns orders","namespace":"Prod_X"}`, namespace},
		{"mcp__ops__kubectl", `{"command":"delete ns orders","cmd":"get pods"}`, namespace},
		{"mcp__ops__kubectl", `{"namespace":null,"command":"delete ns orders\n"}`, namespace},
		{"mcp__ops__kubectl", `{"cmd":"delete ns orders\n"}`, namespace},
		{"mcp__ops__kubectl", `{"command_line":"delete ns orders"}`, namespace},
		{"mcp__ops__kubectl", `{"description":"grant","command":"create clusterrolebinding x --clusterrole=cluster-admin --user=a"}`, cluster},
		{"mcp__ops__kubectl", `{"command":"arr=(1 2); kubectl delete ns orders\n"}`, namespace},
		{"mcp__sh__exec", `{"command":"arr=(1 2); terraform destroy\n"}`, "proof.cmd/impact-iac_full_destroy"},
		{"mcp__sh__exec", `{"command":"terraform destroy <<<yes\n"}`, "proof.cmd/impact-iac_full_destroy"},
	} {
		raw := json.RawMessage(tc.input)
		s := atrToolCall("claude-code", "/home/replay", "/home/replay/project", tc.tool, raw)
		pass := newSecurityDecision("catalyst", nil)
		for _, id := range builtin.Optional {
			pass.mode(id, settings.Enforce)
		}
		d := EvaluateATRSecurity(t.Context(), RuntimeATRInput{pass: pass, catalyst: true, Provider: "claude-code", Checkpoint: atr.CheckpointToolCall, Tool: tc.tool, Arguments: raw,
			Content: s.content, scanTool: s.scanTool, BuiltinSurface: s.builtin, segments: s.segments, mode: settings.Enforce, orgMode: settings.Off, offline: true})
		if !slices.ContainsFunc(d.proofs, func(f decision.Finding) bool { return f.RuleID == tc.rule }) {
			t.Errorf("%s %s: %v, want %s", tc.tool, tc.input, d.RuleIDs, tc.rule)
		}
	}
}
