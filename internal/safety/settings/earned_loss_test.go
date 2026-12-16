package settings

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
)

// earnedFile edits earned.json as a program running as the developer could:
// edit receives its top-level objects, and what it leaves is written back.
func earnedFile(t *testing.T, dir string, edit func(m map[string]json.RawMessage)) {
	t.Helper()
	path := filepath.Join(dir, earned.FileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// dropCheck removes check from the object under key, as deleting its entry.
func dropCheck(t *testing.T, m map[string]json.RawMessage, key, check string) {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(m[key], &obj); err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	delete(obj, check)
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	m[key] = raw
}

// move is one way the measured layer moves a mode, built in its own safety
// directory: a demotion lowers an enforce check of Lockdown to monitor (five
// confirmed marks). Measurement never raises a check, so it is the only move.
type move struct {
	name, preset, check, records string
	moved, from                  string
}

// measuredDirs builds each move with its signed records. Signatures bind
// the directory, so each fixture is built once and put back with reset.
func measuredDirs(t *testing.T) (moves []move, dirs []string, resets []func()) {
	t.Helper()
	for _, m := range []move{
		{name: "demotion", preset: "lockdown", check: checkIn(t, "lockdown", Enforce), records: "demotions", moved: Monitor, from: Enforce},
	} {
		dir := presetDir(t, m.preset)
		demoted(t, dir, m.check)
		if s := resolveEarned(t, dir, layers{}); s.Mode(m.check) != m.moved {
			t.Fatalf("the %s fixture did not move %s: %s", m.name, m.check, s.Mode(m.check))
		}
		path := filepath.Join(dir, earned.FileName)
		good, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		moves, dirs = append(moves, m), append(dirs, dir)
		resets = append(resets, func() {
			t.Helper()
			if err := os.WriteFile(path, good, 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
	return moves, dirs, resets
}

// everyCheckAtItsPreset fails when any check resolves anywhere but the mode
// its preset gives it, from the preset: losing the measured evidence returns
// a check to the preset the developer chose, never below it.
func everyCheckAtItsPreset(t *testing.T, dir, why string) {
	t.Helper()
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	s := resolveEarned(t, dir, layers{})
	for _, ch := range cat.Checks {
		want := cat.Default(ch.ID, s.Preset)
		if got := s.Mode(ch.ID); got != want || s.CheckSources[ch.ID] != SourcePreset {
			t.Errorf("%s: %s is %s from %s, want the preset's %s", why, ch.ID, got, s.CheckSources[ch.ID], want)
		}
		if modeRank[s.Mode(ch.ID)] < modeRank[want] {
			t.Errorf("%s: %s is below its preset: %s < %s", why, ch.ID, s.Mode(ch.ID), want)
		}
	}
}

// forge breaks the signature of check's record under key.
func forge(t *testing.T, m map[string]json.RawMessage, key, check string) {
	t.Helper()
	var recs map[string]map[string]any
	if err := json.Unmarshal(m[key], &recs); err != nil {
		t.Fatal(err)
	}
	recs[check]["sig"] = "forged" + fmt.Sprint(recs[check]["sig"])
	raw, _ := json.Marshal(recs)
	m[key] = raw
}

// Losing the measured evidence returns every check to its preset's mode, and
// below it in no case: a confirmed demotion lives in earned.json, and the
// file is writable by whatever runs as the developer.
func TestLosingTheMeasuredFileReturnsChecksToThePresetNeverBelow(t *testing.T) {
	cases := []struct {
		name string
		lose func(t *testing.T, dir string, m move)
	}{
		{"file removed", func(t *testing.T, dir string, _ move) {
			if err := os.Remove(filepath.Join(dir, earned.FileName)); err != nil {
				t.Fatal(err)
			}
		}},
		{"file unparseable", func(t *testing.T, dir string, _ move) {
			if err := os.WriteFile(filepath.Join(dir, earned.FileName), []byte(`{"version":2,"events":`), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"file emptied", func(t *testing.T, dir string, _ move) {
			if err := os.WriteFile(filepath.Join(dir, earned.FileName), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"record and events deleted", func(t *testing.T, dir string, mv move) {
			earnedFile(t, dir, func(m map[string]json.RawMessage) {
				dropCheck(t, m, mv.records, mv.check)
				dropCheck(t, m, "events", mv.check)
			})
		}},
		{"every event and the record deleted", func(t *testing.T, dir string, mv move) {
			earnedFile(t, dir, func(m map[string]json.RawMessage) {
				delete(m, "events")
				dropCheck(t, m, mv.records, mv.check)
			})
		}},
		{"signature of the record forged", func(t *testing.T, dir string, mv move) {
			earnedFile(t, dir, func(m map[string]json.RawMessage) {
				// A demotion needs its signed record, so its events are kept.
				forge(t, m, mv.records, mv.check)
			})
		}},
	}
	moves, dirs, resets := measuredDirs(t)
	for i, mv := range moves {
		for _, c := range cases {
			t.Run(mv.name+"/"+c.name, func(t *testing.T) {
				resets[i]()
				c.lose(t, dirs[i], mv)
				everyCheckAtItsPreset(t, dirs[i], mv.name+": "+c.name)
			})
		}
	}
}

// A check the developer pinned at enforce stays there whatever happens to
// earned.json: the measured layer never moves a pinned check.
func TestAPinnedCheckIsUnmovedByTheLossOfTheMeasuredFile(t *testing.T) {
	moves, dirs, resets := measuredDirs(t)
	for i, mv := range moves {
		dir := dirs[i]
		writeFile(t, dir, `{"version":1,"preset":"`+mv.preset+`","checks":{"`+mv.check+`":"enforce"}}`)
		for name, lose := range map[string]func(){
			"unparseable": func() {
				if err := os.WriteFile(filepath.Join(dir, earned.FileName), []byte("not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			"removed": func() {
				if err := os.Remove(filepath.Join(dir, earned.FileName)); err != nil {
					t.Fatal(err)
				}
			},
		} {
			resets[i]()
			lose()
			s := resolveEarned(t, dir, layers{})
			if s.Mode(mv.check) != Enforce || s.CheckSources[mv.check] != SourceFile {
				t.Fatalf("%s %s: pinned %s is %s from %s", mv.name, name, mv.check, s.Mode(mv.check), s.CheckSources[mv.check])
			}
		}
	}
}

// An unreadable earned.json says so: the resolver keeps the presets and
// leaves a note, so the loss is never silent.
func TestAnUnparseableMeasuredFileIsNamed(t *testing.T) {
	_, dirs, _ := measuredDirs(t)
	dir := dirs[0]
	if err := os.WriteFile(filepath.Join(dir, earned.FileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	notesName(t, resolveEarned(t, dir, layers{}), earned.FileName+" unreadable", "no check was moved by measurement")
}

// A demotion is bound to a per-check generation that its lift moves on, in
// the store the settings seals use, so an earlier copy of earned.json written
// back after the demotion it held was lifted does not bring that demotion
// back, however many of its marks are still in the window. The same copy is
// the demotion while it was never lifted.
func TestAnEarlierMeasuredFileWrittenBackDoesNotRestoreALiftedDemotion(t *testing.T) {
	dir, check := presetDir(t, "lockdown"), checkIn(t, "lockdown", Enforce)
	demoted(t, dir, check)
	path := filepath.Join(dir, earned.FileName)
	earlier, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if s := resolveEarned(t, dir, layers{}); s.Mode(check) != Monitor || s.CheckSources[check] != SourceMeasured {
		t.Fatalf("setup: the confirmed demotion gives %s from %s", s.Mode(check), s.CheckSources[check])
	}
	// Accepted interruptions dilute the marks below the demotion bar: the
	// demotion is lifted and the check enforces again.
	now := time.Now()
	for i := range 60 {
		if _, err := earned.Interrupted(dir, check, fmt.Sprintf("z-%d", i), now.AddDate(0, 0, -10), now, presetBase("enforce")); err != nil {
			t.Fatal(err)
		}
	}
	if s := resolveEarned(t, dir, layers{}); s.Mode(check) != Enforce {
		t.Fatalf("the diluted demotion was not lifted: %s", s.Mode(check))
	}
	if err := os.WriteFile(path, earlier, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := resolveEarned(t, dir, layers{}); s.Mode(check) != Enforce || s.CheckSources[check] != SourcePreset {
		t.Fatalf("the earlier file written back gives %s from %s: the lifted demotion lowered the check again", s.Mode(check), s.CheckSources[check])
	}
}

// A copy of earned.json taken while a demotion stood, and written back with
// nothing lifted since, is that demotion: the generation it was sealed for is
// still the current one.
func TestAMeasuredFileWrittenBackWhileItsDemotionStandsStillHolds(t *testing.T) {
	dir, check := presetDir(t, "lockdown"), checkIn(t, "lockdown", Enforce)
	demoted(t, dir, check)
	path := filepath.Join(dir, earned.FileName)
	copyOf, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, copyOf, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := resolveEarned(t, dir, layers{}); s.Mode(check) != Monitor || s.CheckSources[check] != SourceMeasured {
		t.Fatalf("a copy of a standing demotion gives %s from %s", s.Mode(check), s.CheckSources[check])
	}
}
