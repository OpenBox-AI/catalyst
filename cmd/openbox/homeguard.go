package main

import (
	"fmt"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// resolveHomeIdentity is the binary's own answer, at run time, to which
// OpenBox home a guarded verb acts on; a seam for tests.
var resolveHomeIdentity = devconfig.ResolveHomeIdentity

// guardedHome resolves the OpenBox home the verb is about to change, from
// the paths and the operating system and not from what the command that
// started it said: every link followed, compared with the account's real
// home as the OS records it. The hook's reading of a command's text decides
// nothing here. A home that cannot be resolved stops the verb (it fails
// closed), and a home that IS the real one, whatever the environment says
// about it (OPENBOX_HOME or HOME pointed at a temporary folder that a link
// planted after the hook looked now leads to the real home), is treated as
// real: the normal rules and the out-of-band confirmation apply, and the
// confirmation says so.
func guardedHome() (id devconfig.HomeIdentity, note string, err error) {
	id, err = resolveHomeIdentity()
	if err != nil {
		return id, "", fmt.Errorf("the OpenBox home this command would change cannot be resolved: %w", err)
	}
	relocated := os.Getenv(devconfig.EnvHome) != ""
	switch {
	case id.IsReal && relocated:
		return id, " (OPENBOX_HOME leads to your real OpenBox home)", nil
	case id.IsReal:
		return id, "", nil
	default:
		return id, " (in the OpenBox home at " + id.Canonical + ", which is not your own)", nil
	}
}
