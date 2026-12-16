package devconfig

import (
	"os"
	"path/filepath"
	"testing"
)

// The OpenBox home the process resolves is the real one when it is, holds or
// leads to the account's own, however the environment was bent to say
// otherwise; and a folder that is only named like a temporary one is not.
func TestResolveHomeIdentity(t *testing.T) {
	accountHomes := AccountHomes()
	if len(accountHomes) == 0 {
		t.Skip("no account home on this system")
	}
	real := filepath.Join(accountHomes[0], ".openbox")

	t.Run("the default home is the real one", func(t *testing.T) {
		t.Setenv(EnvHome, "")
		id, err := ResolveHomeIdentity()
		if err != nil || !id.IsReal {
			t.Fatalf("default home: %+v, %v", id, err)
		}
	})
	t.Run("OPENBOX_HOME set to the real one", func(t *testing.T) {
		t.Setenv(EnvHome, real)
		if id, _ := ResolveHomeIdentity(); !id.IsReal {
			t.Fatalf("%+v", id)
		}
	})
	t.Run("a temporary folder is not the real one", func(t *testing.T) {
		t.Setenv(EnvHome, filepath.Join(t.TempDir(), "o"))
		if id, err := ResolveHomeIdentity(); err != nil || id.IsReal {
			t.Fatalf("%+v, %v", id, err)
		}
	})
	t.Run("a link in a temporary folder to the real home", func(t *testing.T) {
		if err := os.MkdirAll(real, 0o700); err != nil {
			t.Skip("cannot make the real home here")
		}
		dir := t.TempDir()
		link := filepath.Join(dir, ".openbox")
		if err := os.Symlink(real, link); err != nil {
			t.Skipf("no symlinks: %v", err)
		}
		t.Setenv(EnvHome, link)
		if id, _ := ResolveHomeIdentity(); !id.IsReal {
			t.Fatalf("a link to the real home read as throwaway: %+v", id)
		}
	})
	t.Run("a link above a folder not yet made", func(t *testing.T) {
		dir := t.TempDir()
		link := filepath.Join(dir, "h")
		if err := os.Symlink(accountHomes[0], link); err != nil {
			t.Skipf("no symlinks: %v", err)
		}
		t.Setenv(EnvHome, filepath.Join(link, ".openbox", "new"))
		if id, _ := ResolveHomeIdentity(); !id.IsReal {
			t.Fatalf("a not-yet-made folder under a link to the real home read as throwaway: %+v", id)
		}
	})
	t.Run("a folder holding the real home", func(t *testing.T) {
		t.Setenv(EnvHome, filepath.Dir(accountHomes[0]))
		if id, _ := ResolveHomeIdentity(); !id.IsReal {
			t.Fatalf("%+v", id)
		}
	})
	t.Run("a relative home is an error", func(t *testing.T) {
		t.Setenv(EnvHome, "relative/home")
		if _, err := ResolveHomeIdentity(); err == nil {
			t.Fatal("a relative OPENBOX_HOME resolved")
		}
	})
}
