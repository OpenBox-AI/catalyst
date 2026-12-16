package snapshot

import (
	"os"
	"strings"
	"testing"
)

// Every variable a snapshot's git runs without is one the helper reports: what
// the command inherits and the snapshot does not see cannot be covered.
func TestEveryVariableCleanGitEnvDropsIsReportedAsRedirecting(t *testing.T) {
	for name := range strippedGitEnv {
		for _, spelled := range []string{name, strings.ToLower(name)} {
			env := []string{"PATH=/bin", spelled + "=x"}
			if got, bad := envRedirectsGit(env); !bad || got != name {
				t.Errorf("%s: reported %q %v", spelled, got, bad)
			}
			if kept := cleanGitEnv(env); len(kept) != 1 || kept[0] != "PATH=/bin" {
				t.Errorf("%s: cleanGitEnv kept %v", spelled, kept)
			}
		}
	}
	for _, name := range []string{"GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_12"} {
		if got, bad := envRedirectsGit([]string{name + "=x"}); !bad || got != name {
			t.Errorf("%s: reported %q %v", name, got, bad)
		}
	}
}

func TestOrdinaryEnvironmentDoesNotRedirectGit(t *testing.T) {
	env := []string{"PATH=/bin", "HOME=/home/me", "GIT_AUTHOR_NAME=x", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GITHUB_TOKEN=nope", "=C:=C:\\"}
	if got, bad := envRedirectsGit(env); bad {
		t.Fatalf("reported %q", got)
	}
}

func TestEnvRedirectsGitReadsTheProcessEnvironment(t *testing.T) {
	// Environment order varies across shells and Make. Leave only the
	// variable under test so an inherited Git setting cannot win the scan.
	for _, entry := range os.Environ() {
		if _, redirects := envRedirectsGit([]string{entry}); redirects {
			key, _, _ := strings.Cut(entry, "=")
			t.Setenv(key, "") // Restore the original value at test cleanup.
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("GIT_CONFIG_COUNT", "1")
	if got, bad := EnvRedirectsGit(); !bad || got != "GIT_CONFIG_COUNT" {
		t.Fatalf("reported %q %v", got, bad)
	}
}
