package devconfig

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestPersonalReadsEveryInstalledToolWhenNoneIsBound(t *testing.T) {
	const alone, cloud = `{"mode":"standalone"}`, `{"agent_id":"a"}`
	for _, tc := range []struct {
		name            string
		files           map[string]string
		want            bool
		personal, other []string
	}{
		{"nothing installed", nil, false, nil, nil},
		{"one personal tool", map[string]string{"codex/dev.json": alone}, true, []string{"codex"}, nil},
		{"one enrolled tool", map[string]string{"codex/dev.json": cloud}, false, nil, []string{"codex"}},
		{"both", map[string]string{"claude-code/dev.json": cloud, "codex/dev.json": alone}, false, []string{"codex"}, []string{"claude-code"}},
		{"a broken enrollment", map[string]string{"codex/dev.json": alone, "muse/.env": "X=1"}, false, []string{"codex"}, []string{"muse"}},
		{"unreadable", map[string]string{"codex/dev.json": "{"}, false, nil, []string{"codex"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfig(t)
			t.Cleanup(UnbindForTest())
			home := t.TempDir()
			t.Setenv(EnvHome, home)
			t.Setenv(EnvMode, "")
			for path, body := range tc.files {
				writeJSON(t, filepath.Join(home, filepath.FromSlash(path)), body)
			}
			personal, other := PersonalTools()
			if got := Personal(); got != tc.want || !slices.Equal(personal, tc.personal) || !slices.Equal(other, tc.other) {
				t.Fatalf("Personal = %v, tools %v and %v; want %v, %v and %v", got, personal, other, tc.want, tc.personal, tc.other)
			}
		})
	}
}
