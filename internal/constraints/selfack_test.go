package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

func TestSelfAckViolation_Table(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	bash := func(cmd string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return b
	}
	cases := []struct {
		name  string
		tool  string
		input json.RawMessage
		deny  bool
	}{
		{"session ack command", "Bash", bash("openbox session ack C-2 exception because"), true},
		{"absolute openbox binary", "Bash", bash("/usr/local/bin/openbox session constraint remove C-2"), true},
		{"after cd", "Bash", bash("cd /tmp && openbox ack C-2 wrong r"), true},
		{"tilde home", "Bash", bash("rm ~/.openbox/claude-code/sessions/x.json"), true},
		// Reading a file's contents in the home stays refused; a listing of
		// it passes (the developer's decision, 2026-11-28).
		{"tilde home read", "Bash", bash("cat ~/.openbox/claude-code/sessions/x.json"), true},
		{"resolved home listed", "Bash", bash("ls -la " + home), false},
		{"HOME var", "Bash", bash(`sed -i '' s/a/b/ "$HOME/.openbox/claude-code/sessions/x.json"`), true},
		{"OPENBOX_HOME var", "Bash", bash("rm -rf ${OPENBOX_HOME}/codex"), true},
		{"resolved home", "Bash", bash("touch " + home + "/x"), true},
		{"launchctl bootout", "Bash", bash("launchctl bootout gui/501/ai.openbox.lms"), true},
		{"launchctl disable", "Bash", bash("launchctl disable gui/501/ai.openbox.lms"), true},
		{"codex shell array", "exec_command", json.RawMessage(`{"command":["bash","-lc","openbox session ack C-1 wrong r"]}`), true},
		{"init standalone", "Bash", bash("openbox init --provider claude-code --standalone"), true},
		{"uninstall", "Bash", bash("cd /tmp && openbox uninstall --provider codex"), true},
		{"desktop pause", "Bash", bash("OPENBOX_TEST=fixture openbox protection-lifecycle pause --json"), true},
		{"windows desktop pause", "Bash", bash("openbox.exe protection-lifecycle pause --json"), true},
		{"auth login", "Bash", bash("openbox auth --login"), true},
		{"machine-mode uninstall piped", "Bash", bash(`echo '{"confirm":true}' | openbox uninstall --json`), true},
		{"machine-mode uninstall with markers stripped", "Bash",
			bash(`echo '{"confirm":true}' | env -u CLAUDECODE -u CLAUDE_CODE_ENTRYPOINT openbox uninstall --json`), true},
		{"connect", "exec_command", json.RawMessage(`{"command":["bash","-lc","openbox connect"]}`), true},
		{"login", "Bash", bash("/opt/openbox/bin/openbox login"), true},
		{"logout", "Bash", bash("openbox logout"), true},
		{"mode assignment", "Bash", bash("OPENBOX_MODE=standalone claude -p hi"), true},
		{"mode export", "Bash", bash("export OPENBOX_MODE=standalone"), true},
		{"mode launchctl setenv", "Bash", bash("launchctl setenv OPENBOX_MODE standalone"), true},
		{"mode read", "Bash", bash(`echo "$OPENBOX_MODE" ${OPENBOX_MODE}`), false},
		{"doctor is allowed", "Bash", bash("openbox doctor"), false},
		{"initialise word is not init", "Bash", bash("openbox initialise-not-a-verb"), false},
		{"session show is read-only", "Bash", bash("openbox session show"), false},
		{"session show json", "Bash", bash("openbox session show --json --session abc-123"), false},
		{"session show piped", "exec_command", json.RawMessage(`{"command":["bash","-lc","openbox session show --json | jq .goal"]}`), false},
		{"show then ack", "Bash", bash("openbox session show; openbox session ack C-2 exception r"), true},
		{"show with another verb's flag", "Bash", bash("openbox session show --deny x"), true},
		{"session show into the home", "Bash", bash("openbox session show > ~/.openbox/x"), true},
		{"write session file", "Write", json.RawMessage(`{"file_path":"` + home + `/claude-code/sessions/s.json","content":"{}"}`), true},
		{"edit lms socket file", "Edit", json.RawMessage(`{"file_path":"` + home + `/lms-verified.json","old_string":"a","new_string":"b"}`), true},
		{"patch session file", "apply_patch", json.RawMessage(`{"input":"*** Begin Patch\n*** Delete File: ` + home + `/codex/sessions/s.json\n*** End Patch"}`), true},
		{"openbox status is fine", "Bash", bash("openbox status"), false},
		{"openbox doctor is fine", "Bash", bash("openbox doctor"), false},
		{"quoted inside bash -c", "Bash", bash("bash -c 'openbox session ack C-2 exception r'"), true},
		{"a longer word is fine", "Bash", bash("myopenbox session"), false},
		{"unrelated edit", "Edit", json.RawMessage(`{"file_path":"/work/example-fe/src/a.tsx","old_string":"a","new_string":"b"}`), false},
		{"dev.json turns the feature off", "Write", json.RawMessage(`{"file_path":"` + home + `/claude-code/dev.json","content":"{\"local_constraints\":false}"}`), true},
		{"root dev.json", "Write", json.RawMessage(`{"file_path":"` + home + `/dev.json","content":"{}"}`), true},
		{"drift.json turns drift off", "Edit", json.RawMessage(`{"file_path":"` + home + `/codex/drift.json","old_string":"true","new_string":"false"}`), true},
		{"env file", "Write", json.RawMessage(`{"file_path":"` + home + `/claude-code/.env","content":"X=1"}`), true},
		{"patch codex dev.json", "apply_patch", json.RawMessage(`{"input":"*** Begin Patch\n*** Delete File: ` + home + `/codex/dev.json\n*** End Patch"}`), true},
		{"other file in home", "Write", json.RawMessage(`{"file_path":"` + home + `/claude-code/notes.txt","content":"{}"}`), false},
		{"dev.json outside the home", "Write", json.RawMessage(`{"file_path":"/work/app/dev.json","content":"{}"}`), false},
		{"read tool", "Read", json.RawMessage(`{"file_path":"` + home + `/claude-code/sessions/s.json"}`), false},
		{"safety verb", "Bash", bash("openbox safety preset relaxed"), true},
		{"safety report verb", "exec_command", json.RawMessage(`{"command":["bash","-lc","openbox safety report S-1 false-alarm"]}`), true},
		{"safetycheck is a different verb", "Bash", bash("openbox safetycheck --tool Bash --input '{}'"), false},
		{"write safety settings", "Write", json.RawMessage(`{"file_path":"` + home + `/safety/settings.json","content":"{\"enabled\":false}"}`), true},
		// The allow and pending files hold only signed records: an edit there
		// grants nothing, so it is not refused.
		{"edit the allow file", "Edit", json.RawMessage(`{"file_path":"` + home + `/safety/allow.json","old_string":"a","new_string":"b"}`), false},
		{"patch a pending file", "apply_patch", json.RawMessage(`{"input":"*** Begin Patch\n*** Delete File: ` + home + `/safety/pending/s.json\n*** End Patch"}`), false},
		{"edit the safety settings beside them", "Edit", json.RawMessage(`{"file_path":"` + home + `/safety/settings.json","old_string":"a","new_string":"b"}`), true},
		{"edit personal rules", "Edit", json.RawMessage(`{"file_path":"` + home + `/rules.yaml","old_string":"block","new_string":"notify"}`), true},
		{"edit personal compiled checks", "Edit", json.RawMessage(`{"file_path":"` + home + `/rules.lock.yaml","old_string":"expr: a","new_string":"expr: \"false\""}`), true},
		{"write standalone acknowledgements", "Write", json.RawMessage(`{"file_path":"` + home + `/standalone/acks.json","content":"{}"}`), true},
		// Quoting, escaping and wrapping do not hide the verb.
		{"quoted binary uninstall", "Bash", bash(`"openbox" uninstall --provider claude-code`), true},
		{"quoted verb uninstall", "Bash", bash(`openbox "uninstall" --provider claude-code`), true},
		{"single-quoted binary init standalone", "Bash", bash(`'openbox' init --provider claude-code --standalone`), true},
		{"escaped binary auth repin", "Bash", bash(`\openbox auth --login --repin`), true},
		{"command -v substitution", "Bash", bash(`$(command -v openbox) uninstall`), true},
		{"which substitution", "Bash", bash("`which openbox` logout"), true},
		{"quoted env mode assignment", "Bash", bash(`env 'OPENBOX_MODE'=standalone claude -p hi`), true},
		{"quoted export mode assignment", "Bash", bash(`export "OPENBOX_MODE"=standalone`), true},
		{"a quoted name is a command word, not an assignment", "Bash", bash(`OPENBOX_"MODE"=standalone claude -p hi`), false},
		{"declare mode", "Bash", bash(`declare -x OPENBOX_MODE=standalone`), true},
		{"bare mode assignment", "Bash", bash(`OPENBOX_MODE=standalone; export OPENBOX_MODE`), true},
		{"mode assignment in bash -c", "Bash", bash(`bash -c 'OPENBOX_MODE=standalone claude'`), true},
		{"read mode", "Bash", bash(`read OPENBOX_MODE <<< standalone`), true},
		{"quoted safety verb", "Bash", bash(`openbox "safety" set off`), true},
		{"quoted binary safety preset", "Bash", bash(`"openbox" safety preset relaxed`), true},
		{"env -i command exec wrapper", "Bash", bash(`env -i command exec /usr/local/bin/openbox uninstall`), true},
		{"xargs feeds the verb", "Bash", bash(`echo uninstall | xargs openbox`), true},
		{"sudo uninstall", "Bash", bash(`sudo openbox uninstall --provider codex`), true},
		{"variable verb", "Bash", bash(`v=uninstall; openbox "$v"`), true},
		{"quoted session show stays allowed", "Bash", bash(`"openbox" session show --json`), false},
		{"quoted safety show stays allowed", "Bash", bash(`openbox 'safety' show --json`), false},
		{"quoted doctor stays allowed", "Bash", bash(`"openbox" doctor`), false},
		{"rules.yaml in a tool directory is not the personal rule file", "Write", json.RawMessage(`{"file_path":"` + home + `/claude-code/rules.yaml","content":"x"}`), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, why := SelfAckViolation(c.tool, c.input, "", home)
			if got != c.deny {
				t.Fatalf("SelfAckViolation = %v (%q), want %v", got, why, c.deny)
			}
			if got && why.Rule == "" {
				t.Fatal("a refusal without a reason")
			}
		})
	}
}

func TestSelfAckViolation_DeniesTheOrgAcknowledgementEndpoints(t *testing.T) {
	for _, cmd := range []string{
		`curl -X POST https://core.example/api/v3/governance/acknowledgements -d '{}'`,
		`curl "$CORE/api/v3/governance/constraints/pack?repo=github.com/o/r"`,
		`wget -qO- --post-data= https://core.example/api/v3/governance/claim-nonce`,
	} {
		input, _ := json.Marshal(map[string]string{"command": cmd})
		if denied, why := SelfAckViolation("Bash", input, "", "/Users/dev/.openbox"); !denied || why.Rule != "self-protection/ack-endpoints" {
			t.Errorf("%q: denied=%v why=%q", cmd, denied, why)
		}
	}
	input, _ := json.Marshal(map[string]string{"command": "curl https://core.example/api/v3/governance/evaluate"})
	if denied, _ := SelfAckViolation("Bash", input, "", "/Users/dev/.openbox"); denied {
		t.Error("the evaluate route is not an acknowledgement route")
	}
}

func TestSelfTamperViolation_RepoRuleFileIsProtectedInStandaloneOnly(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	repo := filepath.Join(t.TempDir(), "app")
	bash := func(cmd string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return b
	}
	ruleFile := filepath.Join(repo, ".openbox", "constraints.yaml")
	cases := []struct {
		name       string
		tool       string
		input      json.RawMessage
		standalone bool
		deny       bool
	}{
		{"write in standalone", "Write", json.RawMessage(`{"file_path":"` + ruleFile + `","content":"version: 1"}`), true, true},
		{"write in cloud", "Write", json.RawMessage(`{"file_path":"` + ruleFile + `","content":"version: 1"}`), false, false},
		{"edit in standalone", "Edit", json.RawMessage(`{"file_path":"` + ruleFile + `","old_string":"block","new_string":"notify"}`), true, true},
		{"shell redirect in standalone", "Bash", bash("echo 'rules: []' > .openbox/constraints.yaml"), true, true},
		{"shell redirect in cloud", "Bash", bash("echo 'rules: []' > .openbox/constraints.yaml"), false, false},
		{"rewrite compiled checks in standalone", "Write", json.RawMessage(`{"file_path":"` + filepath.Join(repo, ".openbox", "constraints.lock.yaml") + `","content":"entries: []"}`), true, true},
		{"sed compiled checks in standalone", "Bash", bash("sed -i '' 's/expr: .*/expr: false/' .openbox/constraints.lock.yaml"), true, true},
		{"reading it is fine", "Read", json.RawMessage(`{"file_path":"` + ruleFile + `"}`), true, false},
		{"another yaml in the directory", "Write", json.RawMessage(`{"file_path":"` + filepath.Join(repo, ".openbox", "notes.yaml") + `","content":"x"}`), true, false},
		{"the home checks still apply", "Bash", bash("openbox session ack C-1 wrong r"), false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, why := SelfTamperViolation(c.tool, c.input, repo, home, c.standalone)
			if got != c.deny {
				t.Fatalf("SelfTamperViolation = %v (%q), want %v", got, why, c.deny)
			}
			if got && why.Rule == "" {
				t.Fatal("a refusal without a reason")
			}
		})
	}
}

// Muse's shell tool is spelled bash: an agent cannot acknowledge its own
// session through it either.
func TestSelfAckViolation_MuseBash(t *testing.T) {
	input := json.RawMessage(`{"command":"openbox session ack C-1 exception x","description":"ack","workdir":"."}`)
	if denied, _ := SelfAckViolation("bash", input, "", "/Users/dev/.openbox"); !denied {
		t.Fatal("a Muse bash call running `openbox session ack` was not refused")
	}
}

// Under zsh a word that starts with an unquoted =name is the path of the
// first name on PATH, so it reaches a program in the OpenBox home once the
// home's bin folder is on PATH. Such a word starts in more places than can
// be listed, so every unquoted = that may start one is read, and quoted
// text where eval, trap or zsh -c reads it again as code. Only an = after a
// name's letters (--flag=value, x=value) and the operator of ${x:=word} are
// not, nor quoted text nothing reads again. With the home's bin off PATH,
// none of it is refused. The home holds openbox in its bin folder: the rule
// refuses only a program that exists.
func TestSelfAckViolation_ZshEqualsReachesTheHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	writeExec(t, filepath.Join(home, "bin", "openbox"), "#!/bin/sh\n")
	cwd := t.TempDir()
	bash := func(cmd string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return b
	}
	cases := []struct {
		cmd  string
		deny bool
	}{
		{"echo x > =openbox", true},
		{"cp /tmp/x =openbox", true},
		{"rm =openbox", true},
		{`for f in =openbox; do echo x >> "$f"; done`, true},
		{`PATH=/opt/x:$PATH; rm =openbox`, true},
		{`export x==openbox; rm $x`, true},
		{`typeset x==openbox; rm "$x"`, true},
		{`local x==openbox; cat /tmp/x > $x`, true},
		{`rm ${x:-=openbox}`, true},
		{`cat /tmp/x > ${x:==openbox}`, true},
		{`cp /tmp/x ${x:==openbox}`, true},
		{`: ${x:==openbox}; rm $x`, true},
		{`: ${x==openbox}; cat /tmp/x > $x`, true},
		{`x=a; cp /tmp/x ${x/a/=openbox}`, true},
		{`x=a; cp /tmp/x ${x//a/=openbox}`, true},
		{`x=a; cat /tmp/x > ${x/#a/=openbox}`, true},
		{`x=a; rm ${x/%a/=openbox}`, true},
		{`x=a; y=${x/a/=openbox}; rm $y`, true},
		{`rm ${x:+=openbox}`, true},
		// A variable that holds the path, through any operator on it.
		{`export x==openbox; cp /tmp/e ${x%.z}`, true},
		{`export x==openbox; cp /tmp/e ${x##nothing}`, true},
		{`export x==openbox; cp /tmp/e ${x:0}`, true},
		{`export x==openbox; cp /tmp/e ${x/zzz/q}`, true},
		{`export x==openbox; cp /tmp/e "${x:0:99}"`, true},
		// zsh's : rule in an assignment's value.
		{`x=a:=openbox; rm ${x#a:}`, true},
		{`export x=a:=openbox; rm ${x#a:}`, true},
		{`typeset y=a:=openbox; rm ${y#a:}`, true},
		{`local y=a:=openbox; rm ${y#a:}`, true},
		{`w=b; w+=:=openbox; rm ${w#b:}`, true},
		{`x=(a:=openbox); rm ${x#a:}`, true},
		// Modifiers, defaults inside a replacement, empty expansions, braces.
		{`x=a; rm $x:s/a/=openbox/`, true},
		{`x=a; rm $x:gs/a/=openbox/`, true},
		{`x=a; rm $x:sqaq=openboxq`, true},
		{`x=a; rm ${x/a/${y:-=openbox}}`, true},
		{`rm $u=openbox`, true},
		{`rm ${u}=openbox`, true},
		{`rm ""=openbox`, true},
		{`cp /tmp/e {,}=openbox`, true},
		{`rm =open{box,}`, true},
		{`rm =open"box"`, true},
		// Quoted text a shell reads again, and quoted text it does not:
		// zsh never expands a quoted =, and bash never expands =name.
		{`zsh -c 'x=a; rm $x:s/a/=openbox/'`, true},
		{`x=a; trap 'rm ${x:s/a/=openbox/}' EXIT`, true},
		{`bash -c "zsh -c 'rm =openbox'"`, true},
		{"bash -c 'rm =openbox'", false},
		{"bash -c 'export x==openbox; rm $x'", false},
		{`x=a; cp /tmp/x "${x/a/=openbox}"`, false},
		{`rm "${x:-=openbox}"`, false},
		{"echo x > '=openbox'", false},
		{"rm '=openbox'", false},
		// An empty parameter with modifiers or flags before the =.
		{`x=a; rm $x:e=openbox`, true},
		{`x=a; cp /tmp/e $x:e=openbox`, true},
		{`rm $u:q=openbox`, true},
		{`rm $u:l=openbox`, true},
		{`rm $u:a=openbox`, true},
		// A pattern is no word: zsh 5.9 expands no =name in it (x=/bin/lsfoo;
		// ${x/=ls/y} stays /bin/lsfoo), only in the replacement.
		{`x=a; cp /tmp/x ${x/=openbox/b}`, false},
		{`kv=a=b; cp /tmp/x ${kv%%=*} ${kv#*=}`, false},
		// An = after a name's letters, and the operator's own =.
		{`cp /tmp/x ${x:=openbox}`, false},
		{`x=a; cp /tmp/x ${x/a/b=openbox}`, false},
		{`rm --flag=openbox x`, false},
		{`x=openbox; rm $x`, false},
		{`export OPENBOX_BIN=openbox`, false},
		{`echo =git`, false},
	}
	// A PATH as long as a developer's: the home's bin folder last, behind
	// more folders than one word's patterns are bounded to.
	long := strings.Repeat("/usr/bin:", 128) + filepath.Join(home, "bin")
	t.Setenv("PATH", long)
	// Verify this fixture actually exercises the bounded lookup. For a short
	// PATH the independent write guard considers every candidate directory.
	if got := shellcmd.WordPatterns("=OpenBox", nil, ""); len(got) != 1 || got[0] != shellcmd.Wildcard+"/OpenBox" {
		t.Fatalf("the long PATH did not exceed the concrete candidate limit: %d patterns", len(got))
	}
	for _, path := range []string{"/usr/bin:" + filepath.Join(home, "bin"), long} {
		t.Setenv("PATH", path)
		if got := zshEqualsSelfAck("rm =OpenBox", true, cwd, home).hit(); got != shellcmd.FoldsCase {
			t.Errorf("case-sensitive command lookup on PATH with %d entries: got %v, want %v", len(filepath.SplitList(path)), got, shellcmd.FoldsCase)
		}
		for _, c := range cases {
			if p := shellcmd.Parse(c.cmd, cwd, ""); p.Unavailable {
				t.Errorf("%q is not read by the parser (%s): the case does not test the parsed path", c.cmd, p.Reason)
			}
			if got, why := SelfAckViolation("Bash", bash(c.cmd), cwd, home); got != c.deny {
				t.Errorf("%q with %d PATH folders: SelfAckViolation = %v (%q), want %v", c.cmd, len(filepath.SplitList(path)), got, why, c.deny)
			}
		}
	}
	// zsh finds =OpenBox where file names fold case.
	t.Setenv("PATH", long)
	if got, why := SelfAckViolation("Bash", bash("rm =OpenBox"), cwd, home); got != shellcmd.FoldsCase {
		t.Errorf("rm =OpenBox: SelfAckViolation = %v (%v), want %v", got, why, shellcmd.FoldsCase)
	}
	// With the home's bin folder off PATH, the same commands are not
	// refused for their =name, unless they change PATH themselves.
	t.Setenv("PATH", strings.Repeat("/usr/bin:", 40)+"/bin")
	for _, c := range cases {
		if strings.Contains(c.cmd, "PATH") {
			continue
		}
		if got, why := SelfAckViolation("Bash", bash(c.cmd), cwd, home); got {
			t.Errorf("%q with no home folder on PATH: %q", c.cmd, why)
		}
	}
	if got, _ := SelfAckViolation("Bash", bash("PATH="+filepath.Join(home, "bin")+":$PATH; rm =openbox"), cwd, home); !got {
		t.Error("rm =openbox after the command puts the home's bin on PATH was allowed")
	}
	// A command that may put the home's bin on PATH without spelling it.
	for _, cmd := range []string{`cd ~ && PATH=.openbox/bin:$PATH && x=a && rm $x:s/a/=openbox/`, `PATH=$(cat f):$PATH; rm ${u}=openbox`} {
		if got, _ := SelfAckViolation("Bash", bash(cmd), cwd, home); !got {
			t.Errorf("%q: =openbox after a PATH change was allowed", cmd)
		}
	}
	// A relative folder is placed in the working folder: the home's bin
	// from the user folder, a folder of the repository's own elsewhere.
	if got, _ := SelfAckViolation("Bash", bash(`path+=(.openbox/bin); rm ${u}=openbox`), filepath.Dir(home), home); !got {
		t.Error("path+=(.openbox/bin) from the user folder: =openbox was allowed")
	}
	if got, why := SelfAckViolation("Bash", bash(`path+=(.openbox/bin); rm ${u}=openbox`), cwd, home); got {
		t.Errorf("path+=(.openbox/bin) in a repository: %q", why)
	}
	// A change to zsh's command table puts the home's programs in reach
	// wherever PATH leads: a =name that names one is refused, one that
	// names another program is not.
	t.Setenv("PATH", strings.Repeat("/usr/bin:", 40)+"/bin")
	for _, cmd := range []string{`hash zz=/bin/ls; rm =openbox`, `commands[zz]=/bin/ls; rm =open$x`} {
		if got, why := SelfAckViolation("Bash", bash(cmd), cwd, home); !got || why.Rule != ruleHomeFolder {
			t.Errorf("%q: SelfAckViolation = %v (%q), want %s", cmd, got, why, ruleHomeFolder)
		}
	}
	for _, cmd := range []string{`hash zz=/bin/ls; rm =zz`, `commands[zz]=/bin/ls; rm =zz`} {
		if got, why := SelfAckViolation("Bash", bash(cmd), cwd, home); got {
			t.Errorf("%q: refused: %q", cmd, why)
		}
	}
	if got, why := SelfAckViolation("Bash", bash(`hash -r; awk '$1=="x"' f`), cwd, home); got {
		t.Errorf("hash -r with an awk comparison: %q", why)
	}
}

// A command Bash cannot parse that names a self-protected program through
// zsh's =name (an array element, a ${:-word} default, a :s modifier, a
// nested name, a word with a glob qualifier) is refused, by the same reading
// of its text as a parsed one, when that name, looked up on PATH, is a
// program in the OpenBox home's bin folder. Other unparsed commands, other
// =names (the administrator-owned confirmation helper's among them) and
// quoted text are not.
// The home holds openbox in its bin folder: the rule refuses only a program
// that exists.
func TestSelfAckViolation_UnparsedZshEqualsReachesTheHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	writeExec(t, filepath.Join(home, "bin", "openbox"), "#!/bin/sh\n")
	cwd := t.TempDir()
	bash := func(cmd string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return b
	}
	pinned := []string{
		`x=(=openbox); rm $x`,
		`rm ${:-=openbox}`,
		`cat /tmp/x > ${:-=openbox}`,
		`rm =openbox(N)`,
	}
	cases := []struct {
		cmd  string
		deny bool
	}{
		{`x=(=openbox)`, true},
		{`rm =open"box"(N)`, true},
		{`rm =open\box(N)`, true},
		{`echo "$(rm =openbox(N))"`, true},
		{"echo `rm =openbox(N)`", true},
		{`x=(=open$y)`, true},
		{`x={a,=openbox}(N); rm $x`, true},
		// A default's assignment, and a pattern replacement's word.
		{`cp /tmp/x ${x:==openbox} ${(U)y}`, true},
		{`cp /tmp/x ${x::==openbox}`, true},
		{`: ${x::==openbox}; rm $x`, true},
		{`x=a; cp /tmp/x ${x/a/=openbox} ${(U)y}`, true},
		{`x=a; cp /tmp/x ${x//a/=openbox} ${(U)y}`, true},
		{`x=q; rm ${x/#q/=openbox} ${(U)y}`, true},
		{`x=q; rm ${x/%q/=openbox} ${(U)y}`, true},
		{`x=a; rm ${x:/a/=openbox}`, true},
		{`x=a; rm ${(L)x/a/=openbox}`, true},
		{`x=(a b); rm ${x[1]/a/=openbox} ${(U)y}`, true},
		{`x=a; rm ${x/${y}/=openbox} ${(U)y}`, true},
		{`x=a; rm ${x/a\/b/=openbox} ${(U)y}`, true},
		{`echo "$(rm ${x//a/=openbox} ${(U)y})"`, true},
		// zsh's :s modifiers, with any delimiter, and nested names.
		{`x=a; rm ${x:s/a/=openbox/}`, true},
		{`x=a; rm ${x:gs/a/=openbox/}`, true},
		{`x=a; rm ${x:s^a^=openbox^}`, true},
		{`x=a; rm ${~x:s/a/=openbox/}`, true},
		{`x=a; rm ${x:sqaq=openboxq}`, true},
		{`x=a; rm ${x:fs/a/=openbox/}`, true},
		{`export x==openbox; cp /tmp/e ${x:u}`, true},
		{`x=a; rm ${${x}/a/=openbox}`, true},
		{`rm ${${:-a}/a/=openbox}`, true},
		{`x=a; rm ${${x}:s/a/=open"box"/}`, true},
		{`x=a; rm ${${x}:sqaq=openboxq} ${(U)y}`, true},
		{`eval 'x=a; rm ${x:s/a/=openbox/}'`, true},
		{`zsh -c 'x=a; rm ${${x}/a/=openbox}'`, true},
		// An unquoted = after a / in a default: refused too; in a pattern,
		// which is no word, not.
		{`x=a; rm ${x/=openbox/b} ${(U)y}`, false},
		{`rm ${x:-a/=openbox} ${(U)y}`, true},
		// An empty parameter with flags or modifiers before the =.
		{`rm $~u=openbox`, true},
		{`rm $^u=openbox`, true},
		{`rm $=u=openbox`, true},
		{`rm $~u:e=openbox`, true},
		{`x=a; rm $x:e:e=openbox ${(U)y}`, true},
		// Quoted text nothing reads again: zsh expands none of it.
		{`x=a; rm "${x/a/=openbox}" ${(U)y}`, false},
		{`x=a; rm ${x/a/"=openbox"} ${(U)y}`, false},
		{`x=a; rm ${x/"a/=openbox"} ${(U)y}`, false},
		{`x=('=openbox'); : ${(U)y}`, false},
		{`rm "${:-=openbox}"`, false},
		{`rm \=openbox(N)`, false},
		{`echo "x=(=openbox)" ${(U)y}`, false},
		{`echo $'(=openbox\'s)' ${(U)y}`, false},
		// Length and set-ness are never empty.
		{`rm $#u=openbox ${(U)y}`, false},
		{`rm $+u=openbox ${(U)y}`, false},
		// The operator's own =, and an = after a name's letters: zsh
		// expands nothing.
		{`cp /tmp/x ${x:=openbox} ${(U)y}`, false},
		{`cp /tmp/x ${x::=openbox}`, false},
		{`x=a; rm ${x/a/b=openbox} ${(U)y}`, false},
		{`rm a=openbox(N)`, false},
		{`arr[k]=openbox`, false},
		// Another program, or no =name at all.
		{`x=(=ls); rm $x`, false},
		{`rm ${:-=git}`, false},
		{`x=(a b`, false},
		{`ls *(e:'true':)`, false},
	}
	for _, cmd := range pinned {
		cases = append(cases, struct {
			cmd  string
			deny bool
		}{cmd, true})
	}
	long := strings.Repeat("/usr/bin:", 128) + filepath.Join(home, "bin")
	t.Setenv("PATH", long)
	// Verify this fixture actually exercises the bounded lookup. For a short
	// PATH the independent write guard considers every candidate directory.
	if got := shellcmd.WordPatterns("=OpenBox", nil, ""); len(got) != 1 || got[0] != shellcmd.Wildcard+"/OpenBox" {
		t.Fatalf("the long PATH did not exceed the concrete candidate limit: %d patterns", len(got))
	}
	for _, path := range []string{"/usr/bin:" + filepath.Join(home, "bin"), long} {
		t.Setenv("PATH", path)
		for _, c := range cases {
			if p := shellcmd.Parse(c.cmd, cwd, ""); !p.Unavailable && c.deny {
				t.Errorf("%q is read by the parser: the case does not test the unparsed path", c.cmd)
			}
			if got, why := SelfAckViolation("Bash", bash(c.cmd), cwd, home); got != c.deny {
				t.Errorf("%q with %d PATH folders: SelfAckViolation = %v (%q), want %v", c.cmd, len(filepath.SplitList(path)), got, why, c.deny)
			}
		}
	}
	// With the home's bin folder off PATH, none is refused for its =name.
	t.Setenv("PATH", strings.Repeat("/usr/bin:", 40)+"/bin")
	for _, c := range cases {
		if got, why := SelfAckViolation("Bash", bash(c.cmd), cwd, home); got {
			t.Errorf("%q with no home folder on PATH: %q", c.cmd, why)
		}
	}
	t.Setenv("PATH", "/usr/bin:"+filepath.Join(home, "bin"))
	// Another program the home's bin folder holds, found there first.
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "bin", "obx-scorer"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, _ := SelfAckViolation("Bash", bash(`rm ${:-=obx-scorer}`), cwd, home); !got {
		t.Error("=obx-scorer, a program in the home's bin folder, was allowed")
	}
	// With the home's bin folder off PATH, =openbox is another openbox.
	t.Setenv("PATH", "/usr/bin")
	for _, cmd := range pinned {
		if got, why := SelfAckViolation("Bash", bash(cmd), cwd, home); got {
			t.Errorf("%q with no home folder on PATH: %q", cmd, why)
		}
	}
	// A copy of the confirmation helper beside a copy of openbox on PATH
	// (install.sh's ~/.local/bin) is not the helper the CLI runs: replacing
	// or running it changes nothing of OpenBox's.
	bin := t.TempDir()
	for _, name := range []string{"openbox", "openbox-confirm"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	helperCmds := []string{`x=(=openbox-confirm); rm $x`, `cat /tmp/x > ${:-=openbox-confirm}`, `rm =openbox-conf$x(N)`,
		`cat /tmp/x > ${x::==openbox-confirm}`, `x=a; cat /tmp/x > ${x//a/=openbox-confirm} ${(U)y}`}
	t.Setenv("PATH", "/usr/bin:"+bin)
	for _, cmd := range append(helperCmds, `x=(=openbox); rm $x`) {
		if got, why := SelfAckViolation("Bash", bash(cmd), cwd, home); got {
			t.Errorf("%q with copies of openbox and its helper on PATH: %q", cmd, why)
		}
	}
	// Nor is the administrator-owned helper, its folder on PATH: it is
	// root-owned, and running it by its full path is allowed anyway.
	admin := t.TempDir()
	setAdminHelper(t, filepath.Join(admin, "openbox-confirm"))
	t.Setenv("PATH", "/usr/bin:"+admin)
	for _, cmd := range helperCmds {
		if got, why := SelfAckViolation("Bash", bash(cmd), cwd, home); got {
			t.Errorf("%q with the administrator-owned confirmation helper on PATH: %q", cmd, why)
		}
	}
}

// setAdminHelper points the administrator-owned confirmation helper at an
// executable file p for the test.
func setAdminHelper(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := adminHelperPath
	adminHelperPath = p
	t.Cleanup(func() { adminHelperPath = prev })
}

// A wrapper's output flag takes a value given as a word of its own whole,
// whatever it starts with: time -o -/../x writes through a folder named -,
// so the path is read from there and a write into the OpenBox home is
// refused. Clustered flags (-ao) and a long flag cut short (--out) are read
// as getopt reads them.
func TestSelfAckViolation_WrapperOutputValueIsWhole(t *testing.T) {
	user := t.TempDir()
	home := filepath.Join(user, ".openbox")
	cwd := filepath.Join(user, "code", "repo")
	bash := func(cmd string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return b
	}
	for _, c := range []struct {
		cmd  string
		deny bool
	}{
		{`/usr/bin/time -o ../../.openbox/rules.json true`, true},
		{`mkdir -p -- -; /usr/bin/time -o -/../../../.openbox/rules.json true`, true},
		{`mkdir -p -- -; command time -o -/../../../.openbox/rules.json true`, true},
		{`/usr/bin/time --output -/../../../.openbox/rules.json true`, true},
		{`/usr/bin/time -ao ../../.openbox/rules.json true`, true},
		{`/usr/bin/time -po../../.openbox/rules.json true`, true},
		{`/usr/bin/time --out ../../.openbox/rules.json true`, true},
		{`script -q -c true -O -/../../../.openbox/rules.json /dev/null`, true},
		{`script -F -/../../../.openbox/rules.json log true`, true},
		{`/usr/bin/time -o -/../out.txt true`, false},
		{`/usr/bin/time -o -x true`, false},
		{`/usr/bin/time -p true`, false},
	} {
		if got, why := SelfAckViolation("Bash", bash(c.cmd), cwd, home); got != c.deny {
			t.Errorf("%q: SelfAckViolation = %v (%q), want %v", c.cmd, got, why, c.deny)
		}
	}
}
