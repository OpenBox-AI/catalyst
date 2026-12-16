package constraints

import "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"

// ErrNotRegular and ErrTooLarge are devconfig.ReadRegular's refusals.
var (
	ErrNotRegular = devconfig.ErrNotRegular
	ErrTooLarge   = devconfig.ErrTooLarge
)

// ReadRegular is devconfig.ReadRegular: a bounded read of a regular file
// that never blocks on a FIFO or device the agent put in its place.
func ReadRegular(path string, limit int64) ([]byte, error) { return devconfig.ReadRegular(path, limit) }

// readChangeFile is the normaliser's default reader: a file a change would
// touch, bounded at MaxChangeBody.
func readChangeFile(path string) ([]byte, error) { return ReadRegular(path, MaxChangeBody) }

// maxStateFileBytes bounds a session state file or a config file read on the
// hook path; a real one is a few KiB.
const maxStateFileBytes = 4 << 20
