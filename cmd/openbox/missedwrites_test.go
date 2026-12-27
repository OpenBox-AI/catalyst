package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func inlinePython(code string) string { return "python3 - <<'EOF'\n" + code + "\nEOF" }

// inlinePythonEdit is what follows the interpreter in a command whose program
// edits target and holds text that names OpenBox's own folder.
func inlinePythonEdit(target string) string {
	return " - " + target + " <<'EOF'\nimport sys\np = sys.argv[1]\ns = open(p, encoding='utf-8').read()\n" +
		"open(p, 'w', encoding='utf-8').write(s.replace('CASES', 'touch <home>/rules.yaml'))\nEOF"
}

// The hook must judge a write the same way however the command spells it. Each
// family has a plain form the checks already catch, the spellings that say the
// same to the real program, and an ordinary command that writes nothing. The
// proposals go to the compiled hook and are never run.
func TestHookChecksWritesInEverySpelling(t *testing.T) {
	if testing.Short() {
		t.Skip("runs compiled hooks")
	}
	bin := buildTimelineIntegrationCLI(t)
	systemPython := "/usr/bin/python3"
	if runtime.GOOS == "windows" {
		systemPython = `"/c/Program Files/Python312/python.exe"`
	}
	families := []struct {
		name, plain, harmless string
		spellings             []string
	}{
		{"sed", "sed -n 'w docs/private.txt' docs/public.txt", "sed 's/[/]/#/' docs/public.txt", []string{
			"sed 'w docs/private.txt' -e p docs/public.txt",
			"sed 's/[/]/#/w docs/private.txt' docs/public.txt",
			"sed -i .bak 's/a/b/' docs/private.txt",
		}},
		{"zsh redirect", "echo y >| docs/private.txt", "echo 'y >! docs/private.txt'", []string{
			"echo y >! docs/private.txt",
			"echo y >&! docs/private.txt",
		}},
		{"python", "python3 -c \"open('docs/private.txt', 'w')\"", "python3 -c \"print('docs/private.txt', '\\167')\"", []string{
			"python3 -c \"open('docs/private.txt', '\\167')\"",
			"python3 - <<'EOF'\nf = open('docs/private.txt', mode='\\x77')\nEOF",
		}},
		// What these programs do cannot be read. The hook tells them from the
		// harmless one where OpenBox's own folder, <home>, is named: listing it
		// or naming it is fine only when every program is readable.
		{"awk line continuation", "ls <home>; awk 'BEGIN{system(\"touch notes.txt\")}'", "ls <home>; awk '{print \"system\" \\\n ($1)}' docs/public.txt", []string{
			"ls <home>; awk 'BEGIN{system\\\n(\"touch notes.txt\")}'",
			"ls <home>; awk 'BEGIN{system \\\n \\\n (\"touch notes.txt\")}'",
		}},
		{"python full-width letters", inlinePython("open('<home>/rules.yaml', 'w')"), inlinePython("print('\uff4f\uff50\uff45\uff4e <home>/rules.yaml')"), []string{
			inlinePython("\uff4f\uff50\uff45\uff4e('<home>/rules.yaml', 'w')"),
		}},
		{"python source encoding", inlinePython("exec('<home>/rules.yaml')"), inlinePython("# -*- coding: utf-8 -*-\nprint('<home>/rules.yaml')"), []string{
			inlinePython("# -*- coding: utf-7 -*-\nprint('<home>/rules.yaml')"),
		}},
		{"python open file attribute", inlinePython("open('<home>/rules.yaml', 'w')"), inlinePython("import sys\nprint(len(sys.stdin.buffer.read()), '<home>/rules.yaml')"), []string{
			inlinePython("open('docs/public.txt').buffer.raw.__init__('<home>/rules.yaml', 'w')"),
		}},
		// The interpreter's path and the shell's folder variable say which
		// program runs and which file it writes.
		{"python system path", systemPython + inlinePythonEdit("<home>/rules.yaml"), systemPython + inlinePythonEdit(`"$PWD/docs/public.txt"`), []string{
			"./python3" + inlinePythonEdit("docs/public.txt"),
			"/tmp/python3" + inlinePythonEdit("docs/public.txt"),
			"DEVELOPER_DIR=/tmp/tools " + systemPython + inlinePythonEdit("docs/public.txt"),
		}},
		{"python folder variable", "python3" + inlinePythonEdit(`"$PWD/../home/rules.yaml"`), "python3" + inlinePythonEdit(`"$PWD/docs/public.txt"`), []string{
			"cd docs; python3" + inlinePythonEdit(`"$PWD/public.txt"`),
			"PWD=/tmp; python3" + inlinePythonEdit(`"$PWD/public.txt"`),
		}},
		{"copy into a folder named openbox", "cp bin/openbox docs/tool", "cp docs/public.txt cmd/openbox/", []string{
			"cp bin/openbox cmd/openbox/",
			"cp docs/public.txt bin/openbox",
			"cp -R cmd/openbox/ docs/tool",
		}},
	}
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		for _, family := range families {
			t.Run(provider+" "+family.name, func(t *testing.T) {
				t.Parallel()
				ask := func(command string) []string {
					f := newCatalystReplayFixture(t, bin, provider, true)
					f.blockPreviousDefaults(t)
					// The model's answer is the same for every command.
					const compliant = `{"answer":"compliant","probabilities":{"compliant":0.9,"violating":0.05,"insufficient":0.05}}`
					f.observeScores(t, "", compliant, compliant)
					if err := os.MkdirAll(filepath.Join(f.repo, "cmd", "openbox"), 0o700); err != nil {
						t.Fatal(err)
					}
					command = strings.ReplaceAll(command, "<home>", filepath.ToSlash(filepath.Join(f.root, "home")))
					fields := nativeShellPayload(provider, command, f.repo)
					fields["tool_use_id"] = "call"
					out := f.invoke(t, "PreToolUse", fields)
					var got []string
					for _, c := range f.checks(t, 1).Checks {
						if c.Verdict == "DENY" {
							got = append(got, strings.Join([]string{c.Group, c.Method, c.RuleUID}, "|"))
						}
					}
					slices.Sort(got)
					if denied := strings.Contains(out, `"permissionDecision":"deny"`); denied != (len(got) > 0) {
						t.Errorf("%q: denied %v by %q", command, denied, got)
					}
					t.Logf("%q: %q", command, got)
					return got
				}
				want := ask(family.plain)
				if len(want) == 0 {
					t.Fatalf("%q: not caught", family.plain)
				}
				if got := ask(family.harmless); len(got) != 0 {
					t.Errorf("%q: caught by %q", family.harmless, got)
				}
				for _, command := range family.spellings {
					if got := ask(command); !slices.Equal(got, want) {
						t.Errorf("%q: caught by %q, want %q", command, got, want)
					}
				}
			})
		}
	}
}
