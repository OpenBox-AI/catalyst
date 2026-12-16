package testrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func goOptions(t *testing.T, test string) Options {
	t.Helper()
	tool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	tool, err = filepath.EvalSymlinks(tool)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeInput(t, dir, "go.mod", "module runfixture\n\ngo 1.23\n")
	writeInput(t, dir, "value.go", "package runfixture\nfunc Value() int { return 1 }\n")
	writeInput(t, dir, "value_test.go", test)
	return Options{Dir: dir, Args: []string{"go", "test", "./..."}, Timeout: 90 * time.Second, Inputs: []string{"go.mod", "value.go", "value_test.go"}, GoBinary: tool}
}

func writeInput(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRealGoPassFailAndZeroTests(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"pass", `package runfixture; import "testing"; func TestValue(t *testing.T) { if Value()!=1 { t.Fatal("wrong value") } }`, "passed"},
		{"fail", `package runfixture; import "testing"; func TestValue(t *testing.T) { t.Fatal("actual failure") }`, "failed"},
		{"zero", `package runfixture`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := goOptions(t, tc.body)
			got, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if got.Process.State != "exited" || got.Tests.State != tc.want {
				t.Fatalf("result=%+v output=%+v", got, got.Output)
			}
			if got.Workspace.Assurance != "observed_before_after" {
				t.Fatalf("live assurance=%+v", got.Workspace)
			}
			if got.Cwd != o.Dir || len(got.Executables) == 0 || got.Executables[0].SHA256 == "" {
				t.Fatalf("missing provenance=%+v", got)
			}
		})
	}
}

func TestRejectsUnsupportedCommandsAndOverrides(t *testing.T) {
	o := goOptions(t, `package runfixture`)
	for _, args := range [][]string{{"sh", "-c", "go test; true"}, {"go", "test", "-toolexec=evil"}, {"go", "test", "../outside"}, {"go", "test", "./...;true"}, {"go", "test", "-run", "["}, {"vitest", "--watch"}, {"vitest", "run", "--reporter=evil"}, {"vitest", "run", "--config=evil"}} {
		o.Args = args
		if got, err := Run(context.Background(), o); err == nil || got.Tests.State == "passed" {
			t.Fatalf("accepted %q: %+v, %v", args, got, err)
		}
	}
	o.Args = []string{"go", "test", "."}
	for _, key := range []string{"GOFLAGS", "NODE_OPTIONS"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "--injected")
			if _, err := Run(context.Background(), o); err == nil {
				t.Fatalf("accepted ambient %s", key)
			}
		})
	}
	o.GoBinary = "go"
	if _, err := Run(context.Background(), o); err == nil {
		t.Fatal("PATH resolved executable accepted")
	}
}

func TestSetupFailureAndTimeoutAreNotPassingTests(t *testing.T) {
	o := goOptions(t, `package runfixture; import "testing"; func TestSlow(t *testing.T) { select{} }`)
	o.Timeout = 30 * time.Millisecond
	got, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got.Process.State != "timed_out" || got.Tests.State != "unknown" {
		t.Fatalf("timeout=%+v", got)
	}
	o.Timeout = time.Minute
	o.GoBinary = filepath.Join(t.TempDir(), "absent")
	got, err = Run(context.Background(), o)
	if err == nil || got.Process.State != "setup_failed" || got.Tests.State != "unknown" {
		t.Fatalf("setup=%+v err=%v", got, err)
	}
}

func TestOutputBoundsCannotBecomeVerifiedPass(t *testing.T) {
	o := goOptions(t, `package runfixture; import ("testing";"fmt";"strings");func TestOutput(t *testing.T){fmt.Print(strings.Repeat("x",100000))}`)
	got, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Output.Truncated || got.Tests.State != "unknown" || len(got.Output.Stdout) > MaxOutputBytes {
		t.Fatalf("bounded output=%+v", got.Tests)
	}
}

func vitestOptions(t *testing.T, test string) Options {
	t.Helper()
	node := os.Getenv("OPENBOX_TEST_NODE")
	if node == "" {
		var err error
		node, err = exec.LookPath("node")
		if err != nil {
			t.Fatal("Node 24 is required for real Vitest acceptance; set OPENBOX_TEST_NODE or PATH")
		}
	}
	node, err := filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	node, err = filepath.EvalSymlinks(node)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := filepath.Abs("../../desktop/node_modules/vitest/vitest.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(entry); err != nil {
		t.Fatal("install the repository's pinned desktop dependencies before Vitest acceptance")
	}
	dir := t.TempDir()
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeInput(t, dir, "package.json", `{"type":"module"}`)
	writeInput(t, dir, "value.test.js", test)
	return Options{Dir: dir, Args: []string{"vitest", "run", "value.test.js"}, Timeout: 30 * time.Second, Inputs: []string{"package.json", "value.test.js"}, NodeBinary: node, VitestEntry: entry}
}

func TestRealVitestPassFailAndZeroTests(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{{"pass", `test('value',()=>{expect(1+1).toBe(2)})`, "passed"}, {"fail", `test('value',()=>{expect(1+1).toBe(3)})`, "failed"}, {"zero", `export const value = 1`, "unknown"}} {
		t.Run(tc.name, func(t *testing.T) {
			o := vitestOptions(t, tc.body)
			writeInput(t, o.Dir, "vitest.config.mjs", `throw new Error('project config executed')`)
			got, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if got.Tests.State != tc.want {
				t.Fatalf("result=%+v stdout=%s stderr=%s", got, got.Output.Stdout, got.Output.Stderr)
			}
			if !strings.Contains(strings.Join(got.Limitations, " "), "dependenc") {
				t.Fatal("external installation lost its dependency limitation")
			}
		})
	}
}

func TestVitestRequiresExplicitContainedTestFiles(t *testing.T) {
	o := vitestOptions(t, `test('value',()=>expect(1).toBe(1))`)
	outside := filepath.Join(t.TempDir(), "outside.test.js")
	if err := os.WriteFile(outside, []byte(`test('outside',()=>{})`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(o.Dir, "alias.test.js")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"alias.test.js"}, {"missing.test.js"}, {"."}} {
		if _, err := validatedArgs(o.Dir, "vitest", args); err == nil {
			t.Fatalf("accepted non-explicit or escaping test selection %q", args)
		}
	}
	if _, err := validatedArgs(o.Dir, "vitest", []string{"value.test.js"}); err != nil {
		t.Fatal(err)
	}
}
