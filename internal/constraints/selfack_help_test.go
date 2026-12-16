package constraints

import (
	"encoding/json"
	"testing"
)

func TestSelfAckVerifiedCommandHelp(t *testing.T) {
	home := t.TempDir()
	tests := []struct {
		name string
		cmd  string
		want string
	}{
		{"compound help", "openbox --help && openbox session --help && openbox checks --help", ""},
		{"safety help", "openbox safety -h", ""},
		{"quoted argv", `"openbox" "session" "--help"`, ""},
		// -h or --help anywhere before "--" is usage: the CLI prints it and
		// runs nothing else (UsageOnly).
		{"argument after help", "openbox session --help unexpected", ""},
		{"help after a write verb", "openbox session answer Q-1 --help", ""},
		{"install verb help", "~/.local/bin/openbox init --provider claude-code -h | head -40", ""},
		{"help after the end of flags", "openbox session answer Q-1 -- --help", ruleSessionCommands},
		{"help after an expansion", `openbox session answer $ARGS --help`, ruleSessionCommands},
		{"install verb without help", "openbox init --provider claude-code", ruleInstallCommands},
		{"nonliteral help", `openbox session "$requested_flag"`, ruleSessionCommands},
		{"incomplete command", "openbox session --help &&", ruleSessionCommands},
		{"existing read scope", "openbox session list", ruleSessionCommands},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in, err := json.Marshal(map[string]string{"command": tc.cmd})
			if err != nil {
				t.Fatal(err)
			}
			if _, got := SelfAckViolation("Bash", in, "", home); got.Rule != tc.want {
				t.Fatalf("rule = %q, want %q", got.Rule, tc.want)
			}
		})
	}
}
