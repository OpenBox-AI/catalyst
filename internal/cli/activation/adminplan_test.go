//go:build !windows

package activation

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// adminHome is a fake user home whose owner is the test's own uid, resolved by
// the plan loader through the lookup seam instead of the real directory.
func adminHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	prev := lookupHomeFn
	lookupHomeFn = func(uid int) (string, error) {
		if uid != os.Getuid() {
			t.Fatalf("looked up uid %d, want %d", uid, os.Getuid())
		}
		return home, nil
	}
	t.Cleanup(func() { lookupHomeFn = prev })
	return home
}

func samplePlan() AdminPlan {
	return AdminPlan{Purpose: AdminPurposeActivate, Ops: []AdminOp{
		{Kind: AdminOpTrustCA},
		{Kind: AdminOpSetScope, Args: map[string]string{"service": "Wi-Fi", "pac_url": "http://127.0.0.1:8790/proxy.pac"}},
	}}
}

func TestAdminPlanRoundTrip(t *testing.T) {
	home := adminHome(t)
	written, err := WriteAdminPlan(home, samplePlan())
	if err != nil {
		t.Fatalf("WriteAdminPlan: %v", err)
	}
	if filepath.Dir(written.Path) != AdminDir(home) || written.ID == "" || written.UID != os.Getuid() {
		t.Fatalf("written = %+v", written)
	}
	for path, want := range map[string]os.FileMode{AdminDir(home): 0o700, written.Path: 0o600} {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != want {
			t.Fatalf("%s mode = %v (%v), want %v", path, fi.Mode().Perm(), err, want)
		}
	}
	got, err := LoadAdminPlan(written.Path)
	if err != nil {
		t.Fatalf("LoadAdminPlan: %v", err)
	}
	if got.ID != written.ID || got.Home != home || len(got.Ops) != 2 || got.Ops[1].Args["service"] != "Wi-Fi" {
		t.Fatalf("loaded = %+v", got)
	}
}

func TestAdminPlanRejections(t *testing.T) {
	cases := map[string]func(t *testing.T, home, path string) string{
		"symlinked file": func(t *testing.T, home, path string) string {
			link := filepath.Join(AdminDir(home), "plan-link.json")
			if err := os.Symlink(path, link); err != nil {
				t.Fatal(err)
			}
			return link
		},
		"symlinked dir": func(t *testing.T, home, path string) string {
			real := filepath.Join(home, "elsewhere")
			if err := os.Rename(AdminDir(home), real); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, AdminDir(home)); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"file mode": func(t *testing.T, _, path string) string {
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"dir mode": func(t *testing.T, home, path string) string {
			if err := os.Chmod(AdminDir(home), 0o755); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"hard link": func(t *testing.T, home, path string) string {
			if err := os.Link(path, filepath.Join(home, "second-name.json")); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"wrong owner": func(t *testing.T, _, path string) string {
			prev := ownerFn
			ownerFn = func(fi os.FileInfo) (int, uint64, bool) {
				uid, nlink, ok := prev(fi)
				if !fi.IsDir() {
					uid++
				}
				return uid, nlink, ok
			}
			t.Cleanup(func() { ownerFn = prev })
			return path
		},
		"path outside": func(t *testing.T, home, path string) string {
			other := filepath.Join(home, "other", "admin")
			if err := os.MkdirAll(other, 0o700); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			moved := filepath.Join(other, filepath.Base(path))
			if err := os.WriteFile(moved, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			return moved
		},
		"unknown kind": func(t *testing.T, _, path string) string {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(raw), AdminOpTrustCA, "run_shell", 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		},
		"relative path": func(t *testing.T, _, path string) string { return filepath.Base(path) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			home := adminHome(t)
			written, err := WriteAdminPlan(home, samplePlan())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := LoadAdminPlan(mutate(t, home, written.Path)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestAdminPlanRefusesUnsafeArguments(t *testing.T) {
	home := adminHome(t)
	for name, op := range map[string]AdminOp{
		"newline service":  {Kind: AdminOpSetScope, Args: map[string]string{"service": "Wi\nFi", "pac_url": "http://127.0.0.1:1/p"}},
		"remote pac":       {Kind: AdminOpSetScope, Args: map[string]string{"service": "Wi-Fi", "pac_url": "http://evil.example/p"}},
		"localhost pac":    {Kind: AdminOpSetScope, Args: map[string]string{"service": "Wi-Fi", "pac_url": "http://localhost:1/p"}},
		"unknown argument": {Kind: AdminOpTrustCA, Args: map[string]string{"path": "/tmp/ca.pem"}},
		"bad fingerprint":  {Kind: AdminOpDeleteCA, Args: map[string]string{"sha1": "not-hex"}},
	} {
		if _, err := WriteAdminPlan(home, AdminPlan{Purpose: AdminPurposeActivate, Ops: []AdminOp{op}}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAdminPlanFreshness(t *testing.T) {
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		created time.Time
		ok      bool
	}{
		"fresh":  {now.Add(-14 * time.Minute), true},
		"stale":  {now.Add(-16 * time.Minute), false},
		"future": {now.Add(5 * time.Minute), false},
	} {
		err := AdminPlan{CreatedAt: c.created}.CheckFresh(now)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The privileged step resolves the plan owner's home with os/user, and the
// CLI is built with cgo off; this pins that the lookup still works then.
func TestLookupIdWithoutCgo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no uid on Windows")
	}
	u, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil {
		t.Fatalf("LookupId: %v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(u.HomeDir) != filepath.Clean(home) {
		t.Fatalf("LookupId home = %q, want %q", u.HomeDir, home)
	}
}
