package proof

import "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/fixtureroot"

// WithoutFilesystem restricts proof collection to the supplied request. The
// process running a replay or receiving a remote request does not own its paths.
func WithoutFilesystem(fn func()) { fixtureroot.Unread(fn) }
