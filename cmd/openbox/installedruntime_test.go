package main

import (
	"context"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestDesktopStatusCountsAVerifiedInstallAsInstalled(t *testing.T) {
	pin := devconfig.ProviderRuntimeManifestSHA256
	devconfig.ProviderRuntimeManifestSHA256 = "desktop"
	t.Cleanup(func() { devconfig.ProviderRuntimeManifestSHA256 = pin })
	for _, tc := range []struct {
		source, want string
		installed    bool
	}{
		{devconfig.RuntimeBundled, devconfig.RuntimeBundled, true},
		{devconfig.RuntimeExternalVerified, devconfig.RuntimeExternalVerified, true},
		// Anything else still needs OpenBox's download.
		{devconfig.RuntimeExternal, devconfig.RuntimeBundled, false},
		{"", devconfig.RuntimeBundled, false},
	} {
		for _, tool := range []string{"claude-code", "codex", "muse"} {
			var st statusTool
			st.Provider = tool
			st.setRuntime(lms.ProviderStatus{RuntimeSource: tc.source, RuntimeVersion: "9.9.9"}, t.TempDir())
			if st.RuntimeSource != tc.want || st.Installed != tc.installed {
				t.Fatalf("%s from %q: source %q installed %v", tool, tc.source, st.RuntimeSource, st.Installed)
			}
		}
	}
}

func TestConnectAcceptsOnlyAPinnedRuntime(t *testing.T) {
	for _, tc := range []struct {
		source string
		ok     bool
	}{
		{devconfig.RuntimeBundled, true},
		{devconfig.RuntimeExternalVerified, true},
		{devconfig.RuntimeExternal, false},
		{"", false},
	} {
		for _, tool := range []string{"claude-code", "codex", "muse"} {
			isolateHome(t)
			previous := lmsSignInStatus
			lmsSignInStatus = func(context.Context, string, time.Duration) lms.ProviderStatus {
				return lms.ProviderStatus{SignIn: lms.SignedIn, RuntimeSource: tc.source, AuthMode: lms.AuthSubscription,
					Reason: "OpenBox Desktop needs a verified copy of this agent"}
			}
			a, out, _ := testApp(nil)
			a.stdin = heldStdin(t)
			code := a.run([]string{"lms", "login", "--provider", tool, "--require-bundled", "--json"})
			lmsSignInStatus = previous
			res := terminalEvent(t, requireMachineLines(t, out.String()))
			if (code == exitOK) != tc.ok || tc.ok && res["runtime_source"] != tc.source {
				t.Fatalf("%s with %q: exit %d, result %v", tool, tc.source, code, res)
			}
		}
	}
}
