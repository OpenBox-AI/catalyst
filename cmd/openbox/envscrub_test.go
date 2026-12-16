package main

import (
	"os"
	"testing"
)

// ambientSessionEnv ambient agent context must not reach these tests.
var ambientSessionEnv = []string{
	"CODEX_THREAD_ID",
	"CLAUDE_CODE_SESSION_ID",
	"OPENBOX_SESSION",
	"OPENBOX_SESSION_FILE",
	"OPENBOX_SESSION_TTL",
	"OPENBOX_SESSION_DIR",
}

func scrubAmbientSessionEnv() {
	// The governed-session markers too: the CLI refuses a change inside an
	// agent session, so a suite run from an agent's shell would see every
	// such command refused.
	for _, k := range append(ambientSessionEnv, governedSessionMarkers...) {
		os.Unsetenv(k)
	}
}

// TestHarness_NoAmbientSessionEnv names the cause if the scrub is ever
// removed.
func TestHarness_NoAmbientSessionEnv(t *testing.T) {
	for _, k := range ambientSessionEnv {
		if v := os.Getenv(k); v != "" {
			t.Errorf("%s=%q leaked into the test process: TestMain must unset it or ambient "+
				"agent context contaminates session resolution", k, v)
		}
	}
}
