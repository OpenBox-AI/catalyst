package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestSessionProtectionCLI(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "protection-cli")
	scope := goalScopeOf(t, "protection-cli")
	ref := sessionRef{tool: scope.Provider, state: constraints.State{Tool: scope.Provider, AgentID: scope.AgentID, ProjectRoot: scope.Checkout, SessionID: scope.SessionID}}.token()
	run := func(verb, body string) (int, string) {
		a, out, _ := testApp(nil)
		a.stdin = strings.NewReader(body)
		code := a.run([]string{"session", "protection", verb, "--json"})
		return code, out.String()
	}
	body := `{"session_ref":"` + ref + `","expected_revision":0,"paths":[".github/workflows/**"],"lifetime":"until_session_end"}`
	if code, out := run("set", body); code != exitOK || !strings.Contains(out, `"session"`) || !strings.Contains(out, `"protection"`) {
		t.Fatalf("set %d %s", code, out)
	}
	s, _ := constraints.Load(scope)
	if constraints.ActiveProtectionCount(s) != 1 {
		t.Fatal("set did not persist")
	}
	if code, _ := run("set", body); code == exitOK {
		t.Fatal("stale set accepted")
	}
	for _, bad := range []string{`{}`, strings.Replace(body, `"expected_revision":0`, `"expected_revision":null`, 1), body + ` {}`, strings.Replace(body, `"paths"`, `"unexpected"`, 1)} {
		if code, _ := run("set", bad); code == exitOK {
			t.Fatalf("bad accepted %s", bad)
		}
	}
	previous := confirmOutOfBand
	confirmed := false
	confirmOutOfBand = func(io.Writer, string) error { confirmed = true; return nil }
	t.Cleanup(func() { confirmOutOfBand = previous })
	remove := `{"session_ref":"` + ref + `","expected_revision":1,"id":"` + s.Protection.Presets[0].ID + `"}`
	if code, out := run("remove", remove); code != exitOK {
		t.Fatalf("remove %d %s", code, out)
	}
	if !confirmed {
		t.Fatal("removal missed out-of-band confirmation")
	}
	s, _ = constraints.Load(scope)
	if constraints.ActiveProtectionCount(s) != 0 {
		t.Fatal("not removed")
	}
}
func TestSessionProtectionAgentGuardAndCompatibility(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "compat")
	scope := goalScopeOf(t, "compat")
	for _, verb := range []string{"set", "remove"} {
		a, _, _ := testApp(map[string]string{"CODEX_THREAD_ID": "agent"})
		a.stdin = strings.NewReader(`{}`)
		if a.run([]string{"session", "protection", verb, "--json"}) == exitOK {
			t.Fatalf("agent %s accepted", verb)
		}
	}
	check := func(want bool) {
		t.Helper()
		a, out, errb := testApp(map[string]string{"CODEX_THREAD_ID": "agent"})
		if code := a.run([]string{"session", "protection", "compatibility", "--json"}); code != exitOK {
			t.Fatalf("compat %d %s %s", code, out, errb)
		}
		var v struct {
			CanDowngrade bool `json:"can_downgrade"`
		}
		if err := json.Unmarshal(out.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		if v.CanDowngrade != want {
			t.Fatalf("compat %s", out)
		}
	}
	check(true)
	if _, err := constraints.SetProtection(context.Background(), scope, 0, []string{"src/**"}, constraints.ProtectionUntilSessionEnd); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := constraints.Seal(scope, "exit"); err != nil {
		t.Fatal(err)
	}
	check(true)
	dir, _ := constraints.SessionsDir(scope.Provider)
	if err := os.WriteFile(filepath.Join(dir, scope.Key()+".json"), []byte(`{"broken":`), 0600); err != nil {
		t.Fatal(err)
	}
	check(false)
	_ = root
}

func TestSessionProtectionJSONGolden(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "protection-golden")
	scope := goalScopeOf(t, "protection-golden")
	s, err := constraints.SetProtection(context.Background(), scope, 0, []string{".github/workflows/**"}, constraints.ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	v := constraints.ProtectionViewOf(s)
	// Stable clock and identity placeholders preserve every public field.
	v.Presets[0].ID = "P-000000000000000000000001"
	v.Presets[0].CreatedAt = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	todayGolden(t, "session/protection.json.golden", string(b)+"\n")
}
