package devconfig

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// ProviderVersionTimeout bounds one `<tool> --version` probe.
const ProviderVersionTimeout = 2 * time.Second

// ProviderVersion is `<bin> --version`, trimmed, where bin is $binEnv when set
// and defaultBin otherwise; "" when the binary is not on PATH or the probe
// fails or outlives ProviderVersionTimeout.
func ProviderVersion(binEnv, defaultBin string) string {
	if HasBundledProviderRuntimes() {
		rt, _ := BundledProviderRuntimeMetadata(defaultBin)
		return rt.Version
	}
	rt, err := ResolveProviderRuntime(binEnv, defaultBin)
	if err != nil {
		return ""
	}
	out, err := RunWithTimeout(ProviderVersionTimeout, rt.Path, "--version")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// RunWithTimeout runs name with args and returns its stdout, killing it and
// reporting os.ErrDeadlineExceeded once d elapses. The kill goes through the
// command's context, so no goroutine reads cmd.Process while Start writes it;
// WaitDelay stops a child that leaves stdout open from holding the call past d.
func RunWithTimeout(d time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = runWaitDelay
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, os.ErrDeadlineExceeded
	}
	return out, err
}

// runWaitDelay is how long RunWithTimeout waits for a killed command's output
// pipes to close before giving up on them.
const runWaitDelay = 250 * time.Millisecond

// ProviderManaged reports whether a provider's own managed configuration is
// deployed and constrains the session: the first readable path decides
// ("true" when mandated accepts its contents, else "false"); a path that
// exists but cannot be read, with none readable, is "unknown"; no path at all
// is "false".
func ProviderManaged(paths []string, mandated func(raw []byte) bool) string {
	sawPath := false
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			if !os.IsNotExist(err) {
				sawPath = true // exists but unreadable by this user
			}
			continue
		}
		if mandated(raw) {
			return "true"
		}
		return "false" // managed, but not in a way we rely on
	}
	if sawPath {
		return "unknown"
	}
	return "false"
}
