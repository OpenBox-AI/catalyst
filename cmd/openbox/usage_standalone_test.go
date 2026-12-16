package main

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// The top-level help lists the commands a standalone install relies on, as
// shipped commands rather than under the in-development heading.
func TestUsageListsTheStandaloneCommands(t *testing.T) {
	a, _, errb := testApp(nil)
	a.usage()
	got := errb.String()

	initCmd := "openbox init --provider <" + strings.Join(provider.Supported(), "|") + "> --standalone"
	for _, want := range []string{
		initCmd,
		"openbox today [--json]",
		"openbox review [--since 7d|30d|48h] [--json]",
		"openbox rules show --local [--json]",
		"openbox uninstall [--keep-data]",
		"openbox safety show [--json]",
		"openbox safety preset relaxed|recommended|lockdown",
		"openbox safety set <check> off|monitor|enforce",
		"openbox safety report S-n|<finding-id> false-alarm|real-attack <reason>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("usage lacks %q:\n%s", want, got)
		}
	}

	if dev := strings.Index(strings.ToLower(got), "in development"); dev >= 0 {
		section := got[dev:]
		if end := strings.Index(section, "\n\n"); end >= 0 {
			section = section[:end]
		}
		for _, shipped := range []string{"openbox today", "openbox review", "safety show"} {
			if strings.Contains(section, shipped) {
				t.Errorf("%q is listed under the in-development heading:\n%s", shipped, section)
			}
		}
	}
}
