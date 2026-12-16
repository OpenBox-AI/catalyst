package devconfig

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// releaseBuildForTest makes this test run as a release build.
func releaseBuildForTest(t *testing.T) {
	t.Helper()
	prev := BuildChannel
	BuildChannel = ReleaseChannel
	t.Cleanup(func() { BuildChannel = prev })
}

func unsetEnv(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
}

func TestBuildChannelDefaultsToDevelopment(t *testing.T) {
	if ReleaseBuild() || !DevBuild() {
		t.Fatalf("a test binary must be a development build (BuildChannel=%q)", BuildChannel)
	}
	releaseBuildForTest(t)
	if !ReleaseBuild() || DevBuild() {
		t.Fatal("BuildChannel=release must read as a release build")
	}
}

func TestManagedConfigEnvHonouredOnlyInDevBuilds(t *testing.T) {
	p := filepath.Join(t.TempDir(), "managed.json")
	t.Setenv(EnvManagedConfig, p)
	if got := ManagedConfigPath(); got != p {
		t.Fatalf("dev build: path = %q, want the override %q", got, p)
	}
	releaseBuildForTest(t)
	if got := ManagedConfigPath(); got == p {
		t.Fatalf("release build honoured %s", EnvManagedConfig)
	}
}

func TestBrokenManagedConfigFailsClosed(t *testing.T) {
	warn := setupModeLayers(t, `{"mode":"standalone","org_constraints":false,"local_constraints":{"enabled":false}}`, `{"mode":`, "-")
	unsetEnv(t, EnvLocalConstraints, EnvOrgConstraints)
	path, broken := ManagedConfigBroken()
	if !broken || path != os.Getenv(EnvManagedConfig) {
		t.Fatalf("ManagedConfigBroken = (%q, %t), want the managed path and true", path, broken)
	}
	if !Managed().Broken {
		t.Error("Managed().Broken = false")
	}
	if got := ResolveMode(); got != ModeCloud {
		t.Errorf("mode = %q, want cloud (strictest) under a broken managed file", got)
	}
	if !ResolveOrgConstraints() {
		t.Error("org_constraints must be locked on under a broken managed file")
	}
	if p, _ := ResolveLocalConstraintsPolicy(); p != (LocalConstraintsPolicy{true, LocalActionBlock}) {
		t.Errorf("local constraints = %+v, want enabled block", p)
	}
	if !resolveBool("secret_detection", func(c DevConfig) *bool { return c.SecretDetection }, false, EnvSecretDetection) {
		t.Error("secret_detection must be locked on under a broken managed file")
	}
	if !containsSub(LooseningSources(), "cannot be read or parsed") {
		t.Errorf("doctor sources do not name the broken file: %v", LooseningSources())
	}
	_ = warn
}

func TestUnreadableManagedConfigIsBroken(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes do not deny reads here")
	}
	setupModeLayers(t, `{}`, `{}`, "-")
	if err := os.Chmod(os.Getenv(EnvManagedConfig), 0); err != nil {
		t.Fatal(err)
	}
	if _, broken := ManagedConfigBroken(); !broken {
		t.Fatal("an unreadable managed file must read as broken, not absent")
	}
}

func TestModeEnvIsTightenOnly(t *testing.T) {
	t.Run("ignored on a registered cloud install", func(t *testing.T) {
		warn := setupModeLayers(t, `{"agent_id":"agent-1"}`, "", ModeStandalone)
		if got := ResolveMode(); got != ModeCloud {
			t.Fatalf("mode = %q, want cloud", got)
		}
		ResolveMode()
		if n := strings.Count(warn.String(), "is ignored"); n != 1 {
			t.Fatalf("want exactly one warning, got %d: %q", n, warn.String())
		}
		if !containsSub(LooseningSources(), "set and ignored") {
			t.Errorf("doctor sources: %v", LooseningSources())
		}
	})
	t.Run("ignored on a dev.json that does not parse", func(t *testing.T) {
		warn := setupModeLayers(t, `{"agent_id":`, "", ModeStandalone)
		if got := ResolveMode(); got != ModeCloud {
			t.Fatalf("mode = %q, want cloud", got)
		}
		if !strings.Contains(warn.String(), "does not parse") {
			t.Fatalf("warning = %q", warn.String())
		}
		if !containsSub(LooseningSources(), "set and ignored: this tool's dev.json does not parse") {
			t.Errorf("doctor sources: %v", LooseningSources())
		}
	})
	t.Run("honoured with no registered agent", func(t *testing.T) {
		setupModeLayers(t, `{}`, "", ModeStandalone)
		if got := ResolveMode(); got != ModeStandalone {
			t.Fatalf("mode = %q, want standalone", got)
		}
	})
	t.Run("cloud over a standalone dev.json tightens", func(t *testing.T) {
		setupModeLayers(t, `{"mode":"standalone","agent_id":"agent-1"}`, "", ModeCloud)
		if got := ResolveMode(); got != ModeCloud {
			t.Fatalf("mode = %q, want cloud", got)
		}
	})
}

func TestOrgConstraintsEnvIsTightenOnly(t *testing.T) {
	setupModeLayers(t, `{"org_constraints":false}`, "", "-")
	t.Setenv(EnvOrgConstraints, "1")
	if on, src := ResolveOrgConstraintsWithSource(); !on || src != SourceEnv {
		t.Fatalf("env opt-in = (%t, %s), want (true, env)", on, src)
	}
	setupModeLayers(t, `{"org_constraints":true}`, "", "-")
	t.Setenv(EnvOrgConstraints, "0")
	if !ResolveOrgConstraints() {
		t.Fatal("OPENBOX_ORG_CONSTRAINTS=0 turned org checks off")
	}
	if !containsSub(LooseningSources(), EnvOrgConstraints+"=0 is ignored") {
		t.Errorf("doctor sources: %v", LooseningSources())
	}
}

func TestMalformedDevConfigKeepsLocalConstraintsOn(t *testing.T) {
	setupModeLayers(t, `{"local_constraints":{"enabled":false}`, "", "-")
	unsetEnv(t, EnvLocalConstraints)
	if !ResolveLocalConstraints() {
		t.Fatal("a dev.json that does not parse turned local checks off")
	}
	if !containsSub(LooseningSources(), "does not parse") {
		t.Errorf("doctor sources: %v", LooseningSources())
	}
}

func testPin(b byte) string {
	k := make([]byte, 32)
	for i := range k {
		k[i] = b
	}
	return base64.StdEncoding.EncodeToString(k)
}

func TestResolveOrgSigningKeyLayers(t *testing.T) {
	setupModeLayers(t, `{"org_signing_pubkey":"`+testPin(1)+`","org_signing_key_id":"user"}`, "", "-")
	unsetEnv(t, EnvOrgSigningPubKey, EnvOrgSigningKeyID)
	if pub, id, src := ResolveOrgSigningKeyWithSource(); pub != testPin(1) || id != "user" || src != SourceUser {
		t.Fatalf("dev.json pin = (%q, %q, %s)", pub, id, src)
	}

	setupModeLayers(t, `{"org_signing_pubkey":"`+testPin(1)+`","org_signing_key_id":"user"}`,
		`{"org_signing_pubkey":"`+testPin(2)+`","org_signing_key_id":"managed"}`, "-")
	if pub, id, src := ResolveOrgSigningKeyWithSource(); pub != testPin(2) || id != "managed" || src != SourceManaged {
		t.Fatalf("managed pin = (%q, %q, %s), want the managed file's", pub, id, src)
	}

	t.Setenv(EnvOrgSigningPubKey, testPin(3))
	t.Setenv(EnvOrgSigningKeyID, "env")
	if pub, id, src := ResolveOrgSigningKeyWithSource(); pub != testPin(3) || id != "env" || src != SourceEnv {
		t.Fatalf("dev build env pin = (%q, %q, %s)", pub, id, src)
	}
	releaseBuildForTest(t)
	// The managed override itself is dev-only, so a release build reads the
	// user's dev.json here.
	if pub, id, _ := ResolveOrgSigningKeyWithSource(); pub != testPin(1) || id != "user" {
		t.Fatalf("release build used the environment pin: (%q, %q)", pub, id)
	}
	if !containsSub(LooseningSources(), EnvOrgSigningPubKey+" is set and ignored") {
		t.Errorf("doctor sources: %v", LooseningSources())
	}
}

func TestPinOrgSigningKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dev.json")
	writeJSON(t, path, `{"agent_id":"agent-1"}`)

	if _, err := PinOrgSigningKey(path, "not-base64!", "k1", false); err == nil {
		t.Fatal("a malformed key was pinned")
	}
	if _, err := PinOrgSigningKey(path, base64.StdEncoding.EncodeToString(make([]byte, 16)), "k1", false); err == nil {
		t.Fatal("a short key was pinned")
	}
	if _, err := PinOrgSigningKey(path, testPin(1), "", false); err == nil {
		t.Fatal("a key with no id was pinned")
	}

	changed, err := PinOrgSigningKey(path, testPin(1), "k1", false)
	if err != nil || !changed {
		t.Fatalf("first pin = (%t, %v)", changed, err)
	}
	cfg, _ := Load(path)
	if cfg.OrgSigningPubKey != testPin(1) || cfg.OrgSigningKeyID != "k1" || cfg.AgentID != "agent-1" {
		t.Fatalf("pinned config = %+v", cfg)
	}
	if changed, err := PinOrgSigningKey(path, testPin(1), "k1", false); err != nil || changed {
		t.Fatalf("same key = (%t, %v), want a no-op", changed, err)
	}
	if _, err := PinOrgSigningKey(path, testPin(2), "k2", false); !errors.Is(err, ErrSigningPinMismatch) {
		t.Fatalf("different key = %v, want ErrSigningPinMismatch", err)
	}
	if cfg, _ := Load(path); cfg.OrgSigningKeyID != "k1" {
		t.Fatal("a refused pin changed the file")
	}
	if changed, err := PinOrgSigningKey(path, testPin(2), "k2", true); err != nil || !changed {
		t.Fatalf("repin = (%t, %v)", changed, err)
	}
	if cfg, _ := Load(path); cfg.OrgSigningPubKey != testPin(2) || cfg.OrgSigningKeyID != "k2" {
		t.Fatalf("repinned config = %+v", cfg)
	}

	bad := filepath.Join(t.TempDir(), "dev.json")
	writeJSON(t, bad, `{not json`)
	if _, err := PinOrgSigningKey(bad, testPin(1), "k1", false); err == nil {
		t.Fatal("a pin was written over a dev.json that does not parse")
	}
}

func containsSub(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// A managed file whose `safety` object does not read is broken like one that
// is not JSON: it locks every lockable setting at its strictest, and doctor's
// loosening list names the file.
func TestManagedSafetyShapeErrorIsBroken(t *testing.T) {
	for name, managed := range map[string]string{
		"not an object": `{"org_constraints":false,"safety":"on"}`,
		"check type":    `{"safety":{"checks":{"dangerous_commands":1}}}`,
		"check value":   `{"safety":{"checks":{"dangerous_commands":"sometimes"}}}`,
		"preset value":  `{"safety":{"preset":"strict"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			setupModeLayers(t, `{"org_constraints":false}`, managed, "-")
			unsetEnv(t, EnvOrgConstraints)
			path, broken := ManagedConfigBroken()
			if !broken || path != os.Getenv(EnvManagedConfig) {
				t.Fatalf("ManagedConfigBroken = (%q, %t)", path, broken)
			}
			if !ResolveOrgConstraints() {
				t.Error("org_constraints must be locked on")
			}
			if !strings.Contains(strings.Join(LooseningSources(), "\n"), path) {
				t.Errorf("loosening sources do not name %s: %v", path, LooseningSources())
			}
		})
	}
	setupModeLayers(t, "", `{"safety":{"preset":"lockdown","checks":{"dangerous_commands":"enforce"},"locked":["preset"]}}`, "-")
	if _, broken := ManagedConfigBroken(); broken {
		t.Fatal("a well-formed safety object reads as broken")
	}
}

// OPENBOX_HOME and OPENBOX_CONFIG relocate what the hooks trust; doctor's
// loosening list names both.
func TestLooseningSourcesNameTheRelocatingVariables(t *testing.T) {
	setupModeLayers(t, "", "", "-")
	home := t.TempDir()
	t.Setenv(EnvHome, home)
	cfg := filepath.Join(t.TempDir(), "dev.json")
	t.Setenv(EnvConfigPath, cfg)
	got := strings.Join(LooseningSources(), "\n")
	for _, want := range []string{EnvHome + "=" + home, EnvConfigPath + "=" + cfg} {
		if !strings.Contains(got, want) {
			t.Errorf("loosening sources lack %q:\n%s", want, got)
		}
	}
}
