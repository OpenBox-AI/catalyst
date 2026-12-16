package settings

import (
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
		{name: "new profile", source: "default", want: true},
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
