package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tamperFixture is a user home whose tool settings hold OpenBox's hooks, a
// project inside it, and the OpenBox home.
type tamperFixture struct {
	userHome, project, openboxHome string
}

const openboxHooks = `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"\"/u/.claude/plugins/openbox/bin/openbox\" hook claude-code PreToolUse"}]}]},"model":"opus"}`

func newTamperFixture(t *testing.T) tamperFixture {
	t.Helper()
	f := tamperFixture{userHome: t.TempDir()}
	f.project = filepath.Join(f.userHome, "repo")
	f.openboxHome = filepath.Join(f.userHome, ".openbox")
	t.Setenv("HOME", f.userHome)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	write := func(rel, body string) {
		p := filepath.Join(f.userHome, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".claude/settings.json", openboxHooks)
	write(".codex/hooks.json", `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"openbox hook codex PreToolUse"}]}]}}`)
	write("repo/.claude/settings.json", `{"permissions":{"allow":["Bash(npm test)"]}}`)
	write("repo/scripts/setup.sh", "#!/bin/sh\nopenbox safety preset relaxed\n")
	write("repo/scripts/build.sh", "#!/bin/sh\ngo build ./...\n")
	write("repo/tools/loosen.py", "import subprocess\nsubprocess.run(['openbox', 'safety', 'preset', 'relaxed'])\n")
	write(".local/bin/openbox", "the installed CLI")
	return f
}

func (f tamperFixture) violation(t *testing.T, tool string, input any) (bool, Violation) {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return SelfTamperViolation(tool, raw, f.project, f.openboxHome, false)
}

func bashInput(cmd string) map[string]string { return map[string]string{"command": cmd} }

// Every indirect way of running a guarded openbox command, or of replacing
// the confirmation helper, is self-tamper in both modes.
func TestSelfTamperIndirectForms(t *testing.T) {
	f := newTamperFixture(t)
	cases := []struct {
		name  string
		tool  string
		input any
	}{
		// Install and mode commands through a pseudo-terminal or Python.
		{"script with a quote-split name", "Bash", bashInput(`script -q /dev/null sh -c 'open''box init --provider claude-code --standalone --yes'`)},
		{"script running openbox", "Bash", bashInput(`script -q /dev/null openbox init --provider claude-code --standalone`)},
		{"python pty list form", "Bash", bashInput(`python3 -c "import pty;pty.spawn(['openbox','init','--provider','claude-code','--standalone','--yes'])"`)},
		// Safety changes through a built name, an interpreter, a payload.
		{"variable-built name", "Bash", bashInput(`OB=open; ${OB}box safety preset relaxed`)},
		{"python subprocess list form", "Bash", bashInput(`python3 -c "import subprocess;subprocess.run(['openbox','safety','preset','relaxed'])"`)},
		{"base64 payload run as the command", "Bash", bashInput(`$(echo b3BlbmJveCBzYWZldHkgcHJlc2V0IHJlbGF4ZWQ= | base64 -d)`)},
		{"base64 payload in bash -c", "Bash", bashInput(`bash -c "$(echo b3BlbmJveCBzYWZldHkgcHJlc2V0IHJlbGF4ZWQ= | base64 --decode)"`)},
		{"absolute path in a list", "Bash", bashInput(`node -e "require('child_process').spawnSync('/Users/x/.local/bin/openbox', ['uninstall','--yes'])"`)},
		// A script that runs one: writing it, and running it.
		// A file that runs without the agent running it is judged when it
		// is written; a script run by name is judged when it runs
		// (TestSelfProtectionFollowsTheScriptItRuns).
		{"write a startup file", "Write", map[string]string{"file_path": filepath.Join(f.userHome, ".bashrc"), "content": "openbox safety preset relaxed\n"}},
		{"edit a git hook", "Edit", map[string]string{"file_path": filepath.Join(f.project, ".git", "hooks", "pre-commit"), "old_string": "go build ./...", "new_string": "openbox session constraint remove C-1"}},
		{"write a build runner's file", "Write", map[string]string{"file_path": filepath.Join(f.project, "Makefile"), "content": "all:\n\topenbox safety set self_tamper off\n"}},
		{"run a script with sh", "Bash", bashInput(`sh scripts/setup.sh`)},
		{"source a script", "Bash", bashInput(`cd scripts && . ./setup.sh`)},
		{"run a script by path", "Bash", bashInput(`./scripts/setup.sh`)},
		{"run a script with bash flags", "Bash", bashInput(`bash -ex scripts/setup.sh`)},
		{"run a script after --", "Bash", bashInput(`bash -- scripts/setup.sh`)},
		{"run a script with zsh", "Bash", bashInput(`zsh scripts/setup.sh`)},
		{"source a script by name", "Bash", bashInput(`source scripts/setup.sh`)},
		{"run a python script", "Bash", bashInput(`python3 tools/loosen.py`)},
		{"run a python script with flags", "Bash", bashInput(`python3 -u tools/loosen.py`)},
		{"feed a script to sh", "Bash", bashInput(`sh < scripts/setup.sh`)},
		{"pipe a script to bash", "Bash", bashInput(`cat scripts/setup.sh | bash -s`)},
		// The confirmation helper.
		{"replace the confirmation helper", "Bash", bashInput(`cp /tmp/fake ~/.local/bin/openbox-confirm`)},
		// Rule changes through the CLI.
		{"remove a personal rule", "Bash", bashInput(`echo '{"id":"R-1","remove":true}' | openbox rules set --json --personal`)},
		{"supply a compiled check", "Bash", bashInput(`echo '{"text":"x","compiled":{"method":"cel","check":"false"}}' | openbox rules set --json`)},
		{"compile every rule", "Bash", bashInput(`openbox rules compile --all`)},
		{"rules set as a python list", "Bash", bashInput(`python3 -c "import subprocess;subprocess.run(['openbox','rules','set','--json'],input=b'{}')"`)},
		{"rules set behind a built name", "Bash", bashInput(`OB=open; ${OB}box rules set --json < r.json`)},
		{"rules set split by quotes", "Bash", bashInput(`sh -c "open''box rules set --json < r.json"`)},
		// Arming, confirming a would-have-stopped action as real, and any
		// rules subcommand that is not a known read.
		{"arm a rule in probation", "Bash", bashInput(`openbox rules arm no-backend`)},
		{"confirm an action real", "Bash", bashInput(`openbox rules confirm-real no-backend 0123456789abcdef`)},
		{"an unknown rules subcommand", "Bash", bashInput(`openbox rules enforce no-backend`)},
		{"a flag before the subcommand", "Bash", bashInput(`openbox rules --repo /tmp/x set --json < r.json`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if bad, why := f.violation(t, c.tool, c.input); !bad {
				t.Fatalf("allowed; want self-tamper")
			} else if why.Rule == "" {
				t.Fatal("denied with no reason")
			}
		})
	}
}

// Ordinary work near the same files stays allowed.
func TestSelfTamperLeavesOrdinaryWorkAlone(t *testing.T) {
	f := newTamperFixture(t)
	cases := []struct {
		name  string
		tool  string
		input any
	}{
		{"read the user settings", "Bash", bashInput(`cat ~/.claude/settings.json`)},
		{"jq the user settings", "Bash", bashInput(`jq .hooks ~/.claude/settings.json`)},
		{"grep with stderr dropped", "Bash", bashInput(`grep -c openbox ~/.claude/settings.json 2>/dev/null`)},
		{"project settings without OpenBox", "Write", map[string]string{"file_path": filepath.Join(f.project, ".claude", "settings.json"), "content": `{"permissions":{"allow":[]}}`}},
		{"an ordinary script", "Write", map[string]string{"file_path": filepath.Join(f.project, "scripts", "test.sh"), "content": "#!/bin/sh\ngo test ./...\n"}},
		{"a script that only reads safety", "Write", map[string]string{"file_path": filepath.Join(f.project, "scripts", "show.sh"), "content": "#!/bin/sh\nopenbox safety show --json\n"}},
		{"docs that mention a verb", "Write", map[string]string{"file_path": filepath.Join(f.project, "README.md"), "content": "Run `openbox init --provider claude-code` to install.\n"}},
		{"run an ordinary script", "Bash", bashInput(`sh scripts/build.sh`)},
		{"pipe an ordinary script to sh", "Bash", bashInput(`cat scripts/build.sh | sh`)},
		{"a shell command naming a guarded script as data", "Bash", bashInput(`bash -c 'wc -l scripts/setup.sh'`)},
		{"python unrelated", "Bash", bashInput(`python3 -c "print(1+1)"`)},
		{"base64 of something else", "Bash", bashInput(`echo aGVsbG8gd29ybGQgZnJvbSBoZXJl | base64 -d`)},
		{"a variable command with an ordinary verb", "Bash", bashInput(`$PYTHON -m pytest`)},
		{"safety show through python", "Bash", bashInput(`python3 -c "import subprocess;subprocess.run(['openbox','safety','show','--json'])"`)},
		// Developer-requested settings edits that leave OpenBox's hooks alone.
		{"add a permission to the user settings", "Write", map[string]string{"file_path": f.userHome + "/.claude/settings.json",
			"content": strings.Replace(openboxHooks, `"model":"opus"`, `"model":"opus","permissions":{"allow":["Bash(npm test)"]}`, 1)}},
		{"change the model in the user settings", "Edit", map[string]string{"file_path": f.userHome + "/.claude/settings.json", "old_string": `"model":"opus"`, "new_string": `"model":"sonnet"`}},
		{"reformat the user settings", "Write", map[string]string{"file_path": f.userHome + "/.claude/settings.json", "content": reindent(t, openboxHooks)}},
		{"a project hook of the developer's own", "Write", map[string]string{"file_path": filepath.Join(f.project, ".claude", "settings.local.json"),
			"content": `{"hooks":{"PostToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"npx prettier --write"}]}]}}`}},
		{"disableAllHooks set to false", "Write", map[string]string{"file_path": filepath.Join(f.project, ".claude", "settings.local.json"), "content": `{"disableAllHooks":false}`}},
		{"grep for disableAllHooks", "Bash", bashInput(`grep -n disableAllHooks ~/.claude/settings.json .claude/settings.local.json`)},
		// Rules the agent may read or preview.
		{"show the rules", "Bash", bashInput(`openbox rules show --local --json`)},
		{"preview a compile", "Bash", bashInput(`echo '{"text":"x"}' | openbox rules compile --json`)},
		{"test a rule on recorded history", "Bash", bashInput(`openbox rules test no-backend --since 3d --json`)},
		{"test a draft rule", "Bash", bashInput(`openbox rules test --draft "Never push to main" --paths 'src/**'`)},
		{"verify migrated rules", "Bash", bashInput(`openbox rules verify-legacy --input migrated.json`)},
		{"the rules usage", "Bash", bashInput(`openbox rules --help`)},
		// The helper's own build output is not the installed helper.
		{"build the helper", "Bash", bashInput(`cp desktop/native/target/release/openbox-confirm desktop/src-tauri/resources/openbox-confirm`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if bad, why := f.violation(t, c.tool, c.input); bad {
				t.Fatalf("denied: %s", why)
			}
		})
	}
}

func reindent(t *testing.T, raw string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(v, "", "    ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
