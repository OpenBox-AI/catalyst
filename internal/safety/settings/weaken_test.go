package settings

import (
	"strings"
	"testing"
)

// resolveFile resolves f in an empty directory with no outside layers.
func resolveFile(t *testing.T, f File) Settings {
	t.Helper()
	in := layers{}.inputs(t)
	in.file = &f
	// A planned write counts its own values as sealed, as ResolveWith does.
	in.sealed = map[string]bool{}
	for _, k := range allKeys(f) {
		in.sealed[k] = true
	}
	s, err := resolve(t.TempDir(), in)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWeakensNamesEveryLoosening(t *testing.T) {
	off := false
	recommended := resolveFile(t, File{Version: FileVersion, Preset: "recommended"})
	cases := []struct {
		name  string
		after File
		want  string // a line Weakens must report; "" for none
	}{
		{"a lower preset", File{Version: FileVersion, Preset: "relaxed"}, "preset: recommended to relaxed"},
		{"a check turned off", File{Version: FileVersion, Preset: "recommended", Checks: map[string]string{"personal_data": Off}}, "personal_data: monitor to off"},
		{"safety off", File{Version: FileVersion, Enabled: &off}, "safety: on to off"},
		{"a privacy check pinned at its own mode", File{Version: FileVersion, Preset: "recommended", Checks: map[string]string{"secret_in_tool_result": Monitor}}, ""},
		{"a higher preset", File{Version: FileVersion, Preset: "lockdown"}, ""},
		{"a check raised", File{Version: FileVersion, Preset: "recommended", Checks: map[string]string{"personal_data": Enforce}}, ""},
		{"no change", File{Version: FileVersion, Preset: "recommended"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Weakens(recommended, resolveFile(t, c.after))
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("Weakens = %q, want nothing", got)
				}
				return
			}
			if !strings.Contains(strings.Join(got, "\n"), c.want) {
				t.Fatalf("Weakens = %q, want a line with %q", got, c.want)
			}
		})
	}
}
