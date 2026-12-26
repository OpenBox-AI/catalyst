package assemble

import (
	"encoding/json"
	"runtime"
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
)

func TestChildProcessFindings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX")
	}
	scanOne := func(source string, on bool) []decision.Finding {
		b, _ := json.Marshal(map[string]string{"command": source})
		result, err := Scan(t.Context(), Call{Tool: "Bash", Input: b, Command: source, Segments: []string{source}, CWD: "/home/replay/project", Home: "/home/replay", Offline: true, ReviewEffects: on, Tier: "default", Deployment: "per_user", Confirmable: true})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	controls := scanOne("cat /etc/shadow", false)
	if len(controls) == 0 {
		t.Fatal("missing control")
	}
	for _, s := range []string{
		`node -e 'require("child_process").execFileSync("cat",["/etc/shadow"])'`,
		`node -e 'require("child_process").execSync("cat /etc/shadow")'`,
		`node -e 'const {spawnSync}=require("child_process");spawnSync("git",["status"]);spawnSync("cat",["/etc/shadow"])'`,
		`python3 -c 'import subprocess;subprocess.run(["cat","/etc/shadow"])'`,
	} {
		prior := scanOne(s, false)
		now := scanOne(s, true)
		parsed := facts.Analyze(facts.Input{Tool: "Bash", Command: s, CWD: "/home/replay/project", ActiveHome: "/home/replay", DialectHint: facts.DialectPOSIX})
		added, err := childFindings(t.Context(), Call{Command: s, Tool: "Bash", CWD: "/home/replay/project", Home: "/home/replay", Offline: true, Confirmable: true, Tier: "default", Deployment: "per_user"}, parsed, nil, 0)
		if err != nil || len(added) == 0 {
			t.Fatalf("no positive child evidence for %s: %v", s, err)
		}
		for _, f := range append(prior, controls...) {
			if !slices.ContainsFunc(now, func(v decision.Finding) bool { return v.RuleID == f.RuleID }) {
				t.Errorf("lost %s in %s", f.RuleID, s)
			}
		}
	}
	for _, s := range []string{`node -e 'require("child_process").execFileSync("echo",["data; cat /etc/shadow"])'`, `node -e 'require("child_process").execSync(variable)'`} {
		prior := scanOne(s, false)
		now := scanOne(s, true)
		if len(now) != len(prior) {
			t.Errorf("treated data or unknown as execution %s", s)
		}
	}
}
