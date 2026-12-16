package activation

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// installLane activates one lane against a settings file, the way `openbox init`
// does, so the coverage check is compared against a real activation record.
func installLane(t *testing.T, home string, lane Lane, keys map[string]string) string {
	t.Helper()
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"hooks":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Activate(home, settings, lane, keys); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	return settings
}

// TestAVanishedEnvBlockIsDetected is the check that would have caught the
// observed wipe: `~/.claude/settings.json` carried OpenBox's full env block at
// 00:15 and by 00:28 held only `hooks`, `statusLine` and `switchModelsOnFlag`,
// with no removal run at all. The already-running CLI kept relaying, because
// environment routing binds at process start, so it was invisible from inside the
// session and the operator's only signal was absence.
func TestAVanishedEnvBlockIsDetected(t *testing.T) {
	home := t.TempDir()
	settings := installLane(t, home, LaneTransport, map[string]string{
		"HTTPS_PROXY": "http://127.0.0.1:8790",
		"HTTP_PROXY":  "http://127.0.0.1:8790",
	})

	// Intact first: without this control the assertion below could pass on a
	// coverage check that reports everything as missing.
	before, err := CoverageOf(home)
	if err != nil {
		t.Fatalf("CoverageOf: %v", err)
	}
	if len(before) != 1 || !before[0].Intact() {
		t.Fatalf("a freshly installed lane is not intact: %+v", before)
	}

	// The tool rewrites the file from a model that never held OpenBox's block.
	if err := os.WriteFile(settings, []byte(`{"hooks":{},"statusLine":{},"switchModelsOnFlag":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	after, err := CoverageOf(home)
	if err != nil {
		t.Fatalf("CoverageOf: %v", err)
	}
	if len(after) != 1 {
		t.Fatalf("coverage = %+v", after)
	}
	c := after[0]
	if c.Intact() {
		t.Fatal("the wipe was not detected")
	}
	if !c.Vanished() {
		t.Errorf("a wholly absent env block did not read as un-routed: %+v", c)
	}
	if !strings.Contains(c.Describe(), settings) {
		t.Errorf("the report does not name the file: %q", c.Describe())
	}
	if !strings.Contains(c.Describe(), "invisible from inside a session") {
		t.Errorf("the report does not explain why nobody noticed: %q", c.Describe())
	}
}

// TestAChangedValueIsDistinctFromAMissingOne someone else owning the routing is a
// different finding from the routing being gone, and collapsing them would make
// the report unactionable.
func TestAChangedValueIsDistinctFromAMissingOne(t *testing.T) {
	home := t.TempDir()
	settings := installLane(t, home, LaneTransport, map[string]string{
		"HTTPS_PROXY": "http://127.0.0.1:8790",
		"HTTP_PROXY":  "http://127.0.0.1:8790",
	})

	if err := os.WriteFile(settings, []byte(`{"env":{"HTTPS_PROXY":"http://corp-proxy:3128"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	coverage, err := CoverageOf(home)
	if err != nil {
		t.Fatalf("CoverageOf: %v", err)
	}
	c := coverage[0]
	if len(c.Changed) != 1 || c.Changed[0] != "HTTPS_PROXY" {
		t.Errorf("changed = %v, want [HTTPS_PROXY]", c.Changed)
	}
	if len(c.Missing) != 1 || c.Missing[0] != "HTTP_PROXY" {
		t.Errorf("missing = %v, want [HTTP_PROXY]", c.Missing)
	}
	if c.Vanished() {
		t.Error("a partially edited block read as a wholesale un-routing")
	}
}

// TestCoverageIsSilentOnAMachineWithNothingInstalled a report that fires on a
// machine nobody configured trains its reader to ignore it.
func TestCoverageIsSilentOnAMachineWithNothingInstalled(t *testing.T) {
	coverage, err := CoverageOf(t.TempDir())
	if err != nil {
		t.Fatalf("CoverageOf: %v", err)
	}
	if len(coverage) != 0 {
		t.Errorf("coverage = %+v, want nothing", coverage)
	}
}

// TestCoverageRefusesToGuessFromAnUnreadableSettingsFile "the keys are missing"
// and "the file cannot be read" are different findings, and the producer election
// already made the mistake of conflating them once.
func TestCoverageRefusesToGuessFromAnUnreadableSettingsFile(t *testing.T) {
	home := t.TempDir()
	settings := installLane(t, home, LaneTransport, map[string]string{"HTTPS_PROXY": "http://127.0.0.1:8790"})
	if err := os.WriteFile(settings, []byte(`{"env": not json`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := CoverageOf(home); err == nil {
		t.Error("an unreadable settings file was reported as every managed key being missing")
	}
}

// TestTheInstallWindowDoesNotFalsePositive guards a known interaction:
// install ordering starts the daemon BEFORE the env is written, on purpose
// (writing the var first points the tool at a dead port), so "unit installed,
// keys absent" is legitimate for a few seconds. What distinguishes the two is the
// ACTIVATION RECORD -- it is written with the keys, not with the unit -- so a
// lane mid-install has no record and no coverage row at all.
func TestTheInstallWindowDoesNotFalsePositive(t *testing.T) {
	home := t.TempDir()
	// The unit is installed and listening; nothing has been activated yet.
	coverage, err := CoverageOf(home)
	if err != nil {
		t.Fatalf("CoverageOf: %v", err)
	}
	if len(coverage) != 0 {
		t.Errorf("a lane mid-install produced %d coverage finding(s): %+v", len(coverage), coverage)
	}
}

// --- desktop coverage ---

func fakeConns(remotes []string, err error) connLister {
	return func(context.Context, string) ([]string, error) { return remotes, err }
}

// fakePresence stands in for pgrep, so no test shells out to ask about a real
// process on the machine running it.
func fakePresence(running, known bool) presenceCheck {
	return func(context.Context, string) (bool, bool) { return running, known }
}

// fakeResolver answers each provider host from a fixed table, so no test does a
// real DNS lookup.
func fakeResolver(addrs map[string][]string, err error) hostResolver {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		if err != nil {
			return nil, err
		}
		var out []netip.Addr
		for _, a := range addrs[host] {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}

// providerDNS is what the claude-code rows resolve to in these tests.
var providerDNS = map[string][]string{
	"api.anthropic.com": {"160.79.104.10"},
	"claude.ai":         {"160.79.104.10", "2607:6bc0::10"},
	// Shared with other providers, on Meta's shared edge: never probed.
	"api.meta.ai":    {"157.240.22.35"},
	"api.openai.com": {"162.159.140.245"},
	"chatgpt.com":    {"104.18.32.47", "172.64.155.209"},
}

func testProbe(remotes []string, present presenceCheck, pacRoutes bool, resolve hostResolver) desktopProbe {
	return testProbeFor(ClaudeDesktop, remotes, present, pacRoutes, resolve)
}

func testProbeFor(app DesktopApp, remotes []string, present presenceCheck, pacRoutes bool, resolve hostResolver) desktopProbe {
	return desktopProbe{
		app: app,
		// The provider's rows themselves, so a host list that drifted from what
		// the PAC routes fails every provider case below.
		hosts:     providerHostNames(app.Provider),
		relayPort: "8790",
		pacRoutes: pacRoutes,
		list:      fakeConns(remotes, nil),
		present:   present,
		resolve:   resolve,
	}
}

// TestDesktopCoverageClassification the classification is the whole of what can
// be said: a relay connection is routed, a provider address with no relay
// connection is a gap, and any other :443 host says nothing either way.
func TestDesktopCoverageClassification(t *testing.T) {
	for name, tc := range map[string]struct {
		app        DesktopApp // ClaudeDesktop when unset
		remotes    []string
		present    presenceCheck
		pacRoutes  bool
		resolve    hostResolver
		wantRouted bool
		wantGap    bool
		wantNote   bool
		wantSays   string
	}{
		"provider address and no system proxy": {
			remotes:  []string{"160.79.104.10:443", "18.97.36.70:443"},
			present:  fakePresence(true, true),
			wantGap:  true,
			wantSays: "openbox relay enable",
		},
		"provider address with a system proxy that lists claude-code": {
			remotes:   []string{"[2607:6bc0::10]:443"},
			present:   fakePresence(true, true),
			pacRoutes: true,
			wantGap:   true,
			wantSays:  "quit and reopen Claude",
		},
		"ChatGPT: provider address and no system proxy": {
			app:      ChatGPTDesktop,
			remotes:  []string{"172.64.155.209:443", "18.97.36.9:443"},
			present:  fakePresence(true, true),
			wantGap:  true,
			wantSays: "openbox relay enable",
		},
		"ChatGPT: provider address with a system proxy that lists codex": {
			app:       ChatGPTDesktop,
			remotes:   []string{"104.18.32.47:443"},
			present:   fakePresence(true, true),
			pacRoutes: true,
			wantGap:   true,
			wantSays:  "quit and reopen ChatGPT",
		},
		"ChatGPT: through the relay": {
			app:        ChatGPTDesktop,
			remotes:    []string{"127.0.0.1:8790", "172.64.155.209:443"},
			present:    fakePresence(true, true),
			wantRouted: true,
			wantSays:   "reaching the provider through",
		},
		// Each app is checked against its own provider: Claude's address is not
		// ChatGPT's, so it says nothing about ChatGPT's coverage.
		"ChatGPT: only another provider's address": {
			app:      ChatGPTDesktop,
			remotes:  []string{"160.79.104.10:443"},
			present:  fakePresence(true, true),
			wantSays: "cannot be determined",
		},
		"through the relay": {
			remotes:    []string{"127.0.0.1:8790"},
			present:    fakePresence(true, true),
			wantRouted: true,
			wantSays:   "reaching the provider through",
		},
		// A provider connection beside a relay one is the PAC's DIRECT fallback,
		// which doctor already reports as a stopped relay.
		"relay and a provider address": {
			remotes:    []string{"127.0.0.1:8790", "160.79.104.10:443"},
			present:    fakePresence(true, true),
			pacRoutes:  true,
			wantRouted: true,
			wantSays:   "reaching the provider through",
		},
		// Routed is proven by the relay connection alone, so a resolver that
		// cannot run must not unsettle it.
		"relay with provider hosts unresolvable": {
			remotes:    []string{"127.0.0.1:8790", "160.79.104.10:443"},
			present:    fakePresence(true, true),
			pacRoutes:  true,
			resolve:    fakeResolver(nil, errors.New("no such host")),
			wantRouted: true,
			wantSays:   "reaching the provider through",
		},
		// A host several providers share cannot say the connection is this
		// provider's, and its shared edge serves unrelated sites.
		"only a shared host's address": {
			remotes:  []string{"157.240.22.35:443"},
			present:  fakePresence(true, true),
			wantSays: "cannot be determined",
		},
		"provider address with a system proxy, relay down": {
			remotes:   []string{"160.79.104.10:443"},
			present:   fakePresence(true, true),
			pacRoutes: true,
			wantGap:   true,
			wantSays:  "relay is not running",
		},
		"only other :443 hosts": {
			remotes:  []string{"18.97.36.70:443", "34.54.194.141:443"},
			present:  fakePresence(true, true),
			wantSays: "cannot be determined",
		},
		"provider hosts cannot be resolved": {
			remotes:  []string{"160.79.104.10:443"},
			present:  fakePresence(true, true),
			resolve:  fakeResolver(nil, errors.New("no such host")),
			wantNote: true,
			wantSays: "cannot be determined",
		},
		"not running": {
			remotes:  nil,
			present:  fakePresence(false, true),
			wantSays: "not running",
		},
		// The one an ESTABLISHED-only listing cannot see: open, idle, and unrouted
		// reads exactly like absent, and calling that "not running" is an
		// all-clear for a governed surface nothing is governing.
		"open but holding no connections": {
			remotes:  nil,
			present:  fakePresence(true, true),
			wantSays: "holding no provider connections",
		},
		"presence undeterminable": {
			remotes:  nil,
			present:  fakePresence(false, false),
			wantGap:  true,
			wantSays: "could not be established",
		},
		"running but idle": {
			remotes:  []string{"127.0.0.1:5432"},
			present:  fakePresence(true, true),
			wantSays: "cannot be determined",
		},
	} {
		t.Run(name, func(t *testing.T) {
			resolve := tc.resolve
			if resolve == nil {
				resolve = fakeResolver(providerDNS, nil)
			}
			app := tc.app
			if app.Process == "" {
				app = ClaudeDesktop
			}
			d := inspectDesktopWith(context.Background(), testProbeFor(app, tc.remotes, tc.present, tc.pacRoutes, resolve))
			if !d.Supported {
				t.Skip("desktop inspection is macOS-only; Windows is a discovery question")
			}
			if d.Routed() != tc.wantRouted {
				t.Errorf("Routed() = %v, want %v (%+v)", d.Routed(), tc.wantRouted, d)
			}
			if d.Gap() != tc.wantGap {
				t.Errorf("Gap() = %v, want %v (%+v)", d.Gap(), tc.wantGap, d)
			}
			if (d.Note != "") != tc.wantNote {
				t.Errorf("Note = %q, want a note: %v", d.Note, tc.wantNote)
			}
			if got := d.Describe("127.0.0.1:8790"); tc.wantGap && d.Running && !strings.Contains(got, "coverage gap, not evidence") {
				t.Errorf("a gap lost its no-accusation sentence: %q", got)
			}
			if got := d.Describe("127.0.0.1:8790"); strings.Contains(got, "binds at process start") {
				t.Errorf("env-routing advice does not apply to the desktop app: %q", got)
			}
			if got := d.Describe("127.0.0.1:8790"); !strings.Contains(got, tc.wantSays) {
				t.Errorf("Describe() = %q, want it to mention %q", got, tc.wantSays)
			}
			// The wording is a requirement, not a preference: a legitimately
			// unconfigured machine looks identical to a bypassed one, so this must
			// report coverage and never accuse.
			if got := d.Describe("127.0.0.1:8790"); strings.Contains(strings.ToLower(got), "bypass") {
				t.Errorf("the report accuses rather than describes: %q", got)
			}
		})
	}
}

// TestDesktopInspectionFailureIsNotCoverage a check that cannot run must say so,
// never report the surface as fine.
func TestDesktopInspectionFailureIsNotCoverage(t *testing.T) {
	p := testProbe(nil, fakePresence(false, false), false, fakeResolver(providerDNS, nil))
	p.list = fakeConns(nil, os.ErrPermission)
	d := inspectDesktopWith(context.Background(), p)
	if !d.Supported {
		t.Skip("desktop inspection is macOS-only")
	}
	if d.Routed() {
		t.Error("a failed inspection reported the desktop app as routed")
	}
	if d.Note == "" {
		t.Error("a failed inspection recorded no reason")
	}
}

// TestParseLsofRemotes lsof is what produced the original observation, so its
// exact output shape is what this parses.
func TestParseLsofRemotes(t *testing.T) {
	out := `COMMAND   PID     USER   FD   TYPE             DEVICE SIZE/OFF NODE NAME
Claude  40321 dev        31u  IPv6 0xabc              0t0  TCP [2607:bc0::10]:52344->[2607:bc0::11]:443 (ESTABLISHED)
Claude  40321 dev        32u  IPv4 0xdef              0t0  TCP 127.0.0.1:52345->127.0.0.1:8790 (ESTABLISHED)
Claude  40321 dev        33u  IPv4 0x123              0t0  TCP 127.0.0.1:52346 (LISTEN)
`
	got := parseLsofRemotes(out)
	want := []string{"[2607:bc0::11]:443", "127.0.0.1:8790"}
	if len(got) != len(want) {
		t.Fatalf("parsed %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("remote %d = %q, want %q", i, got[i], want[i])
		}
	}
}
