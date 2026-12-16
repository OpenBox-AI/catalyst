//go:build windows

package testrun

import (
	"fmt"
	"os/exec"
)

// Until Windows job-object supervision is verified, never claim owned tree
// cleanup using a parent-only cancellation operation.
func prepareProcess(*exec.Cmd) error {
	return fmt.Errorf("supervised test process groups are currently supported on Unix only")
}
func finishProcess(*exec.Cmd)        {}
func processSignal(*exec.Cmd) string { return "" }
