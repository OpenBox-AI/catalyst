package gatewayservice

import (
	"os"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
)

// TestMain treats every test home as the account's own, so rendered units
// carry the plain gateway label the suite asserts.
func TestMain(m *testing.M) {
	laneservice.IsAccountHome = func(string) bool { return true }
	os.Exit(m.Run())
}
