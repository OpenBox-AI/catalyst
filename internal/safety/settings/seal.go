package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// A value the developer's own files set that lowers protection below what
// the preset, the default or an administrator's managed default gives (a
// check off or watching, a lower preset, safety off, the measured layer off,
// the proxy's secret hold off) counts only when it carries a seal: a
// signature made through approvalsig.SealConfirmedAll after the developer's
// out-of-band confirmation of that very change, which only the CLI verbs that
// write the file obtain (package weakening). The seal binds the settings
// file's path, the key, the value and the key's generation, and is made with
// this machine's approval key, so a seal copied to another key, another
// value, another home or another machine counts as absent, and so does an
// older file written back after the key moved (a raise advances the
// generation; see weakening for where the generations are kept and what that
// store protects on each system). An unsealed lowering value is ignored: the
// resolver keeps the stricter value and leaves a note naming it and the
// command that sets it. A value that raises protection needs no seal. A
// managed value or lock is the administrator's and is never sealed; a server
// lock only raises.

// Keys of the settings file values that can lower protection, as Seals and
// `openbox safety set` name them. A check's key is CheckKey(id).
const (
	KeyEnabled            = "enabled"
	KeyPreset             = "preset"
	KeyEarned             = "earned"
	KeyProxySecretEnforce = "proxy_secret_enforce"
	KeyAgentDecidesAsk    = "agent_decides_ask"
	checkKeyPrefix        = "checks."
)

// Switches are the on/off keys of the settings file. proxy_secret_enforce
// is no longer one: the proxy_secret_hold check took its place, and a file
// that still holds it is read as that check's value (migrateProxyHold).
var Switches = []string{KeyEnabled, KeyEarned}

// CheckKey is the key of check id's mode.
func CheckKey(id string) string { return checkKeyPrefix + id }

// sealScope is the settings file's absolute path, the scope a seal binds.
func sealScope(dir string) string {
	p := filepath.Join(dir, FileName)
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return filepath.Clean(p)
}

func boolValue(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// values is every key f sets, with its value as a seal signs it.
func (f File) values() map[string]string {
	out := map[string]string{}
	if f.Enabled != nil {
		out[KeyEnabled] = boolValue(*f.Enabled)
	}
	if f.Preset != "" {
		out[KeyPreset] = f.Preset
	}
	if f.Earned != nil {
		out[KeyEarned] = boolValue(*f.Earned)
	}
	if f.ProxySecretEnforce != nil {
		out[KeyProxySecretEnforce] = boolValue(*f.ProxySecretEnforce)
	}
	if f.AgentDecidesAsk != nil {
		out[KeyAgentDecidesAsk] = boolValue(*f.AgentDecidesAsk)
	}
	for id, mode := range f.Checks {
		out[CheckKey(id)] = mode
	}
	return out
}

// sealed reports whether f carries a good seal of key at value, at the key's
// current generation, for the settings file in dir.
func (f File) sealed(v *weakening.View, dir, key, value string) bool {
	return v.Check(sealScope(dir), key, value, f.Seals[key]) == nil
}

// Unsealed is a value a developer-owned file sets that would lower protection
// but carries no good seal, so the resolver ignored it.
type Unsealed struct {
	// File is the file the value is in; Key and Value name it there.
	File, Key, Value string
	// Kept is the stricter value in force instead.
	Kept string
	// Fix is the command that sets the value with the confirmation.
	Fix string
}

// String is the note the resolver leaves, for `openbox safety show` and
// `openbox doctor`.
func (u Unsealed) String() string {
	return fmt.Sprintf("%s %s=%s ignored: it lowers protection and was not set with your confirmation (or a later change withdrew it), so %s stays in force; re-set it with `%s`",
		u.File, u.Key, u.Value, u.Kept, u.Fix)
}

// fixCommand is the CLI command that sets key to value.
func fixCommand(key, value string) string {
	if id, ok := strings.CutPrefix(key, checkKeyPrefix); ok {
		return "openbox safety set " + id + " " + value
	}
	if key == KeyPreset {
		return "openbox safety preset " + value
	}
	switch value {
	case "false":
		value = "off"
	case "true":
		value = "on"
	}
	return "openbox safety set " + key + " " + value
}

// Lowering is one value a settings file sets that lowers protection, so it
// counts only sealed.
type Lowering struct {
	Key, Value string
}

// Summary is the change as the developer confirms it.
func (l Lowering) Summary() string { return weakening.Summary(l.Key, l.Value) }

// PlanItems is how a write of f, in which the caller sets keys, moves the
// settings file in dir: one item for each key the caller sets and each key
// whose value the write changes or removes (a preset change clears the
// checks), with whether its new value lowers protection. A key the write
// neither sets nor moves keeps its seal as it is, good or not: a write never
// seals a value the developer did not confirm in it.
func PlanItems(dir string, f File, keys []string) ([]weakening.Item, error) {
	in := ambient()
	in.file = &f
	in.sealed = map[string]bool{}
	for _, k := range keys {
		in.sealed[k] = true
	}
	s, err := resolve(dir, in)
	if err != nil {
		return nil, err
	}
	cur, err := Load(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	old, vals := cur.values(), f.values()
	set := slices.Clone(keys)
	for k, v := range old {
		if vals[k] != v {
			set = append(set, k)
		}
	}
	for k, v := range vals {
		if old[k] != v {
			set = append(set, k)
		}
	}
	slices.Sort(set)
	scope := sealScope(dir)
	var items []weakening.Item
	for _, k := range slices.Compact(set) {
		lv, lowers := s.lowering[k]
		lowers = lowers && lv == vals[k]
		if lowers && !in.sealed[k] {
			// Lowered by hand beside the caller's change: not the
			// developer's to confirm here, so its seal stays as it is.
			continue
		}
		items = append(items, weakening.Item{
			Scope: scope, Key: k,
			Old: old[k], OldSeal: cur.Seals[k],
			New: vals[k], NewSeal: f.Seals[k],
			Lowers: lowers,
		})
	}
	return items, nil
}

// NeedsConfirmation lists the values of f, among the keys the caller sets,
// that lower protection and so are sealed only after the developer's
// out-of-band confirmation (SaveConfirmed).
func NeedsConfirmation(dir string, f File, keys []string) ([]Lowering, error) {
	items, err := PlanItems(dir, f, keys)
	if err != nil {
		return nil, err
	}
	var out []Lowering
	for _, it := range weakening.NewPlan(items).NeedsConfirmation() {
		out = append(out, Lowering{Key: it.Key, Value: it.New})
	}
	return out, nil
}

// SaveConfirmed writes f, in which the caller set keys, with every value of
// those keys that lowers protection sealed, and advances the generation of
// every key the write moves, so a copy of the earlier file no longer counts.
// Values that need a confirmed seal are sealed through
// approvalsig.SealConfirmedAll, which needs the process's confirmer (a CLI
// verb installs it after the developer's out-of-band confirmation); without
// it, or when sealing fails, nothing is written and the error says why. A
// write that lowers nothing needs no confirmer, but it too fails, writing
// nothing, when the generations cannot be advanced: a raise that leaves the
// seal of an earlier lowering valid is not one.
func SaveConfirmed(dir string, f File, keys []string) error {
	items, err := PlanItems(dir, f, keys)
	if err != nil {
		return err
	}
	seals, err := weakening.NewPlan(items).Execute("")
	if err != nil {
		return err
	}
	return SaveSealed(dir, f, items, seals)
}

// SaveSealed writes f with the seals a plan of items made: a key among the
// items carries its new seal, or none; any other key keeps the seal f has.
func SaveSealed(dir string, f File, items []weakening.Item, seals weakening.Seals) error {
	scope := sealScope(dir)
	planned := map[string]bool{}
	for _, it := range items {
		if it.Scope == scope {
			planned[it.Key] = true
		}
	}
	vals := f.values()
	out := map[string]string{}
	for k, sig := range f.Seals {
		if _, ok := vals[k]; ok && !planned[k] && sig != "" {
			out[k] = sig
		}
	}
	for k, sig := range seals[scope] {
		if _, ok := vals[k]; ok && sig != "" {
			out[k] = sig
		}
	}
	f.Seals = nil
	if len(out) > 0 {
		f.Seals = out
	}
	return Save(dir, f)
}

// sealCandidates are the values a seal can sign, across every key.
var sealCandidates = []string{"off", "monitor", "enforce", "relaxed", "recommended", "lockdown", "false", "true"}

// RaisedOverSeal names, one line each, the settings values that were raised
// by hand while their key still carries a good seal of a lower value at the
// key's current generation. A raise written by hand does not advance the
// generation (only a CLI write does), so a copy of the earlier file written
// back, or this file with the value lowered again, counts: the confirmed
// lowering was never withdrawn. The line names the command that does. It
// sees only a seal that is still in the file; a hand edit that also removed
// the seal leaves nothing here to find.
func RaisedOverSeal(dir string) []string {
	f, err := Load(dir)
	if err != nil {
		return nil
	}
	vals := f.values()
	keys := make([]string, 0, len(f.Seals))
	for k := range f.Seals {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var v weakening.View
	var out []string
	for _, key := range keys {
		cur, set := vals[key]
		curRank, ok := weakening.Rank(key, cur)
		if !set || !ok {
			continue
		}
		for _, cand := range sealCandidates {
			if r, ok := weakening.Rank(key, cand); !ok || r >= curRank {
				continue
			}
			if f.sealed(&v, dir, key, cand) {
				out = append(out, fmt.Sprintf("%s %s=%s was raised by hand, but your confirmed %s=%s is still valid at its current generation: an earlier copy of this file written back, or this value lowered again, would take effect; `%s` withdraws it",
					filepath.Join(dir, FileName), key, cur, key, cand, fixCommand(key, cur)))
				break
			}
		}
	}
	return out
}
