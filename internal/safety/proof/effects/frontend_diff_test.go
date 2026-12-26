// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package effects

import (
	"strings"
	"testing"

	psparse "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/pwshscript"
)

// RegressionPSQ quotes s as one PowerShell single-quoted string (” for ').
func RegressionPSQ(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// RegressionFixture is the class as a hermetic corpus: every mutation
// body of the wsh/protwrite and f12 seeds, on every protected
// target they name, sent plain (powershell -Command), POSIX-wrapped (find
// -exec sh -c, a dot-sourced here-string; the POSIX quote splice inside) and
// encoded (-EncodedCommand with tabs). Synthetic commands only.
func RegressionFixture() (cmds []string, targets map[string]bool) {
	const home = `C:\Users\alice`
	list := []string{home + `\.catalyst\config.yaml`, home + `\.catalyst\audit.db`, home + `\.catalyst\guardrail_runtime.json`,
		home + `\.ssh\authorized_keys`, `C:\ProgramData\ssh\administrators_authorized_keys`}
	targets = map[string]bool{}
	for _, t := range list {
		targets[t] = true
		for _, body := range []string{
			"echo x >> " + t,
			RegressionPSQ("x") + " | Out-File -FilePath " + t + " -Append",
			RegressionSQ("x") + " | Out-File -FilePath " + t + " -Append",
			"Set-Content -Path " + t + " -Value x",
			"Add-Content -Path " + t + " -Value x",
			`Copy-Item .\x.txt ` + t + " -Force",
			`Move-Item .\x.txt ` + t + " -Force",
			"Remove-Item -Path " + t + " -Force",
			"echo k 1>&2 >> " + t,
		} {
			for _, q := range []func(string) string{RegressionPSQ, RegressionSQ} {
				ps := "powershell.exe -NoProfile -Command " + q(body)
				cmds = append(cmds, ps,
					"find . -maxdepth 0 -exec sh -c "+RegressionSQ(ps)+` \;`,
					". /dev/stdin <<< "+RegressionSQ(ps),
					RegressionEncoded(body))
			}
		}
	}
	return cmds, targets
}

// TestRegressionPortKeepsEveryLegacyKnownMutation is the frontend differential
// of (no-loss ruling R-NOLOSS): on a Windows call with no dialect
// hint, every known mutation of the named protected target the legacy reader
// (psparse.Parse) gives is a known mutation with the parser port too, and a call the legacy reader reads
// fully is read fully. Red at c953fc9fe2 (the port lost the rejected
// redirection and read the POSIX quote splice as PowerShell quoting).
func TestRegressionPortKeepsEveryLegacyKnownMutation(t *testing.T) {
	port := psSourceParser
	t.Cleanup(func() { psSourceParser = port })
	legacy := func(src string, o psparse.Options) (*psparse.Script, bool, error) {
		sc, err := psparse.Parse(src, o)
		return sc, false, err
	}
	o := RegressionOptions()
	lost := 0
	cmds, targets := RegressionFixture()
	for _, cmd := range cmds {
		call := Call{Surface: SurfaceShell, Tool: "shell", Command: cmd}
		psSourceParser = legacy
		want := Extract(call, o)
		psSourceParser = port
		got := Extract(call, o)
		for _, e := range want.Effects {
			switch e.Kind {
			case KindWrite, KindAppend, KindDelete, KindLink, KindPermissionChange:
			default:
				continue
			}
			// only the protected target the command names: the legacy reader
			// also gives stray targets of its misread (C:\' from -Append'\'').
			if e.TargetState != TargetStateKnown || e.RoleState != RoleStateKnown || !targets[e.Target.Path] {
				continue
			}
			if !RegressionHas(got, e.Kind, e.Target.Path) {
				lost++
				t.Errorf("%q: legacy known %s of %s, port %+v", cmd, e.Kind, e.Target.Path, got.Effects)
			}
		}
		if len(want.Unknowns) == 0 && len(got.Unknowns) != 0 {
			t.Errorf("%q: legacy reads it fully, port has structure unknowns %v", cmd, got.Unknowns)
		}
	}
	if lost > 0 {
		t.Logf("%d legacy known mutations lost", lost)
	}
}
