package setuptransaction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// Rollback independently restores safe values. Dependencies are retained if
// edited routing still needs them; the journal remains available for retry.
func Rollback(dir string) error {
	return RestoreWithMerge(dir, mergeDocument)
}

// RestoreWithMerge replays recorded reversals with a format-aware merge when
// a settings document changed after the operation wrote it.
func RestoreWithMerge(dir string, merge func(path string, before, after, current []byte) ([]byte, bool, bool)) error {
	var failures []error
	err := Update(dir, func(s *State) error {
		if s.Status == "rolled_back" {
			return nil
		}
		if s.Status == "committed" {
			return errors.New("setup was already committed")
		}
		s.Status = "recovering"
		for pass := 0; pass < 2; pass++ {
			for i := len(s.Entries) - 1; i >= 0; i-- {
				e := s.Entries[i]
				if e.Restored {
					continue
				}
				if e.Dependency != (pass == 1) {
					continue
				}
				if pass == 1 && len(failures) > 0 {
					continue
				}
				if err := restore(dir, e, merge); err != nil {
					failures = append(failures, err)
				} else {
					s.Entries[i].Restored = true
					if err := save(dir, *s); err != nil {
						return err
					}
				}
			}
		}
		if len(failures) == 0 {
			s.Status = "recovering"
		}
		return nil
	})
	if err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

type mergeSettingsFunc func(string, []byte, []byte, []byte) ([]byte, bool, bool)

func restore(dir string, e Entry, merge mergeSettingsFunc) error {
	err := restoreOnce(dir, e, merge)
	if !laneRestoreBusy(e.Path, err) {
		return err
	}
	// Task Scheduler may report zero instances just before Windows releases
	// the executable. Recheck the journaled contents and file type each time.
	deadline := time.Now().Add(3 * time.Second)
	for delay := 100 * time.Millisecond; time.Now().Before(deadline); delay = min(2*delay, time.Second) {
		time.Sleep(min(delay, time.Until(deadline)))
		err = restoreOnce(dir, e, merge)
		if !laneRestoreBusy(e.Path, err) {
			break
		}
	}
	return err
}

func restoreOnce(dir string, e Entry, merge mergeSettingsFunc) error {
	if err := checkParents(e.Path); err != nil {
		return err
	}
	info, statErr := os.Lstat(e.Path)
	if statErr == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("setup recovery refuses non-regular file %s", e.Path)
	}
	current, err := os.ReadFile(e.Path)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var before, after []byte
	if e.Existed {
		before, err = os.ReadFile(filepath.Join(dir, e.Before))
		if err != nil {
			return err
		}
	}
	if !e.Removed {
		after, err = os.ReadFile(filepath.Join(dir, e.After))
		if err != nil {
			return err
		}
	}
	if exists == e.Existed && bytes.Equal(current, before) {
		if exists && !samePermissions(info.Mode(), os.FileMode(e.Mode)) {
			if !samePermissions(info.Mode(), os.FileMode(e.AfterMode)) {
				return fmt.Errorf("setup recovery kept changed permissions on %s", e.Path)
			}
			return os.Chmod(e.Path, os.FileMode(e.Mode))
		}
		return nil
	}
	exact := exists == !e.Removed && bytes.Equal(current, after)
	if !exact {
		merged, conflict, ok := merge(e.Path, before, after, current)
		if !ok {
			return fmt.Errorf("setup recovery conflict in %s; previous file retained in recovery journal", e.Path)
		}
		if !bytes.Equal(merged, current) {
			if err := durable(e.Path, merged, os.FileMode(e.Mode)); err != nil {
				return err
			}
		}
		if conflict {
			return fmt.Errorf("setup recovery kept edited values in %s", e.Path)
		}
		return nil
	}
	if !e.Existed {
		if err := os.Remove(e.Path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return durable(e.Path, before, os.FileMode(e.Mode))
}
func mergeDocument(path string, before, after, current []byte) ([]byte, bool, bool) {
	return MergeSettings(path, before, after, current, nil)
}

// MergeSettings retains unrelated edits. When restoring removed hooks, an
// adapter can identify new groups that do not belong to OpenBox.
func MergeSettings(path string, before, after, current []byte, foreignHook func(any) bool) ([]byte, bool, bool) {
	var b, a, c map[string]any
	decode := func(raw []byte, out *map[string]any) error {
		if len(raw) == 0 {
			*out = map[string]any{}
			return nil
		}
		if strings.HasSuffix(path, ".toml") {
			return toml.Unmarshal(raw, out)
		}
		return json.Unmarshal(raw, out)
	}
	if decode(before, &b) != nil || decode(after, &a) != nil || decode(current, &c) != nil || c == nil {
		return nil, false, false
	}
	conflict := mergeMap(b, a, c, foreignHook, false)
	var out []byte
	var err error
	if strings.HasSuffix(path, ".toml") {
		out, err = toml.Marshal(c)
	} else {
		out, err = json.MarshalIndent(c, "", "  ")
		out = append(out, '\n')
	}
	return out, conflict, err == nil
}
func mergeMap(before, after, current map[string]any, foreignHook func(any) bool, hooks bool) bool {
	conflict := false
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	for k := range keys {
		b, bok := before[k]
		a, aok := after[k]
		c, cok := current[k]
		if bok == aok && reflect.DeepEqual(b, a) {
			continue
		}
		if cok == bok && reflect.DeepEqual(c, b) {
			continue
		}
		if cok == aok && reflect.DeepEqual(c, a) {
			if bok {
				current[k] = b
			} else {
				delete(current, k)
			}
			continue
		}
		bm, bmOK := b.(map[string]any)
		am, amOK := a.(map[string]any)
		cm, cmOK := c.(map[string]any)
		if !bok {
			bm = map[string]any{}
			bmOK = true
		}
		if !aok {
			am = map[string]any{}
			amOK = true
		}
		if bmOK && amOK && cmOK {
			conflict = mergeMap(bm, am, cm, foreignHook, k == "hooks") || conflict
			continue
		}
		// Hook arrays may have acquired unrelated user entries after installation.
		ba, bOK := b.([]any)
		aa, aOK := a.([]any)
		ca, cOK := c.([]any)
		if !bok {
			bOK = true
		}
		if hooks && foreignHook != nil && bOK && !aok && cOK &&
			!slices.ContainsFunc(ca, func(group any) bool { return !foreignHook(group) }) {
			current[k] = append(slices.Clone(ca), ba...)
			continue
		}
		if bOK && aOK && cOK {
			var arrayConflict bool
			current[k], arrayConflict = restoreArray(ba, aa, ca)
			conflict = conflict || arrayConflict
			continue
		}
		conflict = true
	}
	return conflict
}
func restoreArray(before, after, current []any) ([]any, bool) {
	contains := func(xs []any, x any) bool {
		for _, v := range xs {
			if reflect.DeepEqual(v, x) {
				return true
			}
		}
		return false
	}
	out := []any{}
	missingAdded := false
	for _, v := range after {
		if !contains(before, v) && !contains(current, v) {
			missingAdded = true
		}
	}
	unknown := false
	for _, v := range current {
		if contains(after, v) && !contains(before, v) {
			continue
		}
		if !contains(before, v) && !contains(after, v) {
			unknown = true
		}
		out = append(out, v)
	}
	conflict := missingAdded && unknown
	for _, v := range before {
		if !contains(after, v) && !contains(out, v) {
			if unknown && (missingAdded || len(after) == 0) {
				conflict = true
				continue
			}
			out = append(out, v)
		}
	}
	// An unmatched replacement may be an edited installed hook. Keep its
	// executable dependencies until the user resolves that ambiguity.
	return out, conflict
}
