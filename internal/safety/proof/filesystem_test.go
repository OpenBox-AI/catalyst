package proof_test

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects/fsres"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/fixtureroot"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/rules"
)

func TestWithoutFilesystemCoversAllReaders(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "fixture")
	if err := os.WriteFile(file, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int64
	defer fixtureroot.ObserveForTest(func(string) { reads.Add(1) })()
	if _, err := fsres.Lstat(file); err != nil || reads.Load() == 0 {
		t.Fatalf("test observation unavailable: %v", err)
	}
	reads.Store(0)
	proof.WithoutFilesystem(func() {
		if _, err := fsres.Lstat(file); err == nil {
			t.Error("file metadata is observable")
		}
		if _, ok := rules.DiskIdentity(file); ok {
			t.Error("file identity is observable")
		}
		if f, err := fixtureroot.Open(file); err == nil {
			f.Close()
			t.Error("fixture content was accessible")
		}
		input := facts.Input{Tool: "Bash", Command: "rg -r token .", ActiveHome: home, CWD: home}
		_ = facts.Analyze(input)
		res := effects.Extract(effects.Call{Tool: "Bash", Command: input.Command}, effects.Options{Home: home, CWD: home, Flavor: effects.FlavorPOSIX})
		_ = rules.Project(res, rules.Env{Home: home})
	})
	if n := reads.Load(); n != 0 {
		t.Errorf("observed %d paths", n)
	}
}
