package devconfig

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalConstraintsPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, user, managed, env string
		want                     LocalConstraintsPolicy
	}{
		{"default", `{}`, `{}`, "", LocalConstraintsPolicy{true, LocalActionNotify}},
		{"empty object", `{"local_constraints":{}}`, `{}`, "", LocalConstraintsPolicy{true, LocalActionNotify}},
		// A value that lowers protection counts only sealed (devseals.go):
		// written by hand it is ignored.
		{"disabled by hand", `{"local_constraints":{"enabled":false}}`, `{}`, "", LocalConstraintsPolicy{true, LocalActionNotify}},
		{"block", `{"local_constraints":{"action":"block"}}`, `{}`, "", LocalConstraintsPolicy{true, LocalActionBlock}},
		{"managed default", `{}`, `{"local_constraints":{"action":"block"}}`, "", LocalConstraintsPolicy{true, LocalActionBlock}},
		{"user notify below a managed block by hand", `{"local_constraints":{"action":"notify"}}`, `{"local_constraints":{"action":"block"}}`, "", LocalConstraintsPolicy{true, LocalActionBlock}},
		{"locked", `{"local_constraints":{"enabled":false,"action":"notify"}}`, `{"local_constraints":{"enabled":true,"action":"block"},"locked":["local_constraints"]}`, "0", LocalConstraintsPolicy{true, LocalActionBlock}},
		// The environment can only turn local checks on.
		{"environment cannot disable", `{"local_constraints":{"action":"block"}}`, `{}`, "0", LocalConstraintsPolicy{true, LocalActionBlock}},
		{"environment enables", `{"local_constraints":{"enabled":false}}`, `{}`, "1", LocalConstraintsPolicy{true, LocalActionNotify}},
		// A managed file that does not parse locks the strictest policy.
		{"broken managed locks strictest", `{"local_constraints":{"enabled":false,"action":"notify"}}`, `{not json`, "", LocalConstraintsPolicy{true, LocalActionBlock}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfig(t)
			p := DefaultConfigPath()
			mp := filepath.Join(t.TempDir(), "managed.json")
			writeJSON(t, p, tc.user)
			writeJSON(t, mp, tc.managed)
			t.Setenv(EnvManagedConfig, mp)
			t.Setenv(EnvLocalConstraints, tc.env)
			if tc.env == "" {
				os.Unsetenv(EnvLocalConstraints)
			}
			got, err := ResolveLocalConstraintsPolicy()
			if err != nil || got != tc.want {
				t.Fatalf("policy = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestLocalConstraintsRejectsOldShapeAndInvalidAction(t *testing.T) {
	for _, body := range []string{`{"local_constraints":true}`, `{"local_constraints":false}`, `{"local_constraints":{"action":"ignore"}}`} {
		t.Run(body, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "dev.json")
			writeJSON(t, p, body)
			if _, err := Load(p); !errors.Is(err, ErrLocalConstraintsConfig) {
				t.Fatalf("Load: %v", err)
			}
			if err := WriteConfig(p, Update{BaseURL: "https://example.invalid"}); !errors.Is(err, ErrLocalConstraintsConfig) {
				t.Fatalf("WriteConfig: %v", err)
			}
			raw, _ := os.ReadFile(p)
			if string(raw) != body {
				t.Fatalf("invalid configuration was overwritten: %s", raw)
			}
		})
	}
}

func TestLocalConstraintsPolicyIsPerTool(t *testing.T) {
	t.Setenv(EnvHome, t.TempDir())
	t.Setenv(EnvConfigPath, "")
	t.Setenv(EnvManagedConfig, filepath.Join(t.TempDir(), "absent"))
	t.Setenv(EnvLocalConstraints, "")
	os.Unsetenv(EnvLocalConstraints)
	p, _ := DevConfigPathFor("claude-code")
	writeJSON(t, p, `{"local_constraints":{"action":"block"}}`)
	cc, err := ResolveLocalConstraintsPolicyFor("claude-code")
	if err != nil || cc.Action != LocalActionBlock {
		t.Fatalf("claude-code: %+v %v", cc, err)
	}
	cx, err := ResolveLocalConstraintsPolicyFor("codex")
	if err != nil || cx != (LocalConstraintsPolicy{true, LocalActionNotify}) {
		t.Fatalf("codex: %+v %v", cx, err)
	}
}

func TestLocalConstraintsPolicyStandaloneDefaultsToNotify(t *testing.T) {
	notify := LocalConstraintsPolicy{true, LocalActionNotify}
	block := LocalConstraintsPolicy{true, LocalActionBlock}
	for _, tc := range []struct {
		name, user, managed, modeEnv string
		want                         LocalConstraintsPolicy
		wantSource                   string
	}{
		{"cloud default is notify", `{}`, `{}`, "-", notify, "default"},
		{"standalone default is notify", `{"mode":"standalone"}`, `{}`, "-", notify, "default"},
		{"standalone from the environment", `{}`, `{}`, "standalone", notify, "default"},
		{"standalone with an empty object", `{"mode":"standalone","local_constraints":{}}`, `{}`, "-", notify, "default"},
		{"standalone as init writes it", `{"mode":"standalone","agent_id":"agent-1","telemetry":true}`, `{}`, "-", notify, "default"},
		{"explicit notify in dev.json", `{"mode":"standalone","local_constraints":{"action":"notify"}}`, `{}`, "-", notify, "config"},
		{"explicit user block in standalone", `{"mode":"standalone","local_constraints":{"action":"block"}}`, `{}`, "-", block, "config"},
		{"explicit user block in standalone from the environment", `{"local_constraints":{"action":"block"}}`, `{}`, "standalone", block, "config"},
		{"unlocked managed block in standalone", `{"mode":"standalone"}`, `{"local_constraints":{"action":"block"}}`, "-", block, "managed"},
		{"locked managed block in standalone", `{"mode":"standalone","local_constraints":{"action":"notify"}}`, `{"local_constraints":{"action":"block"},"locked":["local_constraints"]}`, "-", block, "managed-lock"},
		{"broken managed file locks block in standalone", `{"mode":"standalone","local_constraints":{"action":"notify"}}`, `{not json`, "-", block, "managed-invalid"},
		{"explicit managed notify wins", `{"mode":"standalone"}`, `{"local_constraints":{"action":"notify"}}`, "-", notify, "managed"},
		{"standalone ignores enabled false written by hand", `{"mode":"standalone","local_constraints":{"enabled":false}}`, `{}`, "-", notify, "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupModeLayers(t, tc.user, tc.managed, tc.modeEnv)
			t.Setenv(EnvLocalConstraints, "")
			os.Unsetenv(EnvLocalConstraints)
			got, source, err := ResolveLocalConstraintsPolicySource()
			if err != nil || got != tc.want || source != tc.wantSource {
				t.Fatalf("policy = %+v source %q, %v; want %+v source %q", got, source, err, tc.want, tc.wantSource)
			}
		})
	}
}

// A dev.json that says block keeps it through every re-run of the standalone
// init's config write: the desktop app re-runs init on each update, and init
// never writes the action.
func TestStandaloneInitConfigWriteKeepsAnExplicitBlock(t *testing.T) {
	setupModeLayers(t, "", "", "-")
	t.Setenv(EnvConfigPath, "")
	t.Setenv(EnvLocalConstraints, "")
	os.Unsetenv(EnvLocalConstraints)
	p, err := DevConfigPathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	writeJSON(t, p, `{"mode":"standalone","agent_id":"agent-1","local_constraints":{"enabled":true,"action":"block"}}`)
	on := true
	for run := 1; run <= 2; run++ {
		if err := WriteConfig(p, Update{Mode: ModeStandalone, AgentID: "agent-1", Telemetry: &on}); err != nil {
			t.Fatalf("run %d: WriteConfig: %v", run, err)
		}
		got, err := ResolveLocalConstraintsPolicyFor("claude-code")
		if err != nil || got != (LocalConstraintsPolicy{true, LocalActionBlock}) {
			t.Fatalf("run %d: policy = %+v, %v; want block", run, got, err)
		}
	}
	// And a tool that never chose an action stays on the default through both.
	q, _ := DevConfigPathFor("codex")
	for run := 1; run <= 2; run++ {
		if err := WriteConfig(q, Update{Mode: ModeStandalone, AgentID: "agent-2", Telemetry: &on}); err != nil {
			t.Fatalf("run %d: WriteConfig: %v", run, err)
		}
		got, err := ResolveLocalConstraintsPolicyFor("codex")
		if err != nil || got != (LocalConstraintsPolicy{true, LocalActionNotify}) {
			t.Fatalf("run %d: codex policy = %+v, %v; want notify", run, got, err)
		}
		raw, _ := os.ReadFile(q)
		if strings.Contains(string(raw), "local_constraints") {
			t.Fatalf("run %d: init's config write added local_constraints:\n%s", run, raw)
		}
	}
}
