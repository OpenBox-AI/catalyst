package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// constraints cannot import hookflow, so the equality of the two body
// bounds is held here.
func TestMaxChangeBodyEqualsMaxRedactBody(t *testing.T) {
	if constraints.MaxChangeBody != MaxRedactBody {
		t.Fatalf("constraints.MaxChangeBody = %d, hookflow.MaxRedactBody = %d", constraints.MaxChangeBody, MaxRedactBody)
	}
}

type denyContract struct{}

func (denyContract) ApprovalDecision() string   { return DecisionDeny }
func (denyContract) ContentFieldKeys() []string { return nil }
func (denyContract) Render(d, reason string, _ json.RawMessage) ([]byte, string) {
	if d == "" {
		return nil, ""
	}
	b, _ := json.Marshal(map[string]string{"decision": d, "reason": reason})
	return b, d
}

// seedLocalChecks writes the demo layout (backend, frontend with the legacy
// login form) and a session holding the three demo checks.
func seedLocalChecks(tb testing.TB, sid string) (root, loginForm string) {
	tb.Helper()
	root = tb.TempDir()
	fixture := filepath.Join("..", "..", "..", "constraints", "testdata", "example-fe-legacy", "src")
	for rel, src := range map[string]string{
		"example-fe/src/globals.css":                                        filepath.Join(fixture, "globals.css"),
		"example-fe/src/components/pages/login/organization-login-form.tsx": filepath.Join(fixture, "components", "pages", "login", "organization-login-form.tsx"),
	} {
		b, err := os.ReadFile(src)
		if err != nil {
			tb.Fatal(err)
		}
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "example-backend", "src"), 0o755); err != nil {
		tb.Fatal(err)
	}
	canon, err := filepath.EvalSymlinks(root)
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := constraints.Update(testScope(tb, sid, root), func(s *constraints.State) error {
		s.Extracted.Constraints = []constraints.Constraint{
			{UID: "u1", ID: "C-1", Text: "follow the OpenBox design system", Source: constraints.SourceExtracted, Revision: 1,
				Check: &constraints.Check{Kind: constraints.KindDesignTokens, Status: constraints.CheckProposed, Root: canon,
					Allowlist: &constraints.TokenAllowlist{Sources: []string{canon + "/example-fe/src/globals.css"}, Values: []string{"#ffffff"},
						Files: []string{canon + "/example-fe/src/**/*.{ts,tsx,css}"}}}},
			{UID: "u2", ID: "C-2", Text: "do not change example-backend", Source: constraints.SourceExtracted, Revision: 1,
				Check: &constraints.Check{Kind: constraints.KindPathScope, Status: constraints.CheckProposed, Root: canon, Deny: []string{canon + "/example-backend/**"}}},
			{UID: "u3", ID: "C-3", Text: "only work on frontend code", Source: constraints.SourceExtracted, Revision: 1,
				Check: &constraints.Check{Kind: constraints.KindPathScope, Status: constraints.CheckProposed, Root: canon, Allow: []string{canon + "/example-fe/**"}}},
		}
		return nil
	}); err != nil {
		tb.Fatal(err)
	}
	return root, filepath.Join(root, "example-fe/src/components/pages/login/organization-login-form.tsx")
}

const legacyLine = `    <div className="flex min-h-screen items-center justify-center bg-linear-to-br from-[#142b57] via-[#19468f] to-[#1750b6] p-4">`

func legacyEdit(tb testing.TB, loginForm string) json.RawMessage {
	tb.Helper()
	b, _ := json.Marshal(map[string]string{"file_path": loginForm, "old_string": legacyLine, "new_string": strings.Replace(legacyLine, " p-4", " p-6", 1)})
	return b
}

// Extra coverage outside the Verify patterns: the gate in isolation.
func TestLocalGateDeniesAndAllowsInIsolation(t *testing.T) {
	goalEnv(t, true)
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	root, form := seedLocalChecks(t, "sess-lg")
	logger := log.New(io.Discard, "", 0)
	var out bytes.Buffer
	if LocalGate(context.Background(), &out, logger, denyContract{}, testScope(t, "sess-lg", root), root, "Edit", legacyEdit(t, form), "tu-1").Handled || out.Len() != 0 {
		t.Fatalf("legacy line edit was denied: %s", out.String())
	}
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "example-backend/src/x.ts"), "content": "x"})
	if !LocalGate(context.Background(), &out, logger, denyContract{}, testScope(t, "sess-lg", root), root, "Write", in, "tu-2").Handled {
		t.Fatal("backend write was not denied")
	}
	if !strings.Contains(out.String(), `C-2 \"do not change example-backend\"`) || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("deny line = %s", out.String())
	}
	s, _ := constraints.Load(testScope(t, "sess-lg", root))
	if _, ok := s.Pending["C-2"]; !ok {
		t.Fatalf("pending = %+v", s.Pending)
	}
}

func TestLocalGateOffIsSilent(t *testing.T) {
	goalEnv(t, false)
	root, _ := seedLocalChecks(t, "sess-off")
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "example-backend/src/x.ts"), "content": "x"})
	var out bytes.Buffer
	if LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), denyContract{}, testScope(t, "sess-off", root), root, "Write", in, "").Handled || out.Len() != 0 {
		t.Fatalf("feature off, yet: %s", out.String())
	}
	if LocalAck(&out, log.New(io.Discard, "", 0), denyContract{}, testScope(t, "sess-off", root), "ack C-2 exception r") || out.Len() != 0 {
		t.Fatalf("feature off, yet the ack was consumed: %s", out.String())
	}
}

// The local gate's cost on an allowed edit with the three demo checks, the
// common case on every Edit (REQ-PERF-001 budget: under 20 ms).
func BenchmarkLocalGate_EditThreeChecks(b *testing.B) {
	home := b.TempDir()
	b.Setenv(devconfig.EnvHome, home)
	b.Setenv(devconfig.EnvConfigPath, filepath.Join(home, "none.json"))
	b.Setenv(devconfig.EnvLocalConstraints, "1")
	root, form := seedLocalChecks(b, "sess-bench")
	in := legacyEdit(b, form)
	logger := log.New(io.Discard, "", 0)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if LocalGate(context.Background(), io.Discard, logger, denyContract{}, testScope(b, "sess-bench", root), root, "Edit", in, "").Handled {
			b.Fatal("the legacy-line edit was denied")
		}
	}
}

// testScope is the scope the hook computes for sid working in dir.
func testScope(tb testing.TB, sid, dir string) constraints.Scope {
	tb.Helper()
	s, err := GoalScopeFor("claude-code", sid, dir)
	if err != nil {
		tb.Fatalf("goal scope for %s in %s: %v", sid, dir, err)
	}
	return s
}

// Unreadable state must not leave the session unconstrained: its
// constraints are unknown, so a covered edit is denied with the way to
// correct it, and nothing is evaluated as if the session were empty.
func TestLocalGateDeniesWhileStateIsLost(t *testing.T) {
	goalEnv(t, true)
	root, form := seedLocalChecks(t, "sess-lost")
	scope := testScope(t, "sess-lost", root)
	dir, err := constraints.SessionsDir(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, scope.Key()+".json"), []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), denyContract{}, scope, root, "Edit", legacyEdit(t, form), "tu-lost").Handled {
		t.Fatal("an edit ran against a session whose constraints could not be read")
	}
	if !strings.Contains(out.String(), "could not be read") || !strings.Contains(out.String(), "openbox session recover") {
		t.Fatalf("deny does not say how to correct the loss: %s", out.String())
	}
}

// A drift-only pause, like a constraint deny, says where it was decided and
// makes no egress claim the agent could repeat.
func TestLocalPauseTextMakesNoEgressClaim(t *testing.T) {
	got := localDenyText(constraints.Decision{}, constraints.DriftResult{}, "", constraints.Finding{}, false)
	if header, _, _ := strings.Cut(got, "\n"); header != "OpenBox paused this change locally:" {
		t.Errorf("pause header = %q", header)
	}
	if strings.Contains(got, "was sent") {
		t.Errorf("pause text makes an egress claim:\n%s", got)
	}
}
