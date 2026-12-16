package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRulesVerifyLegacy(t *testing.T) {
	dir := t.TempDir()
	good := `[{"rule_uid":"r1","legacy_check_spec":{"kind":"path_scope","deny":["legacy-lib/**"],"allow":[]},
	  "check_spec":{"engine":"cel","input_version":1,"expr":"changed(\"legacy-lib/**\")"}},
	 {"rule_uid":"r2","legacy_check_spec":{"kind":"judged","family":"component-reuse"},
	  "check_spec":{"kind":"judged","family":"component-reuse"}}]`
	bad := `[{"rule_uid":"r3","legacy_check_spec":{"kind":"path_scope","deny":["legacy-lib/**"]},
	  "check_spec":{"engine":"cel","input_version":1,"expr":"changed(\"other/**\")"}}]`
	for name, body := range map[string]string{"good.json": good, "bad.json": bad} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"rules", "verify-legacy", "--input", filepath.Join(dir, "good.json")}); code != exitOK {
		t.Fatalf("good export: %d %s %s", code, out, errb)
	}
	a, out, _ = testApp(nil)
	if code := a.run([]string{"rules", "verify-legacy", "--input", filepath.Join(dir, "bad.json")}); code == exitOK ||
		!strings.Contains(out.String(), "MISMATCH r3") {
		t.Fatalf("bad export must fail: %s", out)
	}
}
