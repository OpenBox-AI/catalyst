package devconfig

import (
	"runtime/debug"
	"sync"
)

// BuildChannel is "release" only in a binary the release pipeline links, which
// sets it with
//
//	-X github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig.BuildChannel=release
//
// Every other build (go build, go test, install.sh building from source) is a
// development build. A development build honours the overrides that relocate
// a trust input (OPENBOX_MANAGED_CONFIG, OPENBOX_ORG_SIGNING_PUBKEY); a
// release build ignores them, so an environment variable can never replace
// the org's managed file or the signing pin on a shipped binary.
var BuildChannel = ""

// ReleaseChannel is the BuildChannel value the release pipeline links.
const ReleaseChannel = "release"

// ReleaseBuild reports whether this binary came from the release pipeline.
func ReleaseBuild() bool { return BuildChannel == ReleaseChannel }

// DevBuild reports whether this binary is a development build.
func DevBuild() bool { return !ReleaseBuild() }

var buildCommit = sync.OnceValue(func() string {
	info, ok := debug.ReadBuildInfo()
	if ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return ""
})

// BuildCommit reports the revision stamped by the Go toolchain, if present.
func BuildCommit() string { return buildCommit() }
