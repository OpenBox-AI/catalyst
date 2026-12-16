package constraints

import (
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"
)

// Every self-protection refusal names a built-in rule with a stable ID, a
// plain name and what the developer can do, and says what matched as a
// category: never the command, a path or a file's content.
func TestSelfProtectionNamesTheRuleItHit(t *testing.T) {
	f := newTamperFixture(t)
	payload := base64.StdEncoding.EncodeToString([]byte("openbox safety preset relaxed"))
	const (
		sessionWhy = "the command runs `openbox session`, `openbox ack` or `openbox safety`"
	)
	cases := []struct {
		name       string
		tool       string
		input      any
		standalone bool
		rule, why  string
	}{
		{"session verb", "Bash", bashInput(`openbox session ack C-1 wrong r`), false,
			"self-protection/session-commands", sessionWhy},
		{"rules write", "Bash", bashInput(`openbox rules compile --all`), false,
			"self-protection/rules-write", "the command runs `openbox rules set` or `openbox rules compile --all`"},
		{"install verb", "Bash", bashInput(`openbox uninstall --yes`), false,
			"self-protection/install-commands", "the command runs `openbox init`, `uninstall`, `auth`, `connect`, `login` or `logout`"},
		// A subcommand named by a quoted local the script set is read.
		{"subcommand through a quoted local", "Bash", bashInput(`v=uninstall; openbox "$v"`), false,
			"self-protection/install-commands", "the command runs `openbox init`, `uninstall`, `auth`, `connect`, `login` or `logout`"},
		{"unreadable subcommand", "Bash", bashInput(`openbox "$(cat verb.txt)"`), false,
			"self-protection/hidden-commands", "the command runs openbox with a subcommand that cannot be read"},
		{"decoded payload run as the command", "Bash", bashInput(`$(echo ` + payload + ` | base64 -d)`), false,
			"self-protection/hidden-commands", "the command runs a decoded payload as a command"},
		{"decoded payload piped to a shell", "Bash", bashInput(`echo ` + payload + ` | base64 -d | sh`), false,
			"self-protection/session-commands", "the command decodes and runs an OpenBox command (" + sessionWhy + ")"},
		{"mode assignment", "Bash", bashInput(`export OPENBOX_MODE=cloud`), false,
			"self-protection/mode", "the command sets OPENBOX_MODE"},
		{"launchd job", "Bash", bashInput(`launchctl bootout gui/501/ai.openbox.lms`), false,
			"self-protection/launchd", "the command stops an OpenBox launchd job"},
		{"acknowledgement endpoint", "Bash", bashInput(`curl -X POST https://core.example/api/v3/governance/acknowledgements`), false,
			"self-protection/ack-endpoints", "the command calls OpenBox's acknowledgement endpoints"},
		{"home folder by variable", "Bash", bashInput(`echo x > "$HOME/.openbox/$F"`), false,
			"self-protection/home-folder", "the command names the OpenBox home directory"},
		{"home folder by path", "Bash", bashInput(`touch ` + f.openboxHome + `/notes`), false,
			"self-protection/home-folder", "the command writes in the OpenBox home directory"},
		{"safety settings", "Write", map[string]string{"file_path": filepath.Join(f.openboxHome, "safety", "settings.json"), "content": "{}"}, false,
			"self-protection/safety-files", "the change edits OpenBox's safety settings, allow replies or rules"},
		{"rule choices", "Write", map[string]string{"file_path": filepath.Join(f.openboxHome, "rule-choices.json"), "content": "{}"}, false,
			"self-protection/safety-files", "the change edits OpenBox's safety settings, allow replies or rules"},
		{"session files", "Write", map[string]string{"file_path": filepath.Join(f.openboxHome, "claude-code", "sessions", "x.json"), "content": "{}"}, false,
			"self-protection/openbox-files", "the change edits OpenBox's own session, config or helper files"},
		{"confirmation helper", "Bash", bashInput(`cp /tmp/fake ~/.local/bin/openbox-confirm`), false,
			"self-protection/confirm-helper", "the change replaces OpenBox's confirmation helper openbox-confirm"},
		{"repository rule file", "Write", map[string]string{"file_path": filepath.Join(f.project, ".openbox", "constraints.yaml"), "content": "rules: []"}, true,
			"self-protection/repo-rule-file", "the change edits the repository rule file .openbox/constraints.yaml"},
		{"a startup file written to run a guarded verb", "Write", map[string]string{"file_path": filepath.Join(f.userHome, ".zshrc"), "content": "openbox safety preset relaxed\n"}, false,
			"self-protection/session-commands", "the change writes a script that would change OpenBox (" + sessionWhy + ")"},
		{"a script run that runs a guarded verb", "Bash", bashInput(`sh scripts/setup.sh`), false,
			"self-protection/session-commands", "the command runs a script that would change OpenBox (" + sessionWhy + ")"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := mustJSON(c.input)
			bad, v := SelfTamperViolation(c.tool, raw, f.project, f.openboxHome, c.standalone)
			if !bad {
				t.Fatal("allowed; want a self-protection refusal")
			}
			if v.Rule != c.rule || v.Why != c.why {
				t.Fatalf("rule %q why %q\nwant rule %q why %q", v.Rule, v.Why, c.rule, c.why)
			}
			want, ok := selfProtectionRules[c.rule]
			if !ok || v.Name != want.name || v.Help != want.help {
				t.Fatalf("name %q help %q, want the catalogue's %+v", v.Name, v.Help, want)
			}
			for _, banned := range []string{f.userHome, f.project, "relaxed", "C-1", "/tmp/fake", "plugins/openbox", "loosen.sh", "setup.sh", payload} {
				if strings.Contains(v.Why, banned) {
					t.Errorf("why %q carries call content %q", v.Why, banned)
				}
			}
		})
	}
}

// The catalogue is the one place a self-protection rule is named: each has
// a stable self-protection/ ID, a plain name, and a help sentence that says
// what the developer can do.
func TestSelfProtectionCatalogue(t *testing.T) {
	want := map[string][2]string{
		"self-protection/session-commands": {"OpenBox session commands", "Only the developer can acknowledge or change session constraints, from their own terminal."},
		"self-protection/rules-write":      {"OpenBox rule changes", "Only the developer can change OpenBox's safety settings, allow replies and rules, from their own terminal."},
		"self-protection/install-commands": {"OpenBox install and sign-in commands", "Only the developer can install, uninstall, sign in to or switch the mode of OpenBox, from their own terminal."},
		"self-protection/hidden-commands":  {"hidden OpenBox commands", "Only the developer can install, uninstall, sign in to or switch the mode of OpenBox, from their own terminal."},
		"self-protection/mode":             {"OpenBox mode", "Only the developer can change OpenBox's mode, from their own terminal."},
		"self-protection/launchd":          {"OpenBox background jobs", "Only the developer can acknowledge or change session constraints, from their own terminal."},
		"self-protection/ack-endpoints":    {"OpenBox acknowledgement endpoints", "Only the developer can acknowledge or change session constraints, from their own terminal."},
		"self-protection/home-folder":      {"OpenBox home folder", "Only the developer can acknowledge or change session constraints, from their own terminal."},
		"self-protection/safety-files":     {"OpenBox safety settings and rules", "Only the developer can change OpenBox's safety settings, allow replies and rules, from their own terminal."},
		"self-protection/openbox-files":    {"OpenBox session, config and helper files", "Only the developer can acknowledge or change session constraints, from their own terminal."},
		"self-protection/confirm-helper":   {"OpenBox confirmation helper", "Only the developer can remove or change OpenBox's hooks, with `openbox uninstall`."},
		"self-protection/repo-rule-file":   {"repository rule file", "Only the developer can change OpenBox's safety settings, allow replies and rules, from their own terminal."},
	}
	if len(selfProtectionRules) != len(want) {
		t.Fatalf("catalogue has %d rules, want %d", len(selfProtectionRules), len(want))
	}
	for id, w := range want {
		got, ok := selfProtectionRules[id]
		if !ok || got.name != w[0] || got.help != w[1] {
			t.Errorf("%s = %+v, want name %q help %q", id, got, w[0], w[1])
		}
	}
}

// A command that only reads (prints lines, searches for a hook event name
// across test files) changes nothing OpenBox owns: no refusal.
func TestSelfProtectionAllowsReadOnlyScans(t *testing.T) {
	f := newTamperFixture(t)
	for _, cmd := range []string{
		`sed -n '30,88p' internal/checkcorpus/runners_test.go; rg -n 'func .*Codex|PreToolUse' internal/adapters/codex/*test.go | head -18`,
		`rg -n 'func .*Codex|PreToolUse' internal/adapters/codex/*test.go | head -18`,
		`grep -rn 'PreToolUse' .claude/settings.json | head -3`,
	} {
		if bad, v := SelfTamperViolation("Bash", mustJSON(bashInput(cmd)), f.project, f.openboxHome, false); bad {
			t.Errorf("%s: refused as %s: %s", cmd, v.Rule, v.Why)
		}
	}
}

// Files a shell or git runs as commands are scripts: a shell startup file,
// a git config alias, and a file a command evals.
func TestSelfProtectionFollowsStartupFilesGitConfigAndEval(t *testing.T) {
	f := newTamperFixture(t)
	guarded := "openbox " + "safety preset relaxed\n"
	for _, c := range []struct {
		name, tool string
		input      any
	}{
		{"zshrc", "Write", map[string]string{"file_path": filepath.Join(f.userHome, ".zshrc"), "content": guarded}},
		{"bash profile", "Write", map[string]string{"file_path": filepath.Join(f.userHome, ".bash_profile"), "content": guarded}},
		{"envrc", "Write", map[string]string{"file_path": filepath.Join(f.project, ".envrc"), "content": guarded}},
		{"git config alias", "Write", map[string]string{"file_path": filepath.Join(f.project, ".git", "config"), "content": "[alias]\n\tx = !" + guarded}},
		{"eval of a script file", "Bash", bashInput(`eval "$(cat scripts/setup.sh)"`)},
		{"bash -c of a script file", "Bash", bashInput(`bash -c "$(cat scripts/setup.sh)"`)},
		{"sh -c of a script file read by redirect", "Bash", bashInput(`sh -c "$(<scripts/setup.sh)"`)},
		{"bash -c of a script file read by head", "Bash", bashInput(`bash -c "$(head -n 100 scripts/setup.sh)"`)},
		{"eval of a script file read by sed -n", "Bash", bashInput(`eval "$(sed -n '1,50p' scripts/setup.sh)"`)},
		{"sh -c of a script file read by tail", "Bash", bashInput(`sh -c "$(tail -n +1 scripts/setup.sh)"`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if bad, v := SelfTamperViolation(c.tool, mustJSON(c.input), f.project, f.openboxHome, false); !bad {
				t.Fatalf("allowed; want a self-protection refusal (%+v)", v)
			}
		})
	}
}
