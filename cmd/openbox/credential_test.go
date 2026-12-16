package main

import (
	"testing"
)

// TestSelfHostedWithoutDataPlaneWarns the other silent one: a self-hosted
// control plane with the default data plane. Registration succeeds, the config
// looks right, and doctor's reachability check then returns 401 from a URL the operator never
// chose.
func TestSelfHostedWithoutDataPlaneWarns(t *testing.T) {
	warn := []string{
		"http://localhost:3000",
		"http://127.0.0.1:3000",
		"https://openbox.internal",
		"https://10.0.0.5:3000",
		"https://172.16.4.4",
		"https://192.168.1.10:3000",
		"http://example-backend:3000", // single-label service name

		// It asked "does the backend look private?", and none of these do, so the
		// warning never fired and the install went on to sign every request against
		// the hosted core.
		"https://api.example.com/",
		"https://openbox.example.com",
		"https://api.acme.io",
		"https://example-backend.fly.dev",
	}
	for _, u := range warn {
		if !selfHostedWithoutDataPlane(u, "") {
			t.Errorf("no warning for a self-hosted backend %q", u)
		}
		if selfHostedWithoutDataPlane(u, "http://localhost:8086") {
			t.Errorf("warned even though --base-url was given (%q)", u)
		}
	}

	for _, u := range []string{
		"https://api.openbox.ai",
		"https://core.openbox.ai",
		"https://openbox.ai",
		"",
		"not a url",
	} {
		if selfHostedWithoutDataPlane(u, "") {
			t.Errorf("warned for a hosted or unparseable backend %q", u)
		}
	}
}
