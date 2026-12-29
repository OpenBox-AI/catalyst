package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func file(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNotices(t *testing.T) {
	t.Chdir(t.TempDir())
	file(t, "third_party/atr/LICENSE", "atr terms")
	file(t, "third_party/panguard/LICENSE", "panguard terms")
	file(t, "LICENSES/THIRD-PARTY-GO.md", "engine notices")
	file(t, "a/LICENSE", "shared terms\r\n")
	file(t, "a/license_test.go", "package a")
	file(t, "b/LICENCE.txt", "shared terms\n")
	file(t, "b/NOTICE", "b notice")
	var out strings.Builder
	if err := notices(&out, []component{{name: "example.com/a v1", dir: "a"}, {name: "example.com/b v2", dir: "b"}}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"atr terms", "panguard terms", "engine notices", "b notice",
		"example.com/a v1 (LICENSE)\nexample.com/b v2 (LICENCE.txt)\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("notices lack %q", want)
		}
	}
	if strings.Contains(got, "package a") {
		t.Error("a Go source file was taken for a licence")
	}
	if n := strings.Count(got, "shared terms"); n != 1 {
		t.Errorf("a shared text appears %d times", n)
	}

	file(t, "c/NOTICE", "only a notice")
	if err := notices(&out, []component{{name: "example.com/c v1", dir: "c"}}); err == nil || !strings.Contains(err.Error(), "example.com/c v1") {
		t.Errorf("a module without a licence: %v", err)
	}
}

func TestPartWithoutATextShowsWhatItDeclares(t *testing.T) {
	t.Chdir(t.TempDir())
	file(t, "third_party/atr/LICENSE", "atr terms")
	file(t, "third_party/panguard/LICENSE", "panguard terms")
	file(t, "LICENSES/THIRD-PARTY-GO.md", "engine notices")
	file(t, "d/README.md", "no licence here")
	var out strings.Builder
	if err := notices(&out, []component{{name: "crate d 1.0.0", dir: "d", declared: "MIT", source: "https://example.com/d"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "crate d 1.0.0: MIT https://example.com/d\n") {
		t.Errorf("the declared licence is missing:\n%s", out.String())
	}
}

func TestNpmPartsLeaveOutDevelopmentPackages(t *testing.T) {
	dir := t.TempDir()
	file(t, filepath.Join(dir, "package-lock.json"), `{"packages":{"":{},
		"node_modules/@x/ui":{"version":"1.2.3","license":"MIT"},
		"node_modules/a/node_modules/b":{"version":"2.0.0","license":"ISC"},
		"node_modules/test-tool":{"version":"1.0.0","dev":true},
		"node_modules/other-system":{"version":"1.0.0","optional":true}}}`)
	file(t, filepath.Join(dir, "node_modules/@x/ui/LICENSE"), "ui")
	if _, err := npmParts(dir); err == nil || !strings.Contains(err.Error(), "run npm ci") {
		t.Fatalf("a package that is not installed: %v", err)
	}
	file(t, filepath.Join(dir, "node_modules/a/node_modules/b/LICENSE"), "b")
	parts, err := npmParts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || parts[0].name != "npm @x/ui 1.2.3" || parts[1].name != "npm b 2.0.0" {
		t.Errorf("parts: %+v", parts)
	}
}

func TestCratePartsFollowOnlyLinkedCrates(t *testing.T) {
	parts, err := crateParts([]byte(`{"packages":[
		{"id":"root","name":"app","version":"0.0.0","manifest_path":"/app/Cargo.toml"},
		{"id":"a","name":"a","version":"1.0.0","license":"MIT","repository":"https://example.com/a","manifest_path":"/a/Cargo.toml"},
		{"id":"b","name":"b","version":"1.0.0","manifest_path":"/b/Cargo.toml"},
		{"id":"t","name":"t","version":"1.0.0","manifest_path":"/t/Cargo.toml"}],
		"resolve":{"root":"root","nodes":[
		{"id":"root","deps":[{"pkg":"a","dep_kinds":[{"kind":null}]},{"pkg":"t","dep_kinds":[{"kind":"dev"},{"kind":"build"}]}]},
		{"id":"a","deps":[{"pkg":"b","dep_kinds":[{"kind":"build"},{"kind":null}]}]},
		{"id":"b","deps":[]},{"id":"t","deps":[]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || parts[0].name != "crate a 1.0.0" || parts[0].declared != "MIT" || parts[1].name != "crate b 1.0.0" {
		t.Errorf("parts: %+v", parts)
	}
}
