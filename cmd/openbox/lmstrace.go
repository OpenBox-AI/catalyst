package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
)

func (a *app) runLMSTrace(args []string) int {
	if len(args) != 1 || (args[0] != "on" && args[0] != "off" && args[0] != "status") {
		return a.errorf("usage: openbox lms trace on|off|status")
	}
	c := lmstrace.Load()
	if args[0] != "status" {
		path, err := lmstrace.ConfigPath()
		if err != nil {
			return a.errorf("%v", err)
		}
		c = lmstrace.Config{Enabled: args[0] == "on", Directory: filepath.Join(resolveTraceDir(a.getenv), "lms")}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return a.errorf("%v", err)
		}
		b, _ := json.MarshalIndent(c, "", "  ")
		err = atomicfile.Write(path, append(b, '\n'), 0o600)
		if err == nil {
			err = os.Chmod(path, 0o600)
		}
		if err != nil {
			return a.errorf("%v", err)
		}
	}
	fmt.Fprintf(a.stdout, "Inference tracing: %t\n", c.Enabled)
	if c.Directory != "" {
		fmt.Fprintf(a.stdout, "journal: %s\n", c.Directory)
	}
	fmt.Fprintf(a.stdout, "Local only; known secrets redacted; up to 4 × 4 MiB, at most %d days.\n", devconfig.RetentionDays())
	fmt.Fprintln(a.stdout, "Compact: openbox trace <session-id> --lms")
	fmt.Fprintln(a.stdout, "Details: openbox trace <session-id> --lms --json --bodies")
	return exitOK
}
