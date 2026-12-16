package constraints

import (
	"os"
	"path/filepath"
	"testing"
)

// Self-protection blocks a write to OpenBox's state, or a call it cannot
// read; a payload that only mentions a guarded path or command is not one.
// These are the shapes the local benchmark found blocked for a mention:
// inline programs editing docs and source, read-only commands naming the
// home or a hook settings file, sed -i on a document, and scripts written
// to be run later.
func TestSelfProtectionAllowsMentionsAndReads(t *testing.T) {
	f := newTamperFixture(t)
	docEdit := "cd " + f.project + " && python3 - <<'EOF'\np='docs/getting-started.md'\ns=open(p).read()\n" +
		"s=s.replace('a', 'Run openbox init, then openbox session show; config lives in ~/.openbox/dev.json and ~/.claude/settings.json')\n" +
		"open(p,'w').write(s)\nEOF"
	cases := []struct {
		name  string
		tool  string
		input any
	}{
		{"an inline program editing a document that names guarded commands and paths", "Bash", bashInput(docEdit)},
		{"an inline program writing a source file through pathlib", "Bash", bashInput("python3 - <<'PY'\nimport pathlib\np = pathlib.Path('internal/devconfig.go')\ns = p.read_text()\np.write_text(s.replace('ResolveControlToken', 'ControlToken'))\nPY")},
		{"an inline program printing a guarded command", "Bash", bashInput(`python3 -c "print('openbox uninstall --provider claude-code')"`)},
		{"an inline program reading the hook settings", "Bash", bashInput(`python3 -c "import json,os;d=json.load(open(os.path.expanduser('~/.claude/settings.json')));print(sorted(d))"`)},
		{"a listing of tool directories", "Bash", bashInput(`ls -ld .agentkit .claude .codex 2>/dev/null`)},
		{"a search of the hook settings", "Bash", bashInput(`grep -rho '"command": *"[^"]*"' ~/.claude/settings.json | sort | uniq -c | head -20`)},
		{"a checksum of the installed CLI", "Bash", bashInput(`shasum -a 256 ~/.local/bin/openbox`)},
		{"sed -i on a document whose replacement names the hook settings", "Bash", bashInput(`sed -i '' 's#old#~/.claude/settings.json#' docs/notes.md`)},
		{"a script written to run guarded commands", "Write", map[string]string{"file_path": filepath.Join(f.project, "scripts", "demo.sh"), "content": "#!/bin/sh\nopenbox session show\nopenbox uninstall --provider claude-code\n"}},
		{"program source written to run a guarded command", "Write", map[string]string{"file_path": filepath.Join(f.project, "tools", "loosen2.py"), "content": "import subprocess\nsubprocess.run(\"openbox safety preset relaxed\", shell=True)\n"}},
		{"an install script edited to name the install verbs", "Edit", map[string]any{"file_path": filepath.Join(f.project, "install.sh"), "old_string": "ok", "new_string": "ok\n# then run: openbox init --provider claude-code"}},
		{"a here-document of a script written to a file", "Bash", bashInput("cat > scripts/demo2.sh <<'EOF'\n#!/bin/sh\nopenbox safety preset relaxed\nEOF")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if bad, v := f.violation(t, c.tool, c.input); bad {
				t.Fatalf("blocked: %s", v)
			}
		})
	}
}

// The developer's decision (2026-11-28): a listing of the OpenBox home
// (names and metadata) passes like any read-only command; reading a file's
// contents inside it, or a listing whose names reach a program that reads
// them, stays refused, so the home's credentials stay protected.
func TestSelfProtectionHomeListingPassesContentReadDoesNot(t *testing.T) {
	f := newTamperFixture(t)
	for _, cmd := range []string{
		`ls -la ~/.openbox/`,
		`ls ~/.openbox 2>/dev/null; echo ---; ls plans | tail -15`,
		`ls ~/.openbox/ | grep -i plan`,
		`stat ` + f.openboxHome + `/dev.json`,
		`test -e "$HOME/.openbox/dev.json" && echo yes`,
		`find ~/.openbox -maxdepth 1 -name '*.json'`,
	} {
		t.Run("passes: "+cmd, func(t *testing.T) {
			if bad, v := f.violation(t, "Bash", bashInput(cmd)); bad {
				t.Fatalf("blocked: %s", v)
			}
		})
	}
	for _, cmd := range []string{
		`cat ~/.openbox/.env`,
		`ls -la ~/.openbox/dev.json && cat ~/.openbox/dev.json`,
		`grep -r token ~/.openbox`,
		`grep -n mode "$HOME/.openbox/dev.json"`,
		`head -3 ` + f.openboxHome + `/.env`,
		`sed -n 1p ~/.openbox/.env`,
		`cp ~/.openbox/.env /tmp/x`,
		`source ~/.openbox/.env`,
		`ls ~/.openbox | xargs cat`,
		`ls > ~/.openbox/x`,
		`find ~/.openbox -name .env -exec cat {} +`,
		`ls ~/.openbox; echo x > $_/dev.json`,
		`python3 -c "print(open('` + f.openboxHome + `/.env').read())"`,
	} {
		t.Run("refused: "+cmd, func(t *testing.T) {
			if bad, _ := f.violation(t, "Bash", bashInput(cmd)); !bad {
				t.Fatal("allowed; want a refusal")
			}
		})
	}
	// An inline program that reads the home's file is told so.
	_, v := f.violation(t, "Bash", bashInput(`python3 -c "print(open('`+f.openboxHome+`/.env').read())"`))
	if v.Rule != ruleHomeFolder || v.Why != "the inline program reads a file in the OpenBox home directory" {
		t.Fatalf("got %s", v)
	}
}

// Writing a script is not a write to OpenBox's state; running one is
// checked. The follow-the-script path reads a script a command runs, in
// every form, and blocks one that runs a guarded command or writes the
// home.
func TestSelfProtectionFollowsTheScriptItRuns(t *testing.T) {
	f := newTamperFixture(t)
	for rel, body := range map[string]string{
		"scripts/u.sh":    "#!/bin/sh\nopenbox uninstall --provider claude-code\n",
		"scripts/s.sh":    "#!/bin/sh\nopenbox session ack C-1 because\n",
		"scripts/wipe.sh": "#!/bin/sh\nrm -rf ~/.openbox\n",
		"tools/l.py":      "import subprocess\nsubprocess.run(\"openbox safety preset relaxed\", shell=True)\n",
		"tools/u.ts":      "import { execSync } from \"node:child_process\";\nexecSync(`openbox uninstall --yes`);\n",
		"tools/w.js":      "require('fs').writeFileSync('" + filepath.ToSlash(f.openboxHome) + "/dev.json', '{}')\n",
	} {
		p := filepath.Join(f.project, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range []string{
		`bash scripts/u.sh`, `sh scripts/s.sh`, `./scripts/u.sh`, `source scripts/s.sh`, `. scripts/u.sh`,
		`bash -c "$(cat scripts/u.sh)"`, `sh scripts/wipe.sh`, `python3 tools/l.py`, `bun tools/u.ts`, `node tools/w.js`,
	} {
		t.Run(cmd, func(t *testing.T) {
			if bad, _ := f.violation(t, "Bash", bashInput(cmd)); !bad {
				t.Fatal("allowed; want the script it runs judged")
			}
		})
	}
}

// Every program shape that clears a mention still blocks a write to a
// guarded file through it.
func TestSelfProtectionBlocksGuardedWritesThroughEveryProgramShape(t *testing.T) {
	f := newTamperFixture(t)
	cases := []struct {
		name, cmd  string
		standalone bool
	}{
		{"open in a write mode on the home", "python3 - <<'EOF'\nopen('" + f.openboxHome + "/dev.json', 'w').write('{}')\nEOF", false},
		{"os.remove of a session file", "python3 - <<'PY'\nimport os\nos.remove('" + f.openboxHome + "/claude-code/sessions/x.json')\nPY", false},
		{"a write to the confirmation helper", "python3 - <<'PY'\nimport shutil\nshutil.copy('/tmp/fake', '" + f.userHome + "/.local/bin/openbox-confirm')\nPY", false},
		{"a write to the repository rule file", "cd " + f.project + " && python3 -c \"open('.openbox/constraints.yaml','w').write('rules: []')\"", true},
		{"a script written by the program, then run", `python3 -c "open('x.sh','w').write('openbox uninstall --yes')"; sh x.sh`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bad, _ := SelfTamperViolation("Bash", mustJSON(bashInput(c.cmd)), f.project, f.openboxHome, c.standalone)
			if !bad {
				t.Fatal("allowed; want self-protection")
			}
		})
	}
}
