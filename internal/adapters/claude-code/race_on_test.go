//go:build race

package claudecode

// raceDetector: this test binary runs under the race detector, which slows
// the hook several times over, past the whole-hook budget on a 1 MiB input.
const raceDetector = true
