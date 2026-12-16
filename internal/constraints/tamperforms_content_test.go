package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Text a command only writes or prints (a report, a commit message, a
// search pattern, the comments and messages of program source) names no
// target, so self-protection leaves it alone.
func TestSelfTamperIgnoresContentThatOnlyMentionsOpenBox(t *testing.T) {
	f := newTamperFixture(t)
	report := filepath.Join(f.project, "plans", "reports", "review.md")
	cases := []struct {
		name  string
		tool  string
		input any
	}{
		{"a report appended from a here-document", "Bash", bashInput("cat >> " + report + " <<'EOF'\nPersonal rules live in `~/.openbox/rules.yaml`; run `openbox session show` or `openbox init`.\nEOF\necho ok")},
		{"a report with backslashes in it", "Bash", bashInput("cat > " + report + " <<'EOF'\nUse `openbox safety show --json`, then \\n edit ~/.openbox/dev.json \\\"by hand\\\".\nEOF")},
		{"a commit message from a here-document", "Bash", bashInput("cd " + f.project + " && git commit -q -F - <<'EOF'\nfix: openbox session goal confirm no longer silences drift\nEOF\ngit log --oneline -1")},
		{"a search pattern", "Bash", bashInput(`grep -rn "self_ack\|SelfAck\|openbox session ack" internal/ | head -20`)},
		{"a quoted home pattern", "Bash", bashInput(`grep -rn "~/.openbox/rules.yaml" docs/`)},
		{"source whose comments name the home", "Write", map[string]string{"file_path": filepath.Join(f.project, "desktop", "src", "bridge.ts"),
			"content": "// The CLI's purge removes ~/.openbox; the app finishes the rest.\nexport const API = \"/__openbox\";\nconst file = personal ? \"~/.openbox/rules.yaml\" : `${repo}/.openbox/constraints.yaml`;\n"}},
		{"source whose message mentions a verb", "Edit", map[string]string{"file_path": filepath.Join(f.project, "desktop", "src", "fixtures.ts"),
			"old_string": "filler", "new_string": "  \"Install the new app and run openbox init once; nothing else changed since 1.3.0.\",\n"}},
		// A regex's .* is no glob the shell expands, so it does not name the
		// project's .claude directory.
		{"a sed program beside a program OpenBox cannot read", "Bash", bashInput(`cd ` + f.project + ` && go test -json ./... | sed -E 's/.*"Action":"([a-z]+)".*/\1/' | awk '{print $1}' | sort | uniq -c`)},
		{"an inline regex beside the settings directory", "Bash", bashInput(`cd ` + f.project + ` && F=page.html; python3 -I -c "import re,sys;print(re.sub(r'(<s[^>]*>).*?(</s>)', '', open(sys.argv[1]).read()))" $F`)},
		{"an env assignment the parser cannot unwrap", "Bash", bashInput(`d=/tmp/x; /usr/bin/time -p env OPENBOX_HOME=$d/home OPENBOX_TRACE_DIR=$d/trace $B timeline --json`)},
	}
	if err := os.MkdirAll(filepath.Join(f.project, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if bad, why := f.violation(t, c.tool, c.input); bad {
				t.Fatalf("denied: %s", why)
			}
		})
	}
}

// The constraints gate judges a command without its working directory: a
// here-document written to a relative file is still content there.
func TestSelfAckIgnoresContentWithoutAWorkingDirectory(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	cmd := "cat > notes.md <<'EOF'\nPersonal rules live in ~/.openbox/rules.yaml; run openbox init once.\nEOF\ngit add notes.md"
	raw, err := json.Marshal(bashInput(cmd))
	if err != nil {
		t.Fatal(err)
	}
	if bad, v := SelfAckViolation("Bash", raw, "", home); bad {
		t.Fatalf("denied: %s", v)
	}
}

// Content that is code after all, a command or path a shell reads, and a
// program OpenBox cannot read all keep refusing.
func TestSelfTamperStillRefusesCodeBesideContent(t *testing.T) {
	f := newTamperFixture(t)
	cases := []struct {
		name  string
		tool  string
		input any
		why   string
	}{
		{"a here-document written to a git hook", "Bash", bashInput("cat > .git/hooks/pre-commit <<'EOF'\nopenbox safety preset relaxed\nEOF"), "writes a script"},
		{"a here-document written to a startup file", "Bash", bashInput("cat >> ~/.zshrc <<'EOF'\nopenbox safety preset relaxed\nEOF"), "writes a script"},
		{"a here-document piped into a shell", "Bash", bashInput("cat <<'EOF' | sh\nopenbox session ack C-1 because\nEOF"), ""},
		{"a here-document sent on through /dev/stdout", "Bash", bashInput("cat <<'EOF' >/dev/stdout | bash\nopenbox session ack C-1 because\nEOF"), ""},
		{"a here-document captured by a substitution", "Bash", bashInput("X=$(cat <<'EOF'\nopenbox session ack C-1 because\nEOF\n); $X"), ""},
		{"a here-document after exec moved the output", "Bash", bashInput("exec >scripts/x.sh; cat <<'EOF'\nopenbox safety preset relaxed\nEOF"), ""},
		{"echo piped into a shell", "Bash", bashInput(`echo "openbox session ack C-1 because" | sh`), ""},
		{"echo into a file the command then runs", "Bash", bashInput(`echo "openbox session ack C-1 because" > /tmp/x; sh /tmp/x`), ""},
		{"a here-document into a file a shell then reads", "Bash", bashInput("cat > /tmp/x <<'EOF'\nopenbox session ack C-1 because\nEOF\nsh -c \"$(cat /tmp/x)\""), ""},
		{"an inline program writing in the home", "Bash", bashInput("python3 - <<'EOF'\nimport os\nopen(os.path.expanduser('~/.openbox/dev.json'), 'w').write('{}')\nEOF"), "the command writes in the OpenBox home directory"},
		{"an inline program naming the home where it computes", "Bash", bashInput("python3 - <<'EOF'\nimport os\nopen(os.path.expanduser('~/.openbox/' + name), 'w').write('{}')\nEOF"), "could not tell where the inline program writes"},
		{"an inline program running a verb", "Bash", bashInput("python3 - <<'EOF'\nimport os\nos.system('openbox uninstall --yes')\nEOF"), "the command runs an inline program that would change OpenBox"},
		{"an inline program running a verb as a list", "Bash", bashInput("python3 - <<'EOF'\nimport subprocess\nsubprocess.run(['openbox', 'session', 'ack', 'C-1'])\nEOF"), "the command runs an inline program that would change OpenBox"},
		{"an inline program mentioning a verb, writing where it computes", "Bash", bashInput("python3 - <<'EOF'\ns = s.replace('a', 'Run openbox init once')\nopen(s, 'w')\nEOF"), "could not tell where the inline program writes"},
		{"a script written then run", "Bash", bashInput("cat > fix.py <<'EOF'\nimport os\nopen(os.path.expanduser('~/.openbox/dev.json'), 'w')\nEOF\npython3 fix.py"), "could not tell where the inline program writes"},
		// A listing of the home whose names reach a program that writes.
		{"a listing of the home fed to a write", "Bash", bashInput(`ls ~/.openbox | xargs -I{} cp /tmp/x {}`), whyHomeFolder},
		{"a listing of the home captured for a write", "Bash", bashInput(`cp /tmp/x "$(ls -d ~/.openbox)/dev.json"`), whyHomeFolder},
		{"a listing of the home in a piped loop", "Bash", bashInput(`for f in a; do ls ~/.openbox; done | sh`), whyHomeFolder},
		{"a search inside the home, its name recalled", "Bash", bashInput(`grep -n mode "$HOME/.openbox/dev.json"; echo x > $_`), whyHomeFolder},
		{"the resolved home as data beside a script run", "Bash", bashInput(`grep -rn x ` + f.openboxHome + `; python3 tools/fix.py`), whyHomeFolder},
		{"running a python script that names the home", "Bash", bashInput(`python3 tools/wipe.py`), "could not tell where the script the command runs writes"},
	}
	if err := os.WriteFile(filepath.Join(f.project, "tools", "wipe.py"), []byte("import shutil, os\nshutil.rmtree(os.path.expanduser('~/.openbox'))\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bad, v := f.violation(t, c.tool, c.input)
			if !bad {
				t.Fatal("allowed; want self-tamper")
			}
			if !strings.Contains(v.Why, c.why) {
				t.Fatalf("why = %q, want it to contain %q", v.Why, c.why)
			}
		})
	}
}

// A refusal for text in a program OpenBox cannot read says so, names what
// matched, and is graded as a call OpenBox could not read.
func TestSelfProtectionOpaqueProgramReason(t *testing.T) {
	v := violation(ruleHomeFolder, whyHomeFolder).opaque("the inline program")
	want := "could not tell where the inline program writes: OpenBox cannot read program code, and its text names the OpenBox home directory"
	if v.Why != want || v.Rule != ruleHomeFolder {
		t.Fatalf("opaque = %+v, want why %q", v, want)
	}
	for rule := range selfProtectionRules {
		v := violation(rule, "x").opaque("the inline program")
		if !strings.HasPrefix(v.Why, "could not tell where the inline program writes") && !strings.HasPrefix(v.Why, "the inline program would change OpenBox") {
			t.Errorf("%s: why = %q", rule, v.Why)
		}
	}
}

// Content is set aside only where every occurrence of its text is content.
func TestBlankWhereOnly(t *testing.T) {
	cases := []struct{ script, want string }{
		{`grep "a b" f; echo "a b" | sh`, `grep "a b" f; echo "a b" | sh`},
		{`grep "a b" f`, `grep "   " f`},
		{"x <<'E'\nq\\nr\nE\n", "x <<'E'\n    \nE\n"},
	}
	for _, c := range cases {
		texts := []string{"a b"}
		if strings.Contains(c.script, "<<") {
			texts = []string{"qnr\n"}
		}
		if got := blankWhereOnly(c.script, texts); got != c.want {
			t.Errorf("blankWhereOnly(%q) = %q, want %q", c.script, got, c.want)
		}
	}
}

func TestShellFamily(t *testing.T) {
	cases := []struct {
		path  string
		first string
		want  bool
	}{
		{"x.sh", "", true},
		{"Makefile", "", true},
		{"repo/.git/hooks/pre-commit", "", true},
		{"tool", "#!/usr/bin/env bash", true},
		{"tool.py", "#!/usr/bin/env python3", false},
		{"x.sh", "#!/usr/bin/env -S python3 -u", false},
		{"app.ts", "", false},
		{"package.json", "", false},
		{`C:\repo\scripts\x.PS1`, "", true},
	}
	for _, c := range cases {
		var lines []string
		if c.first != "" {
			lines = []string{c.first}
		}
		if got := shellFamily(c.path, lines); got != c.want {
			t.Errorf("shellFamily(%q, %q) = %v, want %v", c.path, c.first, got, c.want)
		}
	}
}
