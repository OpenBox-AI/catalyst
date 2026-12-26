package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devinit"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var testSeedB64 = base64.StdEncoding.EncodeToString(make([]byte, 32))

func readEnvFile(t *testing.T, home string) map[string]string {
	t.Helper()
	kv, err := devconfig.ParseEnvFile(filepath.Join(home, ".env"))
	if err != nil {
		t.Fatalf("parse credential file: %v", err)
	}
	return kv
}

func readDevJSON(t *testing.T, home string) devconfig.DevConfig {
	t.Helper()
	cfg, err := devconfig.Load(filepath.Join(home, "dev.json"))
	if err != nil {
		t.Fatalf("load dev.json: %v", err)
	}
	return cfg
}

const organizationPrompt = "Organization (the name you type on the dashboard login page)"

// TestAuthPromptsTheOrgConnectionAndLogsIn `auth` is the org connection and
// the person's login, and nothing else: two URLs and the organization, then one
// browser login. The agent id, DID, API key and signing key prompts are gone
// with the registration they fed -- `init --provider <tool>` mints that tool's
// agent -- so a script holding exactly three answers must be exhausted, and a
// fourth prompt would fail the run by running out of answers.
func TestAuthPromptsTheOrgConnectionAndLogsIn(t *testing.T) {
	home := isolateHome(t)
	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	p := scriptedAuth(t, a, "", "", testOrgAlias)
	// Registration is not merely unused here: it must be unreachable.
	a.newRegistrar = func(_, _, _ string) devinit.Registrar {
		panic("auth registered an agent; init owns registration now")
	}

	if code := a.run([]string{"auth"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%q", code, errb.String())
	}
	if p.Remaining() != 0 {
		t.Errorf("Remaining = %d; auth asked fewer than its three questions", p.Remaining())
	}
	want := []string{"Backend URL (control plane)", "Core URL (data plane)", organizationPrompt}
	if len(p.Prompts) != len(want) {
		t.Fatalf("prompts = %v, want %v", p.Prompts, want)
	}
	for i := range want {
		if p.Prompts[i] != want[i] {
			t.Errorf("prompt[%d] = %q, want %q", i, p.Prompts[i], want[i])
		}
	}
	if len(lf.logins) != 1 || lf.logins[0] != [2]string{devconfig.DefaultBackendURL, testOrgAlias} {
		t.Fatalf("logins = %v, want one login against the backend for %s", lf.logins, testOrgAlias)
	}
	// Not one per-tool file: identity is init's to write, per tool.
	for _, tool := range provider.Supported() {
		if _, err := os.Stat(filepath.Join(home, tool)); !os.IsNotExist(err) {
			t.Errorf("auth created %s's identity directory (err=%v)", tool, err)
		}
	}
}

// TestURLPromptsPrefillTheHostedDefaults both URL prompts prefill with the
// hosted defaults, and accepting them writes those values rather than an empty
// string.
func TestURLPromptsPrefillTheHostedDefaults(t *testing.T) {
	p := &prompt.Scripted{Answers: []string{"", "", testOrgAlias}}
	got, err := collectAuthFields(p, authFields{
		backendURL: devconfig.DefaultBackendURL,
		baseURL:    devconfig.DefaultBaseURL,
	})
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if got.backendURL != devconfig.DefaultBackendURL {
		t.Errorf("backend URL = %q, want the hosted default", got.backendURL)
	}
	if got.baseURL != devconfig.DefaultBaseURL {
		t.Errorf("core URL = %q, want the hosted default", got.baseURL)
	}
	if !strings.Contains(p.Out.String(), devconfig.DefaultBackendURL) {
		t.Errorf("the backend prompt should show the default it will accept:\n%s", p.Out.String())
	}
}

// TestURLPromptsAcceptOverrides a self-hosted user must be able to override
// either URL.
func TestURLPromptsAcceptOverrides(t *testing.T) {
	p := &prompt.Scripted{Answers: []string{"https://api.internal", "https://core.internal", testOrgAlias}}
	got, err := collectAuthFields(p, authFields{backendURL: devconfig.DefaultBackendURL, baseURL: devconfig.DefaultBaseURL})
	if err != nil {
		t.Fatal(err)
	}
	if got.backendURL != "https://api.internal" || got.baseURL != "https://core.internal" {
		t.Errorf("overrides not honoured: %+v", got)
	}
}

// TestBlankKeepsCurrentValues blank input keeps the current value, which is
// what makes a re-run safe: pressing Enter through every field must not erase
// the organization a stored login is for.
func TestBlankKeepsCurrentValues(t *testing.T) {
	current := authFields{backendURL: "https://api.internal", baseURL: "https://core.internal", organization: testOrgAlias}
	p := &prompt.Scripted{Answers: []string{"", "", ""}}
	got, err := collectAuthFields(p, current)
	if err != nil {
		t.Fatal(err)
	}
	if got != current {
		t.Errorf("blank input changed values:\n got %+v\nwant %+v", got, current)
	}
	if !strings.Contains(p.Out.String(), testOrgAlias) {
		t.Errorf("the organization prompt should show the stored alias it keeps:\n%s", p.Out.String())
	}
}

// TestAuthAcceptsTheBackendAliasRule the alias is validated exactly as the
// backend validates it, so a typo is caught here rather than surfacing as a
// login the identity provider refuses with nothing naming the alias.
func TestAuthAcceptsTheBackendAliasRule(t *testing.T) {
	for in, want := range map[string]string{"acme": "acme", "acme.example": "acme.example", "a_b": "a_b", " ACME ": "acme", "a-1": "a-1"} {
		p := &prompt.Scripted{Answers: []string{"", "", in}}
		got, err := collectAuthFields(p, authFields{})
		if err != nil {
			t.Errorf("alias %q refused: %v", in, err)
			continue
		}
		if got.organization != want {
			t.Errorf("alias %q stored as %q, want %q", in, got.organization, want)
		}
	}
	for _, bad := range []string{"master", "MASTER", "-x", "X Y", "a/b", "." + strings.Repeat("a", 3), strings.Repeat("a", 64)} {
		p := &prompt.Scripted{Answers: []string{"", "", bad}}
		if _, err := collectAuthFields(p, authFields{}); err == nil {
			t.Errorf("alias %q accepted; the backend refuses it", bad)
		}
	}
	p := &prompt.Scripted{Answers: []string{"", "", ""}}
	_, err := collectAuthFields(p, authFields{})
	if err == nil || !strings.Contains(err.Error(), "organization alias is required") {
		t.Errorf("a blank alias with none stored = %v, want the required-alias sentence", err)
	}
}

// TestAuthNeverTouchesPosture tHE posture guard. `auth` must build
// devconfig.Update literally, leaving every posture pointer nil, so
// WriteConfig's tri-state merge carries the developer's posture forward
// untouched.
func TestAuthNeverTouchesPosture(t *testing.T) {
	home := isolateHome(t)
	devPath := filepath.Join(home, "dev.json")

	tr, fa := true, false
	// Enforce has no Update field any more (no install-time knob left at all),
	// so this seeds it directly the way an old dev.json still on disk would
	// carry one: raw, not through WriteConfig.
	seed, err := json.Marshal(devconfig.DevConfig{
		Enforce: &tr, Tier2: &tr, Findings: &tr,
		ContentCapture: &fa, InstallGitHook: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(devPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(devPath, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	var postureBefore map[string]any
	if err := json.Unmarshal(before, &postureBefore); err != nil {
		t.Fatal(err)
	}

	a, _, _ := testApp(nil)
	if code := a.writeCoordinates(authFields{
		backendURL: "https://api.internal", baseURL: "https://core.internal", organization: testOrgAlias,
	}); code != exitOK {
		t.Fatalf("writeCoordinates exit = %d", code)
	}

	var postureAfter map[string]any
	raw, _ := os.ReadFile(devPath)
	if err := json.Unmarshal(raw, &postureAfter); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"enforce", "tier2", "findings", "content_capture", "install_git_hook"} {
		if postureBefore[field] != postureAfter[field] {
			t.Errorf("posture field %q changed: %v → %v; auth must not write posture",
				field, postureBefore[field], postureAfter[field])
		}
	}
	cfg := readDevJSON(t, home)
	if cfg.BackendURL != "https://api.internal" || cfg.BaseURL != "https://core.internal" || cfg.Organization != testOrgAlias {
		t.Errorf("coordinates not written: %+v", cfg)
	}
	// The agent id came off this write with registration: it identifies one
	// tool's agent, and the org config is shared by all of them.
	if cfg.AgentID != "" {
		t.Errorf("auth wrote an agent id (%q) into the org config", cfg.AgentID)
	}
}

// TestSecretsAndCoordinatesGoToDifferentFiles tHE split, with both halves
// replaced: the secret is the person's login now and the coordinates are the
// two URLs and the organization. The rule survived the replacement and is what
// it always was -- a coordinate in .env or a secret in dev.json reintroduces
// the stale-copy bug that reverted a corrected DID on every install.
func TestSecretsAndCoordinatesGoToDifferentFiles(t *testing.T) {
	home := isolateHome(t)
	a, _, _ := testApp(nil)
	f := authFields{backendURL: "https://api.internal", baseURL: "https://core.internal", organization: testOrgAlias}

	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	res := &devicelogin.Result{AccessToken: testBearer, RefreshToken: testRefresh1, Email: testLoginEmail}
	deployment := devconfig.Deployment{Endpoints: devconfig.Endpoints{Backend: f.backendURL}}
	if code := a.saveLogin(orgEnv, deployment, deployment, res); code != exitOK {
		t.Fatalf("writeLogin exit = %d", code)
	}
	if code := a.writeCoordinates(f); code != exitOK {
		t.Fatalf("writeCoordinates exit = %d", code)
	}

	envRaw, err := os.ReadFile(orgEnv)
	if err != nil {
		t.Fatal(err)
	}
	devRaw, err := os.ReadFile(filepath.Join(home, "dev.json"))
	if err != nil {
		t.Fatal(err)
	}

	for _, coord := range []string{devconfig.EnvDID, devconfig.EnvAgentID, devconfig.EnvBaseURL, devconfig.EnvBackendURL, devconfig.EnvOrganization} {
		if strings.Contains(string(envRaw), coord+"=") {
			t.Errorf(".env carries the coordinate %s; secrets and coordinates must not share a file:\n%s", coord, envRaw)
		}
	}
	if strings.Contains(string(devRaw), testRefresh1) || strings.Contains(string(devRaw), testBearer) {
		t.Errorf("dev.json leaked a token:\n%s", devRaw)
	}
	if !strings.Contains(string(devRaw), "https://api.internal") || !strings.Contains(string(devRaw), "https://core.internal") ||
		!strings.Contains(string(devRaw), `"organization": "acme"`) {
		t.Errorf("the coordinates were not written:\n%s", devRaw)
	}
	kv := readEnvFile(t, home)
	if kv[devconfig.EnvLoginRefreshToken] != testRefresh1 {
		t.Errorf("the login was not written: %v", kv)
	}
	if strings.Contains(string(envRaw), testBearer) {
		t.Errorf("the access token reached the secrets file:\n%s", envRaw)
	}
}

// TestSecondRunOverwritesTheFirst `init` structurally could not update
// credentials; the reuse path returned before any write. Auth must overwrite
// unconditionally, so a second run with different input leaves the second
// value on disk -- and a re-run answering blank to everything must leave the
// coordinates byte-identical, which is the other half of the same contract and
// the one a "keeps current" bug hides in. Every run is a fresh login, so the
// secrets file holds that run's login and nothing else.
func TestSecondRunOverwritesTheFirst(t *testing.T) {
	home := isolateHome(t)
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}

	runAuthWith := func(refresh string, answers ...string) *loginFakes {
		t.Helper()
		a, _, errb := testApp(nil)
		lf := installLoginFakes(a)
		lf.login = func() (*devicelogin.Result, error) {
			return &devicelogin.Result{AccessToken: testBearer, RefreshToken: refresh, Email: testLoginEmail}, nil
		}
		scriptedAuth(t, a, answers...)
		if code := a.run([]string{"auth"}); code != exitOK {
			t.Fatalf("auth exit = %d; stderr=%q", code, errb.String())
		}
		return lf
	}

	runAuthWith("login-one", "https://api.one", "", testOrgAlias)
	runAuthWith("login-two", "https://api.two", "", "beta")
	kv := readEnvFile(t, home)
	if kv[devconfig.EnvLoginRefreshToken] != "login-two" {
		t.Error("the stored login is not the second value")
	}
	cfg := readDevJSON(t, home)
	if cfg.BackendURL != "https://api.two" || cfg.Organization != "beta" {
		t.Errorf("backend URL = %q, organization = %q; want the second values", cfg.BackendURL, cfg.Organization)
	}

	devBefore, err := os.ReadFile(filepath.Join(home, "dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	lf := runAuthWith("login-three", "", "", "")
	devAfter, err := os.ReadFile(filepath.Join(home, "dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(devBefore) != string(devAfter) {
		t.Errorf("an all-blank re-run changed the dev config:\n%s\n---\n%s", devBefore, devAfter)
	}
	if len(lf.logins) != 1 || lf.logins[0] != [2]string{"https://api.two", "beta"} {
		t.Errorf("the blank re-run logged in with %v, want the kept URL and organization", lf.logins)
	}
	kv, err = devconfig.ParseEnvFile(orgEnv)
	if err != nil {
		t.Fatal(err)
	}
	if len(kv) != 1 || kv[devconfig.EnvLoginRefreshToken] != "login-three" {
		t.Errorf("the secrets file after a re-run = %v, want only the newest login", kv)
	}
}

// TestAuthStoresTheLoginOrgLevelOnly the login is the person's, and it lives in
// the org file and nowhere else. It can enrol developer agents as that person
// in their organization; keeping it out of every per-tool store is what stops
// one compromised tool store from carrying it, and the negative half of this
// case is the enforcement of that, not the comment.
func TestAuthStoresTheLoginOrgLevelOnly(t *testing.T) {
	home := isolateHome(t)

	a, _, errb := testApp(nil)
	scriptedAuth(t, a, "", "", testOrgAlias)
	if code := a.run([]string{"auth"}); code != exitOK {
		t.Fatalf("auth exit = %d; stderr=%q", code, errb.String())
	}

	kv := readEnvFile(t, home)
	if kv[devconfig.EnvLoginRefreshToken] != testRefresh1 {
		t.Errorf("the login was not persisted to the org credential file: %v", kv)
	}
	if _, ok := kv[devconfig.EnvControlToken]; ok {
		t.Errorf("auth wrote %s; the organization key is no longer used", devconfig.EnvControlToken)
	}
	for _, agentKey := range []string{devconfig.EnvAPIKeyDirect, devconfig.EnvAgentPrivateKey, devconfig.EnvWorkloadPrivateKey} {
		if _, ok := kv[agentKey]; ok {
			t.Errorf("auth wrote %s; agent credentials are init's, per tool", agentKey)
		}
	}
	// And nowhere else. Not a per-tool store, and not the dev config.
	for _, tool := range provider.Supported() {
		perTool, err := devconfig.EnvFilePathFor(tool)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(perTool); !os.IsNotExist(err) {
			t.Errorf("auth created %s (err=%v); the login must never reach a per-tool store", perTool, err)
		}
	}
	cfg := readDevJSON(t, home)
	if cfg.Organization != testOrgAlias {
		t.Errorf("dev.json organization = %q, want %s", cfg.Organization, testOrgAlias)
	}
	devRaw, err := os.ReadFile(filepath.Join(home, "dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(devRaw), testRefresh1) {
		t.Errorf("the login reached dev.json:\n%s", devRaw)
	}
	// It is readable from the file by a later process, which is the whole
	// point of persisting it.
	if got, err := devconfig.ReadLoginRefreshToken(); err != nil || got != testRefresh1 {
		t.Errorf("the stored login does not read back from the org file: %q, %v", got, err)
	}
}

// TestAuthRemovesAStoredControlToken the login replaces the organization key in
// one write, and says so: a key left on disk is a credential nobody uses that
// can still create agents.
func TestAuthRemovesAStoredControlToken(t *testing.T) {
	home := isolateHome(t)
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(orgEnv, map[string]string{devconfig.EnvControlToken: "x"}); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	scriptedAuth(t, a, "", "", testOrgAlias)
	if code := a.run([]string{"auth"}); code != exitOK {
		t.Fatalf("auth exit = %d; stderr=%q", code, errb.String())
	}
	kv := readEnvFile(t, home)
	if _, ok := kv[devconfig.EnvControlToken]; ok {
		t.Errorf("the organization key survived auth: %v", kv)
	}
	if kv[devconfig.EnvLoginRefreshToken] != testRefresh1 {
		t.Errorf("the login was not written: %v", kv)
	}
	if !strings.Contains(out.String(), "removed the organization key") || !strings.Contains(out.String(), "no longer used") {
		t.Errorf("auth did not say it removed the organization key:\n%s", out.String())
	}
}

// TestAuthReRunRevokesTheOldLogin a re-run replaces the stored login, and the
// replaced one is ended at the identity provider it came from -- the backend
// it was saved against, read before this run overwrites it -- rather than left
// valid in a file nobody reads. Revocation is best-effort: a failure is a
// warning, and the new login is still saved.
func TestAuthReRunRevokesTheOldLogin(t *testing.T) {
	for _, failing := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoke fails=%v", failing), func(t *testing.T) {
			home := isolateHome(t)
			old, fresh := fakeRefreshToken(t, "session-old"), fakeRefreshToken(t, "session-new")
			seedLoginAt(t, old, "https://api.old.example")

			a, _, errb := testApp(nil)
			lf := installLoginFakes(a)
			lf.login = func() (*devicelogin.Result, error) {
				return &devicelogin.Result{AccessToken: testBearer, RefreshToken: fresh, Email: testLoginEmail}, nil
			}
			if failing {
				lf.revokeErr = errors.New("revocation endpoint unreachable")
			}
			scriptedAuth(t, a, "https://api.new.example", "", testOrgAlias)
			if code := a.run([]string{"auth"}); code != exitOK {
				t.Fatalf("auth exit = %d; stderr=%q", code, errb.String())
			}
			if len(lf.revokes) != 1 || lf.revokes[0] != old {
				t.Fatalf("revoked %d logins, want the replaced one once", len(lf.revokes))
			}
			if lf.revokedAt[0] != "https://api.old.example" {
				t.Errorf("revoked against %q, want the backend the old login was saved for", lf.revokedAt[0])
			}
			if len(lf.logins) != 1 || lf.logins[0][0] != "https://api.new.example" {
				t.Errorf("logins = %v, want one against the new backend", lf.logins)
			}
			if got := readEnvFile(t, home)[devconfig.EnvLoginRefreshToken]; got != fresh {
				t.Fatal("the stored login is not the new one")
			}
			if failing && !strings.Contains(errb.String(), "could not revoke the previous login") {
				t.Errorf("a failed revocation was not reported:\n%s", errb.String())
			}
			if strings.Contains(errb.String(), old) {
				t.Errorf("the replaced login reached stderr")
			}
		})
	}
}

// TestAuthReRunKeepsALoginThatSharesItsSession a second device login approved
// in the same browser session lands in the same identity-provider session as
// the first, and revoking the old token would end that session -- taking the
// login just saved with it. So the old one is revoked only when both carry a
// session id and the two differ; otherwise it is left to expire, and one line
// says so without printing either token.
func TestAuthReRunKeepsALoginThatSharesItsSession(t *testing.T) {
	for name, tc := range map[string]struct{ oldSid, newSid string }{
		"same session":       {"session-1", "session-1"},
		"old has no session": {"", "session-1"},
		"new has no session": {"session-1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			home := isolateHome(t)
			old, fresh := fakeRefreshToken(t, tc.oldSid), fakeRefreshToken(t, tc.newSid)
			seedLoginAt(t, old, "")

			a, out, errb := testApp(nil)
			lf := installLoginFakes(a)
			lf.login = func() (*devicelogin.Result, error) {
				return &devicelogin.Result{AccessToken: testBearer, RefreshToken: fresh, Email: testLoginEmail}, nil
			}
			scriptedAuth(t, a, "", "", testOrgAlias)
			if code := a.run([]string{"auth"}); code != exitOK {
				t.Fatalf("auth exit = %d; stderr=%q", code, errb.String())
			}
			if len(lf.revokes) != 0 {
				t.Fatal("the replaced login was revoked although its session could be the new login's")
			}
			if got := readEnvFile(t, home)[devconfig.EnvLoginRefreshToken]; got != fresh {
				t.Fatal("the stored login is not the new one")
			}
			all := out.String() + errb.String()
			if !strings.Contains(all, "did not revoke the previous login") {
				t.Errorf("auth did not say it kept the previous login:\n%s", all)
			}
			if strings.Contains(all, old) || strings.Contains(all, fresh) {
				t.Error("a login token reached the output")
			}
		})
	}
}

// TestAuthWritesTheOrganizationBeforeTheLogin the coordinates go to disk
// before the login is saved, so a run that cannot write them leaves no login
// paired with a stale or missing organization.
func TestAuthWritesTheOrganizationBeforeTheLogin(t *testing.T) {
	home := isolateHome(t)
	// dev.json cannot be written: a directory stands where it would go.
	if err := os.MkdirAll(filepath.Join(home, "dev.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	scriptedAuth(t, a, "", "", testOrgAlias)
	if code := a.run([]string{"auth"}); code == exitOK {
		t.Fatal("auth succeeded without writing its coordinates")
	}
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orgEnv); !os.IsNotExist(err) {
		t.Errorf("the login was saved although the coordinates were not (err=%v)", err)
	}
	if len(lf.revokes) != 0 {
		t.Error("a login was revoked by a run that saved nothing")
	}
	if !strings.Contains(errb.String(), "read dev config") {
		t.Errorf("the failure does not name the dev config:\n%s", errb.String())
	}
}

// seedLoginAt is a previous `auth`'s result: the login in the org secrets
// file, and the backend it was made against (empty keeps the default).
func seedLoginAt(t *testing.T, refresh, backendURL string) {
	t.Helper()
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(orgEnv, map[string]string{devconfig.EnvLoginRefreshToken: refresh}); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteConfig(orgConfigPathForTest(t), devconfig.Update{Organization: testOrgAlias, BackendURL: backendURL}); err != nil {
		t.Fatal(err)
	}
}

// TestAuthLoginFailureWritesNothing a failed login leaves the machine as it
// was: no half-written connection that `init` would then read as "logged in to
// a different organization".
func TestAuthLoginFailureWritesNothing(t *testing.T) {
	home := isolateHome(t)
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	devPath := filepath.Join(home, "dev.json")
	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	lf.login = func() (*devicelogin.Result, error) { return nil, errors.New("the login was declined in the browser") }
	scriptedAuth(t, a, "https://api.internal", "", testOrgAlias)
	if code := a.run([]string{"auth"}); code == exitOK {
		t.Fatal("auth succeeded after a failed login")
	}
	for _, p := range []string{orgEnv, devPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("a failed login wrote %s (err=%v)", p, err)
		}
	}
	for _, want := range []string{"login failed", "declined", "No login was written"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("the failure does not say %q:\n%s", want, errb.String())
		}
	}
}

// TestEnvShadowWarningNamesTheRightFile a real env var beats both files, so
// writing while one is exported produces a config that silently has no effect.
// One pair per coordinate auth writes: warning about a variable that shadows a
// file this run did not touch sends somebody unsetting a variable that is doing
// no harm.
func TestEnvShadowWarningNamesTheRightFile(t *testing.T) {
	home := isolateHome(t)
	envPath := filepath.Join(home, ".env")
	devPath := filepath.Join(home, "dev.json")

	for _, tc := range []struct{ varName, wantFile string }{
		{devconfig.EnvBaseURL, devPath},
		{devconfig.EnvBackendURL, devPath},
		{devconfig.EnvOrganization, devPath},
	} {
		t.Run(tc.varName, func(t *testing.T) {
			a, _, errb := testApp(map[string]string{tc.varName: "set"})
			a.warnShadowedByEnv(envPath)
			s := errb.String()
			if !strings.Contains(s, tc.varName) {
				t.Errorf("warning should name %s:\n%s", tc.varName, s)
			}
			if !strings.Contains(s, tc.wantFile) {
				t.Errorf("warning for %s should name %s:\n%s", tc.varName, tc.wantFile, s)
			}
		})
	}
	// The organization key is retired from the CLI: an export of it is not
	// shadowing anything, it is simply unused, and the warning has to say that
	// rather than send its reader to reconcile it with a file.
	t.Run(devconfig.EnvControlToken, func(t *testing.T) {
		a, _, errb := testApp(map[string]string{devconfig.EnvControlToken: "set"})
		a.warnShadowedByEnv(envPath)
		s := errb.String()
		if !strings.Contains(s, devconfig.EnvControlToken) || !strings.Contains(s, "no longer used") {
			t.Errorf("warning does not say the variable is no longer used:\n%s", s)
		}
		if strings.Contains(s, "so it overrides what was just written") {
			t.Errorf("warning claims the organization key still takes effect:\n%s", s)
		}
	})

	// And not about anything auth no longer writes.
	for _, gone := range []string{devconfig.EnvAPIKeyDirect, devconfig.EnvAgentPrivateKey, devconfig.EnvDID, devconfig.EnvAgentID} {
		a, _, errb := testApp(map[string]string{gone: "set"})
		a.warnShadowedByEnv(envPath)
		if strings.Contains(errb.String(), gone) {
			t.Errorf("auth warned that %s shadows a file it does not write:\n%s", gone, errb.String())
		}
	}
}

// TestEnvShadowStillWrites warn, never refuse: exporting these in CI is a
// documented pattern.
func TestEnvShadowStillWrites(t *testing.T) {
	home := isolateHome(t)
	a, _, errb := testApp(map[string]string{devconfig.EnvOrganization: "from-env"})
	scriptedAuth(t, a, "", "", testOrgAlias)
	if code := a.run([]string{"auth"}); code != exitOK {
		t.Fatalf("a shadowed field must still be written; exit = %d, stderr=%q", code, errb.String())
	}
	if got := readDevJSON(t, home).Organization; got != testOrgAlias {
		t.Errorf("the file should hold what auth wrote, regardless of the environment; got %q", got)
	}
	if !strings.Contains(errb.String(), devconfig.EnvOrganization) {
		t.Errorf("the shadowing variable was not named:\n%s", errb.String())
	}
}

func TestAuthIsDispatchedAndInHelp(t *testing.T) {
	a, _, errb := testApp(nil)
	a.usage()
	s := errb.String()
	if !strings.Contains(s, "openbox auth") {
		t.Errorf("usage should list auth:\n%s", s)
	}
	if strings.Index(s, "openbox auth") > strings.Index(s, "openbox init --provider") {
		t.Errorf("auth should be listed before init:\n%s", s)
	}
}

// TestNoAuthFlagTakesASecretValue no flag may accept a secret value (INV-1):
// flags name sources.
func TestNoAuthFlagTakesASecretValue(t *testing.T) {
	raw, err := os.ReadFile("auth.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, banned := range []string{
		`StringVar(&apiKey, "api-key"`,
		`StringVar(&privateKey, "private-key"`,
		`"api-key",`,
		`"private-key",`,
		`"control-token",`,
	} {
		if strings.Contains(body, banned) {
			t.Errorf("auth.go defines a flag that takes a secret value: %s", banned)
		}
	}
	// The stronger claim now, and the one that subsumes the list above: `auth`
	// registers no flags at all, so there is no flag left that could take a
	// secret value.
	if strings.Contains(body, "fs.StringVar(") || strings.Contains(body, "fs.BoolVar(") {
		t.Error("auth.go registers a flag; `openbox auth` takes none")
	}
}

// TestNonInteractiveFailsFastAndNamesTheProvisioningRoutes. A command that
// blocks on stdin in CI hangs to the job timeout with no output, so this has to
// fail immediately — and the failure has to say what to do instead, because
// there is no flag left to reach for.
func TestNonInteractiveFailsFastAndNamesTheProvisioningRoutes(t *testing.T) {
	isolateHome(t)
	a, _, errb := testApp(nil)
	// The real terminal gate, not the test seam: this is what a pipe hits.
	a.newPrompt = func() (prompt.Prompter, error) {
		return nil, fmt.Errorf("%w\n%s", prompt.ErrNotATerminal, prompt.NonInteractiveHelp)
	}
	code := a.run([]string{"auth"})
	if code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
	for _, want := range []string{"OPENBOX_API_KEY", ".openbox/.env", "dev.json"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("the failure does not name %q as a provisioning route:\n%s", want, errb.String())
		}
	}
	if strings.Contains(errb.String(), devconfig.EnvControlToken) {
		t.Errorf("the failure still offers the retired organization key:\n%s", errb.String())
	}
}

// TestAuthTakesNoFlagAtAll. Thirteen of them are gone, and each was also a way
// to get this wrong: a secret in argv, a confirmation skipped, a credential file
// written where the hooks do not read. A flag that parses and does nothing would
// be worse than one that fails.
func TestAuthTakesNoFlagAtAll(t *testing.T) {
	for _, flag := range []string{
		"--rotate", "--yes", "--api-key-stdin", "--private-key-stdin", "--env-file",
		"--icon", "--description", "--force", "--base-url", "--backend-url",
		"--did", "--agent-id", "--control-token-stdin",
	} {
		a, _, errb := testApp(nil)
		if code := a.run([]string{"auth", flag, "x"}); code == exitOK {
			t.Errorf("auth accepted %s", flag)
			continue
		}
		if !strings.Contains(errb.String(), "not defined") {
			t.Errorf("%s was refused for the wrong reason: %s", flag, errb.String())
		}
	}
}

// TestAuthSuccessNamesInitAsTheNextStep success names the command that
// actually installs governance: auth alone governs nothing, and a user who
// stops here has telemetry from no session at all.
func TestAuthSuccessNamesInitAsTheNextStep(t *testing.T) {
	isolateHome(t)
	a, out, errb := testApp(nil)
	scriptedAuth(t, a, "", "", testOrgAlias)
	if code := a.run([]string{"auth"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%q", code, errb.String())
	}
	s := out.String()
	if !strings.Contains(s, "openbox init") {
		t.Errorf("success output should name `openbox init`:\n%s", s)
	}
	// Each tool carries its own agent now, so the next step is per tool and the
	// output has to say so or a second tool is silently ungoverned.
	if !strings.Contains(s, "once per tool") {
		t.Errorf("success output should say init is run per tool:\n%s", s)
	}
	// One install governs the whole machine, so telling somebody to repeat it per
	// project would send them doing work that does nothing.
	if !strings.Contains(s, "every session on this machine") {
		t.Errorf("success output should state what the next step governs:\n%s", s)
	}
	// init cannot register at all until an admin has initialized the org's
	// identity provider; the person who just ran auth is often not that admin,
	// so the next-steps output has to name the precondition rather than let
	// them discover it from a 409 later.
	if !strings.Contains(s, "identity provider") || !strings.Contains(s, "admin") {
		t.Errorf("success output should name the identity-provider precondition:\n%s", s)
	}
	// The login just saved is what init uses: no second browser login, and the
	// role it needs is named before init is refused for want of it.
	for _, want := range []string{"uses this login", "no browser", "Developer role in " + testOrgAlias, "logged in as " + testLoginEmail} {
		if !strings.Contains(s, want) {
			t.Errorf("success output should say %q:\n%s", want, s)
		}
	}
	for _, gone := range []string{"THIS DIRECTORY", "--scope", "each project"} {
		if strings.Contains(s, gone) {
			t.Errorf("success output still describes per-project scope (%q):\n%s", gone, s)
		}
	}
}

// TestNothingButTheRefreshTokenIsWritten where each token can and cannot
// appear: the access token nowhere on disk, the refresh token only in the org
// secrets file, and neither in the trace -- which keeps everything else it
// sees, so it is checked with a record present rather than an empty directory.
func TestNothingButTheRefreshTokenIsWritten(t *testing.T) {
	traceDir := t.TempDir()
	prev := trace.Dir()
	trace.SetDir(traceDir)
	t.Cleanup(func() { trace.SetDir(prev) })

	home := isolateHome(t)
	a, _, errb := testApp(nil)
	scriptedAuth(t, a, "", "", testOrgAlias)
	if code := a.run([]string{"auth"}); code != exitOK {
		t.Fatalf("auth exit = %d; stderr=%q", code, errb.String())
	}
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	assertTokensConfined(t, traceDir, []string{home, os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME")}, orgEnv, testRefresh1)
}

// assertTokensConfined walks every file under roots and traceDir: the trace
// must hold at least one record (or the search proves nothing), the access
// token may appear in no file, and refresh only in allowedFile.
func assertTokensConfined(t *testing.T, traceDir string, roots []string, allowedFile, refresh string) {
	t.Helper()
	records := 0
	walk := func(root string) {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			if root == traceDir {
				records += strings.Count(string(raw), "\n")
			}
			if strings.Contains(string(raw), testBearer) {
				t.Errorf("the access token reached %s", p)
			}
			if strings.Contains(string(raw), refresh) && p != allowedFile {
				t.Errorf("the refresh token reached %s; it belongs only in %s", p, allowedFile)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	walk(traceDir)
	if records == 0 {
		t.Fatal("the trace holds no record; searching it for tokens would pass vacuously")
	}
	for _, r := range roots {
		if r != "" {
			walk(r)
		}
	}
}
