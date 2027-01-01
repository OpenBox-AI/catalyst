package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func init() {
	for _, name := range []string{"show", "preset", "set"} {
		safetySubcommands[name] = func(args []string) int {
			return safetySettingsMain(append([]string{name}, args...), os.Stdout, os.Stderr)
		}
	}
}

var safetyPresets = []string{"relaxed", "recommended", "lockdown"}
var safetyModes = []string{settings.Off, settings.Monitor, settings.Enforce}

// safetySourceLabels names each resolver layer for the developer.
var safetySourceLabels = map[string]string{
	settings.SourceDefault:        "default",
	settings.SourcePreset:         "preset",
	settings.SourceMeasured:       "measured",
	settings.SourceManagedDefault: "managed default",
	settings.SourceFile:           "file",
	settings.SourceEnv:            "env",
	settings.SourceServerLock:     "server lock",
	settings.SourceManaged:        "managed lock",
}

func safetySourceLabel(source string) string {
	if l, ok := safetySourceLabels[source]; ok {
		return l
	}
	return source
}

// safetyLockedBy names who locked a value, or "" when it is not locked.
func safetyLockedBy(source string) string {
	switch source {
	case settings.SourceManaged:
		return "the managed config"
	case settings.SourceServerLock:
		return "your OpenBox organisation"
	}
	return ""
}

type safetyCheckView struct {
	Check     string `json:"check"`
	Mode      string `json:"mode"`
	Source    string `json:"source"`
	Evaluated bool   `json:"evaluated"`
	// Title and Description are the catalogue's, for a screen that lists
	// every check without a table of its own.
	Title       string `json:"title"`
	Description string `json:"description"`
	// Locked: a managed or server lock sets the mode; nothing on this
	// device changes it.
	Locked bool `json:"locked"`

	// Measured says how the developer's own answers moved this check's mode
	// (source "measured"): the numbers behind a demotion.
	Measured string `json:"measured,omitempty"`
	// Presets is what each preset would give this check, for a screen that
	// previews a strictness before it is saved. Only for a check the preset
	// or the settings file sets: a check set any other way (env, managed,
	// server) keeps its mode under every preset.
	Presets map[string]safetyPresetCheck `json:"presets,omitempty"`
}

// safetyPresetCheck is one check under one preset: its mode.
type safetyPresetCheck struct {
	Mode string `json:"mode"`
}

// safetyRuleNote is one detector nothing evaluates yet, inside a check that
// runs.
type safetyRuleNote struct {
	Rule         string `json:"rule"`
	NotEvaluated string `json:"not_evaluated"`
}

// proxySecretEnforceEffect is what proxy_secret_enforce does today: the
// hook and the proxy record a secret in a tool result and never hold the
// response.
const proxySecretEnforceEffect = "recorded_only"

type safetySettingsView struct {
	Enabled       bool              `json:"enabled"`
	EnabledSource string            `json:"enabled_source"`
	Preset        string            `json:"preset"`
	PresetSource  string            `json:"preset_source"`
	File          string            `json:"file"`
	FileState     string            `json:"file_state"`
	Checks        []safetyCheckView `json:"checks"`
	Rules         []safetyRuleNote  `json:"rules_not_evaluated"`
	// ProxySecretEnforce is the resolved switch; ProxySecretEnforceEffect
	// says it is recorded only.
	ProxySecretEnforce       bool     `json:"proxy_secret_enforce"`
	ProxySecretEnforceEffect string   `json:"proxy_secret_enforce_effect"`
	Ignored                  []string `json:"ignored"`
	// WarnOnlyTools are the installed tools in Personal mode, whose hooks warn
	// where a check says enforce, unless the managed config locks it there.
	WarnOnlyTools []string `json:"warn_only_tools,omitempty"`
}

// safetySettingsMain runs `openbox safety show|preset|set`. All three read
// and write the settings file the hook resolves, in the safety directory.
func safetySettingsMain(args []string, stdout, stderr io.Writer) int {
	return safetySettingsMainAt(args, stdout, stderr, time.Now())
}

func safetySettingsMainAt(args []string, stdout, stderr io.Writer, now time.Time) int {
	home, err := devconfig.Home()
	if err != nil {
		fmt.Fprintln(stderr, "safety:", err)
		return exitError
	}
	dir := store.Dir(home)
	cat, err := builtin.Catalogue()
	if err != nil {
		fmt.Fprintln(stderr, "safety:", err)
		return exitError
	}
	checks := make([]string, 0, len(cat.Checks))
	for _, ch := range cat.Checks {
		checks = append(checks, ch.ID)
	}
	switch args[0] {
	case "show":
		return safetyShow(args[1:], dir, checks, stdout, stderr, now)
	case "preset":
		return safetyPreset(args[1:], dir, stdout, stderr)
	default:
		return safetySet(args[1:], dir, checks, stdout, stderr)
	}
}

func safetyShow(args []string, dir string, checks []string, stdout, stderr io.Writer, now time.Time) int {
	asJSON := false
	switch {
	case len(args) == 0:
	case len(args) == 1 && (args[0] == "--json" || args[0] == "-json"):
		asJSON = true
	default:
		fmt.Fprintln(stderr, "usage: openbox safety show [--json]")
		return exitUsage
	}
	// A demotion the window no longer supports ends, and that is recorded
	// here, where the developer looks, as well as by the next interruption.
	if changes, err := settings.Sync(dir, now); err == nil {
		hookflow.TraceModeChanges("", "", changes)
	}
	s, err := settings.ResolveInForce(dir, now)
	if err != nil {
		fmt.Fprintln(stderr, "safety show:", err)
		return exitError
	}
	v := safetySettingsView{Enabled: s.Enabled, EnabledSource: safetySourceLabel(s.EnabledSource), Preset: s.Preset,
		PresetSource: safetySourceLabel(s.PresetSource), File: filepath.Join(dir, settings.FileName),
		FileState: s.FileState, Checks: []safetyCheckView{}, Rules: []safetyRuleNote{}, Ignored: []string{},
		ProxySecretEnforce: s.ProxySecretEnforce, ProxySecretEnforceEffect: proxySecretEnforceEffect}
	personal, others := devconfig.PersonalTools()
	v.WarnOnlyTools = personal
	cat, err := builtin.Catalogue()
	if err != nil {
		fmt.Fprintln(stderr, "safety show:", err)
		return exitError
	}
	for _, id := range checks {
		spec, _ := cat.Check(id)
		cv := safetyCheckView{Check: id, Mode: s.Mode(id), Source: safetySourceLabel(s.CheckSources[id]), Evaluated: true,
			Title: spec.Title, Description: spec.Description, Locked: s.Locked(id)}
		if c, ok := s.Measured[id]; ok && s.CheckSources[id] == settings.SourceMeasured {
			cv.Measured = c.Summary()
		}
		// Saving a preset clears the file's per-check overrides, so a check
		// the preset or the file sets follows a newly chosen preset.
		if (s.CheckSources[id] == settings.SourcePreset || s.CheckSources[id] == settings.SourceFile || s.CheckSources[id] == settings.SourceMeasured) && !s.LocksOnly {
			cv.Presets = map[string]safetyPresetCheck{}
			for _, p := range safetyPresets {
				pc := safetyPresetCheck{Mode: cat.Default(id, p)}
				if id == builtin.CheckClearHarm && devconfig.Personal() {
					pc.Mode = cat.PersonalDefault(id, p)
				}
				// An active measured change shows in the preview too: the
				// preset would give this mode, and the answers still move it.
				if m, ok := s.Measured[id]; ok && m.Kind == earned.Demotion && pc.Mode == settings.Enforce {
					pc.Mode = settings.Monitor
				}
				cv.Presets[p] = pc
			}
		}
		v.Checks = append(v.Checks, cv)
	}
	v.Ignored = append(v.Ignored, s.Ignored...)
	if asJSON {
		if err := machine.Document(stdout, v); err != nil {
			fmt.Fprintln(stderr, "safety show:", err)
			return exitError
		}
		return exitOK
	}
	state := "off"
	if v.Enabled {
		state = "on"
	}
	fmt.Fprintf(stdout, "OpenBox safety: %s (%s)\n", state, v.EnabledSource)
	fmt.Fprintf(stdout, "Preset: %s (%s)\n", v.Preset, v.PresetSource)
	fmt.Fprintf(stdout, "Settings file: %s (%s)\n\n", v.File, v.FileState)
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CHECK\tMODE\tSOURCE")
	for _, c := range v.Checks {
		note := ""
		if c.Measured != "" {
			note = c.Measured + "; pin it with openbox safety set " + c.Check + " <mode>"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s", c.Check, c.Mode, c.Source)
		if note != "" {
			fmt.Fprintf(tw, " (%s)", note)
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
	switch {
	case devconfig.Personal():
		fmt.Fprintln(stdout, "note: Personal mode warns and does not block, except for clear_harm and any check your administrator locks to enforce.")
	case len(personal) > 0 && len(others) > 0:
		fmt.Fprintf(stdout, "note: these modes apply to %s. %s runs in Personal mode, which warns where a check other than clear_harm says enforce, unless your administrator locks it.\n",
			strings.Join(others, ", "), strings.Join(personal, ", "))
	}
	for _, line := range v.Ignored {
		fmt.Fprintf(stdout, "note: %s\n", line)
	}
	fmt.Fprintln(stdout, "\nChange with: openbox safety preset relaxed|recommended|lockdown, openbox safety set <check> off|monitor|enforce,")
	fmt.Fprintln(stdout, "openbox safety set enabled|earned on|off. A value that lowers protection counts only when set this way,")
	fmt.Fprintln(stdout, "with your confirmation; one written into the settings file by hand is ignored.")
	return exitOK
}

// safetyLoadForWrite reads the settings file to change it. A missing file
// starts empty; a file that cannot be read is never overwritten.
func safetyLoadForWrite(dir string) (settings.File, error) {
	f, err := settings.Load(dir)
	switch {
	case err == nil:
		return f, nil
	case errors.Is(err, fs.ErrNotExist):
		return settings.File{Version: settings.FileVersion}, nil
	}
	return settings.File{}, fmt.Errorf("%s cannot be read (%v); fix or remove it, then retry",
		filepath.Join(dir, settings.FileName), err)
}

// safetyPreset sets the preset. A preset that protects less than the
// settings in force needs the developer's out-of-band confirmation
// (safetySave); `config set` writes its safety changes itself
// (planConfigWrite).
func safetyPreset(args []string, dir string, stdout, stderr io.Writer) int {
	if len(args) != 1 || !slices.Contains(safetyPresets, args[0]) {
		fmt.Fprintln(stderr, "usage: openbox safety preset relaxed|recommended|lockdown")
		fmt.Fprintln(stderr, "presets: "+strings.Join(safetyPresets, ", "))
		return exitUsage
	}
	preset := args[0]
	cur, err := settings.Resolve(dir)
	if err != nil {
		fmt.Fprintln(stderr, "safety preset:", err)
		return exitError
	}
	if by := safetyLockedBy(cur.PresetSource); by != "" && cur.Preset != preset {
		fmt.Fprintf(stderr, "safety preset: the preset is locked to %s by %s; nothing was written\n", cur.Preset, by)
		return exitError
	}
	f, err := safetyLoadForWrite(dir)
	if err != nil {
		fmt.Fprintln(stderr, "safety preset:", err)
		return exitError
	}
	path := filepath.Join(dir, settings.FileName)
	if len(f.Checks) > 0 {
		fmt.Fprintln(stdout, "Clearing per-check overrides:")
		ids := make([]string, 0, len(f.Checks))
		for id := range f.Checks {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			fmt.Fprintf(stdout, "  %s: %s\n", id, f.Checks[id])
		}
		f.Checks = nil
	}
	f.Preset = preset
	if !safetySave(dir, f, []string{settings.KeyPreset}, stderr, "openbox safety preset") {
		return exitError
	}
	fmt.Fprintf(stdout, "Preset set to %s in %s.\n", preset, path)
	return safetyReportEffective(stdout, stderr, dir, func(s settings.Settings) (string, string) {
		return s.Preset, s.PresetSource
	}, "preset", preset)
}

// safetySetUsage is `openbox safety set`'s usage line.
const safetySetUsage = "usage: openbox safety set <check> off|monitor|enforce\n       openbox safety set enabled|earned on|off"

// safetySet sets one check's mode, or one of the settings file's on/off
// switches, confirmed out of band as safetyPreset is.
func safetySet(args []string, dir string, checks []string, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, safetySetUsage)
		return exitUsage
	}
	if slices.Contains(settings.Switches, args[0]) {
		return safetySetSwitch(args[0], args[1], dir, stdout, stderr)
	}
	id, mode := args[0], args[1]
	if !slices.Contains(checks, id) {
		fmt.Fprintf(stderr, "safety set: no check %q\nchecks: %s\nswitches: %s\n", id, strings.Join(checks, ", "), strings.Join(settings.Switches, ", "))
		return exitUsage
	}
	if !slices.Contains(safetyModes, mode) {
		fmt.Fprintln(stderr, safetySetUsage)
		return exitUsage
	}
	cur, err := settings.Resolve(dir)
	if err != nil {
		fmt.Fprintln(stderr, "safety set:", err)
		return exitError
	}
	if by := safetyLockedBy(cur.CheckSources[id]); by != "" && cur.Mode(id) != mode {
		fmt.Fprintf(stderr, "safety set: %s is locked to %s by %s; nothing was written\n", id, cur.Mode(id), by)
		return exitError
	}
	f, err := safetyLoadForWrite(dir)
	if err != nil {
		fmt.Fprintln(stderr, "safety set:", err)
		return exitError
	}
	if f.Checks == nil {
		f.Checks = map[string]string{}
	}
	f.Checks[id] = mode
	if !safetySave(dir, f, []string{settings.CheckKey(id)}, stderr, "openbox safety set") {
		return exitError
	}
	fmt.Fprintf(stdout, "%s set to %s in %s.\n", id, mode, filepath.Join(dir, settings.FileName))
	return safetyReportEffective(stdout, stderr, dir, func(s settings.Settings) (string, string) {
		return s.Mode(id), s.CheckSources[id]
	}, id, mode)
}

// safetySetSwitch sets one of the settings file's on/off switches: enabled
// (safety itself) or earned (the measured layer).
func safetySetSwitch(key, value, dir string, stdout, stderr io.Writer) int {
	if value != "on" && value != "off" {
		fmt.Fprintln(stderr, safetySetUsage)
		return exitUsage
	}
	on := value == "on"
	cur, err := settings.Resolve(dir)
	if err != nil {
		fmt.Fprintln(stderr, "safety set:", err)
		return exitError
	}
	if key == settings.KeyEnabled {
		if by := safetyLockedBy(cur.EnabledSource); by != "" && cur.Enabled != on {
			fmt.Fprintf(stderr, "safety set: safety is locked %s by %s; nothing was written\n", onOff(cur.Enabled), by)
			return exitError
		}
	}
	f, err := safetyLoadForWrite(dir)
	if err != nil {
		fmt.Fprintln(stderr, "safety set:", err)
		return exitError
	}
	if key == settings.KeyEnabled {
		f.Enabled = &on
	} else {
		f.Earned = &on
	}
	if !safetySave(dir, f, []string{key}, stderr, "openbox safety set") {
		return exitError
	}
	fmt.Fprintf(stdout, "%s set to %s in %s.\n", key, value, filepath.Join(dir, settings.FileName))
	return safetyReportEffective(stdout, stderr, dir, func(s settings.Settings) (string, string) {
		if key == settings.KeyEnabled {
			return onOff(s.Enabled), s.EnabledSource
		}
		return onOff(!s.EarnedOff), settings.SourceDefault
	}, key, value)
}

// safetyReportEffective re-resolves after a write and says so when another
// layer (an environment override that tightens) keeps a different value in
// force.
func safetyReportEffective(stdout, stderr io.Writer, dir string, get func(settings.Settings) (string, string), what, wrote string) int {
	s, err := settings.ResolveInForce(dir, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "safety:", err)
		return exitError
	}
	got, source := get(s)
	switch {
	case got == wrote:
	case wrote == settings.Enforce && got == settings.Monitor && source == settings.SourceFile && devconfig.Personal():
		fmt.Fprintf(stdout, "Note: Personal mode offers Off and Warn for this check, so %s warns; Block applies in Cloud mode.\n", what)
	default:
		fmt.Fprintf(stdout, "Note: %s stays %s while the %s value is in force.\n", what, got, safetySourceLabel(source))
	}
	return exitOK
}

// safetySave writes next, the settings file with keys changed. A change that
// protects less than the settings in force, or that sets a value lowering
// protection below the preset or the default, needs
// the developer's out-of-band confirmation, and the lowering values are
// sealed with it (settings.SaveConfirmed), which is what lets them count.
// Those seals are the write's only lasting effect (a value that needs none
// counts as the file holds it, however it got there), so the confirmation is
// confirmLastingRecords': the macOS prompt before the write, or on Windows
// the one consent window that signs the seals, where a no writes nothing.
// ok is false when nothing was written.
func safetySave(dir string, next settings.File, keys []string, stderr io.Writer, command string) (ok bool) {
	if lines := safetyWeakening(dir, next, keys); len(lines) > 0 {
		e, release := confirmLastingRecords(stderr, command, weakeningReason("lower OpenBox's safety checks", lines))
		if e != nil {
			fmt.Fprintf(stderr, "error: %s\n", e.message)
			return false
		}
		defer release()
	}
	if err := settings.SaveConfirmed(dir, next, keys); err != nil {
		var e *machineInputError
		if errors.As(declinedRecords(command, err), &e) {
			fmt.Fprintf(stderr, "error: %s\n", e.message)
		} else {
			fmt.Fprintf(stderr, "%s: %v\n", strings.TrimPrefix(command, "openbox "), err)
		}
		return false
	}
	return true
}

// safetyWeakening is how next, with keys changed, loosens the settings in
// force, one line each, or, when it lowers nothing in force but sets a value
// below the preset or the default (which counts only sealed), what it sets.
// A resolution that fails counts as loosening.
func safetyWeakening(dir string, next settings.File, keys []string) []string {
	before, err := settings.Resolve(dir)
	if err != nil {
		return []string{err.Error()}
	}
	after, err := settings.ResolveWith(dir, next, keys)
	if err != nil {
		return []string{err.Error()}
	}
	if lines := settings.Weakens(before, after); len(lines) > 0 {
		return lines
	}
	need, err := settings.NeedsConfirmation(dir, next, keys)
	if err != nil {
		return []string{err.Error()}
	}
	lines := make([]string, len(need))
	for i, l := range need {
		lines[i] = l.Summary()
	}
	return lines
}
