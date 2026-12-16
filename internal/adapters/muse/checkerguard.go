package muse

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// CheckerHook reports whether a Muse hook was fired by an OpenBox checker run,
// which must be dropped exactly as lms.InferenceChild drops one: the caller
// owns that model result, and the run must never acquire a session of its own.
//
// Muse clears the environment its hooks run in, so the inherited marker
// InferenceChild reads never arrives. The checker runs Muse with its working
// directory inside the temp profile, which the hook sees as its own working
// directory and as the payload's cwd; lms.MuseCheckerRun then requires proof
// that this OpenBox started the run, never the directory name alone. The
// checker profile hides the developer's settings, so a hook reaching here is
// already a second failure; this is the second line of defense.
//
// When the hook is kept, rest replays every byte read from stdin followed by
// the unread remainder, so the engine sees exactly what Muse sent.
func CheckerHook(stdin io.Reader, getwd func() (string, error)) (drop bool, rest io.Reader) {
	if wd, err := getwd(); err == nil && lms.MuseCheckerRun(wd) {
		return true, stdin
	}
	head, err := io.ReadAll(io.LimitReader(stdin, maxHookPayload))
	rest = io.MultiReader(bytes.NewReader(head), stdin)
	if err != nil {
		return false, rest
	}
	var payload struct {
		Cwd string `json:"cwd"`
	}
	if json.Unmarshal(head, &payload) == nil && lms.MuseCheckerRun(payload.Cwd) {
		return true, rest
	}
	return false, rest
}
