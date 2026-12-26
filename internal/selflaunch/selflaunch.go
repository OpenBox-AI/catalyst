// Package selflaunch resolves this program's own file for the callers that
// start it again as a helper process.
//
// A test program must never do that: it ignores a helper's arguments and runs
// its whole suite again, and those tests reach the same launch, so the
// processes multiply until the machine stops.
package selflaunch

import (
	"errors"
	"os"
	"testing"
)

// ErrTestProgram means this process is a test program, which never starts
// itself again.
var ErrTestProgram = errors.New("a test program does not start itself again")

// Path returns the file to start for a helper copy of this program, never a
// PATH lookup. A test program gets ErrTestProgram, whatever its file is
// called: `go test` marks the program when it links it, so a program built
// with `go test -c -o <any name>` is still recognised.
func Path() (string, error) {
	if testing.Testing() {
		return "", ErrTestProgram
	}
	return os.Executable()
}
