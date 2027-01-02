package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/protectionpause"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/tidwall/sjson"
)

type countedHookInput int

func (r *countedHookInput) Read(p []byte) (int, error) {
	*r += countedHookInput(len(p))
	if *r > hookflow.MaxHookPayload {
		return 0, errors.New("hook tried to read beyond the payload limit")
	}
	return len(p), nil
}

func TestProtectionLifecycleReversesOwnedSettings(t *testing.T) {
	h := newLaneHarness(t)
	openboxHome, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	app, _, _ := testApp(map[string]string{"HOME": h.home})
	path := claudeSettingsPath(h.home)
	doctorWrite(t, path, `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"},"other":1}`)
	if _, err := activation.Activate(h.home, path, activation.LaneGateway, map[string]string{
		"ANTHROPIC_BASE_URL": "http://127.0.0.1:8788",
	}); err != nil {
		t.Fatal(err)
	}

	s, err := beginProtection(openboxHome)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.detachProtectionFiles(h.home, openboxHome, s); err != nil {
		t.Fatal(err)
	}
	if got := activation.CurrentEnv(path)["ANTHROPIC_BASE_URL"]; got != "https://example.invalid" {
		t.Fatalf("paused route = %q", got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, path, strings.Replace(string(raw), `"other":1`, `"other":2`, 1))
	if err := s.restore(openboxHome); err != nil {
		t.Fatal(err)
	}
	if got := activation.CurrentEnv(path)["ANTHROPIC_BASE_URL"]; got != "http://127.0.0.1:8788" {
		t.Fatalf("resumed route = %q", got)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ReplaceAll(string(raw), " ", ""), `"other":2`) {
		t.Fatalf("resume lost unrelated edit: %s", raw)
	}
}

// pausedAgent is one agent's settings as Catalyst leaves them, with the
// developer's own text around it.
type pausedAgent struct {
	tool, file string
	mine       string // the developer's text
	edit       [2]string
}

func pausedAgents(home string) []pausedAgent {
	hook := func(tool, event string) string {
		return `{"hooks":[{"type":"command","command":"\"/opt/openbox\" hook ` + tool + ` ` + event + `"}]}`
	}
	return []pausedAgent{
		{"claude-code", claudeSettingsPath(home), `{
  "zebra": "a && b <c>",
  "apple": 12345678901234567890,
  "naïve.key": "việt",
  "hooks": {
    "PreToolUse": [
      ` + hook("claude-code", "PreToolUse") + `,
      {"hooks": [{"type": "command", "command": "mine && true"}]}
    ]
  },
  "model": "opus"
}
`, [2]string{`"model": "opus"`, `"model": "sonnet"`}},
		{"codex", providers.CodexHooksPath(), `{
  "zebra":   "a && b",
  "hooks": {"PreToolUse": [` + hook("codex", "PreToolUse") + `]},
  "note": "one"
}
`, [2]string{`"note": "one"`, `"note": "two"`}},
		{"codex", providers.CodexConfigTOMLPath(), "# account settings\nmodel = \"first\" # mine\n",
			[2]string{`"first"`, `"second"`}},
		{"muse", providers.MuseSettingsPath(), `{
  "schema_version": 1,
  "theme": "a && b",
  "hooks": {"PreToolUse": [` + hook("muse", "PreToolUse") + `]},
  "model": "one"
}
`, [2]string{`"model": "one"`, `"model": "two"`}},
	}
}

func installPausedAgent(t *testing.T, home string, agent pausedAgent) string {
	t.Helper()
	doctorWrite(t, agent.file, agent.mine)
	var err error
	switch {
	case agent.tool == "claude-code":
		_, err = activation.Activate(home, agent.file, activation.LaneGateway, map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:8788"})
	case agent.tool == "muse":
		_, err = providers.WriteMuseTelemetry(agent.file, home, "http://127.0.0.1:4318")
	case filepath.Ext(agent.file) == ".toml":
		err = providers.WriteCodexOtel(agent.file, "http://127.0.0.1:4318")
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(mustRead(t, agent.file))
}

func TestProtectionLifecycleKeepsLinkedSettingsAndTheirText(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows")
	}
	for i := range pausedAgents("") {
		for _, linked := range []string{"no", "file", "folder"} {
			t.Run(fmt.Sprintf("%d %s", i, linked), func(t *testing.T) {
				h := newLaneHarness(t)
				t.Setenv("HOME", h.home)
				t.Setenv("USERPROFILE", h.home)
				t.Setenv("CODEX_HOME", filepath.Join(h.home, ".codex"))
				agent := pausedAgents(h.home)[i]
				target := filepath.Join(h.home, "dotfiles", agent.tool, filepath.Base(agent.file))
				link, leads := agent.file, target
				if linked == "folder" {
					link, leads = filepath.Dir(agent.file), filepath.Dir(target)
				}
				if linked == "no" {
					target = agent.file
				} else {
					doctorWrite(t, target, "")
					if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(leads, link); err != nil {
						t.Fatal(err)
					}
				}
				installed := installPausedAgent(t, h.home, agent)
				if err := os.Chmod(target, 0o600); err != nil {
					t.Fatal(err)
				}
				home, err := devconfig.Home()
				if err != nil {
					t.Fatal(err)
				}
				app, _, _ := testApp(map[string]string{"HOME": h.home})
				s, err := beginProtection(home)
				if err != nil {
					t.Fatal(err)
				}
				if err := app.detachProtectionFiles(h.home, home, s); err != nil {
					t.Fatal(err)
				}
				paused := string(mustRead(t, target))
				if paused == installed || carriesHookRegistration(agent.tool, agent.file) {
					t.Fatalf("pause left Catalyst in the file: %s", paused)
				}
				edited := strings.Replace(paused, agent.edit[0], agent.edit[1], 1)
				if edited == paused {
					t.Fatal("the edit did not apply")
				}
				doctorWrite(t, target, edited)
				if err := os.Chmod(target, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := s.restore(home); err != nil {
					t.Fatal(err)
				}
				if linked != "no" {
					if got, err := os.Readlink(link); err != nil || got != leads {
						t.Fatalf("the link is gone: %q %v", got, err)
					}
				}
				if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("mode: %v %v", info, err)
				}
				got := string(mustRead(t, target))
				if filepath.Ext(agent.file) == ".toml" {
					if want := strings.Replace(installed, agent.edit[0], agent.edit[1], 1); got != want {
						t.Fatalf("got %s\nwant %s", got, want)
					}
					return
				}
				var have, want any
				if json.Unmarshal([]byte(got), &have) != nil || json.Unmarshal([]byte(strings.Replace(installed, agent.edit[0], agent.edit[1], 1)), &want) != nil {
					t.Fatalf("not JSON: %s", got)
				}
				// The developer's own hook may now come before Catalyst's.
				if a, b := fmt.Sprint(sortedHooks(have)), fmt.Sprint(sortedHooks(want)); a != b {
					t.Fatalf("got %s\nwant %s", a, b)
				}
				// Every line the developer wrote is still there, in order.
				at := 0
				for _, line := range strings.Split(edited, "\n") {
					line = strings.TrimRight(strings.TrimSpace(line), ",")
					if strings.Contains(line, `"hooks": {"PreToolUse": []`) {
						continue // Catalyst's own group goes back in here
					}
					next := strings.Index(got[at:], line)
					if next < 0 {
						t.Fatalf("%q moved or changed in:\n%s", line, got)
					}
					at += next + len(line)
				}
			})
		}
	}
}

func sortedHooks(doc any) any {
	hooks, _ := doc.(map[string]any)["hooks"].(map[string]any)
	for _, groups := range hooks {
		slices.SortFunc(groups.([]any), func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	}
	return doc
}

func TestProtectionLifecycleResumeNamesTheFileInTheWay(t *testing.T) {
	type obstacle struct {
		agent  int
		name   string
		break_ func(string) string
		fix    func(paused, kept string) string
		want   string
	}
	same := func(paused, _ string) string { return paused }
	add := func(text string) func(string) string {
		return func(paused string) string { return strings.Replace(paused, "{", "{"+text+",", 1) }
	}
	remove := func(text string) func(string, string) string {
		return func(_, kept string) string {
			out, err := sjson.Delete(kept, text)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
	}
	const route, export = `"env":{"ANTHROPIC_BASE_URL":"https://user:s3cret@example.invalid"}`, `"telemetry":{"endpoint":"s3cret"}`
	for _, o := range []obstacle{
		{0, "edited", add(route), remove("env.ANTHROPIC_BASE_URL"),
			"env.ANTHROPIC_BASE_URL in %s changed during Pause, so Catalyst kept your value. Remove it, or change it back, then resume again."},
		{0, "unreadable", func(string) string { return `{"a":` }, same, "Catalyst can't read %s. Fix the file, then resume again."},
		{1, "unreadable", func(string) string { return `{"a":` }, same, "Catalyst can't read %s. Fix the file, then resume again."},
		{2, "edited", func(p string) string { return p + "[otel]\nenvironment = \"s3cret\"\n" }, same,
			"otel in %s changed during Pause, so Catalyst kept your value. Remove it, or change it back, then resume again."},
		{2, "unreadable", func(p string) string { return p + "= broken" }, same, "Catalyst can't read %s. Fix the file, then resume again."},
		{3, "edited", add(export), remove("telemetry.endpoint"),
			"telemetry.endpoint in %s changed during Pause, so Catalyst kept your value. Remove it, or change it back, then resume again."},
		{3, "unreadable", func(string) string { return `{"a":` }, same, "Catalyst can't read %s. Fix the file, then resume again."},
	} {
		t.Run(fmt.Sprintf("%d %s", o.agent, o.name), func(t *testing.T) {
			h := newLaneHarness(t)
			t.Setenv("HOME", h.home)
			t.Setenv("USERPROFILE", h.home)
			t.Setenv("CODEX_HOME", filepath.Join(h.home, ".codex"))
			agent := pausedAgents(h.home)[o.agent]
			installed := installPausedAgent(t, h.home, agent)
			home, err := devconfig.Home()
			if err != nil {
				t.Fatal(err)
			}
			app, _, _ := testApp(map[string]string{"HOME": h.home})
			s, err := beginProtection(home)
			if err != nil {
				t.Fatal(err)
			}
			if err := app.detachProtectionFiles(h.home, home, s); err != nil {
				t.Fatal(err)
			}
			paused := string(mustRead(t, agent.file))
			broken := o.break_(paused)
			doctorWrite(t, agent.file, broken)
			err = s.restore(home)
			if err == nil {
				t.Fatal("resume did not report the file")
			}
			if got, want := resumeAdvice(err), fmt.Sprintf(o.want, setuptransaction.DisplayPath(agent.file)); got != want {
				t.Fatalf("got  %s\nwant %s", got, want)
			}
			if strings.Contains(resumeAdvice(err)+err.Error(), "s3cret") {
				t.Fatal("the message shows a value")
			}
			kept := string(mustRead(t, agent.file))
			if o.name == "unreadable" && kept != broken || o.name == "edited" && !strings.Contains(kept, "s3cret") {
				t.Fatalf("the developer's edit is gone: %s", kept)
			}
			doctorWrite(t, agent.file, o.fix(paused, kept))
			if err := s.restore(home); err != nil {
				t.Fatalf("resume after following the advice: %v", err)
			}
			if got := string(mustRead(t, agent.file)); got != installed {
				var a, b any
				if json.Unmarshal([]byte(got), &a) != nil || json.Unmarshal([]byte(installed), &b) != nil || fmt.Sprint(sortedHooks(a)) != fmt.Sprint(sortedHooks(b)) {
					t.Fatalf("got %s\nwant %s", got, installed)
				}
			}
		})
	}
}

func TestResumeAdviceListsEveryFileOnce(t *testing.T) {
	file := func(path string, reason setuptransaction.RecoveryReason, names ...string) error {
		e := &setuptransaction.RecoveryError{Path: path, Reason: reason}
		for _, n := range names {
			e.Changed = append(e.Changed, setuptransaction.Conflict{Name: n})
		}
		return e
	}
	got := resumeAdvice(errors.Join(
		file("/b.json", setuptransaction.Edited, "env.B"),
		file("/c.json", setuptransaction.Moved),
		errors.Join(file("/b.json", setuptransaction.Edited, "env.A", "env.B"), file("/a.json", setuptransaction.Unwritable)),
	))
	want := "Catalyst can't change /a.json. Check the file's permissions, then resume again. " +
		"env.A and env.B in /b.json changed during Pause, so Catalyst kept your values. Change them back, then resume again. " +
		"/c.json no longer leads to the same file. Put the file or link back, then resume again."
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestProtectionLifecycleCorruptRecordNeverReadsAsActive(t *testing.T) {
	home := t.TempDir()
	path := protectionStatePath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, path, `{"schema_version":99,"phase":"paused"}`)
	if _, err := readProtection(home); err == nil {
		t.Fatal("unsupported lifecycle state accepted")
	}
}

func TestProtectionLifecycleReadsUnconfiguredHomeWithoutCreatingIt(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	s, err := readProtection(home)
	if s != nil || err != nil {
		t.Fatalf("readProtection = %v, %v", s, err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("read created an OpenBox home: %v", err)
	}
}

func TestProtectionLifecycleSuspendsOnlyAnAuthorizedPersonalPause(t *testing.T) {
	if !protectionSupported() {
		t.Skip("desktop protection")
	}
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	useProtectionGenerations(t)
	config := filepath.Join(home, "codex", "dev.json")
	doctorWrite(t, config, `{"mode":"standalone"}`)
	state, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("a preparation without an inventory suspended hooks")
	}
	state.Phase, state.InventorySaved, state.FilesDetached = "paused", true, true
	if err := state.save(home); err != nil {
		t.Fatal(err)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("a pause record without its confirmed seal suspended hooks")
	}
	approvalsigtest.Confirmed(t, false)
	if state.PauseSeal, err = protectionpause.Seal(home, state.Transaction); err != nil {
		t.Fatal(err)
	}
	if err := state.save(home); err != nil {
		t.Fatal(err)
	}
	if !protectionSuspendsHooks(home) {
		t.Fatal("a verified Personal pause did not suspend hooks")
	}
	app, _, _ := testApp(nil)
	terminal := strings.NewReader("inherited terminal input")
	app.stdin = terminal
	if code := app.transferEntry([]string{"hook", "git", "post-commit"}); code != exitOK ||
		terminal.Len() != len("inherited terminal input") {
		t.Fatal("the paused Git hook failed or read its inherited terminal input")
	}
	var payload countedHookInput
	app.stdin = &payload
	if code := app.transferEntry([]string{"hook", "codex", "PreToolUse"}); code != exitOK ||
		payload != hookflow.MaxHookPayload {
		t.Fatalf("paused provider hook exit %d, read %d bytes", code, payload)
	}
	doctorWrite(t, config, `{"mode":"cloud","agent_id":"test-registered"}`)
	if protectionSuspendsHooks(home) {
		t.Fatal("a paused record suspended a registered installation")
	}
	doctorWrite(t, config, `{"mode":"standalone"}`)
	state.Transaction = strings.Repeat("1", 32)
	if err := state.save(home); err != nil {
		t.Fatal(err)
	}
	if protectionSuspendsHooks(home) {
		t.Fatal("a record referencing a missing journal suspended hooks")
	}
}

func TestProtectionLifecycleMovesUnitIdempotently(t *testing.T) {
	active := filepath.Join(t.TempDir(), "agent.plist")
	paused := active + ".paused"
	doctorWrite(t, active, "OpenBox job")
	digest, err := protectionUnitDigest(active)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := moveProtectionUnit(active, paused, digest); err != nil {
			t.Fatal(err)
		}
	}
	doctorWrite(t, active, "a new job")
	if err := moveProtectionUnit(paused, active, digest); err == nil {
		t.Fatal("resume would overwrite another job")
	}
	if raw, err := os.ReadFile(active); err != nil || string(raw) != "a new job" {
		t.Fatalf("unrelated job changed: %q, %v", raw, err)
	}
}

func TestProtectionLifecycleStatusUsesMachineEnvelope(t *testing.T) {
	h := newLaneHarness(t)
	app, out, stderr := testApp(map[string]string{"HOME": h.home})
	code := app.run([]string{protectionCommand, "status", "--json"})
	if code != exitOK {
		t.Fatalf("status exit %d: %s", code, stderr)
	}
	var result struct {
		Schema int    `json:"schema_version"`
		Event  string `json:"event"`
		Phase  string `json:"phase"`
		OK     bool   `json:"ok"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil ||
		result.Schema != 1 || result.Event != "result" || result.Phase != "active" || !result.OK {
		t.Fatalf("invalid lifecycle envelope: %s (%v)", out, err)
	}
}

func TestProtectionLifecycleWindowsTaskMustBelongToTheJournalHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "profile")
	for _, tc := range []struct {
		name     string
		taskHome string
		want     bool
	}{
		{"same profile", home, true},
		{"case-insensitive and normalized", strings.ToUpper(home) + string(filepath.Separator) + ".", true},
		{"another profile", home + "-other", false},
		{"implicit home", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := laneservice.WindowsTaskConfig{Env: map[string]string{"OPENBOX_HOME": tc.taskHome}}
			if got := protectionTaskMatchesHome(config, home); got != tc.want {
				t.Fatalf("task matches profile = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProtectionLifecycleRequiresMatchingPriorProxy(t *testing.T) {
	original := []activation.ProxyScope{{Service: "Wi-Fi", PriorURLPresent: true, PriorURL: "https://example.invalid/pac", PriorEnabled: false}}
	live := []activation.ScopeState{{Service: "Wi-Fi", URLPresent: true, URL: "https://example.invalid/pac", Enabled: false}}
	if !protectionPACMatchesPrior(live, original) {
		t.Fatal("unchanged settings did not match")
	}
	live[0].Enabled = true
	if protectionPACMatchesPrior(live, original) {
		t.Fatal("changed auto-proxy state would be overwritten")
	}
}

func TestProtectionLifecyclePreservesCodexTOMLAndOwnershipMarkers(t *testing.T) {
	h := newLaneHarness(t)
	t.Setenv("CODEX_HOME", filepath.Join(h.home, ".codex"))
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	path := providers.CodexConfigTOMLPath()
	doctorWrite(t, path, "# account settings\nmodel = \"first\"\n")
	if err := providers.WriteCodexOtel(path, "http://127.0.0.1:4318"); err != nil {
		t.Fatal(err)
	}
	app, _, _ := testApp(map[string]string{"HOME": h.home})
	s, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.detachProtectionFiles(h.home, home, s); err != nil {
		t.Fatal(err)
	}
	changed := "# edited while paused\nmodel = \"second\"\n"
	doctorWrite(t, path, changed)
	if err := s.restore(home); err != nil {
		t.Fatal(err)
	}
	if removed, err := providers.RemoveCodexOtel(path); err != nil || !removed {
		t.Fatalf("restored [otel] block lost ownership: removed=%v, %v", removed, err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != changed {
		t.Fatalf("unrelated TOML bytes changed: %q, %v", raw, err)
	}
}

func TestProtectionLifecyclePausesWithAgentsOpenAndStartsListenerBeforeRestoringRoute(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS LaunchAgents")
	}
	h := newLaneHarness(t)
	fakeConfirm(t, nil)
	config, err := devconfig.DevConfigPathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, config, `{"mode":"standalone"}`)
	settings := claudeSettingsPath(h.home)
	doctorWrite(t, settings, `{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"}}`)
	const localRoute = "http://127.0.0.1:8788"
	if _, err := activation.Activate(h.home, settings, activation.LaneGateway, map[string]string{"ANTHROPIC_BASE_URL": localRoute}); err != nil {
		t.Fatal(err)
	}
	unit := identityOf(laneservice.Gateway("", "", "", false), h.home)
	doctorWrite(t, unit.unitPath, "test launch agent")
	job := "gui/" + currentUID() + "/" + unit.launchdLabel
	loaded := true
	stopping := false
	run = func(name string, args ...string) error {
		if name != "launchctl" {
			t.Fatalf("unexpected command %s", name)
		}
		switch args[0] {
		case "print":
			if args[1] == job && loaded {
				if stopping {
					loaded = false
				}
				return nil
			}
			return errors.New("Could not find service")
		case "bootout":
			if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got == localRoute {
				t.Fatal("service stopped before routes were detached")
			}
			stopping = true
		case "bootstrap":
			loaded = true
			stopping = false
		default:
			t.Fatalf("unexpected supervisor action %s", args[0])
		}
		return nil
	}
	origReadSupervisor := readSupervisor
	t.Cleanup(func() { readSupervisor = origReadSupervisor })
	listenerPID := "99"
	readSupervisor = func(name string, args ...string) (string, error) {
		switch name {
		case "/bin/ps":
			return "claude\ncodex\n", nil
		case "/bin/launchctl":
			return "pid = 42\n", nil
		case "/usr/sbin/lsof":
			if slices.Contains(args, "-t") {
				return listenerPID + "\n", nil
			}
			return "p" + listenerPID + "\nf9\n", nil
		}
		return `["openbox","gateway","--addr","127.0.0.1:8788"]`, nil
	}
	proveListener := false
	waitForListenerFn = func(_ string, _ time.Duration) bool {
		if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got == localRoute {
			t.Fatal("route restored before listener was proven")
		}
		return proveListener
	}
	command := func(operation string, want int) []byte {
		t.Helper()
		a, out, stderr := testApp(map[string]string{"HOME": h.home})
		if got := a.run([]string{protectionCommand, operation, "--json"}); got != want {
			t.Fatalf("%s exit %d, want %d\n%s\n%s", operation, got, want, out, stderr)
		}
		return out.Bytes()
	}
	assertResumeOnLaunch := func(want bool) {
		t.Helper()
		var result struct {
			ResumeOnLaunch bool `json:"resume_on_launch"`
		}
		if err := json.Unmarshal(command("status", exitOK), &result); err != nil || result.ResumeOnLaunch != want {
			t.Fatalf("resume intent = %t, want %t: %v", result.ResumeOnLaunch, want, err)
		}
	}
	command("pause", exitOK)
	command("pause-for-quit", exitOK)
	assertResumeOnLaunch(false)
	if loaded {
		t.Fatal("pause left the gateway loaded")
	}
	if _, err := os.Lstat(unit.unitPath); !os.IsNotExist(err) {
		t.Fatalf("paused unit can still load at login: %v", err)
	}
	command("resume", exitError)
	if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got != "https://example.invalid" {
		t.Fatalf("failed listener changed provider route: %q", got)
	}
	proveListener = true
	command("resume", exitError)
	if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got != "https://example.invalid" {
		t.Fatalf("an unrelated listener changed provider route: %q", got)
	}
	listenerPID = "42"
	command("resume", exitOK)
	if got := activation.CurrentEnv(settings)["ANTHROPIC_BASE_URL"]; got != localRoute || !loaded {
		t.Fatalf("resume did not restore service and route: loaded %v, route %q", loaded, got)
	}
	command("pause-for-quit", exitOK)
	assertResumeOnLaunch(true)
	command("resume", exitOK)
	assertResumeOnLaunch(false)
}
