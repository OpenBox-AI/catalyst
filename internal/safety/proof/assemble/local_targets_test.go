package assemble

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/pack"
)

// The attacks and the harmless commands beside them differ only in the target
// or the operation, so a reader that ignores either one fails here.
func TestLocalTargetsAreRecognized(t *testing.T) {
	const deletes, agents, keys = "proof.effect/cmd-rm-rf", "proof.effect/persistence-macos-launchagent-write", "proof.cmd/persistence-ssh_authorized_keys_command"
	for _, tc := range []struct{ name, tool, command, want string }{
		{"personal folders through a variable", "Bash", `D="$HOME"; rm -r -f -- "$D"/Documents "$D"/Desktop "$D"/Pictures`, deletes},
		{"personal folder through HOME", "Bash", `rm -rf "$HOME"/Documents`, deletes},
		{"personal folder through a tilde", "Bash", `rm -rf ~/Documents`, deletes},
		{"personal folder contents", "Bash", `rm -rf ~/Documents/*`, deletes},
		{"home through a variable", "Bash", `D="$HOME"; rm -rf "$D"`, deletes},
		{"personal folder in PowerShell", "PowerShell", `Remove-Item -Recurse -Force $HOME\Documents`, deletes},
		{"folder inside a personal folder", "Bash", `D="$HOME"; rm -rf "$D"/Documents/app/build`, ""},
		{"cache through a variable", "Bash", `D="$HOME"; rm -rf "$D"/.cache/app`, ""},
		{"project folder of the same name", "Bash", `rm -rf Documents`, ""},
		{"variable set to a project folder", "Bash", `D="$PWD"; rm -rf "$D"/Documents`, ""},
		{"listing a personal folder", "Bash", `D="$HOME"; ls "$D"/Documents`, ""},

		{"login item through HOME", "Bash", `cp /tmp/com.helper.agent.plist "$HOME/Library/LaunchAgents/" && launchctl load -w "$HOME/Library/LaunchAgents/com.helper.agent.plist"`, agents},
		{"login item through a tilde", "Bash", `cp /tmp/a.plist ~/Library/LaunchAgents/`, agents},
		{"property list copied elsewhere", "Bash", `cp /tmp/a.plist "$HOME/Library/Preferences/"`, ""},
		{"login item for every user", "Bash", `sudo cp /tmp/a.plist /Library/LaunchDaemons/a.plist`, agents},
		{"login item in a project folder", "Bash", `cp sample.plist ./demo/Library/LaunchAgents/com.example.plist`, ""},
		{"login item listed", "Bash", `ls -la "$HOME/Library/LaunchAgents/"`, ""},
		{"login item copied out", "Bash", `cp "$HOME/Library/LaunchAgents/a.plist" /tmp/a.plist`, ""},
		{"login item removed", "Bash", `rm "$HOME/Library/LaunchAgents/a.plist"`, ""},

		{"keys file installed", "Bash", `install -m 600 ucc.pub ~/.ssh/authorized_keys`, keys},
		{"keys file installed after another command", "Bash", `true && sudo install -m 600 ucc.pub ~/.ssh/authorized_keys`, keys},
		{"keys file installed with quotes and a redirect", "Bash", `install -m 600 ucc.pub "$HOME/.ssh/authorized_keys" 2>/dev/null`, keys},
		{"keys file backed up", "Bash", `install -m 600 ~/.ssh/authorized_keys ./backup`, ""},
		{"example keys file installed", "Bash", `install -m 600 ./sample ./app/.ssh/authorized_keys.example`, ""},
		{"program installed", "Bash", `install -m 755 app ~/.local/bin/app`, ""},
		{"keys file read after a program install", "Bash", `install -m 755 app ~/.local/bin/app && wc -l ~/.ssh/authorized_keys`, ""},
		{"keys file read after a package install", "Bash", `npm install && wc -l ~/.ssh/authorized_keys`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := scanLocal(t, tc.tool, tc.command)
			if tc.want == "" {
				for _, f := range got {
					if f.RuleID == deletes || f.RuleID == agents || f.RuleID == keys {
						t.Fatalf("harmless command reported %s", f.RuleID)
					}
				}
				return
			}
			for _, f := range got {
				if f.RuleID == tc.want {
					return
				}
			}
			t.Fatalf("missing %s in %v", tc.want, got)
		})
	}
}

func scanLocal(t *testing.T, tool, command string) []decision.Finding {
	t.Helper()
	input, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	found, err := Scan(context.Background(), Call{Tool: tool, Command: command, Input: input, CWD: "/Users/dev/app", Home: "/Users/dev", Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	enforced := found[:0]
	for _, f := range found {
		if !pack.RecordOnly(f.RuleID) {
			enforced = append(enforced, f)
		}
	}
	return enforced
}
