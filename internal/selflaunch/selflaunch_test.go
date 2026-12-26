package selflaunch

import (
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPathRefusesATestProgram(t *testing.T) {
	if path, err := Path(); path != "" || !errors.Is(err, ErrTestProgram) {
		t.Fatalf("Path() = %q, %v; want ErrTestProgram", path, err)
	}
}

// An ordinary program gets its own file, and linking this package gives it
// none of the test flags.
func TestAnOrdinaryProgramGetsItsOwnFileAndNoTestFlags(t *testing.T) {
	if flag.Lookup("test.run") == nil {
		t.Fatal("a test program has no test.run flag; the check below would prove nothing")
	}
	exe := filepath.Join(t.TempDir(), "ordinary")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-o", exe, "./testdata/ordinary")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, err := exec.CommandContext(t.Context(), exe).CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	path, flags, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	got, err := os.Stat(strings.TrimSpace(path))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(got, want) {
		t.Errorf("Path() = %q, want %q", path, exe)
	}
	if flags != "" {
		t.Errorf("an ordinary program has the flags %q", flags)
	}
}
