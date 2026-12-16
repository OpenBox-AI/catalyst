package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/blocklist"
)

func TestInitStandaloneReportsTheReleaseSignature(t *testing.T) {
	_, out := runStandaloneInit(t, "claude-code")
	if !strings.Contains(out, "  signature    catalogue and block list verified") {
		t.Errorf("init --standalone does not report the verified signature:\n%s", out)
	}
}

func TestInitStandaloneReportsAFailedSignatureAndStillInstalls(t *testing.T) {
	saved := releaseAssets
	t.Cleanup(func() { releaseAssets = saved })
	releaseAssets = func() (blocklist.List, error) {
		return blocklist.List{}, errors.New(blocklist.CatalogueFileName + ": signature does not verify")
	}
	_, out := runStandaloneInit(t, "claude-code")
	for _, want := range []string{
		"  signature    FAILED: checks.json: signature does not verify",
		"the release block list is skipped and the built-in",
		"\nDone.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("init --standalone output does not say %q:\n%s", want, out)
		}
	}
}
