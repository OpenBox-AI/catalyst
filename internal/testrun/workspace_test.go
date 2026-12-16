package testrun

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCapturedInputsIgnoreLaterSourceEditsAndAreRemoved(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	o := goOptions(t, fmt.Sprintf(`package runfixture; import("testing";"os";"time");func TestValue(t *testing.T){cwd,_:=os.Getwd();os.WriteFile(%q,[]byte(cwd),0600);time.Sleep(300*time.Millisecond);if Value()!=1{t.Fatal("changed source leaked in")}}`, marker))
	o.Capture = true
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	type answer struct {
		result Result
		err    error
	}
	done := make(chan answer, 1)
	go func() { got, err := Run(ctx, o); done <- answer{got, err} }()
	for {
		select {
		case got := <-done:
			t.Fatalf("captured run ended before test start: %+v %v", got.result, got.err)
		case <-ctx.Done():
			t.Fatal("captured test never started")
		default:
		}
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	writeInput(t, o.Dir, "value.go", "package runfixture\nfunc Value() int { return 2 }\n")
	var answerValue answer
	select {
	case answerValue = <-done:
	case <-ctx.Done():
		t.Fatal("captured test did not finish")
	}
	got := answerValue.result
	if answerValue.err != nil {
		t.Fatal(answerValue.err)
	}
	if got.Tests.State != "passed" || got.Workspace.Changed || got.Workspace.Assurance != "captured_inputs" {
		t.Fatalf("captured result=%+v", got)
	}
	if got.Cwd != o.Dir {
		t.Fatal("record leaked a disposable execution cwd")
	}
	if len(got.Workspace.Before) != 3 || len(got.Workspace.After) != 3 {
		t.Fatalf("manifest=%+v", got.Workspace)
	}
	if captured, err := os.ReadFile(marker); err != nil {
		t.Fatal(err)
	} else if _, err = os.Stat(string(captured)); !os.IsNotExist(err) {
		t.Fatalf("captured workspace was not cleaned: %v", err)
	}
}

func TestCapturedMutationLowersAssurance(t *testing.T) {
	o := goOptions(t, `package runfixture;import("testing";"os");func TestMutate(t *testing.T){os.WriteFile("value.go",[]byte("changed after compile"),0600)}`)
	o.Capture = true
	got, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tests.State != "passed" || !got.Workspace.Changed || got.Workspace.Assurance != "incomplete" {
		t.Fatalf("mutation=%+v", got)
	}
	if raw, _ := os.ReadFile(filepath.Join(o.Dir, "value.go")); string(raw) != "package runfixture\nfunc Value() int { return 1 }\n" {
		t.Fatal("captured test mutated original")
	}
}

func TestCaptureRefusesEscapesSecretsAndUnboundedInputs(t *testing.T) {
	o := goOptions(t, `package runfixture`)
	o.Capture = true
	outside := filepath.Join(t.TempDir(), "outside.go")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(o.Dir, "escape.go")); err != nil {
		t.Fatal(err)
	}
	for _, inputs := range [][]string{nil, {"../outside.go"}, {"escape.go"}, {".env"}, {"node_modules/library.js"}} {
		o.Inputs = inputs
		if got, err := Run(context.Background(), o); err == nil || got.Tests.State == "passed" {
			t.Fatalf("captured %v: %+v %v", inputs, got, err)
		}
	}
	writeInput(t, o.Dir, "large.go", string(make([]byte, MaxInputFileBytes+1)))
	o.Inputs = []string{"large.go"}
	if _, err := Run(context.Background(), o); err == nil {
		t.Fatal("oversized input captured")
	}
}

func TestCapturedVitestKeepsExternalDependencyLimitation(t *testing.T) {
	o := vitestOptions(t, `test('value',()=>expect(2).toBe(2))`)
	o.Capture = true
	got, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tests.State != "passed" || got.Workspace.Assurance != "incomplete" {
		t.Fatalf("Vitest capture=%+v", got)
	}
}

func TestCapturedTraversalBoundsEmptyDirectories(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxInputs*4+1; i++ {
		if err := os.Mkdir(filepath.Join(dir, fmt.Sprintf("dir-%04d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := capturedNames(context.Background(), dir); err == nil {
		t.Fatal("unbounded empty-directory traversal accepted")
	}
}

func TestCapturedTraversalHonorsCancellationBeforeOpeningRoot(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := capturedNames(ctx, t.TempDir()); err != context.Canceled {
		t.Fatalf("cancelled traversal: %v", err)
	}
}
