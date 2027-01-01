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

func TestCratePartsFollowOnlyLinkedCrates(t *testing.T) {
	parts, err := crateParts([]byte(`{"packages":[
		{"id":"root","name":"app","version":"0.0.0","manifest_path":"/app/Cargo.toml"},
		{"id":"a","name":"a","version":"1.0.0","license":"MIT","repository":"https://example.com/a","source":"registry","manifest_path":"/a/Cargo.toml"},
		{"id":"b","name":"b","version":"1.0.0","source":"registry","manifest_path":"/b/Cargo.toml"},
		{"id":"o","name":"own","version":"0.0.0","source":null,"manifest_path":"/app/own/Cargo.toml"},
		{"id":"t","name":"t","version":"1.0.0","source":"registry","manifest_path":"/t/Cargo.toml"}],
		"resolve":{"root":"root","nodes":[
		{"id":"root","deps":[{"pkg":"a","dep_kinds":[{"kind":null}]},{"pkg":"o","dep_kinds":[{"kind":null}]},{"pkg":"t","dep_kinds":[{"kind":"dev"},{"kind":"build"}]}]},
		{"id":"a","deps":[{"pkg":"b","dep_kinds":[{"kind":"build"},{"kind":null}]}]},
		{"id":"b","deps":[]},{"id":"t","deps":[]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || parts[0].name != "crate a 1.0.0" || parts[0].declared != "MIT" || parts[1].name != "crate b 1.0.0" {
		t.Errorf("parts: %+v", parts)
	}
}
