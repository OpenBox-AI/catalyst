package main

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestDoctorNamesInferenceProviders(t *testing.T) {
	providerFixture(t, modelState(lms.Claude, lms.CodeModelNotReady, "run claude auth login"), modelState(lms.Codex, lms.StateAvailable, ""))
	a, out, _ := testApp(nil)
	a.reportLMS()
	for _, want := range []string{"claude-sonnet-5-5 (low)", "run claude auth login", "gpt-6-luna"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}
