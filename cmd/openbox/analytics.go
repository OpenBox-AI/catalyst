package main

import (
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
)

// Sharing usage data with OpenBox: nothing is sent until this machine's record
// says granted. Desktop setup records that by default, says so on screen and
// keeps an earlier "declined"; the desktop app asks once on a machine set up
// before then. The command line alone never turns it on. `openbox analytics disable` withdraws it.
// Every sender reads the same answer, and sends only while it reads granted.
const (
	analyticsGranted  = "granted"
	analyticsDeclined = "declined"
	analyticsNotAsked = "not_asked"

	// analyticsConsentFile is the developer's answer, in the OpenBox home.
	analyticsConsentFile = usageanalytics.ConsentFile
)

// analyticsStatus is the answer as `openbox status` reports it.
type analyticsStatus struct {
	// Consent is granted, declined or not_asked.
	Consent           string `json:"consent"`
	DisclosureVersion int    `json:"disclosure_version,omitempty"`
}

func analyticsAnswer(consent string) analyticsStatus {
	status := analyticsStatus{Consent: consent}
	if consent == analyticsGranted {
		status.DisclosureVersion = usageanalytics.DisclosureVersion
	}
	return status
}

func readAnalyticsConsent() string {
	if consent, _ := readConsent(analyticsConsentFile, analyticsGranted, analyticsDeclined); consent != "" {
		return consent
	}
	return analyticsNotAsked
}

func (a *app) runAnalytics(args []string) int {
	if len(args) == 0 {
		fmt.Fprintf(a.stdout, "analytics: %s\n", readAnalyticsConsent())
		return exitOK
	}
	answers := map[string]string{"enable": analyticsGranted, "disable": analyticsDeclined}
	consent, ok := answers[args[0]]
	if len(args) > 1 || !ok {
		fmt.Fprintln(a.stderr, "usage: openbox analytics enable|disable [--json]")
		fmt.Fprintln(a.stderr, "       openbox analytics          (shows your answer)")
		fmt.Fprintln(a.stderr, "Google Analytics counts of opens, screens, setup, tours, agent use and protection,")
		fmt.Fprintln(a.stderr, "scans, decisions, rule changes, cost receipt views and feedback submissions. Includes a random")
		fmt.Fprintln(a.stderr, "installation ID, version and timing. Excludes prompts, code, paths, answers, costs and feedback content.")
		return exitUsage
	}
	// Only the developer answers: an agent cannot agree on their behalf.
	if code, stop := a.refuseInAgentSession("openbox analytics " + args[0]); stop {
		return code
	}
	if err := writeConsent(analyticsConsentFile, consent); err != nil {
		return a.errorf("recording your answer: %v", err)
	}
	if consent == analyticsGranted {
		a.row("analytics", "shared with OpenBox")
	} else {
		a.row("analytics", "not shared, turned off by you")
	}
	a.setResult("analytics", analyticsAnswer(consent))
	return exitOK
}
