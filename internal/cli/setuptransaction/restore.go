package setuptransaction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Rollback independently restores safe values. Dependencies are retained if
// edited routing still needs them; the journal remains available for retry.
func Rollback(dir string) error {
	return RestoreWithMerge(dir, mergeDocument)
}

// RestoreWithMerge replays recorded reversals with a format-aware merge when
// a settings document changed after the operation wrote it.
func RestoreWithMerge(dir string, merge func(path string, before, after, current []byte) ([]byte, []Conflict, bool)) error {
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

type mergeSettingsFunc func(string, []byte, []byte, []byte) ([]byte, []Conflict, bool)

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

// RecoveryError is one file recovery left alone, and why. It names settings,
// never their values.
type RecoveryError struct {
	Path   string
	Reason RecoveryReason
	// Changed are the settings whose current value is the user's own.
	Changed []Conflict
	err     error
}

type RecoveryReason int

const (
	// Unwritable is every failure that is not about what the file holds.
	Unwritable RecoveryReason = iota
	// Unreadable is a file that cannot be read or is no longer valid.
	Unreadable
	// Edited is a file where the user changed what recovery had to put back.
	Edited
	// Moved is a file that became a link, or whose link leads elsewhere now.
	Moved
)

// Conflict is one setting that holds the user's own value.
type Conflict struct {
	Name string
	// Removable says that recovery can go on once the setting is gone.
	Removable bool
}

func (e *RecoveryError) Error() string {
	switch e.Reason {
	case Edited:
		return "setup recovery kept edited values in " + e.Path
	case Unreadable:
		return fmt.Sprintf("setup recovery conflict in %s; previous file retained in recovery journal", e.Path)
	}
	return fmt.Sprintf("setup recovery left %s as it is: %v", e.Path, e.err)
}

func (e *RecoveryError) Unwrap() error { return e.err }

// shownPath is the path the user knows the file by.
func (e Entry) shownPath() string {
	if e.Link != "" {
		return e.Link
	}
	return e.Path
}

// checkTarget refuses a file that is not where the change was made: a link
// that now leads elsewhere must not redirect recovery into another file.
func (e Entry) checkTarget() error {
	if e.Link != "" {
		target, err := UserFile(e.Link)
		if err != nil {
			return err
		}
		if target != e.Path {
			return fmt.Errorf("%s now leads to another file", e.Link)
		}
	}
	if err := checkParents(e.Path); err != nil {
		return err
	}
	if info, err := os.Lstat(e.Path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("setup recovery refuses non-regular file %s", e.Path)
	}
	return nil
}

func restoreOnce(dir string, e Entry, merge mergeSettingsFunc) error {
	failed := func(reason RecoveryReason, err error) error {
		return &RecoveryError{Path: e.shownPath(), Reason: reason, err: err}
	}
	if err := e.checkTarget(); err != nil {
		return failed(Moved, err)
	}
	info, statErr := os.Lstat(e.Path)
	current, err := os.ReadFile(e.Path)
	exists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return failed(Unreadable, err)
	}
	if exists && statErr != nil {
		return failed(Unreadable, statErr)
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
				return nil // the user's own change since
			}
			return os.Chmod(e.Path, os.FileMode(e.Mode))
		}
		return nil
	}
	mode := os.FileMode(e.Mode)
	if exists && e.AfterMode != 0 && !samePermissions(info.Mode(), os.FileMode(e.AfterMode)) {
		mode = info.Mode() // the user's own change since
	}
	replace := func(data []byte) error {
		if err := durable(e.Path, data, mode); err != nil {
			return failed(Unwritable, err)
		}
		return nil
	}
	exact := exists == !e.Removed && bytes.Equal(current, after)
	if !exact {
		merged, conflicts, ok := merge(e.shownPath(), before, after, current)
		if !ok {
			return failed(Unreadable, nil)
		}
		if !bytes.Equal(merged, current) {
			if err := replace(merged); err != nil {
				return err
			}
		}
		if len(conflicts) > 0 {
			return &RecoveryError{Path: e.shownPath(), Reason: Edited, Changed: conflicts}
		}
		return nil
	}
	if !e.Existed {
		if err := os.Remove(e.Path); err != nil && !os.IsNotExist(err) {
			return failed(Unwritable, err)
		}
		return nil
	}
	return replace(before)
}
func mergeDocument(_ string, before, after, current []byte) ([]byte, []Conflict, bool) {
	return MergeSettings(before, after, current, nil)
}

// MergeSettings undoes one recorded change to a JSON settings file the user
// edited since. Only the settings that change holds are touched: every other
// byte of the file stays as the user left it. When restoring removed hooks,
// an adapter can identify new groups that do not belong to OpenBox. ok is
// false when a file does not parse, or a setting cannot be placed exactly.
func MergeSettings(before, after, current []byte, foreignHook func(any) bool) (out []byte, conflicts []Conflict, ok bool) {
	var b, a, c map[string]any
	decode := func(raw []byte, out *map[string]any) error {
		if len(raw) == 0 {
			*out = map[string]any{}
			return nil
		}
		return json.Unmarshal(raw, out)
	}
	if decode(before, &b) != nil || decode(after, &a) != nil || decode(current, &c) != nil || c == nil {
		return nil, nil, false
	}
	m := settingsMerge{before: before, text: current, foreignHook: foreignHook}
	if len(current) == 0 {
		m.text = []byte("{}\n")
	}
	m.object(nil, b, a, c)
	if m.failed {
		return nil, nil, false
	}
	// The edited text must hold exactly the merged values.
	var placed map[string]any
	if json.Unmarshal(m.text, &placed) != nil || !reflect.DeepEqual(placed, c) {
		return nil, nil, false
	}
	return m.text, m.conflicts, true
}

// settingsMerge works out the merged values and makes the same edits in the
// text of the current file.
type settingsMerge struct {
	before      []byte
	text        []byte
	foreignHook func(any) bool
	conflicts   []Conflict
	failed      bool
}

func (m *settingsMerge) object(path []string, before, after, current map[string]any) {
	keys := slices.Collect(maps.Keys(before))
	for k := range after {
		if _, ok := before[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		at := append(slices.Clone(path), k)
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
				m.set(at)
			} else {
				delete(current, k)
				m.remove(at)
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
			m.object(at, bm, am, cm)
			continue
		}
		// Hook arrays may have acquired unrelated user entries after installation.
		ba, bOK := b.([]any)
		aa, aOK := a.([]any)
		ca, cOK := c.([]any)
		if !bok {
			bOK = true
		}
		if len(path) > 0 && path[len(path)-1] == "hooks" && m.foreignHook != nil && bOK && !aok && cOK &&
			!slices.ContainsFunc(ca, func(group any) bool { return !m.foreignHook(group) }) {
			current[k] = append(slices.Clone(ca), ba...)
			all := make([]int, len(ba))
			for i := range all {
				all[i] = i
			}
			m.array(at, nil, all)
			continue
		}
		if bOK && aOK && cOK {
			merged, drop, add, conflict := restoreArray(ba, aa, ca)
			current[k] = merged
			m.array(at, drop, add)
			if conflict {
				m.conflict(at, !aok || !bok)
			}
			continue
		}
		m.conflict(at, !aok || !bok)
	}
}

func (m *settingsMerge) conflict(path []string, removable bool) {
	m.conflicts = append(m.conflicts, Conflict{Name: strings.Join(path, "."), Removable: removable})
}

// valueAt finds the value at path in doc, by its offset. Where a file names a
// setting twice the last one counts, as it does for the agents.
func valueAt(doc []byte, path []string) (gjson.Result, bool) {
	v := gjson.ParseBytes(doc)
	v.Raw = strings.TrimRight(v.Raw, " \t\r\n") // the document's Raw runs to the end of the text
	for _, key := range path {
		found := false
		if !v.IsObject() {
			return v, false
		}
		v.ForEach(func(k, child gjson.Result) bool {
			if k.Str == key {
				v, found = child, true
			}
			return true
		})
		if !found {
			return v, false
		}
	}
	return v, true
}

func (m *settingsMerge) splice(from, to int, text string) {
	m.text = slices.Concat(m.text[:from], []byte(text), m.text[to:])
}

// set puts the value path had before the change back into the text.
func (m *settingsMerge) set(path []string) {
	old, ok := valueAt(m.before, path)
	if !ok {
		m.failed = true
		return
	}
	if now, ok := valueAt(m.text, path); ok {
		m.splice(now.Index, now.Index+len(now.Raw), old.Raw)
		return
	}
	parent, ok := valueAt(m.text, path[:len(path)-1])
	if !ok || !parent.IsObject() {
		m.failed = true
		return
	}
	name, err := json.Marshal(path[len(path)-1])
	if err != nil {
		m.failed = true
		return
	}
	// It goes back after the member that came before it, where that is still
	// there, so the file reads in the order the user knows.
	at := 0
	position := map[string]int{}
	parent.ForEach(func(k, _ gjson.Result) bool {
		position[k.Str] = len(position) + 1
		return true
	})
	was, _ := valueAt(m.before, path[:len(path)-1])
	was.ForEach(func(k, _ gjson.Result) bool {
		if k.Str == path[len(path)-1] {
			return false
		}
		if p := position[k.Str]; p > 0 {
			at = p
		}
		return true
	})
	m.insert(parent, at, string(name)+": "+old.Raw)
}

// spans are the members of an object, or the elements of an array, as they
// stand in the text.
func spans(parent gjson.Result) [][2]int {
	var out [][2]int
	parent.ForEach(func(k, v gjson.Result) bool {
		from := v.Index
		if parent.IsObject() {
			from = k.Index
		}
		out = append(out, [2]int{from, v.Index + len(v.Raw)})
		return true
	})
	return out
}

// insert adds a member or element after the first at of parent, on a line of
// its own when its neighbours have one.
func (m *settingsMerge) insert(parent gjson.Result, at int, member string) {
	all := spans(parent)
	if len(all) == 0 {
		m.splice(parent.Index+1, parent.Index+len(parent.Raw)-1, member)
		return
	}
	lead := " "
	if space := string(m.text[parent.Index+1 : all[0][0]]); strings.Contains(space, "\n") {
		lead = space[strings.LastIndex(space, "\n"):]
	}
	if at == 0 {
		m.splice(all[0][0], all[0][0], member+","+lead)
		return
	}
	end := all[min(at, len(all))-1][1]
	m.splice(end, end, ","+lead+member)
}

// remove takes the member at path out of the text, every time it is there.
func (m *settingsMerge) remove(path []string) {
	for found := false; ; found = true {
		parent, ok := valueAt(m.text, path[:len(path)-1])
		if !ok || !parent.IsObject() {
			m.failed = true
			return
		}
		target, i := -1, 0
		parent.ForEach(func(k, _ gjson.Result) bool {
			if k.Str == path[len(path)-1] {
				target = i
			}
			i++
			return true
		})
		if target < 0 && found {
			return
		}
		m.cut(parent, target)
		if m.failed {
			return
		}
	}
}

// cut removes one of the members or elements of parent, with its comma.
func (m *settingsMerge) cut(parent gjson.Result, i int) {
	all := spans(parent)
	switch {
	case i < 0 || i >= len(all):
		m.failed = true
	case i > 0:
		m.splice(all[i-1][1], all[i][1], "")
	case len(all) > 1:
		m.splice(all[0][0], all[1][0], "")
	default:
		m.splice(parent.Index+1, parent.Index+len(parent.Raw)-1, "")
	}
}

// array drops elements of the current array at path, and adds elements the
// array had before the change. Both are indexes.
func (m *settingsMerge) array(path []string, drop, add []int) {
	for _, i := range slices.Backward(drop) {
		now, ok := valueAt(m.text, path)
		if !ok || !now.IsArray() {
			m.failed = true
			return
		}
		m.cut(now, i)
	}
	if len(add) == 0 {
		return
	}
	old, ok := valueAt(m.before, path)
	if !ok {
		m.failed = true
		return
	}
	elements := old.Array()
	for _, i := range add {
		now, ok := valueAt(m.text, path)
		if !ok || !now.IsArray() || i >= len(elements) {
			m.failed = true
			return
		}
		m.insert(now, len(now.Array()), elements[i].Raw)
	}
}

// restoreArray answers the merged array, the elements of current it drops and
// those of before it adds back, both as indexes.
func restoreArray(before, after, current []any) (out []any, drop, add []int, conflict bool) {
	contains := func(xs []any, x any) bool {
		for _, v := range xs {
			if reflect.DeepEqual(v, x) {
				return true
			}
		}
		return false
	}
	out = []any{}
	missingAdded := false
	for _, v := range after {
		if !contains(before, v) && !contains(current, v) {
			missingAdded = true
		}
	}
	unknown := false
	for i, v := range current {
		if contains(after, v) && !contains(before, v) {
			drop = append(drop, i)
			continue
		}
		if !contains(before, v) && !contains(after, v) {
			unknown = true
		}
		out = append(out, v)
	}
	conflict = missingAdded && unknown
	for i, v := range before {
		if !contains(after, v) && !contains(out, v) {
			if unknown && (missingAdded || len(after) == 0) {
				conflict = true
				continue
			}
			out = append(out, v)
			add = append(add, i)
		}
	}
	// An unmatched replacement may be an edited installed hook. Keep its
	// executable dependencies until the user resolves that ambiguity.
	return out, drop, add, conflict
}
