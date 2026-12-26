package settings

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestUnifiedAutonomousJudgingMigratesLegacyChoices(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name    string
		judging bool
		source  string
		ask     *bool
		sealed  bool
		want    bool
	}{
		{name: "new profile asks the developer", source: "default"},
		{name: "previous judging on only", judging: true, source: "legacy"},
		{name: "previous ASK on only", source: "default", ask: &on, sealed: true},
		{name: "both previously on", judging: true, source: "legacy", ask: &on, sealed: true, want: true},
		{name: "unconfirmed ASK on", judging: true, source: "legacy", ask: &on},
		{name: "explicit ASK off", source: "default", ask: &off},
		{name: "unified off", judging: false, source: "user", ask: &on, sealed: true},
		{name: "unified on", judging: true, source: "user", ask: &off, want: true},
		{name: "managed off", source: "managed", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv(devconfig.EnvManagedConfig, "")
			if tc.sealed {
				useMemStore(t)
				approvalsigtest.Confirmed(t, false)
				if err := SaveConfirmed(dir, File{AgentDecidesAsk: tc.ask}, []string{KeyAgentDecidesAsk}); err != nil {
					t.Fatal(err)
				}
			} else if tc.ask != nil {
				raw := `{"version":1,"agent_decides_ask":false}`
				if *tc.ask {
					raw = `{"version":1,"agent_decides_ask":true}`
				}
				writeFile(t, dir, raw)
			}
			got, _, err := resolveAutonomousJudging(dir, tc.judging, tc.source)
			if err != nil || got != tc.want {
				t.Fatalf("enabled = %t, error = %v; want %t", got, err, tc.want)
			}
		})
	}
}

// Nothing chosen asks the developer about held actions, but leaves the checker
// on where nobody can be asked. An explicit off turns both off.
func TestCheckerStaysOnUntilAgentDecisionsAreTurnedOff(t *testing.T) {
	for _, tc := range []struct {
		name, config   string
		agent, checker bool
	}{
		{name: "nothing chosen", config: `{}`, checker: true},
		{name: "turned off", config: `{"local_constraints":{"autonomous_judging":false},"locked":["local_constraints"]}`},
		{name: "turned on", config: `{"local_constraints":{"autonomous_judging":true},"locked":["local_constraints"]}`, agent: true, checker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(devconfig.EnvHome, t.TempDir())
			managed := filepath.Join(t.TempDir(), "managed.json")
			if err := os.WriteFile(managed, []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(devconfig.EnvManagedConfig, managed)
			dir := t.TempDir()
			agent, _, _, err := ResolveAutonomousJudging(dir)
			if err != nil || agent != tc.agent {
				t.Errorf("agent decides = %t, %v; want %t", agent, err, tc.agent)
			}
			checker, err := CheckerDecidesAsk(dir)
			if err != nil || checker != tc.checker {
				t.Errorf("checker decides = %t, %v; want %t", checker, err, tc.checker)
			}
		})
	}
}
