package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// The recorded decision: reads, searches and fetches are not checked by
// default until the recorded-session corpus shows added p95 <= 1 s per read
// and the product thresholds pass. dev.json and the environment can turn it
// on for a developer who wants it now.
func TestReadsDefaultIsTheRecordedDecision(t *testing.T) {
	isolateHome(t)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	os.Unsetenv(devconfig.EnvCheckReads)
	if devconfig.CheckReadsDefault {
		t.Fatal("check_reads defaults on only after the corpus gate passes; the recorded decision is off")
	}
	if devconfig.ResolveCheckReads() {
		t.Fatal("reads are checked with nothing configured")
	}
	t.Setenv(devconfig.EnvCheckReads, "1")
	if !devconfig.ResolveCheckReads() {
		t.Fatal("OPENBOX_CHECK_READS=1 must turn the read path on")
	}
}
