package devconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// sealedWrite writes u to the dev.json at path the way `openbox config set`
// does once the developer confirmed it: the values that lower protection
// sealed, every moved key's generation advanced.
func sealedWrite(t *testing.T, path string, u Update) {
	t.Helper()
	cur, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	next := u.Apply(cur)
	for k, v := range sealedValues(next) {
		if sealedValues(cur)[k] != v || u.SecretDetection != nil && k == KeySecretDetection {
			keys = append(keys, k)
		}
	}
	items := SealItems(path, cur, next, keys)
	seals, err := weakening.NewPlan(items).Execute("")
	if err != nil {
		t.Fatal(err)
	}
	u.Seals = SealsUpdate(path, items, seals)
	if err := WriteConfig(path, u); err != nil {
		t.Fatal(err)
	}
}

func sealTestLayers(t *testing.T, managed string) string {
	t.Helper()
	isolateConfig(t)
	t.Cleanup(approvalsigtest.Use())
	approvalsigtest.Confirmed(t, false)
	mp := filepath.Join(t.TempDir(), "managed.json")
	if managed != "" {
		writeJSON(t, mp, managed)
	}
	t.Setenv(EnvManagedConfig, mp)
	for _, name := range []string{EnvSecretDetection, EnvLocalConstraints, EnvOrgConstraints} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	path := DefaultConfigPath()
	writeJSON(t, path, `{}`)
	return path
}

// The reviewer's probe: {"secret_detection":false} written by hand leaves
// detection on, and doctor names the ignored value; set through `config set`
// (sealed with the confirmation) it takes effect.
func TestHandWrittenSecretDetectionOffIsIgnored(t *testing.T) {
	path := sealTestLayers(t, "")
	writeJSON(t, path, `{"secret_detection":false}`)
	if !ResolveSecretDetection() {
		t.Fatal("a hand-written secret_detection:false turned detection off")
	}
	if v, src := resolveBoolWithSource("secret_detection", func(c DevConfig) *bool { return c.SecretDetection }, true, EnvSecretDetection); !v || src != SourceDefault {
		t.Fatalf("source = %v %s, want the default", v, src)
	}
	notes, err := UnsealedAt(path)
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0], "secret_detection=false ignored") {
		t.Fatalf("UnsealedAt = %q, %v", notes, err)
	}

	writeJSON(t, path, `{}`)
	off := false
	sealedWrite(t, path, Update{SecretDetection: &off})
	if ResolveSecretDetection() {
		t.Fatal("a confirmed secret_detection:false did not take effect")
	}
	if v, _, _ := ResolveBoolAtWithSource(path, "secret_detection"); v {
		t.Fatal("ResolveBoolAtWithSource ignored the sealed value")
	}
	if notes, _ := UnsealedAt(path); len(notes) != 0 {
		t.Fatalf("a sealed value was reported: %q", notes)
	}
}

// Every dev.json value that lowers protection: by hand it is ignored; sealed
// it counts; a sealed copy written back after the developer raised it is
// ignored again.
func TestDevJSONLoweringValuesAreSealedAndNotReplayable(t *testing.T) {
	off, on := false, true
	cases := []struct {
		name, managed, hand string
		lower, raise        Update
		lowered             func() bool
	}{
		{"secret_detection", "", `{"secret_detection":false}`,
			Update{SecretDetection: &off}, Update{SecretDetection: &on}, func() bool { return !ResolveSecretDetection() }},
		{"org_constraints", "", `{"org_constraints":false}`,
			Update{OrgConstraints: &off}, Update{OrgConstraints: &on}, func() bool { return !ResolveOrgConstraints() }},
		{"local_constraints.enabled", "", `{"local_constraints":{"enabled":false}}`,
			Update{LocalConstraints: &LocalConstraintsConfig{Enabled: &off}}, Update{LocalConstraints: &LocalConstraintsConfig{Enabled: &on}},
			func() bool { return !ResolveLocalConstraints() }},
		{"local_constraints.autonomous_judging", "", `{"local_constraints":{"autonomous_judging":true}}`,
			Update{LocalConstraints: &LocalConstraintsConfig{AutonomousJudging: &on}},
			Update{LocalConstraints: &LocalConstraintsConfig{AutonomousJudging: &off}},
			func() bool { enabled, _, _, _ := ResolveAutonomousJudging(); return enabled }},
		{"local_constraints.action", `{"local_constraints":{"action":"block"}}`, `{"local_constraints":{"action":"notify"}}`,
			Update{LocalConstraints: &LocalConstraintsConfig{Action: LocalActionNotify}}, Update{LocalConstraints: &LocalConstraintsConfig{Action: LocalActionBlock}},
			func() bool { p, _ := ResolveLocalConstraintsPolicy(); return p.Action == LocalActionNotify }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := sealTestLayers(t, c.managed)
			if c.name == KeyAutonomousJudging {
				var err error
				path, err = AutonomousJudgingPath()
				if err != nil {
					t.Fatal(err)
				}
			}
			writeJSON(t, path, c.hand)
			if c.lowered() {
				t.Fatal("the hand-written value counted")
			}
			writeJSON(t, path, `{}`)
			sealedWrite(t, path, c.lower)
			if !c.lowered() {
				t.Fatal("the sealed value did not count")
			}
			if c.name == KeyAutonomousJudging {
				sealedWrite(t, path, Update{Findings: &on})
				if !c.lowered() {
					t.Fatal("an unrelated config change revoked the opt-in")
				}
			}
			copyRaw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			sealedWrite(t, path, c.raise)
			if c.lowered() {
				t.Fatal("the raise did not take effect")
			}
			writeJSON(t, path, string(copyRaw))
			if c.lowered() {
				t.Fatal("a sealed copy written back after the raise counted")
			}
			if notes, _ := UnsealedAt(path); len(notes) != 1 {
				t.Fatalf("UnsealedAt = %q, want the replayed value named", notes)
			}
		})
	}
}

// A dev.json value no lower than the default needs no seal; one that a
// managed lock overrides is not reported.
func TestDevJSONRaisingNeedsNoSeal(t *testing.T) {
	path := sealTestLayers(t, "")
	writeJSON(t, path, `{"secret_detection":true,"local_constraints":{"action":"block"}}`)
	if !ResolveSecretDetection() {
		t.Fatal("secret detection off")
	}
	if p, _ := ResolveLocalConstraintsPolicy(); p.Action != LocalActionBlock {
		t.Fatalf("a hand-written block (a raise) did not count: %+v", p)
	}
	if items := SealItems(path, DevConfig{}, DevConfig{SecretDetection: new(bool)}, []string{KeySecretDetection}); len(items) != 1 || !items[0].Lowers {
		t.Fatalf("SealItems for secret_detection off = %+v", items)
	}
}

// A lowering value already in the file by hand is sealed when the developer
// sets that same value through config set, and only then: a write of another
// key leaves it ignored.
func TestDevJSONSealsAHandWrittenValueOnlyWhenSet(t *testing.T) {
	path := sealTestLayers(t, "")
	writeJSON(t, path, `{"secret_detection":false}`)
	off, on := false, true
	sealedWrite(t, path, Update{Findings: &on})
	if !ResolveSecretDetection() {
		t.Fatal("a write of another key sealed the hand-written value")
	}
	sealedWrite(t, path, Update{SecretDetection: &off})
	if ResolveSecretDetection() {
		t.Fatal("setting the hand-written value through config set did not seal it")
	}
}

func TestSecretDetectionEnvironmentCanOnlyTighten(t *testing.T) {
	for _, tc := range []struct {
		name, managed, user, override string
		want                          bool
		source                        Source
	}{
		{"zero", "", "", "0", true, SourceDefault},
		{"false", "", "unsealed", "false", true, SourceDefault},
		{"empty", "", "", "", true, SourceDefault},
		{"invalid", "", "", "invalid", true, SourceDefault},
		{"confirmed", "", "sealed", "0", false, SourceUser},
		{"tightened", "", "sealed", "1", true, SourceEnv},
		{"locked off", `{"secret_detection":false,"locked":["secret_detection"]}`, "", "1", false, SourceManaged},
		{"locked on", `{"secret_detection":true,"locked":["secret_detection"]}`, "unsealed", "0", true, SourceManaged},
		{"broken", "{", "", "0", true, SourceManaged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := sealTestLayers(t, tc.managed)
			switch tc.user {
			case "sealed":
				sealedWrite(t, path, Update{SecretDetection: new(bool)})
			case "unsealed":
				writeJSON(t, path, `{"secret_detection":false}`)
			}
			t.Setenv(EnvSecretDetection, tc.override)
			p := EffectivePosture()
			at := resolveBoolAt(KeySecretDetection, func(c DevConfig) *bool { return c.SecretDetection }, true, EnvSecretDetection, path)
			v, src, ok := ResolveBoolAtWithSource(path, KeySecretDetection)
			if !ok || ResolveSecretDetection() != tc.want || at != tc.want || v != tc.want || src != tc.source || p.SecretDetection != tc.want || p.ConfigSource[KeySecretDetection] != string(tc.source) {
				t.Fatalf("runtime %v, path %v, settings %v/%s, posture %v/%s, want %v/%s", ResolveSecretDetection(), at, v, src, p.SecretDetection, p.ConfigSource[KeySecretDetection], tc.want, tc.source)
			}
			if !IsTruthy(tc.override) && !strings.Contains(strings.Join(LooseningSources(), "\n"), EnvSecretDetection) {
				t.Fatal("doctor omitted ignored environment setting")
			}
		})
	}
}

func TestSecretDetectionOptOutDoesNotFollowCopiedConfig(t *testing.T) {
	path := sealTestLayers(t, "")
	sealedWrite(t, path, Update{SecretDetection: new(bool)})
	if ResolveSecretDetection() {
		t.Fatal("original opt-out was not active")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "dev.json")
	writeJSON(t, copyPath, string(raw))
	t.Setenv(EnvConfigPath, copyPath)
	t.Setenv(EnvSecretDetection, "0")
	if v, src, ok := ResolveBoolAtWithSource(copyPath, KeySecretDetection); !ok || !v || src != SourceDefault || !ResolveSecretDetection() {
		t.Fatal("copied opt-out or environment weakened detection at a new path")
	}
}
