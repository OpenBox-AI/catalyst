package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/safetyhook"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/blocklist"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// releaseKeyBroken reports a release build that still embeds the development
// signing key: its "signed" block list and catalogue prove nothing, so doctor
// fails on it.
func releaseKeyBroken() bool {
	return blocklist.ReleaseKeyError(devconfig.ReleaseBuild(), blocklist.ReleaseKeyStatus()) != nil
}

// settingsHookVariables names the variables a Claude Code settings file sets
// for its hooks that would move a managed hook off its enrollment. Doctor's
// own environment never shows them. Values are left out: some are credentials.
func settingsHookVariables() []string {
	var out []string
	for _, level := range hookSettingsLevels() {
		raw, err := os.ReadFile(level.path)
		if err != nil {
			continue
		}
		var doc struct {
			Env map[string]any `json:"env"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		var names []string
		for _, name := range devconfig.ManagedHookVariables() {
			if _, set := doc.Env[name]; set {
				names = append(names, name)
			}
		}
		for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
			if _, set := doc.Env[name]; set {
				out = append(out, fmt.Sprintf("Claude Code %s settings %s set %s; managed hooks follow it, and it can stop their policy checks, which then deny, but not read them", level.label, level.path, name))
			}
		}
		if len(names) > 0 {
			out = append(out, fmt.Sprintf("Claude Code %s settings %s set %s; managed hooks on an account with an install ignore them unless the managed config allows it", level.label, level.path, strings.Join(names, ", ")))
		}
	}
	return out
}

// reportLoosening names every input on this machine that turns a check off,
// replaces a trust root, or was refused because it would have.
func (a *app) reportLoosening() {
	sources := devconfig.LooseningSources()
	for _, tool := range provider.Supported() {
		p, err := devconfig.DevConfigPathFor(tool)
		if err != nil || !fileExists(p) {
			continue
		}
		if _, err := devconfig.Load(p); err != nil {
			sources = append(sources, fmt.Sprintf("%s: %s does not parse (%v); its hooks deny gated calls until it is fixed", tool, p, err))
			continue
		}
		// A dev.json value written by hand that lowers protection is
		// refused the same way: it counts only sealed by `config set`.
		if notes, err := devconfig.UnsealedAt(p); err == nil {
			for _, n := range notes {
				sources = append(sources, tool+": "+n)
			}
		}
		if on, err := devconfig.ResolveLocalConstraintsFor(tool); err == nil && !on {
			sources = append(sources, tool+": local_constraints.enabled is false; local goal and constraint checks are off")
		}
	}

	// A safety value written by hand that lowers protection is refused: it
	// counts only when set through the CLI with the developer's confirmation.
	if home, err := devconfig.Home(); err == nil {
		if s, err := settings.Resolve(store.Dir(home)); err == nil {
			for _, u := range s.Unsealed {
				sources = append(sources, u.String())
			}
		}
	}
	sources = append(sources, settingsHookVariables()...)
	if releaseKeyBroken() {
		sources = append(sources, "this release build embeds the development block-list key")
	}
	if len(sources) == 0 {
		a.row("loosening", "none; no setting, variable or file turns a check off")
	} else {
		a.row("loosening", "%d source(s):", len(sources))
		for _, s := range sources {
			a.wrapRow("", "%s", s)
		}
	}
	// A value raised by hand leaves the earlier confirmed lowering valid.
	if home, err := devconfig.Home(); err == nil {
		for _, n := range settings.RaisedOverSeal(store.Dir(home)) {
			a.wrapRow("stale seal", "%s", n)
		}
	}
	// The generation store is what makes a raise and the lift of a step-back
	// durable; when it cannot be read they fail (nothing is written) instead of
	// leaving an earlier lowering's seal valid.
	if err := weakening.CheckStore(); err != nil {
		a.wrapRow("seal generations", "UNUSABLE: %v; lowering values are ignored, and raising a setting or lifting a measured step-back fails until it is fixed", err)
	}
	// An item that is not OpenBox's in the way of one key's next generation
	// makes only that key's raise or lift fail; each is named with its account.
	for _, p := range weakening.StoreProblems() {
		a.wrapRow("seal generations", "BLOCKED: %s", p)
	}
	// A step-back that ended but could not be recorded in the generation store
	// is retried; until it is, an earlier copy of earned.json is not refused.
	if home, err := devconfig.Home(); err == nil {
		if st, err := earned.Load(store.Dir(home)); err == nil {
			for _, check := range st.PendingLifts() {
				a.wrapRow("measured mode", "%s: its step-back ended but the seal generation store would not record that; it is retried, and until then an earlier copy of earned.json is not refused", check)
			}
		}
	}
}

// reportCloudSafety is doctor's safety section for a cloud install: what the
// safety check enforces here, and whether each of its inputs (the scanner,
// the org signing pin, the signed bundle and the
// release block list) is present and fresh.
func (a *app) reportCloudSafety() {
	fmt.Fprintf(a.stdout, "\nSafety check\n")
	home, err := devconfig.Home()
	if err != nil {
		a.row("home", "UNUSABLE: %v", err)
		return
	}
	dir := store.Dir(home)
	a.reportStandaloneSafety(dir)
	a.reportEnforcedChecks(dir)
	a.reportStandaloneScanner(dir)
	a.reportSigningPin()
	a.reportBundleAge()
	a.reportStandaloneRelease()
}

func (a *app) reportEnforcedChecks(dir string) {
	s, err := settings.Resolve(dir)
	if err != nil || !s.Enabled {
		return
	}
	var enforced, monitored []string
	for id, mode := range s.Checks {
		switch mode {
		case settings.Enforce:
			enforced = append(enforced, id)
		case settings.Monitor:
			monitored = append(monitored, id)
		}
	}
	sort.Strings(enforced)
	if len(enforced) == 0 {
		a.row("enforced", "none (%d check(s) monitor only)", len(monitored))
		return
	}
	a.wrapRow("enforced", "%s (%d more monitor only)", strings.Join(enforced, ", "), len(monitored))
}

func (a *app) reportSigningPin() {
	reported := false
	for _, tool := range provider.Supported() {
		p, err := devconfig.DevConfigPathFor(tool)
		if err != nil || !fileExists(p) {
			continue
		}
		if mode, err := devconfig.ResolveModeFor(tool); err != nil || mode != devconfig.ModeCloud {
			continue
		}
		reported = true
		pub, keyID, src, err := devconfig.ResolveOrgSigningKeyFor(tool)
		switch {
		case err != nil:
			a.row("signing pin", "%s: UNREADABLE (%v)", tool, err)
		case pub == "" && keyID == "":
			a.row("signing pin", "%s: MISSING; team safety locks are not applied", tool)
			a.row("", "`openbox auth --login` pins your organization's key, fetched with this tool's agent key; "+
				"if it reported HTTP 401, the backend does not accept that key: re-register with `openbox init --provider %s`", tool)
		default:
			a.row("signing pin", "%s: key %s (from %s)", tool, orUnset(keyID), src)
		}
	}
	if !reported {
		a.row("signing pin", "no cloud tool installed")
	}
}

// reportBundleAge reports, per cloud tool, the safety bundle the hooks
// cached, verified against that tool's pin now: a cache left from a rotated
// key, or one that was tampered with, reads as missing, not verified.
func (a *app) reportBundleAge() {
	reported := false
	for _, tool := range provider.Supported() {
		p, err := devconfig.DevConfigPathFor(tool)
		if err != nil || !fileExists(p) {
			continue
		}
		if mode, err := devconfig.ResolveModeFor(tool); err != nil || mode != devconfig.ModeCloud {
			continue
		}
		reported = true
		st, err := cachedBundleStatusFor(tool)
		switch {
		case err != nil:
			a.row("bundle", "%s: cannot check it (%v)", tool, err)
		case !st.Pinned:
			a.row("bundle", "%s: no verified bundle cached yet; it needs a signing pin", tool)
		case st.State == safetyhook.BundleMissing:
			a.row("bundle", "%s: no verified bundle cached yet; the next session fetches it", tool)
		case st.State == safetyhook.BundleStale:
			a.row("bundle", "%s: STALE: last verified %s ago; team locks may be out of date (is the backend reachable?)", tool, doctorAge(st.Age))
		default:
			a.row("bundle", "%s: verified %s ago", tool, doctorAge(st.Age))
		}
	}
	if !reported {
		a.row("bundle", "no cloud tool installed")
	}
}

// cachedBundleStatusFor is safetyhook.CachedBundleStatus for one tool.
func cachedBundleStatusFor(tool string) (safetyhook.BundleStatus, error) {
	release, err := devconfig.BindProvider(tool)
	if err != nil {
		return safetyhook.BundleStatus{}, err
	}
	defer release()
	return safetyhook.CachedBundleStatus()
}
