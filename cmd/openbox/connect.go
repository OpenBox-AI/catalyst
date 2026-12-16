package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// Connecting a standalone install to OpenBox is three commands and no
// reinstall: `openbox auth` saves the login, `openbox init --provider <tool>`
// registers the tool's agent (the install stays standalone, because dev.json's
// mode is left alone by a registered init), and `openbox auth --login` links
// the agent to the developer. Only that last step, once the agent has an
// owner, flips the tool to cloud mode; before it, a hook would be governing
// through an agent nobody owns.
//
// The switch rewrites one key in the tool's dev.json. Everything kept on the
// machine stays where it is and is never uploaded: the local identity
// (~/.openbox/standalone/identity.json), session memory, the personal rule
// file and the local acknowledgements and suppressions. `openbox init
// --provider <tool> --standalone` switches back and leaves the saved login and
// the tool's credentials untouched.

// switchToCloud moves each named tool whose own dev.json says standalone to
// cloud mode. It is called with the tools whose agents a sign-in just linked
// (or found already owned); a tool already in cloud mode is not touched.
func (a *app) switchToCloud(tools []string) {
	var switched []string
	for _, tool := range tools {
		path, err := devconfig.DevConfigWritePathFor(tool)
		if err != nil {
			fmt.Fprintf(a.stderr, "  %s: cannot resolve its dev.json to leave standalone mode: %v\n", tool, err)
			continue
		}
		cfg, err := devconfig.Load(path)
		if err != nil {
			fmt.Fprintf(a.stderr, "  %s: cannot read %s to leave standalone mode: %v\n", tool, path, err)
			continue
		}
		if cfg.Mode != devconfig.ModeStandalone {
			continue
		}
		if err := devconfig.WriteConfig(path, devconfig.Update{Mode: devconfig.ModeCloud}); err != nil {
			fmt.Fprintf(a.stderr, "  %s: linked, but could not switch to cloud mode (write %s: %v); it is still standalone\n", tool, path, err)
			continue
		}
		switched = append(switched, tool)
		fmt.Fprintf(a.stdout, "  %s: switched from standalone to cloud mode (%s); no reinstall needed\n", tool, path)
		// The environment or a locked managed config outranks dev.json; say so
		// rather than report a switch the hooks will not see.
		if mode, err := devconfig.ResolveModeFor(tool); err == nil && mode != devconfig.ModeCloud {
			fmt.Fprintf(a.stderr, "  %s: %s or the managed config still selects %s mode, which outranks dev.json\n",
				tool, devconfig.EnvMode, mode)
		}
	}
	if len(switched) == 0 {
		return
	}
	home, err := devconfig.Home()
	if err != nil {
		fmt.Fprintf(a.stderr, "cannot resolve the OpenBox home: %v\n", err)
		return
	}
	fmt.Fprintf(a.stdout, "Kept on this machine: your session memory and your local identity (%s), left in place.\n", identity.Path(home))
	fmt.Fprintf(a.stdout, "Your personal rules (%s) are kept and are local-only in cloud mode: they are not uploaded, "+
		"and the hooks enforce your organization's rules instead. Repo rules in .openbox/constraints.yaml are synced by the server from your repository.\n",
		filepath.Join(home, localcore.UserRuleFile))
	fmt.Fprintf(a.stdout, "Your local acknowledgements and suppressions stay in %s and are not uploaded.\n",
		filepath.Join(home, "standalone"))
	fmt.Fprintf(a.stdout, "To go back: `openbox init --provider %s --standalone` (your saved login is kept).\n",
		strings.Join(switched, "|"))
}

// pinOrgSigningKeys fetches the org's safety-bundle signing key as each
// linked tool's agent and pins it in that tool's dev.json (trust on first
// use), so the hooks verify the org's signed bundle from the first session.
// A backend with no key configured is a warning. Any other failure is an
// error (failed is true): a refused agent key, a key that differs from the
// one already pinned (without --repin), or a key for another organization.
// The last is also returned in wrongOrg, so the caller leaves that tool's
// mode alone.
func (a *app) pinOrgSigningKeys(ctx context.Context, d loginDeps, tools []string) (failed bool, wrongOrg map[string]bool) {
	wrongOrg = map[string]bool{}
	for _, tool := range tools {
		key, err := d.signingKey(ctx, tool)
		var apiErr *backend.APIError
		switch {
		case errors.As(err, &apiErr) && apiErr.StatusCode == 404:
			fmt.Fprintf(a.stderr, "  %s: OpenBox has no safety-bundle signing key configured for your organization yet; "+
				"team safety locks stay off until it has one. Re-run `openbox auth --login` then.\n", tool)
			continue
		case errors.As(err, &apiErr) && apiErr.StatusCode == 401:
			fmt.Fprintf(a.stderr, "  %s: the backend refused this tool's agent key when fetching the safety-bundle signing key (HTTP 401); "+
				"nothing was pinned and team safety locks stay off. Run `openbox doctor`.\n", tool)
			failed = true
			continue
		case err != nil:
			fmt.Fprintf(a.stderr, "  %s: could not fetch your organization's safety-bundle signing key (%v); "+
				"team safety locks stay off. Re-run `openbox auth --login` to pin it.\n", tool, err)
			failed = true
			continue
		case key == nil:
			fmt.Fprintf(a.stderr, "  %s: the backend returned no safety-bundle signing key; team safety locks stay off.\n", tool)
			failed = true
			continue
		}
		if d.org != "" {
			want, werr := devconfig.NormalizeOrganizationAlias(d.org)
			got, gerr := devconfig.NormalizeOrganizationAlias(key.OrganizationID)
			if werr != nil || gerr != nil || want != got {
				fmt.Fprintf(a.stderr, "  %s: refusing the safety-bundle signing key: it is for organization %q, but you signed in to %q; "+
					"its mode is unchanged\n", tool, key.OrganizationID, d.org)
				failed = true
				wrongOrg[tool] = true
				continue
			}
		}
		path, err := devconfig.DevConfigWritePathFor(tool)
		if err != nil {
			fmt.Fprintf(a.stderr, "  %s: cannot resolve its dev.json to pin the signing key: %v\n", tool, err)
			failed = true
			continue
		}
		changed, err := devconfig.PinOrgSigningKey(path, key.PublicKey, key.SigningKeyID, d.repin)
		switch {
		case errors.Is(err, devconfig.ErrSigningPinMismatch):
			fmt.Fprintf(a.stderr, "  %s: refusing the safety-bundle signing key %q: %v. If your organization rotated its key, "+
				"run `openbox auth --login --repin` yourself.\n", tool, key.SigningKeyID, err)
			failed = true
		case err != nil:
			fmt.Fprintf(a.stderr, "  %s: could not pin the safety-bundle signing key: %v\n", tool, err)
			failed = true
		case changed:
			fmt.Fprintf(a.stdout, "  %s: pinned your organization's safety-bundle signing key %s\n", tool, key.SigningKeyID)
		}
	}
	return failed, wrongOrg
}

// standaloneRegisterHint is the remedy when a sign-in finds no registered
// agent on a machine with standalone tools: those have a local identity only,
// which OpenBox has never seen and cannot link. Empty when no tool is
// standalone.
func standaloneRegisterHint() string {
	var tools []string
	for _, tool := range provider.Supported() {
		if mode, err := devconfig.ResolveModeFor(tool); err == nil && mode == devconfig.ModeStandalone {
			tools = append(tools, tool)
		}
	}
	if len(tools) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n  %s is a standalone install, with no OpenBox agent to link yet. To connect it to OpenBox:\n", strings.Join(tools, " and "))
	b.WriteString("    openbox auth\n")
	for _, tool := range tools {
		fmt.Fprintf(&b, "    openbox init --provider %s\n", tool)
	}
	b.WriteString("    openbox auth --login\n")
	b.WriteString("  It stays standalone until the last step links its agent to you.")
	return b.String()
}
