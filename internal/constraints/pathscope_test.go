package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func pathChecks(root string) (deny, allow Check) {
	deny = Check{Kind: KindPathScope, Status: CheckProposed, Root: root, Deny: []string{filepath.Join(root, "example-backend") + "/**"}}
	allow = Check{Kind: KindPathScope, Status: CheckProposed, Root: root, Allow: []string{filepath.Join(root, "example-fe") + "/**"}}
	return deny, allow
}

func TestCheckPath_DenyAndAllow(t *testing.T) {
	root, _ := buildTree(t, map[string]string{"example-backend/src/x.ts": "", "example-fe/src/y.ts": "", "README.md": ""}, nil)
	deny, allow := pathChecks(root)
	write := func(rel string) FileChange {
		return Normalise("Write", mustJSON(map[string]any{"file_path": filepath.Join(root, rel), "content": "z"}), root, nil)[0]
	}
	cases := []struct {
		name               string
		fc                 FileChange
		denyRes, allowRes  string
		denyMatch, allowMt string
	}{
		{"backend file", write("example-backend/src/x.ts"), ResultViolation, ResultViolation, "example-backend/src/x.ts", "example-backend/src/x.ts"},
		{"frontend file", write("example-fe/src/y.ts"), "", "", "", ""},
		{"root file outside every allow scope", write("README.md"), "", ResultViolation, "", "README.md"},
		{"outside the project root", Normalise("Write", mustJSON(map[string]any{"file_path": filepath.Join(filepath.Dir(root), "elsewhere.ts"), "content": "z"}), root, nil)[0], "", "", "", ""},
		{"rename into backend", FileChange{Path: filepath.Join(root, "example-backend/a.ts"), CanonicalPath: Canonical(filepath.Join(root, "example-backend/a.ts")),
			OldPath: filepath.Join(root, "example-fe/a.ts"), OldCanonicalPath: Canonical(filepath.Join(root, "example-fe/a.ts")), Op: OpRename, Coverage: CoverageFull},
			ResultViolation, ResultViolation, "example-backend/a.ts", "example-backend/a.ts"},
		{"rename out of backend", FileChange{Path: filepath.Join(root, "example-fe/a.ts"), CanonicalPath: Canonical(filepath.Join(root, "example-fe/a.ts")),
			OldPath: filepath.Join(root, "example-backend/a.ts"), OldCanonicalPath: Canonical(filepath.Join(root, "example-backend/a.ts")), Op: OpRename, Coverage: CoverageFull},
			ResultViolation, ResultViolation, "example-backend/a.ts", "example-backend/a.ts"},
		{"unknown path", FileChange{Op: OpWrite, Coverage: CoverageUnavailable, Reason: "the write target \"$OUT\" is only known when the shell runs"},
			ResultUnavailable, ResultUnavailable, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, side := range []struct {
				check         Check
				result, match string
			}{{deny, c.denyRes, c.denyMatch}, {allow, c.allowRes, c.allowMt}} {
				got := CheckPath(side.check, c.fc)
				if side.result == "" {
					if len(got) != 0 {
						t.Errorf("deny=%v allow=%v: findings %+v, want none", side.check.Deny, side.check.Allow, got)
					}
					continue
				}
				if len(got) != 1 {
					t.Fatalf("deny=%v allow=%v: %d findings, want 1: %+v", side.check.Deny, side.check.Allow, len(got), got)
				}
				f := got[0]
				if f.Result != side.result || f.Match != side.match || f.Kind != KindPathScope {
					t.Errorf("finding = %+v, want result %s match %q", f, side.result, side.match)
				}
				if f.Fingerprint != Fingerprint(KindPathScope, f.Match) && f.Result == ResultViolation {
					t.Errorf("fingerprint %s is not Fingerprint(path_scope, match)", f.Fingerprint)
				}
				if f.Result == ResultUnavailable && f.Reason == "" {
					t.Error("an unavailable finding must say why")
				}
			}
		})
	}
	// Checks of other kinds produce nothing here.
	if got := CheckPath(Check{Kind: KindAdvisory, Root: root}, write("example-backend/src/x.ts")); len(got) != 0 {
		t.Errorf("advisory check produced %+v", got)
	}
}

func TestCheckPath_SymlinkIntoDenied(t *testing.T) {
	root, canon := buildTree(t, map[string]string{"example-backend/src/login.dto.ts": "x\n"}, map[string]string{"fe-link": "example-backend"})
	deny, _ := pathChecks(canon)
	fc := Normalise("Write", mustJSON(map[string]any{"file_path": filepath.Join(root, "fe-link/src/login.dto.ts"), "content": "y\n"}), root, nil)[0]
	got := CheckPath(deny, fc)
	if len(got) != 1 || got[0].Result != ResultViolation || got[0].Match != "example-backend/src/login.dto.ts" {
		t.Fatalf("write through a symlink into example-backend: %+v", got)
	}
	if got[0].Path != filepath.Join(canon, "example-backend/src/login.dto.ts") {
		t.Errorf("finding path = %s, want the canonical path", got[0].Path)
	}
	// The given path alone does not match: only the canonical one does.
	if Match(deny.Deny[0], fc.Path) {
		t.Fatal("fixture is vacuous: the given path already matches the deny glob")
	}
	if _, err := os.Lstat(filepath.Join(root, "fe-link")); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
