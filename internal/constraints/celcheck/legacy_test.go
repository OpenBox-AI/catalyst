package celcheck_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

type vectorFile struct {
	Version int      `json:"version"`
	Vectors []vector `json:"vectors"`
}

type vector struct {
	Name    string            `json:"name"`
	Check   map[string]any    `json:"check"`
	Trigger []string          `json:"trigger"`
	Files   map[string]string `json:"files"`
	Expr    string            `json:"expr"`
	Cases   []vectorCase      `json:"cases"`
}

type vectorCase struct {
	Name    string `json:"name"`
	Changes []struct {
		Path     string   `json:"path"`
		OldPath  string   `json:"old_path"`
		Op       string   `json:"op"`
		Added    []string `json:"added"`
		Removed  []string `json:"removed"`
		Coverage string   `json:"coverage"`
	} `json:"changes"`
	Session struct {
		FirstChange    bool   `json:"first_change"`
		TicketKey      string `json:"ticket_key"`
		TicketRead     bool   `json:"ticket_read"`
		ReadUnprovable bool   `json:"read_unprovable"`
	} `json:"session"`
	Want string `json:"want"`
}

func loadVectors(t *testing.T) vectorFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy-to-cel.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f vectorFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Version != 1 || len(f.Vectors) == 0 {
		t.Fatalf("vectors = %+v", f)
	}
	return f
}

// abs makes a vector path absolute under root; an absolute or empty path
// stays as it is.
func abs(root, p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(root, filepath.FromSlash(p))
}

// celOutcome is the CEL result in the old evaluator's terms.
func celOutcome(c celcheck.Call, v vector, chk *celcheck.Checked) string {
	if !c.Touches(v.Trigger) {
		return orgconstraints.ResultNotApplicable
	}
	switch chk.Eval(c.Scoped(v.Trigger)).Outcome() {
	case celcheck.OutcomeBreaks:
		return orgconstraints.ResultViolation
	case celcheck.OutcomeOK:
		return orgconstraints.ResultPass
	}
	return orgconstraints.ResultUnavailable
}

func legacyOutcome(t *testing.T, root string, v vector, changes []constraints.FileChange, s orgconstraints.Session) string {
	t.Helper()
	norm, kind, err := rulefile.NormaliseCheck(v.Check)
	if err != nil {
		t.Fatalf("%s: %v", v.Name, err)
	}
	check, _ := json.Marshal(norm)
	trigger, _ := json.Marshal(map[string]any{"paths": v.Trigger})
	pack := &orgconstraints.Cached{ETag: `"e"`, Pack: orgconstraints.Pack{Rules: []orgconstraints.Rule{{
		RuleUID: "r", RuleRevisionUID: "v", Trigger: trigger, Check: check, CheckKind: kind,
	}}}}
	f := orgconstraints.Evaluate(orgconstraints.Input{Pack: pack, RepoRoot: root, Changes: changes, Session: s})
	var out struct {
		Results []struct {
			Result string `json:"result"`
		} `json:"results"`
	}
	if err := json.Unmarshal(f.Marshal(), &out); err != nil || len(out.Results) != 1 {
		t.Fatalf("facts = %s", f.Marshal())
	}
	return out.Results[0].Result
}

func TestLegacyVectorsConvert(t *testing.T) {
	for _, v := range loadVectors(t).Vectors {
		got, err := celcheck.FromLegacy(v.Check)
		if err != nil || got != v.Expr {
			t.Errorf("%s: FromLegacy = %q, %v; want %q", v.Name, got, err, v.Expr)
		}
		if _, err := celcheck.Compile(v.Expr); err != nil {
			t.Errorf("%s: %v", v.Name, err)
		}
	}
	for _, bad := range []map[string]any{
		{"kind": "judged", "family": "component-reuse"}, {"kind": "path_scope"}, {"kind": "sequence", "require": []any{}}, {"kind": "x"},
	} {
		if _, err := celcheck.FromLegacy(bad); err == nil {
			t.Errorf("FromLegacy accepted %v", bad)
		}
	}
}

// For every vector and every case, the old typed evaluator and the converted
// CEL check give the same result, and both give the case's labelled result.
func TestLegacyEquivalence(t *testing.T) {
	n := 0
	for _, v := range loadVectors(t).Vectors {
		chk, err := celcheck.Compile(v.Expr)
		if err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		for _, tc := range v.Cases {
			t.Run(v.Name+"/"+tc.Name, func(t *testing.T) {
				root := t.TempDir()
				for p, body := range v.Files {
					path := abs(root, p)
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				root = constraints.Canonical(root)
				var changes []constraints.FileChange
				for _, c := range tc.Changes {
					p, old := abs(root, c.Path), abs(root, c.OldPath)
					changes = append(changes, constraints.FileChange{Path: p, CanonicalPath: p, OldPath: old, OldCanonicalPath: old,
						Op: c.Op, Added: c.Added, Removed: c.Removed, Coverage: c.Coverage})
				}
				legacySession := orgconstraints.Session{FirstMutation: tc.Session.FirstChange, TicketKey: tc.Session.TicketKey,
					TicketRead: tc.Session.TicketRead, ReadUnprovable: tc.Session.ReadUnprovable}
				cs := checkinput.Session{FirstChange: tc.Session.FirstChange, TicketKey: tc.Session.TicketKey,
					ReadUnprovable: tc.Session.ReadUnprovable}
				if tc.Session.TicketRead {
					cs.TicketsRead = []string{tc.Session.TicketKey}
				}
				legacy := legacyOutcome(t, root, v, changes, legacySession)
				in := checkinput.Build(checkinput.Params{Tool: "Edit", RepoRoot: root, Changes: changes, Session: cs})
				got := celOutcome(celcheck.Call{Input: in, Root: root, Changes: changes}, v, chk)
				if legacy != tc.Want || got != legacy {
					t.Fatalf("legacy %s, cel %s, want %s", legacy, got, tc.Want)
				}
			})
			n++
		}
	}
	if n < 40 {
		t.Fatalf("only %d shared cases", n)
	}
}

// Every rule-file fixture's typed check converts and type-checks.
func TestLegacyFixturesConvert(t *testing.T) {
	for _, file := range []string{"valid-minimal.yaml", "valid-design-tokens.yaml"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "localcore", "rulefile", "testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		rules, err := rulefile.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rules {
			expr, err := celcheck.FromLegacy(r.Check)
			if err != nil {
				t.Fatalf("%s/%s: %v", file, r.Label, err)
			}
			if _, err := celcheck.Compile(expr); err != nil {
				t.Fatalf("%s/%s: %s: %v", file, r.Label, expr, err)
			}
		}
	}
}
