//go:build darwin || linux

package lane

import (
	"context"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
)

// Mux sends a request to the handler of the longest prefix its path starts with, and every
// other request to Default. Each part the lane serves (status, the vault, and later leases and
// scratch cleanup) keeps its own handler and its own paths.
type Mux struct {
	Default  Handler
	Prefixes map[string]Handler // "/vault/" -> the vault
}

// HandleCtx implements Handler.
func (m *Mux) HandleCtx(ctx context.Context, path string, peer int, req api.Req) (any, error) {
	best := ""
	for p := range m.Prefixes {
		if strings.HasPrefix(path, p) && len(p) > len(best) {
			best = p
		}
	}
	if best != "" {
		return m.Prefixes[best].HandleCtx(ctx, path, peer, req)
	}
	return m.Default.HandleCtx(ctx, path, peer, req)
}
