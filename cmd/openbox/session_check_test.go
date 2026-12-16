package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestSessionCLI_ConstraintCheckEdits(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "sess-check")
	for _, d := range []string{"example-backend/src", "example-frontend/src"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	canon, _ := filepath.EvalSymlinks(root)
	run := func(args ...string) (int, string, string) {
		a, out, errb := testApp(nil)
		code := a.run(append([]string{"session", "constraint", "check"}, args...))
		return code, out.String(), errb.String()
	}

	// A name resolves to the directory; flags may follow the ids.
	code, out, errb := run("C-2", "--deny", "example-backend")
	if want := "C-2 path_scope deny " + canon + "/example-backend/** (proposed)\n"; code != exitOK || out != want {
		t.Fatalf("set deny: exit %d out %q err %q, want %q", code, out, errb, want)
	}
	code, out, _ = run("--kind", "path_scope", "--allow", "example-frontend", "C-3")
	if want := "C-3 path_scope allow " + canon + "/example-frontend/** (proposed)\n"; code != exitOK || out != want {
		t.Fatalf("set allow: exit %d out %q", code, out)
	}
	// Several ids at once; the glob list uses the path-list separator.
	code, out, _ = run("C-2", "C-3", "--confirm")
	if code != exitOK || strings.Count(out, "(confirmed)\n") != 2 {
		t.Fatalf("confirm: exit %d out %q", code, out)
	}
	code, out, _ = run("C-2", "--deny", "example-backend/src"+string(os.PathListSeparator)+"docs/**")
	if want := "C-2 path_scope deny " + canon + "/example-backend/src/**, " + canon + "/docs/** (confirmed)\n"; code != exitOK || out != want {
		t.Fatalf("two globs: exit %d out %q want %q", code, out, want)
	}

	s, _ := constraints.Load(goalScopeOf(t, "sess-check"))
	if c := s.Accepted.Constraints[0].Check; c == nil || c.Status != constraints.CheckConfirmed || len(c.Deny) != 2 {
		t.Fatalf("stored C-2 = %+v", c)
	}
	if s.Extracted.Constraints[0].Check != nil {
		t.Errorf("C-1 was never edited but has %+v", s.Extracted.Constraints[0].Check)
	}

	// Refusals: unknown kind, unknown id, confirming nothing, clearing the
	// only scope, a scope on a non-path check. None of them writes.
	for _, bad := range [][]string{
		{"C-2", "--kind", "bogus"},
		{"C-9", "--confirm"},
		{"C-1", "--confirm"},
		{"C-3", "--allow", ""},
		{"C-1", "--kind", "advisory", "--deny", "x"},
		{},
		{"C-2", "extra"},
	} {
		if code, _, errb := run(bad...); code != exitError || errb == "" {
			t.Errorf("%q: exit %d stderr %q", bad, code, errb)
		}
	}
	if after, _ := constraints.Load(goalScopeOf(t, "sess-check")); after.Accepted.Constraints[1].Check == nil || len(after.Accepted.Constraints[1].Check.Allow) != 1 {
		t.Errorf("a refused edit changed C-3: %+v", after.Accepted.Constraints[1].Check)
	}

	// show prints the check; --json carries it in full.
	a, out2, _ := testApp(nil)
	a.run([]string{"session", "show"})
	if !strings.Contains(out2.String(), "C-2 \"do not change example-backend\"    check: path_scope deny "+canon+"/example-backend/src/**") ||
		!strings.Contains(out2.String(), "C-1 \"follow the OpenBox design system\"    check: pending (extracted)\n") {
		t.Errorf("show:\n%s", out2.String())
	}
	a, out3, _ := testApp(nil)
	a.run([]string{"session", "show", "--json"})
	var v struct {
		Constraints []struct {
			Check       string             `json:"check"`
			CheckDetail *constraints.Check `json:"check_detail"`
		} `json:"constraints"`
	}
	if err := json.Unmarshal(out3.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Constraints[0].Check != "path_scope (confirmed)" || v.Constraints[0].CheckDetail == nil || v.Constraints[2].CheckDetail != nil {
		t.Errorf("json constraints = %+v", v.Constraints)
	}
}
