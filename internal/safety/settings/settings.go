// Package settings is the one resolver that answers "is the Safety check on,
// and what mode is each check" for the hook and the transport lane alike.
//
// Precedence, highest first: a managed lock (the managed dev.json's `safety`
// object, keys named in its `locked` list), a server lock (cloud mode only;
// ignored in standalone), the environment (OPENBOX_SAFETY_ENABLED,
// OPENBOX_SAFETY_PRESET and OPENBOX_SAFETY_MODE_<CHECK>, which may only
// tighten what the layers below give), the local settings.json, an unlocked
// managed value, and the preset default. With no file the preset is
// `recommended` and safety is on, in both modes; an unreadable file resolves
// the same way, never off. A value the developer's own files set that lowers
// protection below the preset, the default or the managed default counts only
// sealed after the developer's confirmation (seal.go); unsealed, it is
// ignored with a note.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// FileName is the settings file in the safety directory.
const FileName = "settings.json"

// FileVersion is the settings file format version.
const FileVersion = 1

// Modes, ordered off < monitor < enforce.
const (
	Off     = "off"
	Monitor = "monitor"
	Enforce = "enforce"
)

// DefaultPreset is the preset with no file, in both modes.
const DefaultPreset = "recommended"

// devJSON and devPresetKey name dev.json's earlier single-key form in notes.
const (
	devJSON      = "dev.json"
	devPresetKey = "safety_preset"
)

// Sources name the layer a resolved value came from.
const (
	SourceDefault        = "default"         // nothing set it
	SourcePreset         = "preset"          // a check mode the preset gives
	SourceMeasured       = "measured"        // the preset's mode, moved by the developer's own answers (internal/safety/earned)
	SourceManagedDefault = "managed_default" // the managed file, unlocked
	SourceFile           = "file"            // settings.json
	SourceEnv            = "env"             // an OPENBOX_SAFETY_* variable that tightened
	SourceServerLock     = "server_lock"     // a lock from the server (cloud only)
	SourceManaged        = "managed"         // a managed lock
)

// File states.
const (
	FilePresent    = "present"
	FileMissing    = "missing"
	FileUnreadable = "unreadable"
)

// Environment variables a hook reads. OPENBOX_SAFETY_DIR is a lane-unit
// variable and is never read here.
const (
	envEnabled    = "OPENBOX_SAFETY_ENABLED"
	envPreset     = "OPENBOX_SAFETY_PRESET"
	envModePrefix = "OPENBOX_SAFETY_MODE_"
)

var presetRank = map[string]int{"relaxed": 0, "recommended": 1, "lockdown": 2}
var modeRank = map[string]int{Off: 0, Monitor: 1, Enforce: 2}

// File is settings.json as written. Absent fields leave the layer below in
// place.
type File struct {
	Version            int               `json:"version"`
	Enabled            *bool             `json:"enabled,omitempty"`
	Preset             string            `json:"preset,omitempty"`
	Checks             map[string]string `json:"checks,omitempty"`
	ProxySecretEnforce *bool             `json:"proxy_secret_enforce,omitempty"`
	AgentDecidesAsk    *bool             `json:"agent_decides_ask,omitempty"`
	// Earned false pins every check to its preset's mode: the measured layer
	// (internal/safety/earned) is not applied. Absent or true applies it.
	Earned *bool `json:"earned,omitempty"`
	// Seals holds, by key ("enabled", "preset", "earned",
	// "proxy_secret_enforce", "agent_decides_ask" or "checks.<id>"), the seal of a value that
	// lowers protection; such a value counts only with a good seal (seal.go).
	Seals map[string]string `json:"seals,omitempty"`
}

// managedSafety is the managed dev.json's `safety` object. Locked names the
// keys ("enabled", "preset", "proxy_secret_enforce" or a check id) that are
// mandates rather than defaults.
type managedSafety struct {
	Enabled            *bool             `json:"enabled"`
	Preset             string            `json:"preset"`
	Checks             map[string]string `json:"checks"`
	ProxySecretEnforce *bool             `json:"proxy_secret_enforce"`
	Locked             []string          `json:"locked"`
}

// Lock is a server-side lock on one check's mode.
type Lock struct {
	Check string
	Mode  string
}

// Settings is one resolution.
type Settings struct {
	Enabled       bool
	EnabledSource string
	Preset        string
	PresetSource  string
	// Checks holds every catalogue check's mode; CheckSources the layer that
	// set it (SourcePreset when only the preset did).
	Checks       map[string]string
	CheckSources map[string]string
	// Measured holds, for each check whose mode the developer's answers moved
	// (CheckSources is SourceMeasured), the change that moved it.
	Measured map[string]earned.Change
	// EarnedOff is set when settings.json pins every check to its preset.
	EarnedOff bool
	// ProxySecretEnforce is the proxy_secret_hold check at enforce: the
	// transport proxy holds a request whose new message carries a secret.
	ProxySecretEnforce    bool
	AgentDecidesAskSource string
	agentDecidesAsk       bool
	// LocksOnly: safety was off on this device and is on only because a
	// server lock requires some checks; nothing else runs.
	LocksOnly bool
	FileState string
	// ManagedBroken names the managed config file when it exists but cannot
	// be read or parsed. Every lockable key is then locked at its strictest
	// value (safety on, lockdown, every check enforce, the proxy switch on).
	ManagedBroken string
	// Ignored lists the values that were not applied (an env value looser
	// than the layers below, an unknown check, an unreadable file, a value
	// that lowers protection without a seal), one human-readable line each,
	// for the caller to log.
	Ignored []string
	// Unsealed lists the values that lower protection and were ignored for
	// want of a good seal; each is in Ignored too.
	Unsealed []Unsealed
	// lowering holds, by key, every settings file value that lowers
	// protection, sealed or not.
	lowering map[string]string
}

// RuntimeATRModelDecisionsEnabled reports the sealed legacy preference used by migration.
func (s Settings) RuntimeATRModelDecisionsEnabled() bool { return s.agentDecidesAsk }

// Mode is a check's resolved mode; "" for a check the catalogue does not
// name.
func (s Settings) Mode(checkID string) string { return s.Checks[checkID] }

// Locked reports whether a managed or server lock set the check's mode: the
// only block no answer in the agent's chat may release.
func (s Settings) Locked(checkID string) bool {
	src := s.CheckSources[checkID]
	return src == SourceManaged || src == SourceServerLock
}

var (
	lockMu     sync.Mutex
	lockSource func() ([]Lock, error)
)

// RegisterLockSource sets where server locks come from; nil removes it. No
// source means no server locks. Locks are never read in standalone mode.
func RegisterLockSource(fn func() ([]Lock, error)) {
	lockMu.Lock()
	defer lockMu.Unlock()
	lockSource = fn
}

func registeredLocks() ([]Lock, error) {
	lockMu.Lock()
	fn := lockSource
	lockMu.Unlock()
	if fn == nil {
		return nil, nil
	}
	return fn()
}

// inputs are the layers outside the safety directory.
type inputs struct {
	standalone  bool
	managedPath string
	getenv      func(string) string
	locks       func() ([]Lock, error)
	// managedBroken reports the managed config file when it is present but
	// unreadable or malformed.
	managedBroken func() (string, bool)
	// devPreset is dev.json `safety_preset`, the earlier single-key form:
	// the user's value, the managed value and whether it is locked.
	devPreset func() (user, managed string, locked bool)
	// file, when set, stands in for settings.json: a change resolved before
	// it is written. sealed names the keys of it the write seals, which
	// count as sealed here.
	file   *File
	sealed map[string]bool
	// earned reads the measured state of the safety directory; nil applies
	// none. now is the clock the measured rules read; nil is time.Now.
	earned func(dir string) (earned.State, error)
	now    func() time.Time
}

func ambient() inputs {
	return inputs{
		standalone:    devconfig.Standalone(),
		managedPath:   devconfig.ManagedConfigPath(),
		getenv:        os.Getenv,
		locks:         registeredLocks,
		devPreset:     devconfig.SafetyPresetLayers,
		managedBroken: ManagedConfigBroken,
		earned:        earned.Load,
	}
}

// ManagedConfigBroken reports the managed config file when it exists but
// cannot be read or does not parse. A missing file is not broken: it is an
// unmanaged machine. It is devconfig's answer, so that the settings resolver
// and every other lockable setting agree on one reading of the file,
// including a `safety` object whose members do not read.
var ManagedConfigBroken = devconfig.ManagedConfigBroken

// Enabled reports whether safety is on for the safety directory dir, and
// the layer that said so.
func Enabled(dir string) (bool, string) {
	s, err := Resolve(dir)
	if err != nil {
		// Only the embedded catalogue can fail; safety stays on.
		return true, SourceDefault
	}
	return s.Enabled, s.EnabledSource
}

// Resolve applies the precedence to the safety directory dir. The error is
// only the embedded catalogue failing to load; a missing or unreadable file
// resolves to the defaults with a note.
func Resolve(dir string) (Settings, error) { return ResolveAt(dir, time.Now()) }

// ResolveAt applies the same settings precedence, evaluating measured modes at now.
func ResolveAt(dir string, now time.Time) (Settings, error) {
	in := ambient()
	in.now = func() time.Time { return now }
	return resolve(dir, in)
}

// ResolveInForce is ResolveAt for a command that tells the developer what the
// hooks do. The hooks act for one tool each and such a command for none, so
// Personal mode counts when every installed tool is in it (devconfig.Personal).
func ResolveInForce(dir string, now time.Time) (Settings, error) {
	in := ambient()
	in.standalone = devconfig.Personal()
	in.now = func() time.Time { return now }
	return resolve(dir, in)
}

// ResolveWith is Resolve with f in place of settings.json: what a change
// that sets keys would resolve to, before it is written. The values of keys
// count as sealed, since SaveConfirmed seals them when it writes; every other
// value counts only with its own seal.
func ResolveWith(dir string, f File, keys []string) (Settings, error) {
	in := ambient()
	in.file = &f
	in.sealed = map[string]bool{}
	for _, k := range keys {
		in.sealed[k] = true
	}
	return resolve(dir, in)
}

func resolve(dir string, in inputs) (Settings, error) {
	cat, err := builtin.Catalogue()
	if err != nil {
		return Settings{}, err
	}
	s := Settings{
		Enabled: true, EnabledSource: SourceDefault,
		Preset: DefaultPreset, PresetSource: SourceDefault,
		Checks: map[string]string{}, CheckSources: map[string]string{}, Measured: map[string]earned.Change{},
	}
	note := func(format string, args ...any) { s.Ignored = append(s.Ignored, fmt.Sprintf(format, args...)) }
	settingsPath := filepath.Join(dir, FileName)
	// unsealed ignores a lowering value from a developer-owned file.
	unsealed := func(from, key, value, kept, fix string) {
		u := Unsealed{File: from, Key: key, Value: value, Kept: kept, Fix: fix}
		s.Unsealed = append(s.Unsealed, u)
		s.Ignored = append(s.Ignored, u.String())
	}
	s.lowering = map[string]string{}

	file, ferr := Load(dir)
	// lowers records that the settings file's key lowers protection and
	// reports whether it may be applied: only with a good seal at the key's
	// current generation, or when the write being resolved seals it.
	var seals weakening.View
	lowers := func(key, value string) bool {
		s.lowering[key] = value
		return in.sealed[key] || file.sealed(&seals, dir, key, value)
	}
	if in.file != nil {
		file, ferr = *in.file, nil
	}
	switch {
	case ferr == nil:
		s.FileState = FilePresent
	case errors.Is(ferr, fs.ErrNotExist):
		s.FileState, file = FileMissing, File{}
	default:
		s.FileState, file = FileUnreadable, File{}
		note("%s unreadable, using the %s defaults: %v", settingsPath, DefaultPreset, ferr)
	}
	if file.AgentDecidesAsk != nil {
		switch {
		case !*file.AgentDecidesAsk:
			s.AgentDecidesAskSource = SourceFile
		case lowers(KeyAgentDecidesAsk, "true"):
			s.agentDecidesAsk, s.AgentDecidesAskSource = true, SourceFile
		default:
			unsealed(settingsPath, KeyAgentDecidesAsk, "true", "agent decisions off", "Settings → General")
		}
	}
	managed, locked := loadManaged(in.managedPath)
	// dev.json `safety_preset` ranks with the layer it was written in: the
	// user's value just below settings.json, a managed value as a managed
	// default (or, locked, a managed lock) unless the managed `safety`
	// object already says. "off" turns safety off at that layer.
	var devUser, devManaged string
	var devLocked bool
	if in.devPreset != nil {
		devUser, devManaged, devLocked = in.devPreset()
		if managed.Preset != "" || managed.Enabled != nil {
			devManaged, devLocked = "", false
		}
	}
	off := func(p string) *bool {
		if p == Off {
			f := false
			return &f
		}
		return nil
	}

	// enabled and proxy_secret_enforce: managed default, file, env (enabled
	// only, tightening), managed lock. A developer-owned value that turns
	// either off where the default or the managed default has it on needs a
	// seal; dev.json carries none, so its `off` counts only where safety is
	// already off by default.
	if managed.Enabled != nil {
		s.Enabled, s.EnabledSource = *managed.Enabled, SourceManagedDefault
	}
	if devManaged != "" && !devLocked {
		if v := off(devManaged); v != nil {
			s.Enabled, s.EnabledSource = false, SourceManagedDefault
		}
	}
	baseEnabled := s.Enabled
	if v := off(devUser); v != nil {
		if baseEnabled {
			unsealed(devJSON, devPresetKey, Off, "safety on", fixCommand(KeyEnabled, "false"))
		} else {
			s.Enabled, s.EnabledSource = false, SourceFile
		}
	}
	if file.Enabled != nil {
		if !*file.Enabled && baseEnabled && !lowers(KeyEnabled, "false") {
			unsealed(settingsPath, KeyEnabled, "false", "safety on", fixCommand(KeyEnabled, "false"))
		} else {
			s.Enabled, s.EnabledSource = *file.Enabled, SourceFile
		}
	}
	if v := strings.TrimSpace(in.getenv(envEnabled)); v != "" {
		switch on := devconfig.IsTruthy(v); {
		case on && !s.Enabled:
			s.Enabled, s.EnabledSource = true, SourceEnv
		case !on && s.Enabled:
			note("%s=%s ignored: the environment may only tighten safety", envEnabled, v)
		}
	}
	if locked["enabled"] && managed.Enabled != nil {
		s.Enabled, s.EnabledSource = *managed.Enabled, SourceManaged
	}
	if devManaged != "" && devLocked {
		s.Enabled, s.EnabledSource = devManaged != Off, SourceManaged
	}
	// proxy_secret_enforce, the earlier switch, is the proxy_secret_hold
	// check's value where the same layer does not name the check itself:
	// on holds (enforce), off only records (monitor). Its seal keeps its own
	// key, so a sealed value written before the check existed still counts.
	fileChecks, legacyHold := migrateProxyHold(file.Checks, file.ProxySecretEnforce)
	managed.Checks, _ = migrateProxyHold(managed.Checks, managed.ProxySecretEnforce)
	if locked[KeyProxySecretEnforce] {
		locked[builtin.CheckProxySecretHold] = true
	}

	// preset: managed default, file, env (stricter only), managed lock.
	setPreset := func(p, source, from string) {
		if _, ok := presetRank[p]; !ok {
			note("preset %q from %s ignored: not one of relaxed, recommended, lockdown", p, from)
			return
		}
		s.Preset, s.PresetSource = p, source
	}
	if managed.Preset != "" {
		setPreset(managed.Preset, SourceManagedDefault, "the managed config")
	}
	if devManaged != "" && devManaged != Off && !devLocked {
		setPreset(devManaged, SourceManagedDefault, "the managed safety_preset")
	}
	// A developer-owned preset lower than the default or the managed default
	// needs a seal; dev.json carries none.
	basePreset := s.Preset
	below := func(p string) bool {
		r, ok := presetRank[p]
		return ok && r < presetRank[basePreset]
	}
	if devUser != "" && devUser != Off {
		if below(devUser) {
			unsealed(devJSON, devPresetKey, devUser, "preset "+basePreset, fixCommand(KeyPreset, devUser))
		} else {
			setPreset(devUser, SourceFile, devJSON+" safety_preset")
		}
	}
	if file.Preset != "" {
		if below(file.Preset) && !lowers(KeyPreset, file.Preset) {
			unsealed(settingsPath, KeyPreset, file.Preset, "preset "+basePreset, fixCommand(KeyPreset, file.Preset))
		} else {
			setPreset(file.Preset, SourceFile, FileName)
		}
	}
	// The preset a check's own value is measured against: the environment
	// only tightens, and is left out, so that the CLI that seals a value and
	// the hook that reads it agree on which values lower protection.
	checkPreset := s.Preset
	if p := strings.TrimSpace(in.getenv(envPreset)); p != "" {
		if r, ok := presetRank[p]; ok && r <= presetRank[s.Preset] {
			if r < presetRank[s.Preset] {
				note("%s=%s ignored: looser than %s", envPreset, p, s.Preset)
			}
		} else {
			setPreset(p, SourceEnv, envPreset)
		}
	}
	if locked["preset"] && managed.Preset != "" {
		setPreset(managed.Preset, SourceManaged, "the managed config")
	}
	if devManaged != "" && devManaged != Off && devLocked {
		setPreset(devManaged, SourceManaged, "the managed safety_preset")
	}
	if s.PresetSource == SourceManaged {
		checkPreset = s.Preset
	}

	// Per check: the preset's mode, then each layer.
	known := map[string]bool{}
	for _, ch := range cat.Checks {
		known[ch.ID] = true
		s.Checks[ch.ID], s.CheckSources[ch.ID] = cat.Default(ch.ID, s.Preset), SourcePreset
		if in.standalone && ch.ID == builtin.CheckClearHarm {
			s.Checks[ch.ID] = cat.PersonalDefault(ch.ID, s.Preset)
		}
	}
	// The developer's own history moves a preset mode before any layer above
	// it: a check at enforce steps back to monitor on a signed demotion the
	// window still supports. Measurement never raises a check: one at
	// monitor stays at monitor however its history reads. settings.json, the environment and every lock still win, and
	// the ones that tighten (a server or managed lock) tighten over this.
	// Turning the measured layer off is a switch, and every switch needs a
	// seal.
	if file.Earned != nil && !*file.Earned {
		if lowers(KeyEarned, "false") {
			s.EarnedOff = true
		} else {
			unsealed(settingsPath, KeyEarned, "false", "measured modes on", fixCommand(KeyEarned, "false"))
		}
	}
	if in.earned != nil && !s.EarnedOff {
		clock := in.now
		if clock == nil {
			clock = time.Now
		}
		now := clock()
		if st, err := in.earned(dir); err != nil {
			note("%s unreadable, so no check was moved by measurement: %v", earned.FileName, err)
		} else {
			for _, ch := range cat.Checks {
				if st.Kind(ch.ID, s.Checks[ch.ID], now) != earned.Demotion {
					continue
				}
				s.Checks[ch.ID], s.CheckSources[ch.ID] = Monitor, SourceMeasured
				s.Measured[ch.ID] = st.LastChange(ch.ID, earned.Demotion)
			}
		}
	}
	setMode := func(id, mode, source, from string) {
		if !known[id] {
			note("check %q from %s ignored: no such check", id, from)
			return
		}
		if _, ok := modeRank[mode]; !ok {
			note("mode %q for %s from %s ignored: not one of off, monitor, enforce", mode, id, from)
			return
		}
		s.Checks[id], s.CheckSources[id] = mode, source
	}
	for _, id := range sortedKeys(managed.Checks) {
		if !locked[id] {
			setMode(id, managed.Checks[id], SourceManagedDefault, "the managed config")
		}
	}
	// A check's file value lowers protection when it is below what the
	// preset or the managed default gives the check: it needs a seal.
	for _, id := range sortedKeys(fileChecks) {
		v := fileChecks[id]
		if _, ok := modeRank[v]; ok && known[id] {
			base := cat.Default(id, checkPreset)
			if id == builtin.CheckClearHarm {
				// Whatever mode the process that writes the file runs in, the
				// value has to count for a Personal hook too.
				base = cat.PersonalDefault(id, checkPreset)
			}
			if m, set := managed.Checks[id]; set && !locked[id] {
				if _, valid := modeRank[m]; valid {
					base = m
				}
			}
			key, signed := CheckKey(id), v
			if id == builtin.CheckProxySecretHold && legacyHold != "" {
				key, signed = KeyProxySecretEnforce, legacyHold
			}
			if modeRank[v] < modeRank[base] && !lowers(key, signed) {
				unsealed(settingsPath, key, signed, base, fixCommand(CheckKey(id), v))
				continue
			}
		}
		setMode(id, v, SourceFile, FileName)
	}
	for _, ch := range cat.Checks {
		key := envModePrefix + strings.ToUpper(strings.ReplaceAll(ch.ID, ".", "_"))
		v := strings.TrimSpace(in.getenv(key))
		if v == "" {
			continue
		}
		r, ok := modeRank[v]
		switch {
		case !ok:
			note("%s=%s ignored: not one of off, monitor, enforce", key, v)
		case r < modeRank[s.Checks[ch.ID]]:
			note("%s=%s ignored: looser than %s", key, v, s.Checks[ch.ID])
		case r > modeRank[s.Checks[ch.ID]]:
			s.Checks[ch.ID], s.CheckSources[ch.ID] = v, SourceEnv
		}
	}
	if !in.standalone && in.locks != nil {
		locks, err := in.locks()
		if err != nil {
			note("server locks unavailable: %v", err)
		}
		// A server lock is a floor: it raises a check to its mode and never
		// lowers one.
		raised := false
		for _, l := range locks {
			if modeRank[l.Mode] > modeRank[s.Checks[l.Check]] || !known[l.Check] {
				setMode(l.Check, l.Mode, SourceServerLock, "a server lock")
				raised = raised || (known[l.Check] && modeRank[l.Mode] > modeRank[Off])
			}
		}
		// A lock also holds on a device where the developer turned safety
		// off: only the locked checks run there; a managed lock still wins.
		if raised && !s.Enabled && s.EnabledSource != SourceManaged {
			off := s.EnabledSource
			s.Enabled, s.EnabledSource, s.LocksOnly = true, SourceServerLock, true
			for id, src := range s.CheckSources {
				if src != SourceServerLock {
					s.Checks[id], s.CheckSources[id] = Off, off
				}
			}
		}
	}
	// Personal mode offers Off and Warn only: a check any developer-owned
	// layer, the preset or measurement put at enforce watches instead. Only
	// clear_harm and a managed lock, applied next, block there.
	if in.standalone {
		for id, mode := range s.Checks {
			if mode == Enforce && id != builtin.CheckClearHarm {
				s.Checks[id] = Monitor
			}
		}
	}
	for _, id := range sortedKeys(managed.Checks) {
		if locked[id] {
			setMode(id, managed.Checks[id], SourceManaged, "the managed config")
		}
	}
	if err := seals.Err(); err != nil {
		note("%v; every value in %s that lowers protection is ignored", err, settingsPath)
	}
	if in.managedBroken != nil {
		if path, broken := in.managedBroken(); broken {
			lockStrictest(&s, path)
		}
	}
	s.ProxySecretEnforce = s.Checks[builtin.CheckProxySecretHold] == Enforce
	return s, nil
}

// migrateProxyHold folds the earlier proxy_secret_enforce switch into one
// layer's proxy_secret_hold check, unless that layer names the check: on is
// enforce, off is monitor (findings recorded, nothing held). It returns the
// layer's checks and, when it folded the switch in, the switch's value as
// its seal signs it.
func migrateProxyHold(checks map[string]string, enforce *bool) (map[string]string, string) {
	if enforce == nil {
		return checks, ""
	}
	if _, set := checks[builtin.CheckProxySecretHold]; set {
		return checks, ""
	}
	out := make(map[string]string, len(checks)+1)
	for id, mode := range checks {
		out[id] = mode
	}
	out[builtin.CheckProxySecretHold] = Monitor
	if *enforce {
		out[builtin.CheckProxySecretHold] = Enforce
	}
	return out, boolValue(*enforce)
}

// lockStrictest is the resolution under a managed file that exists but
// cannot be read: nothing it might have locked may loosen, so every lockable
// key is locked at its strictest value.
func lockStrictest(s *Settings, path string) {
	s.ManagedBroken = path
	s.Enabled, s.EnabledSource, s.LocksOnly = true, SourceManaged, false
	s.Preset, s.PresetSource = "lockdown", SourceManaged
	for id := range s.Checks {
		s.Checks[id], s.CheckSources[id] = Enforce, SourceManaged
	}
	s.Ignored = append(s.Ignored, fmt.Sprintf("the managed config %s cannot be read; every lockable safety setting is locked at its strictest until it is fixed", path))
}

// loadManaged reads the managed dev.json's `safety` object; a missing or
// unreadable managed file, or one that is not administrator-owned
// (devconfig.ReadManagedFile), contributes nothing here (an unreadable one locks
// everything at its strictest, see lockStrictest).
func loadManaged(path string) (managedSafety, map[string]bool) {
	var doc struct {
		Safety managedSafety `json:"safety"`
	}
	raw, err := devconfig.ReadManagedFile(path)
	if err != nil || json.Unmarshal(raw, &doc) != nil {
		return managedSafety{}, nil
	}
	locked := map[string]bool{}
	for _, k := range doc.Safety.Locked {
		locked[strings.TrimSpace(k)] = true
	}
	return doc.Safety, locked
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Load reads settings.json from the safety directory dir. An absent file is
// an fs.ErrNotExist error.
func Load(dir string) (File, error) {
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		return File{}, err
	}
	var f File
	if err := json.Unmarshal(raw, &f); err != nil {
		return File{}, fmt.Errorf("%s: %w", FileName, err)
	}
	return f, nil
}

// Save writes settings.json atomically, 0600, in a 0700 directory.
func Save(dir string, f File) error {
	if f.Version == 0 {
		f.Version = FileVersion
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", FileName, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, FileName), append(raw, '\n'), 0o600)
}

// EnsureDefault writes settings.json with safety on and the `recommended`
// preset when no file exists; an existing file, readable or not, is left
// alone. It reports whether it wrote.
func EnsureDefault(dir string) (bool, error) {
	if _, err := os.Lstat(filepath.Join(dir, FileName)); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	on := true
	if err := Save(dir, File{Version: FileVersion, Enabled: &on, Preset: DefaultPreset}); err != nil {
		return false, err
	}
	return true, nil
}

// earnedBase is the mode each check has before any measurement: the preset's,
// for a check no other layer sets, else "" (counted, never moved).
func (s Settings) earnedBase(cat builtin.CatalogueFile) earned.Base {
	return func(check string) string {
		if s.EarnedOff {
			return ""
		}
		if src := s.CheckSources[check]; src == SourcePreset || src == SourceMeasured {
			return cat.Default(check, s.Preset)
		}
		return ""
	}
}

// measuredContext resolves the check that owns rule and the base function.
func measuredContext(dir, rule string, now time.Time) (check string, base earned.Base, ok bool, err error) {
	cat, err := builtin.Catalogue()
	if err != nil {
		return "", nil, false, err
	}
	spec, found := cat.Rule(rule)
	if !found || spec.Check == "" {
		return "", nil, false, nil
	}
	cur, err := ResolveAt(dir, now)
	if err != nil {
		return "", nil, false, err
	}
	return spec.Check, cur.earnedBase(cat), true, nil
}

// RecordInterruption counts one interruption of rule's check in the safety
// directory dir, once per occurrence id, and returns the changes that made.
// A rule the catalogue does not name is not measured.
func RecordInterruption(dir, rule, id string, at, now time.Time) ([]earned.Change, error) {
	check, base, ok, err := measuredContext(dir, rule, now)
	if !ok || err != nil {
		return nil, err
	}
	return earned.Interrupted(dir, check, id, at, now, base)
}

// WouldDemote reports whether marking the interruption id of rule's check
// wrong would demote it, so the caller can ask for confirmation first.
func WouldDemote(dir, rule, id string, at, now time.Time) (check string, would bool, err error) {
	check, base, ok, err := measuredContext(dir, rule, now)
	if !ok || err != nil {
		return "", false, err
	}
	would, err = earned.WouldDemote(dir, check, id, at, now, base(check))
	return check, would, err
}

// MarkWrong records the developer's mark on the interruption id of rule's
// check. A mark that demotes the check is sealed only when the process holds
// the developer's confirmation of it (approvalsig.SetConfirmer). A rule the
// catalogue does not name is not measured.
func MarkWrong(dir, rule, id string, at, now time.Time) (earned.MarkResult, error) {
	check, base, ok, err := measuredContext(dir, rule, now)
	if !ok || err != nil {
		return earned.MarkResult{}, err
	}
	return earned.Mark(dir, check, id, at, now, base)
}

// Sync records the changes time alone made to the measured modes.
func Sync(dir string, now time.Time) ([]earned.Change, error) {
	cat, err := builtin.Catalogue()
	if err != nil {
		return nil, err
	}
	cur, err := ResolveAt(dir, now)
	if err != nil {
		return nil, err
	}
	return earned.Sync(dir, now, cur.earnedBase(cat))
}
