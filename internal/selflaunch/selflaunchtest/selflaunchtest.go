// Package selflaunchtest runs a test program under a name that does not end
// in ".test" and counts how often it would start itself. Nothing outside
// tests may import it.
//
// Three limits keep a mistake here from multiplying processes: the launch is
// a Counter, which starts nothing; the renamed program runs under a process
// limit and a deadline; and any program it did start would exit in this
// package's init, before a single test runs.
package selflaunchtest

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"testing"
	"time"
)

const (
	generationEnv = "OPENBOX_TEST_SELF_LAUNCH_GENERATION"
	renamed       = "renamed"
	nested        = "nested"

	deadline = time.Minute
	// room is how many processes the account may gain while the renamed
	// program runs. Linux counts threads, which the program needs itself and
	// which other tests start by the hundred.
	room = 40
)

var threadRoom = map[string]int{"linux": 1000}

func init() {
	if os.Getenv(generationEnv) == nested {
		os.Stderr.WriteString("selflaunchtest: a renamed test program started itself; stopping\n")
		os.Exit(99)
	}
}

// Counter stands in for (*exec.Cmd).Start. It starts nothing.
type Counter struct{ Launches int }

// Start counts the launch and reports that it did not happen.
func (c *Counter) Start(*exec.Cmd) error {
	c.Launches++
	return errors.New("counted, not started")
}

// Renamed reports whether this process is the renamed program RunRenamed
// started. From then on, anything this process starts exits at once.
func Renamed(t *testing.T) bool {
	t.Helper()
	if os.Getenv(generationEnv) != renamed {
		return false
	}
	t.Setenv(generationEnv, nested)
	return true
}

// limited lowers the process limit to at most $1 for itself, then becomes the
// program. It never raises a lower limit that already applies.
const limited = `cap=$1; shift
now=$(ulimit -u) || exit 97
if [ "$now" != unlimited ] && [ "$now" -lt "$cap" ]; then cap=$now; fi
ulimit -u "$cap" || exit 97
exec "$@"`

// RunRenamed copies this test program to a name without ".test" and runs only
// the calling test in it, where Renamed reports true. It fails the test when
// that run fails.
func RunRenamed(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no account process limit to run a renamed test program under")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash sets the process limit, and there is none here")
	}
	program := filepath.Join(t.TempDir(), "openbox_suite.bin")
	copySelf(t, program)
	ctx, cancel := context.WithTimeout(t.Context(), deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, bash, "-c", limited, "bash", strconv.Itoa(processes(ctx, t)+max(room, threadRoom[runtime.GOOS])),
		program, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.v", "-test.count=1", "-test.timeout="+(deadline/2).String())
	cmd.Env = append(os.Environ(), generationEnv+"="+renamed)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the renamed test program: %v\n%s", err, out)
	}
	if !regexp.MustCompile(`(?m)^--- PASS: ` + regexp.QuoteMeta(t.Name()) + ` `).Match(out) {
		t.Fatalf("the renamed test program did not run %s:\n%s", t.Name(), out)
	}
}

func copySelf(t *testing.T, to string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		t.Fatal(err)
	}
}

// processes counts what the account's process limit counts: its processes,
// and on Linux their threads.
func processes(ctx context.Context, t *testing.T) int {
	t.Helper()
	args := []string{"-U", strconv.Itoa(os.Getuid()), "-o", "pid="}
	if runtime.GOOS == "linux" {
		args = append(args, "-L")
	}
	out, err := exec.CommandContext(ctx, "ps", args...).Output()
	if err != nil {
		t.Fatalf("count the account's processes: %v", err)
	}
	n := 0
	for _, b := range out {
		if b == '\n' {
			n++
		}
	}
	return n
}
