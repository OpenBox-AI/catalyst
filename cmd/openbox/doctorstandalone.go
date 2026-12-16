package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/blocklist"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Seams for the standalone section: a test pins the clock, the release
// assets, the scanner and the checkout instead of reaching real ones.
var (
	doctorNow           = time.Now
	releaseAssets       = blocklist.Release
	doctorScannerStatus = func(ctx context.Context, socket string) (scanner.Status, error) {
		return (&scanner.Client{Socket: socket, Deadline: time.Second, AckWait: 2 * time.Second}).Status(ctx)
	}
	// doctorCheckout is the git checkout of the current directory, or "".
	doctorCheckout = func() string {
		wd, err := os.Getwd()
		if err != nil {
			return ""
		}
		top, err := obgit.Git{Dir: wd}.Worktree()
		if err != nil {
			return ""
		}
		return top
	}
)

// standaloneTools returns the tools whose dev.json resolves to standalone,
// and whether this machine is a standalone install: at least one tool is
// standalone and no installed tool is a cloud install. A machine with both
// is reported as cloud, whose rows still apply to its registered tool.
func standaloneTools() ([]string, bool) {
	var tools []string
	for _, tool := range provider.Supported() {
		p, err := devconfig.DevConfigPathFor(tool)
		if err != nil || !fileExists(p) {
			continue
		}
		mode, err := devconfig.ResolveModeFor(tool)
		if err != nil || mode != devconfig.ModeStandalone {
			return nil, false
		}
		tools = append(tools, tool)
	}
	if len(tools) == 0 && devconfig.Standalone() {
		return nil, true
	}
	return tools, len(tools) > 0
}

// doctorStandalone reports whether doctor should leave out the rows about
// an OpenBox server: login, control-plane reachability, the gateway and
// telemetry lanes, the delivery spool and org constraints.
func doctorStandalone() bool {
	_, ok := standaloneTools()
	return ok
}

// reportStandalone is doctor's standalone section: everything that decides
// a call on a machine with no OpenBox account. Prints nothing in cloud mode.
// Upper-case values are the rows that need fixing.
func (a *app) reportStandalone() {
	tools, ok := standaloneTools()
	if !ok {
		return
	}
	fmt.Fprintf(a.stdout, "\nStandalone (local policy and session storage)\n")
	if len(tools) == 0 {
		a.row("mode", "standalone")
	} else {
		a.row("mode", "standalone (%s)", strings.Join(tools, ", "))
	}
	home, err := devconfig.Home()
	if err != nil {
		a.row("home", "UNUSABLE: %v", err)
		return
	}

	id, idErr := identity.Load(home)
	if idErr != nil {
		a.row("identity", "UNUSABLE: %v", idErr)
		a.row("", "hooks have no identity to act under; run `openbox init --provider <tool> --standalone`")
	} else {
		a.row("identity", "agent %s (%s)", id.AgentID, identity.Path(home))
	}
	a.row("model", "%s", summarizeProviders(a.providers(true)))

	dir := store.Dir(home)
	a.reportStandaloneScanner(dir)
	a.reportStandaloneSafety(dir)
	a.reportStandaloneRelease()
	a.reportStandaloneRules(home, id.AgentID)
	a.row("egress", "Goal and constraint inference uses the configured CLI endpoint.")
}

func (a *app) reportStandaloneScanner(dir string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := doctorScannerStatus(ctx, store.SocketPath(dir))
	switch {
	case errors.Is(err, scanner.ErrUnreachable):
		a.row("scanner", "NOT RUNNING; the threat rules that only watch are not checked (`openbox scanner`)")
	case err != nil:
		a.row("scanner", "UNHEALTHY: %v", err)
	default:
		a.row("scanner", "running (corpus %s, %d rules)", orUnset(st.CorpusVersion), st.Rules)
	}
}

func (a *app) reportStandaloneSafety(dir string) {
	s, err := settings.Resolve(dir)
	path := filepath.Join(dir, settings.FileName)
	switch {
	case err != nil:
		a.row("safety", "UNUSABLE: %v", err)
		return
	case !s.Enabled:
		a.row("safety", "off (from %s)", s.EnabledSource)
	default:
		a.row("safety", "on, preset %s (from %s)", s.Preset, s.PresetSource)
	}
	switch s.FileState {
	case settings.FilePresent:
		a.row("", "%s", path)
	case settings.FileMissing:
		a.row("", "%s absent; the defaults apply", path)
	default:
		a.row("", "%s UNREADABLE; the defaults apply", path)
	}
	for _, line := range s.Ignored {
		a.row("", "ignored: %s", line)
	}
	a.reportSnapshots()
}

func (a *app) reportStandaloneRelease() {
	l, err := releaseAssets()
	if err != nil {
		a.row("signature", "FAILED: %v", err)
		a.row("", "a build-integrity check: the release block list is skipped and the built-in")
		a.row("", "checks still run. Reinstall openbox from an official release.")
		a.row("block list", "skipped")
		return
	}
	key := "release key"
	switch {
	case releaseKeyBroken():
		key = "DEVELOPMENT KEY IN A RELEASE BUILD; this build is not release-signed"
	case blocklist.ReleaseKeyStatus():
		key = "development key; not a release build"
	}
	a.row("signature", "catalogue and block list verified (%s)", key)
	a.row("block list", "corpus %s, %d rule(s), signed %s", l.CorpusVersion, len(l.Rules), l.SignedAt.UTC().Format(time.DateOnly))
}

// doctorAge is a coarse age: days and hours past a day, else minutes.
func doctorAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= 24*time.Hour {
		return fmt.Sprintf("%dd %dh", d/(24*time.Hour), (d%(24*time.Hour))/time.Hour)
	}
	return d.Round(time.Minute).String()
}

// reportStandaloneRules reads each rule file through the same source the
// gate uses, so a file reported fine here is one the gate accepts.
func (a *app) reportStandaloneRules(home, agentID string) {
	if checkout := doctorCheckout(); checkout == "" {
		a.row("rules (repo)", "no git checkout in the current directory")
	} else {
		path, err := localcore.RepoRulePath(checkout)
		if err != nil {
			a.reportBrokenRuleFile("rules (repo)", err)
		} else {
			src := localcore.FileSource{RepoRoot: checkout, AgentID: agentID}.WithResolvedRepoFile(path)
			a.reportRuleFile("rules (repo)", path, src, checkout)
		}
	}
	path := filepath.Join(home, localcore.UserRuleFile)
	a.reportRuleFile("rules (user)", path, localcore.FileSource{Home: home, AgentID: agentID}, home)
}

func (a *app) reportBrokenRuleFile(label string, err error) {
	a.row(label, "BROKEN: %v", err)
	a.row("", "every governed call is blocked until it is fixed")
}

// reportRuleFile builds src's pack under a local repo name for dir; the
// name only keys the pack's identifiers, so any canonical one will do.
func (a *app) reportRuleFile(label, path string, src localcore.FileSource, dir string) {
	if !fileExists(path) {
		a.row(label, "%s absent", path)
		return
	}
	p, err := src.Pack(localcore.LocalRepo(doctorUserName(), dir))
	if err != nil {
		a.reportBrokenRuleFile(label, err)
		return
	}
	a.row(label, "%s: %d rule(s) in force", path, len(p.Rules))
	rep, err := src.Inspect()
	if err != nil {
		return // Pack already read the same file; nothing more to say
	}
	if len(rep.MissingID) > 0 {
		a.row("", "rules.missing_id: %d rule(s) have no id yet (%s); `openbox rules set` writes them",
			len(rep.MissingID), strings.Join(rep.MissingID, ", "))
	}
	if len(rep.Uncompiled) > 0 {
		a.row("", "rules.uncompiled: %d rule(s) are not checked yet (%s); `openbox rules compile --all` compiles them",
			len(rep.Uncompiled), strings.Join(rep.Uncompiled, ", "))
	}
	if len(rep.JudgedAsks) > 0 {
		// The file asks for a block it does not get: a warning, though the
		// rule still asks.
		a.rowSeverity("warn")
		a.row("rules.judged_block", "%s: %s; set When broken to Warn or Ask Me",
			strings.Join(rep.JudgedAsks, ", "), rulefile.JudgedCannotBlock)
	}
}

func doctorUserName() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return os.Getenv("USERNAME")
}
