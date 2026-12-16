package devconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTeamPresenceIsOffUntilTurnedOn(t *testing.T) {
	t.Setenv(EnvHome, t.TempDir())
	t.Setenv(EnvTeamPresence, "")
	if on, src, err := TeamPresence(); on || src != "default" || err != nil {
		t.Fatalf("default: %v %s %v", on, src, err)
	}
	if err := SetTeamPresenceAudience("group:0b9a7c1e-1111-4222-8333-444455556666"); err != nil {
		t.Fatal(err)
	}
	if err := SetTeamPresence(true); err != nil {
		t.Fatal(err)
	}
	if !ResolveTeamPresence() {
		t.Fatal("not on after set")
	}
	g, ok := ResolveTeamPresenceGroups()
	if !ok || len(g) != 1 || g[0] != "0b9a7c1e-1111-4222-8333-444455556666" {
		t.Fatalf("groups %v %v (setting the choice kept the audience)", g, ok)
	}
	t.Setenv(EnvTeamPresence, "0")
	if ResolveTeamPresence() {
		t.Fatal("env did not turn it off")
	}
}

func TestTeamPresenceAudienceIsValidated(t *testing.T) {
	t.Setenv(EnvHome, t.TempDir())
	for _, bad := range []string{"everyone", "group:nope", "org,group:x"} {
		if err := SetTeamPresenceAudience(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if g, err := ParseTeamPresenceAudience("org"); err != nil || g != nil {
		t.Fatalf("org: %v %v", g, err)
	}
	// A damaged audience shares with nobody rather than the organization.
	home, _ := Home()
	if err := os.WriteFile(filepath.Join(home, teamPresenceFileName), []byte(`{"enabled":true,"audience":"group:bad"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ResolveTeamPresenceGroups(); ok {
		t.Fatal("a damaged audience resolved")
	}
}
