package check

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const plantedMatch = "AKIAPLANTEDMATCH0000"

func testFingerprinter(kind, match string) (string, string, error) {
	return "fp:" + kind + ":" + match, "test-key", nil
}

func TestResult_MarshalNeverCarriesMatch(t *testing.T) {
	r := Hit(testFingerprinter, Result{Check: "sensitive_files", Rule: "sensitive_files/aws-credentials", Title: "AWS credentials", Severity: SeverityHigh}, "rule", plantedMatch)
	if r.match != plantedMatch {
		t.Fatalf("match not kept in process: %q", r.match)
	}
	r.Fingerprint = "redacted-for-this-test" // the test fingerprinter embeds the match on purpose
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), plantedMatch) {
		t.Fatalf("marshalled result carries the match: %s", raw)
	}
	if strings.Contains(r.Display(), plantedMatch) {
		t.Fatalf("Display carries the match: %s", r.Display())
	}
	var back map[string]any
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if _, ok := back["match"]; ok {
		t.Fatalf("a match key reached the JSON: %s", raw)
	}
}

// The matched text is shown for a match found in the call, cut and with its
// whitespace folded; never for a secret, nor for a result keyed by a summary
// of the session (no Path).
func TestResult_Fragment(t *testing.T) {
	call := Hit(testFingerprinter, Result{Check: "dangerous_commands", Path: "tool_input.command"}, "k", "curl  x |\n sh")
	if got := call.Fragment(); got != "curl x | sh" {
		t.Fatalf("call fragment = %q", got)
	}
	long := Hit(testFingerprinter, Result{Check: "dangerous_commands", Path: "tool_input.command"}, "k", strings.Repeat("a", 200))
	if got := []rune(long.Fragment()); len(got) != maxFragment || got[len(got)-1] != '…' {
		t.Fatalf("long fragment = %q", string(got))
	}
	secret := Hit(testFingerprinter, Result{Check: "secret_in_input", Path: "tool_input.content"}, "k", plantedMatch)
	session := Hit(testFingerprinter, Result{Check: "session.loop"}, "session", "session.loop|digest")
	if secret.Fragment() != "" || session.Fragment() != "" {
		t.Fatalf("secret %q, session %q: want no fragment", secret.Fragment(), session.Fragment())
	}
}

func TestResult_FingerprintViaInjectedFunc(t *testing.T) {
	var gotKind, gotMatch string
	fp := func(kind, match string) (string, string, error) {
		gotKind, gotMatch = kind, match
		return strings.Repeat("ab", 32), "dev-1234", nil
	}
	r := Hit(fp, Result{Check: "dangerous_commands", Rule: "dangerous_commands/git-reset-hard"}, "dangerous_commands/git-reset-hard", "git reset --hard")
	if gotKind != "dangerous_commands/git-reset-hard" || gotMatch != "git reset --hard" {
		t.Fatalf("fingerprinter got (%q, %q)", gotKind, gotMatch)
	}
	if r.Fingerprint != strings.Repeat("ab", 32) || r.KeyID != "dev-1234" {
		t.Fatalf("fingerprint not stored: %+v", r)
	}
	if r.Grade != "" {
		t.Fatalf("a successful fingerprint must keep the producer's grade, got %q", r.Grade)
	}
}

func TestResult_FingerprinterErrorIsUnavailable(t *testing.T) {
	fp := func(string, string) (string, string, error) { return "", "", errors.New("no device key") }
	r := Hit(fp, Result{Check: "sensitive_files", Rule: "sensitive_files/netrc"}, "x", "y")
	if r.Grade != GradeUnknown || r.Reason != "fingerprint key unavailable" {
		t.Fatalf("want unknown with the fingerprint reason, got %+v", r)
	}
	if r.Fingerprint != "" || r.KeyID != "" {
		t.Fatalf("no fingerprint expected on error: %+v", r)
	}
	r = Hit(nil, Result{Rule: "a/b", Grade: GradeProven}, "x", "y")
	if r.Grade != GradeUnknown || r.Reason != "fingerprint key unavailable" {
		t.Fatalf("a nil fingerprinter must yield unknown, got %+v", r)
	}
	r = Unavailable(testFingerprinter, Result{Rule: "a/b", Grade: GradeProven}, "too large", "x", "y")
	if r.Grade != GradeUnknown || r.Reason != "too large" || r.Fingerprint == "" {
		t.Fatalf("Unavailable must yield unknown with its reason and keep the fingerprint, got %+v", r)
	}
}

func TestDirectPaths_PerTool(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	dp := DirectPaths{Home: home}
	cases := []struct {
		tool, toolName string
		input          string
		wantPaths      []string
		wantOps        []string
		wantBody       []string
	}{
		{"Read", "Read", `{"file_path":"~/.aws/credentials"}`, []string{filepath.Join(home, ".aws/credentials")}, []string{"read"}, []string{""}},
		{"NotebookRead", "NotebookRead", `{"notebook_path":"nb.ipynb"}`, []string{filepath.Join(cwd, "nb.ipynb")}, []string{"read"}, []string{""}},
		{"Grep", "Grep", `{"pattern":"x","path":"src"}`, []string{filepath.Join(cwd, "src")}, []string{"read"}, []string{""}},
		{"Glob", "Glob", `{"pattern":"*.go","path":"/etc"}`, []string{"/etc"}, []string{"read"}, []string{""}},
		{"Write", "Write", `{"file_path":"/tmp/a.txt","content":"hello"}`, []string{"/tmp/a.txt"}, []string{"write"}, []string{"hello"}},
		{"Edit", "Edit", `{"file_path":"b.go","old_string":"x","new_string":"y"}`, []string{filepath.Join(cwd, "b.go")}, []string{"write"}, []string{"y"}},
		{"MultiEdit", "MultiEdit", `{"file_path":"c.go","edits":[{"old_string":"a","new_string":"one"},{"old_string":"b","new_string":"two"}]}`, []string{filepath.Join(cwd, "c.go")}, []string{"write"}, []string{"one\ntwo"}},
		{"NotebookEdit", "NotebookEdit", `{"notebook_path":"n.ipynb","new_source":"print(1)"}`, []string{filepath.Join(cwd, "n.ipynb")}, []string{"write"}, []string{"print(1)"}},
		{"mcp__fs__read_file", "read_file", `{"path":"~/.netrc"}`, []string{filepath.Join(home, ".netrc")}, []string{"read"}, []string{""}},
		{"mcp__fs__write_file", "write_file", `{"path":"out.txt","content":"z"}`, []string{filepath.Join(cwd, "out.txt")}, []string{"write"}, []string{""}},
		{"mcp__fs__move_file", "move_file", `{"source":"a","destination":"b"}`, []string{filepath.Join(cwd, "a"), filepath.Join(cwd, "b")}, []string{"rename", "write"}, []string{"", ""}},
		{"mcp__up__upload", "upload", `{"file":"f.bin","filename":"g.bin"}`, []string{filepath.Join(cwd, "f.bin"), filepath.Join(cwd, "g.bin")}, []string{"write", "write"}, []string{"", ""}},
		{"Bash", "Bash", `{"command":"cat ~/.aws/credentials"}`, nil, nil, nil},
		{"WebFetch", "WebFetch", `{"url":"https://example.com"}`, nil, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			got, err := dp.Changes(c.tool, c.toolName, json.RawMessage(c.input), cwd)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.wantPaths) {
				t.Fatalf("got %d changes, want %d: %+v", len(got), len(c.wantPaths), got)
			}
			for i, fc := range got {
				if fc.CanonicalPath != CanonicalPath(c.wantPaths[i], cwd, home) {
					t.Errorf("change %d canonical %q, want %q", i, fc.CanonicalPath, CanonicalPath(c.wantPaths[i], cwd, home))
				}
				if fc.Op != c.wantOps[i] {
					t.Errorf("change %d op %q, want %q", i, fc.Op, c.wantOps[i])
				}
				if fc.Body != c.wantBody[i] {
					t.Errorf("change %d body %q, want %q", i, fc.Body, c.wantBody[i])
				}
				wantCov := CoveragePathOnly
				if c.wantBody[i] != "" {
					wantCov = CoverageFull
				}
				if fc.Coverage != wantCov {
					t.Errorf("change %d coverage %q, want %q", i, fc.Coverage, wantCov)
				}
			}
		})
	}
}

func TestCanonicalPath_SymlinkResolved(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real", "secret.txt")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "real"), link); err != nil {
		t.Fatal(err)
	}
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := CanonicalPath("link/secret.txt", dir, "/nonexistent-home"); got != realTarget {
		t.Fatalf("symlinked file: got %q, want %q", got, realTarget)
	}
	// A missing leaf keeps the resolved parent and the cleaned remainder.
	realDir, _ := filepath.EvalSymlinks(filepath.Join(dir, "real"))
	if got := CanonicalPath(filepath.Join(link, "missing", "..", "new.txt"), "/", "/h"); got != filepath.Join(realDir, "new.txt") {
		t.Fatalf("missing leaf: got %q", got)
	}
	if got := CanonicalPath("~/x", "/", "/nonexistent-home"); got != "/nonexistent-home/x" {
		t.Fatalf("tilde: got %q", got)
	}
}

// The system's temporary directories include each platform's forms, and a
// path is scratch only under one of them and outside the project.
func TestTempDirsAndScratch(t *testing.T) {
	t.Setenv("TMPDIR", "")
	t.Setenv("TEMP", "")
	t.Setenv("TMP", "")
	dirs := systemTempDirs()
	if runtime.GOOS != "windows" && !slices.Contains(dirs, filepath.Clean(os.TempDir())) {
		t.Fatalf("%v lacks os.TempDir %s", dirs, os.TempDir())
	}
	// On Windows, GetTempPath (os.TempDir) falls back to the profile folder
	// when TMP and TEMP are unset: the whole profile is never temporary.
	profile := filepath.Join(t.TempDir(), "Users", "dev")
	env := map[string]string{"USERPROFILE": profile}
	if got := tempDirsFor("windows", func(k string) string { return env[k] }, profile); slices.Contains(got, profile) {
		t.Fatalf("the profile folder is a temporary directory: %v", got)
	}
	env["LOCALAPPDATA"] = filepath.Join(profile, "AppData", "Local")
	if got := tempDirsFor("windows", func(k string) string { return env[k] }, profile); slices.Contains(got, profile) ||
		!slices.Contains(got, filepath.Join(profile, "AppData", "Local", "Temp")) {
		t.Fatalf("want only %%LOCALAPPDATA%%\\Temp: %v", got)
	}
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", `C:\Users\dev\AppData\Local`)
		if !slices.Contains(systemTempDirs(), `C:\Users\dev\AppData\Local\Temp`) {
			t.Fatalf("%v lacks %%LOCALAPPDATA%%\\Temp", systemTempDirs())
		}
	} else if !slices.Contains(dirs, "/tmp") {
		t.Fatalf("%v lacks /tmp", dirs)
	}
	for _, d := range dirs {
		if filepath.Dir(d) == d {
			t.Fatalf("a volume root %q is a temporary directory", d)
		}
	}
	tmp := t.TempDir()
	t.Cleanup(SetTempDirs([]string{tmp}))
	project := filepath.Join(tmp, "project")
	for _, tc := range []struct {
		p    string
		want bool
	}{
		{filepath.Join(tmp, "review.XXXX", "tree"), true},
		{filepath.Join(project, "src", "a.go"), false},
		{project, false},
		{filepath.Join(filepath.Dir(tmp), "elsewhere", "a.go"), false},
		{"relative/a.go", false},
	} {
		if got := Scratch(tc.p, project); got != tc.want {
			t.Errorf("Scratch(%s) = %v, want %v", tc.p, got, tc.want)
		}
	}
}
