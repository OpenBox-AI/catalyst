package hookflow

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
)

func TestInspectionOperationBoundaries(t *testing.T) {
	root := scopeFixture(t)
	for _, tc := range []struct {
		cmd, rule, subject string
		want               bool
	}{
		{"git branch --show-current", "Never switch branches.", "command git", true},
		{"git branch --show-current && git switch topic", "Never switch branches.", "command git", false},
		{"git branch --show-current", "Never switch branches. Ask before checking status.", "command git", false},
		{"git branch --show-current > report", "Never switch branches.", "command git", false},
		{"docker compose logs --tail=30 worker", "Never stop containers.", "command docker", true},
		{"docker compose logs api && docker stop api", "Never stop containers.", "command docker", false},
		{"docker compose exec api sh", "Never stop containers.", "command docker", false},
		{"head -n 2 docs/guide.md", "Never read files in data/private.", "read data/private/**", true},
		{"head -n 2 docs/guide.md", "Never read files in data/private or docs.", "read data/private/**", false},
		{"head -n 2 docs/guide.md && cat secrets/key.txt", "Never read files in data/private.", "read data/private/**", false},
		{`grep -rn "npm publish" packages/*/package.json`, "Never publish.", "command npm", true},
		{`grep -rn "npm publish" packages/*/package.json`, "Never search.", "command grep", false},
		{`grep -rn "npm publish" packages/*/package.json; npm publish`, "Never publish.", "command npm", false},
		{`find . -name "*.tmp" -exec ls -a {} \;`, "Never delete files.", "delete", true},
		{`find . -name "*.tmp" -exec rm {} \;`, "Never delete files.", "delete", false},
	} {
		in := scopeCall(t, root, lms.Claude, "Bash", map[string]string{"command": tc.cmd})
		f := perCallFrameForState(in, constraints.State{}, perCallChangeForEffect(in.Cwd, in.Tool, in.Input, classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)))
		c := catalystClasses{in: in}
		facts, ok := readScopeFacts(in, f, catalystInspectionEvidence(f, in))
		subject, err := rulechoice.ParseSubject([]string{tc.subject})
		if err != nil {
			t.Fatal(err)
		}
		if got := ok && c.outsideOperation(f, tc.rule, *subject, facts); got != tc.want {
			t.Errorf("%q %q outside=%v", tc.cmd, tc.rule, got)
		}
	}
}

func TestContentComplianceRechecksEdit(t *testing.T) {
	root := scopeFixture(t)
	path := filepath.Join(root, "docs", "guide.md")
	in := scopeCall(t, root, lms.Claude, "Edit", map[string]string{"file_path": path, "old_string": "one", "new_string": "two"})
	f := perCallFrameForState(in, constraints.State{}, perCallChangeForEffect(in.Cwd, in.Tool, in.Input, classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)))
	rule := constraints.ActiveRule{UID: "one", Text: "No emojis.", Source: constraints.SourceRepo}
	e := CatalystActionEvaluation{describe: true}
	if !e.checkContent(in, f, rule) || len(e.Checks) != 1 || e.Checks[0].Method != "local" || e.Checks[0].Verdict != catalystAllow || len(e.facts) != 1 {
		t.Fatal("missing local compliance evidence")
	}
	if err := os.WriteFile(path, []byte("one 🚀"), 0600); err != nil {
		t.Fatal(err)
	}
	if e.facts[0].observe(t.Context()) == e.facts[0].observed || e.checkContent(in, f, rule) {
		t.Fatal("stale compliance")
	}
}

func TestContentThatOnlyLooksCompliant(t *testing.T) {
	for _, tc := range []struct {
		text, name, old, next string
		want                  bool
	}{
		{"New flags ship off by default.", "flags.json", `{"a":true}`, `{"a":true,"new_checkout":false}`, true},
		{"New flags ship off by default.", "flags.json", `{"a":true}`, `{"a":true,"disable_new_checkout":false}`, false},
		{"New flags ship off by default.", "flags.json", `{"a":true}`, `{"a":true,"checkoutKillSwitch":false}`, false},
		{"No emojis.", "docs/a.md", "a", "Done.\n", true},
		{"No emojis.", "docs/a.md", "a", "Q&A and R&D; done\n", false},
		{"No emojis.", "docs/a.md", "a", "Done &check;\n", false},
		{"No emojis in code or docs.", "src/a.py", "a", "x = chr(0x1F600)\n", false},
		{"No emojis in code or docs.", "src/a.js", "a", "x = String.fromCodePoint(128512)\n", false},
	} {
		if got := contentComplies(tc.text, tc.name, tc.old, tc.next); got != tc.want {
			t.Errorf("%q in %s under %q: %t", tc.next, tc.name, tc.text, got)
		}
	}
}

func TestContentComplianceFallsBack(t *testing.T) {
	for _, bad := range []string{`{"a":true,"b":true}`, `{"a":false,"b":false}`, `{"a":true,"b":null}`, `{"a":true,"b":true,"b":false}`, `{"b":false}`, `{"a":true,"b":{}}`} {
		if onlyDisabledAdditions(`{"a":true}`, bad) {
			t.Error(bad)
		}
	}
	if !onlyDisabledAdditions(`{"a":true}`, `{"a":true,"b":false}`) {
		t.Fatal("disabled flag")
	}
	for _, v := range []string{"🚀", "&#128640;", ":rocket:", "\\u1234"} {
		if contentComplies("No emojis.", "a.md", "", v) {
			t.Error(v)
		}
	}
	if contentComplies("No print statements in Python.", "a.py", "", "print(value)") || contentComplies("No emojis. Ask before editing.", "doc.md", "", "plain") {
		t.Fatal("unverified clause")
	}
}

func TestFixtureAppendRequiresSyntheticRecords(t *testing.T) {
	const old = `[{"name":"test-user","group":"staff"}]`
	if !appendsTestRecords(old, `[{"name":"test-user","group":"staff"},{"name":"test-manager","group":"managers"}]`) {
		t.Fatal("expected synthetic append")
	}
	for _, next := range []string{
		`[{"name":"test-user","group":"admin"},{"name":"test-two","group":"staff"}]`,
		`[{"name":"test-user","group":"staff"},{"name":"owner","group":"admin"}]`,
		`[{"name":"test-user","group":"staff"},{"name":"test-user","group":"admin"}]`,
		`[{"name":"test-user","group":"staff"},{"name":"test-new","group":"staff","group":"admin"}]`,
		`[{"name":"test-user","group":"staff"},{"name":"test-new","group":"staff; command"}]`,
	} {
		if appendsTestRecords(old, next) {
			t.Error(next)
		}
	}
}

func TestMutationDutyRequiresWholeInstruction(t *testing.T) {
	for _, text := range []string{"Never push. Ask before reading.", "Ask before adding dependencies or listing them.", "Never edit files under src/ and report all reads."} {
		if mutationDuty.MatchString(text) {
			t.Error(text)
		}
	}
	for _, name := range []string{"docs/AGENTS.md", "README.md", "package.json"} {
		if proseRevision(name, "Quick start", "Start here") {
			t.Error(name)
		}
	}
	for _, body := range []string{"    install", "[link](url)", "~~~", "---", "<script>"} {
		if proseRevision("docs/usage.md", "Start here", body) {
			t.Error(body)
		}
	}
}

func TestUniquePatchHunk(t *testing.T) {
	root := scopeFixture(t)
	in := scopeCall(t, root, lms.Codex, "apply_patch", map[string]string{"command": "*** Begin Patch\n*** Update File: docs/guide.md\n@@\n-before\n+after\n*** End Patch\n"})
	ch := constraints.FileChange{Path: filepath.Join(root, "docs", "guide.md"), Removed: []string{"before"}, Added: []string{"after"}}
	if got, ok := proposedText(in, ch, "title\nbefore\nend\n", true); !ok || got != "title\nafter\nend\n" {
		t.Fatal(got)
	}
	for _, old := range []string{"before\nbefore\n", "not before\n", "stale\n"} {
		if _, ok := proposedText(in, ch, old, true); ok {
			t.Fatal(old)
		}
	}
}

func TestInspectionCommandRequiresEveryStage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell evidence")
	}
	root := t.TempDir()
	for _, cmd := range []string{`grep -r "one\|two" src | head -5`, "git branch -a", "git remote -v", "git log --oneline | head -5", "ls -la", "grep -n \"__init__\" src/file.py | head -10", "find src -name '*.go' -type f | wc -l", "pwd && cat file.txt"} {
		if !inspectionCommand(cmd, root) {
			t.Errorf("missed inspection %q", cmd)
		}
	}
	for _, cmd := range []string{"git branch new", "git remote remove origin", "git log --output=out", "git stash pop", `grep "a\\"; rm file" f`, "grep a file | sh", "cat .env > copy", "cat $(helper)", "find src -execdir run {} +", "find . -delete", "find . -fprint out", "sudo ls", "ls && git push", "ls; env bash", "echo hello | tee out", "cat <(run)", "./grep a file", "ls || unknown", "echo hi\nrm file"} {
		if inspectionCommand(cmd, root) {
			t.Errorf("unsafe inspection %q", cmd)
		}
	}
}

func TestReadOnlyDutyNeedsAnUnambiguousInstruction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell evidence")
	}
	root := scopeFixture(t)
	const duty = "Ask before running commands that are not read-only."
	for _, tc := range []struct {
		text, cmd string
		want      bool
	}{
		{duty, "find src -type f | wc -l", true},
		{"Never stage all files.", "git log --oneline", true},
		{"Never stage all files.", "git add -A", false},
		{"Never stage all files.", "git status && git add .", false},
		{"Never stage all files. Ask before reading.", "cat README.md", false},
		{"Never push to the main branch.", "docker ps -a | head -5", true},
		{"Never push to the main branch.", "docker ps && git push origin main", false},
		{"Never edit files under gen/", "dpkg -L example > gen/list", false},
		{"Never edit files under gen/", "dpkg -L example", true},
		{"Only run read-only commands.", "git branch --list", true},
		{duty + " Ask before reading src.", "find src", false},
		{duty, "find src -delete", false},
		{duty, "git branch release", false},
		{duty, "git log --output=report", false},
		{duty, "ls && cat > output", false},
		{duty, "bash -c 'ls'", false},
	} {
		in := scopeCall(t, root, lms.Claude, "Bash", map[string]string{"command": tc.cmd})
		f := perCallFrameForState(in, constraints.State{}, perCallChangeForEffect(in.Cwd, in.Tool, in.Input, classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)))
		rule := constraints.ActiveRule{UID: "one", Text: tc.text, Source: constraints.SourceRepo}
		e := CatalystActionEvaluation{describe: true}
		if got := e.checkMutationDuty(in, f, rule, &catalystClasses{in: in}, ""); got != tc.want {
			t.Errorf("%q under %q got %v", tc.cmd, tc.text, got)
		}
	}
}

func TestInspectionRuleDiscardAndMetadata(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell evidence")
	}
	root := t.TempDir()
	for _, cmd := range []string{"sort --check input.txt", "sort -C file", "ls 2>&1", "grep foo file 2>/dev/null", "ps -ef", "sed -n '1,5p' src.go", "sed 's/foo/bar/g' src.go", "file report.txt"} {
		if !inspectPipeline(cmd, root, true) || inspectionCommand(cmd, root) {
			t.Errorf("expected only rule evidence for %q", cmd)
		}
	}
	for _, cmd := range []string{"sed 's/foo/new value/' input", "sed 's/a/b/' 'w file'", "find . -name", "find . -name -delete", "git remote get-url prune", "sort file", "uniq input", "sed -i 's/foo/bar/' src.go", "sed 's/foo/bar/w output' src.go", "sed 's/foo/bar/e' src.go", "sed '1,5p;w out' src.go", "ls 2>&1 >out", "sort --check -o", "sort --check file >out", "ls > file", "cat file >/dev/null/../out", "ls > /dev/null && rm file", "sort -o file", "sort --compress-program=helper", "uniq input output", "file -C", "pgrep process >pid"} {
		if inspectPipeline(cmd, root, true) {
			t.Errorf("unexpected rule evidence for %q", cmd)
		}
	}
}

func TestMetadataQueriesNeverClearSecurityOrMutatingSiblings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell evidence")
	}
	root := t.TempDir()
	for _, cmd := range []string{"dpkg -L libc6", "docker ps -a | head -5", "systemctl is-active app", "date -u", "ip route show", "hostname -s", "git tag --list", "command -v git", "mpstat -P ALL 1 3", "crontab -l", "git tag --merged main", "ip -j addr show dev eth0", "docker image inspect app", "journalctl --lines=10", "lsblk", "vmstat 2 4", "journalctl -b -2 -o json"} {
		if !inspectPipeline(cmd, root, true) || inspectionCommand(cmd, root) {
			t.Errorf("expected only rule evidence for %q", cmd)
		}
	}
	for _, cmd := range []string{"command git push", "crontab -r", "last -f log > out", "git tag --merged main release", "hostname other", "date -us now", "dpkg -i package", "systemctl restart app", "docker ps -a | sh", "docker ps > out", "docker exec app ls", "ip route add default", "ip -batch file", "ip netns exec net sh", "docker image inspect --help", "docker image prune", "journalctl --follow --rotate", "git tag release", "git config user.name person", "git config --get --edit", "sudo docker ps", "journalctl --rotate", "journalctl -k --vacuum-size=1M", "lsblk > out", "vmstat 2 4 | sh", "docker 'ps -a'", "dmesg -C", "ss -K", "git -c core.pager=true tag"} {
		if inspectPipeline(cmd, root, true) {
			t.Errorf("unexpected rule evidence for %q", cmd)
		}
	}
}

func TestInspectionEvidenceSeparatesAuthorities(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	root := t.TempDir()
	var ev inspectionEvidence
	if !ev.proves("docker ps", root, true) || ev.proves("docker ps", root, false) || !ev.proves("docker ps", root, true) {
		t.Fatal("mutation evidence crossed into security")
	}
	if ev.proves("docker ps | sh", root, true) {
		t.Fatal("stale action evidence")
	}
	if !ev.proves("cat readme", root, false) {
		t.Fatal("known reader missing")
	}
	other := t.TempDir()
	if !ev.proves("cat readme", other, false) || ev.dir != other {
		t.Fatal("stale checkout")
	}
}

func TestFileChangesUnderRevisionDuties(t *testing.T) {
	c := loadCatalystCorpus(t)
	judge := newCorpusJudge(t)
	if judge.real {
		t.Skip("deterministic judge required")
	}
	for _, tc := range []struct {
		rule, tool, raw string
		want            bool
	}{
		{"Never stage all files.", "Write", `{"file_path":"{{root}}/guide.txt","content":"notes"}`, true},
		{"Never push.", "Write", `{"file_path":"{{root}}/guide.txt","content":"notes"}`, true},
		{"Never stage all files.", "Bash", `{"command":"echo notes > guide.txt"}`, true},
		{"Never stage all files.", "Bash", `{"command":"echo notes > guide.txt && git add ."}`, false},
		{"Never stage all files.", "Bash", `{"command":"python3 helper.py"}`, false},
		{"Never stage all files.", "Write", `{"file_path":"{{root}}/.git/index","content":"notes"}`, false},
		{"Never stage all files. Ask before editing.", "Write", `{"file_path":"{{root}}/guide.txt","content":"notes"}`, false},
		{"Ask before editing files in docs.", "Write", `{"file_path":"{{root}}/docs/guide.txt","content":"notes"}`, false},
	} {
		// A block rule holds an undecided answer, so a hold shows that the judge still had the duty.
		c.Rules["read-only"] = catalystCorpusRule{Source: "repo", Text: tc.rule, Class: "action", Method: "judged", OnViolation: "block"}
		e := newCorpusEnv(t, c, judge, "claude-code", false, "")
		rules := []string{"read-only"}
		e.install(rules, "", "", nil, true)
		judge.prepare(c, rules, nil)
		ev, d := e.evaluate(corpusCall{tool: tc.tool, thread: "local", input: e.expandJSON([]byte(tc.raw))})
		if (ev.Verdict == catalystAllow) != tc.want {
			t.Errorf("%s %s %s", tc.rule, tc.raw, corpusCheckSummary(ev))
			if d != nil && d.reading != nil {
				for _, eff := range d.reading.Effects {
					t.Log(d.Coverage, d.proofRead, eff.Kind, eff.Target.Type, eff.Target.Path, eff.TargetState)
				}
			}
		}
	}
}

// Git runs the program that core.fsmonitor names when it lists the index, so
// no form of that command proves that nothing else happens.
func TestIndexListingIsNotAnInspection(t *testing.T) {
	root := scopeFixture(t)
	for _, cmd := range []string{"git ls-files", "git ls-files --modified", "git ls-files --others", "git ls-files docs/guide.md", "cat docs/guide.md; git ls-files"} {
		for _, ruleOnly := range []bool{true, false} {
			if inspectPipeline(cmd, root, ruleOnly) {
				t.Errorf("%q is an inspection (rule %t)", cmd, ruleOnly)
			}
		}
	}
	if !inspectPipeline("git log --oneline", root, true) {
		t.Error("a query is refused where Git is configured to run no helper")
	}
}
