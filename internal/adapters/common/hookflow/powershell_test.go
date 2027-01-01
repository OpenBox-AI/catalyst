package hookflow

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

func powerShellInput(t *testing.T, tool, command string) PerCallInput {
	t.Helper()
	root := constraints.Canonical(t.TempDir())
	data, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return PerCallInput{Tool: tool, Input: data, Cwd: root, Scope: constraints.Scope{Provider: "claude-code", Checkout: root}}
}

func TestPowerShellRuleInput(t *testing.T) {
	const command = "Set-Content -LiteralPath 'report one.txt' -Value draft"
	for _, tool := range []string{"PowerShell", "pwsh", "POWERSHELL", "PwSh"} {
		in := powerShellInput(t, tool, command)
		effect := classifyCall(in.Scope, in.Cwd, tool, in.Input)
		frame := perCallFrameForState(in, constraints.State{}, perCallChangeForEffect(in.Cwd, tool, in.Input, effect))
		a := frame.call.Input.Action
		if check.KindOf(tool) != check.KindPowerShell || !proofShell(tool) || a.Kind != checkinput.KindCommand || a.Tool != tool || a.Command != command || a.Target != command || !frame.changing {
			t.Errorf("%s: unexpected command input %+v", tool, a)
		}
		if len(a.Changes) != 1 || a.Changes[0].Path != "report one.txt" || a.Changes[0].Op != constraints.OpWrite || a.Changes[0].Coverage != constraints.CoveragePathOnly {
			t.Errorf("%s: changes %+v", tool, effect)
		}
	}
}

func TestPowerShellGitDiscards(t *testing.T) {
	for command, want := range map[string]bool{"git status; git reset --hard": true, "git clean -fd": true, "git status": false, "Write-Output 'git reset --hard'": false} {
		in := powerShellInput(t, "PowerShell", command)
		if got := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input).CanChangeFiles(); got != want {
			t.Errorf("%q can change files: %v, want %v", command, got, want)
		}
	}
}

func TestPowerShellRulePaths(t *testing.T) {
	for _, tc := range []struct {
		command, op string
		incomplete  bool
	}{
		{"Remove-Item 'My File.txt'", constraints.OpDelete, false},
		{"'text' >> 'My File.txt'", constraints.OpWrite, false},
		{"Set-Content $target draft", "", true},
		{"Set-Content 'unfinished", "", true},
		{"'draft' > $target", "", true},
		{"rm 'My File.txt'", "", true},
		{"ri 'My File.txt'", constraints.OpDelete, false},
		{"sc 'My File.txt' draft", "", true},
		{"Remove-Item 'My File.txt'; Set-Content $target draft", constraints.OpDelete, true},
		{"Get-Content 'My File.txt'", "", false},
		{"Write-Output 'Remove-Item f'", "", false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			in := powerShellInput(t, "PowerShell", tc.command)
			e := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)
			if tc.op != "" {
				if len(e.Changes) != 1 || e.Changes[0].Op != tc.op || e.Changes[0].Path != filepath.Join(in.Cwd, "My File.txt") {
					t.Errorf("unexpected changes %+v", e)
				}
			} else if len(e.Changes) > 0 {
				t.Errorf("unexpected confirmed change %+v", e)
			}
			unavailable := slices.ContainsFunc(e.ProtectionChanges(), func(c constraints.FileChange) bool { return c.Coverage == constraints.CoverageUnavailable })
			if e.PathCoverageIncomplete != tc.incomplete || unavailable != tc.incomplete {
				t.Errorf("wrong coverage %+v", e)
			}
		})
	}
}

func TestPowerShellSessionProtection(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    string
	}{
		{"Set-Content -LiteralPath 'REPORT One.txt' -Value draft", constraints.ResultViolation},
		{"Remove-Item -LiteralPath 'report one.txt'", constraints.ResultViolation},
		{"Set-Content $destination draft", constraints.ResultUnavailable},
		{"rm 'report one.txt'", constraints.ResultUnavailable},
		{"Set-Content other.txt draft", ""},
		{"Get-Content 'report one.txt'", ""},
	} {
		t.Run(tc.command, func(t *testing.T) {
			in := powerShellInput(t, "PowerShell", tc.command)
			const protected = "report one.txt"
			preset := constraints.ProtectionPreset{ID: "test", Status: "active", Paths: []string{protected},
				CanonicalPaths: []string{filepath.ToSlash(filepath.Join(in.Cwd, protected))}}
			state := constraints.State{ProjectRoot: in.Cwd, Protection: &constraints.ProtectionState{Presets: []constraints.ProtectionPreset{preset}}}
			e := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)
			findings := constraints.CheckProtection(state, e.ProtectionChanges())
			if tc.want == "" && len(findings) != 0 || tc.want != "" && (len(findings) != 1 || findings[0].Result != tc.want) {
				t.Errorf("protection findings %+v, want %q", findings, tc.want)
			}
		})
	}
}

func TestPowerShellCriticalPrograms(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    *alwaysAskItem
		act     string
	}{
		{"git push origin HEAD", publishes, pushAct},
		{"& 'git.exe' push --force origin HEAD", publishes, forcePushAct},
		{"npm publish", publishes, otherAct},
		{"terraform destroy", publishes, otherAct},
		{"git reset --hard", cannotBeUndone, ""},
		{"git status; git push", publishes, pushAct},
		{"Write-Output 'git push origin HEAD'", nil, ""},
		{"npm publish --dry-run", nil, ""},
		{"git push --dry-run origin HEAD", nil, ""},
		{"git push $remote HEAD", nil, ""},
		{"git status --short", nil, ""},
		{"git push 'unterminated", nil, ""},
	} {
		t.Run(tc.command, func(t *testing.T) {
			in := powerShellInput(t, "PowerShell", tc.command)
			got := criticalEffect(t.Context(), in, CatalystActionEvaluation{}, RuntimeATRDecision{})
			if got != tc.want {
				t.Fatalf("effect %+v, want %+v", got, tc.want)
			}
			if tc.act != "" {
				_, acts := criticalEffects(t.Context(), in, got)
				if !slices.Contains(acts, tc.act) {
					t.Errorf("publication %v, want %s", acts, tc.act)
				}
			}
		})
	}
}

func TestPowerShellUnknownCallIsNotARead(t *testing.T) {
	in := powerShellInput(t, "pwsh", "git push $remote HEAD")
	for _, input := range []json.RawMessage{in.Input, nil, json.RawMessage(`{"command":12}`)} {
		in.Input = input
		if !PerCallChanging(in.Scope, in.Cwd, in.Tool, in.Input).Changing {
			t.Error("incomplete call treated as a read")
		}
		if _, bad, known := heldCannotBeUndone(t.Context(), in); !bad || known {
			t.Errorf("incomplete call got bad=%v known=%v", bad, known)
		}
	}
}

func TestPowerShellKeepsMultipleNamedEffects(t *testing.T) {
	in := powerShellInput(t, "PowerShell", "git reset --hard; git push")
	first := criticalEffect(t.Context(), in, CatalystActionEvaluation{}, RuntimeATRDecision{})
	if first == nil {
		t.Fatal("no critical effect")
	}
	items, acts := criticalEffects(t.Context(), in, first)
	if !slices.Contains(items, publishes) || !slices.Contains(items, cannotBeUndone) || !slices.Contains(acts, pushAct) {
		t.Errorf("wanted both loss and publication, got %v, %v", items, acts)
	}
}
