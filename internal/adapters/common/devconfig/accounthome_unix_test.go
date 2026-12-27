//go:build !windows

package devconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPasswdHome(t *testing.T) {
	const file = "root:x:0:0:root:/root:/bin/sh\n# note\ndev:x:1000:1000:Dev:/home/dev:/bin/zsh\n"
	if got := passwdHome(file, 1000); got != "/home/dev" {
		t.Fatalf("home = %q", got)
	}
	if got := passwdHome(file, 4242); got != "" {
		t.Fatalf("an account the file does not list has home %q", got)
	}
}

func fakeGetent(t *testing.T, script string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "getent")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLookupHomeAsksTheSystem(t *testing.T) {
	const entry = "echo dev:x:4242:4242:Dev:/net/home/dev:/bin/sh"
	good := fakeGetent(t, entry)
	if os.Getuid() != 0 && lookupHome([]string{good}, 4242) != "" {
		t.Fatal("a getent the developer could have written was run")
	}
	meAsAdmin(t)
	missing := filepath.Join(t.TempDir(), "getent")
	if got := lookupHome([]string{missing, good}, 4242); got != "/net/home/dev" {
		t.Fatalf("home = %q", got)
	}
	seen := filepath.Join(t.TempDir(), "environment")
	t.Setenv("LD_PRELOAD_FIXTURE", "from-the-agent")
	lookupHome([]string{fakeGetent(t, "/usr/bin/env > '"+seen+"'\n"+entry)}, 4242)
	if raw, err := os.ReadFile(seen); err != nil || strings.Contains(string(raw), "from-the-agent") {
		t.Fatalf("getent's environment = %q, %v", raw, err)
	}
	for name, script := range map[string]string{
		"another account": "echo dev:x:1:1:Dev:/net/home/dev:/bin/sh", "a relative home": "echo dev:x:4242:4242:Dev:home:/bin/sh",
		"no answer": "exit 2", "garbage": "echo no",
	} {
		if got := lookupHome([]string{fakeGetent(t, script)}, 4242); got != "" {
			t.Errorf("%s: home = %q", name, got)
		}
	}
	start := time.Now()
	if got := lookupHome([]string{fakeGetent(t, "exec /bin/sleep 20")}, 4242); got != "" || time.Since(start) > 3*lookupTimeout {
		t.Fatalf("a slow lookup held the hook for %s and gave %q", time.Since(start), got)
	}
}
