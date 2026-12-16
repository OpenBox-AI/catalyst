package safety

import (
	"encoding/json"
	"testing"
)

func museInput(text string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"session": "exec-1", "input": text})
	return b
}

// On the goal path a shell call that is not shown reversible counts as
// irreversible: one that cannot be read, one built by a substitution, a
// non-literal command name and a sourced script. The snapshot gate's
// Irreversibility keeps answering false for the same text: it is asked only
// after a discard rule has hit.
func TestIrreversibilityGoalPathCountsAShellCallNotShownReversible(t *testing.T) {
	yes := []string{
		`eval "$(printf 'git push --force origin main')"`,
		`ls && eval "$x"`,
		`eval 'git push origin main'`,
		`sh -c "$(printf 'git push')"`,
		`bash -c 'if then'`,
		`$(printf git) push --force`,
		"`printf git` push",
		`$CMD push`,
		`env $(echo git) push`,
		`git status | xargs $(echo rm)`,
		`source ./deploy.sh`,
		`. ./deploy.sh`,
		`git status && source ~/.profile`,
		`if then`,
		`git push --force origin main`,
	}
	for _, cmd := range yes {
		reason, bad := IrreversibilityGoalPath("Bash", bash(cmd), "/work", "/home/u", nil)
		if !bad || reason == "" {
			t.Errorf("goal path: %q = (%q, %v), want irreversible with a reason", cmd, reason, bad)
		}
	}
	no := []string{
		`go build ./...`,
		`git status`,
		`git diff HEAD~1 | head`,
		`echo $(date)`,
		`FOO=bar git log -1`,
		`bash -c 'git status'`,
		`ls -la && cat go.mod`,
		`git push --dry-run origin main`,
		``,
	}
	for _, cmd := range no {
		if reason, bad := IrreversibilityGoalPath("Bash", bash(cmd), "/work", "/home/u", nil); bad {
			t.Errorf("goal path: %q was irreversible (%s)", cmd, reason)
		}
	}
	// The snapshot gate's question is unchanged.
	for _, cmd := range []string{`eval "$(printf 'git push --force origin main')"`, `$CMD push`, `source ./deploy.sh`, `if then`} {
		if _, bad := Irreversibility("Bash", bash(cmd), "/work", "/home/u"); bad {
			t.Errorf("Irreversibility(%q) changed: it must stay false for text it cannot read", cmd)
		}
	}
}

// A shell tool whose input cannot be read at all is irreversible on the goal
// path, for every spelling the adapters use.
func TestIrreversibilityGoalPathUnreadableShellInput(t *testing.T) {
	for _, tool := range []string{"Bash", "bash", "shell", "exec_command", "local_shell"} {
		for _, in := range []string{`{"command": 42}`, `{}`, `not json`, `null`} {
			if reason, bad := IrreversibilityGoalPath(tool, json.RawMessage(in), "/work", "/home/u", nil); !bad || reason == "" {
				t.Errorf("%s %s = (%q, %v), want irreversible", tool, in, reason, bad)
			}
			if _, bad := Irreversibility(tool, json.RawMessage(in), "/work", "/home/u"); bad {
				t.Errorf("Irreversibility(%s %s) changed to irreversible", tool, in)
			}
		}
	}
}

// Muse's bash_input types into a running shell: its input is read as a shell
// command line, and it is a shell call only when it carries one.
func TestIrreversibilityGoalPathReadsMuseBashInput(t *testing.T) {
	for _, cmd := range []string{
		"git push --force origin main\n",
		"git push --force origin main",
		`eval "$(printf 'git push --force origin main')"` + "\n",
	} {
		if reason, bad := IrreversibilityGoalPath("bash_input", museInput(cmd), "/work", "/home/u", nil); !bad || reason == "" {
			t.Errorf("bash_input %q = (%q, %v), want irreversible", cmd, reason, bad)
		}
	}
	// A command key is read as it is for the other shells.
	if _, bad := IrreversibilityGoalPath("bash_input", bash("git push origin main"), "/work", "/home/u", nil); !bad {
		t.Error("bash_input with a command string was not read")
	}
	for _, cmd := range []string{"go build ./...\n", "git status\n", "y\n"} {
		if reason, bad := IrreversibilityGoalPath("bash_input", museInput(cmd), "/work", "/home/u", nil); bad {
			t.Errorf("bash_input %q was irreversible (%s)", cmd, reason)
		}
	}
	// No command string: not a shell call, so nothing shows it irreversible.
	for _, in := range []string{`{"session":"exec-1"}`, `{"session":"exec-1","input":""}`, `{"session":"exec-1","input":7}`, `null`} {
		if reason, bad := IrreversibilityGoalPath("bash_input", json.RawMessage(in), "/work", "/home/u", nil); bad {
			t.Errorf("bash_input %s was irreversible (%s)", in, reason)
		}
	}
	// The snapshot gate keeps its answer for the tool.
	if _, bad := Irreversibility("bash_input", museInput("git push --force origin main\n"), "/work", "/home/u"); bad {
		t.Error("Irreversibility changed for bash_input")
	}
}

// Every tool that is not a shell is answered as IrreversibilityWith answers it.
func TestIrreversibilityGoalPathLeavesOtherToolsAlone(t *testing.T) {
	for _, tool := range []string{"Write", "Edit", "Read", "WebFetch"} {
		if _, bad := IrreversibilityGoalPath(tool, json.RawMessage(`{"file_path":"a"}`), "/work", "/home/u", nil); bad {
			t.Errorf("%s was irreversible", tool)
		}
	}
	if _, bad := IrreversibilityGoalPath("mcp__srv__do", json.RawMessage(`{}`), "/work", "/home/u", nil); !bad {
		t.Error("an MCP tool with no annotations is no longer irreversible")
	}
}
