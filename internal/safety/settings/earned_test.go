package settings

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
)

// TestMain installs the test signer and keeps the seal generations (and
// anything else the OpenBox home holds) in a temporary home.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "settings-test-home-")
	if err != nil {
		panic(err)
	}
	os.Setenv(devconfig.EnvHome, home)
	restore := approvalsigtest.Use()
	code := m.Run()
	restore()
	os.RemoveAll(home)
	os.Exit(code)
}

// checkAt is a catalogue check whose `recommended` mode is mode.
func checkAt(t *testing.T, mode string) string {
	t.Helper()
	return checkIn(t, DefaultPreset, mode)
}

// checkIn is a catalogue check whose mode under preset is mode.
func checkIn(t *testing.T, preset, mode string) string {
	t.Helper()
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range cat.Checks {
		if cat.Default(ch.ID, preset) == mode {
			return ch.ID
		}
	}
	t.Fatalf("no check is %s in %s", mode, preset)
	return ""
}

// otherCheckAt is a check other than not whose `recommended` mode is mode.
func otherCheckAt(t *testing.T, mode, not string) string {
	t.Helper()
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range cat.Checks {
		if ch.ID != not && cat.Default(ch.ID, DefaultPreset) == mode {
			return ch.ID
		}
	}
	t.Fatalf("no second check is %s in %s", mode, DefaultPreset)
	return ""
}

// presetDir is a safety directory whose settings.json sets preset by hand.
// Recommended blocks nothing, so a demotion (an enforce check measured down
// to monitor) needs Lockdown; raising the preset needs no seal.
func presetDir(t *testing.T, preset string) string {
	t.Helper()
	dir := t.TempDir()
	if preset != DefaultPreset {
		writeFile(t, dir, `{"version":1,"preset":"`+preset+`"}`)
	}
	return dir
}

func presetBase(mode string) earned.Base { return func(string) string { return mode } }

// demoted gives check a confirmed demotion: six interruptions, all marked wrong.
func demoted(t *testing.T, dir, check string) {
	t.Helper()
	approvalsigtest.Confirmed(t, false)
	now := time.Now()
	for i := range 6 {
		id := fmt.Sprintf("d-%d", i)
		if _, err := earned.Interrupted(dir, check, id, now, now, presetBase("enforce")); err != nil {
			t.Fatal(err)
		}
		if _, err := earned.Mark(dir, check, id, now, now, presetBase("enforce")); err != nil {
			t.Fatal(err)
		}
	}
}

// accepted gives check n interruptions the developer let stand for ten days.
func accepted(t *testing.T, dir, check string, n int) {
	t.Helper()
	now := time.Now()
	for i := range n {
		if _, err := earned.Interrupted(dir, check, fmt.Sprintf("a-%d", i), now.AddDate(0, 0, -10), now, presetBase("monitor")); err != nil {
			t.Fatal(err)
		}
	}
}

func resolveEarned(t *testing.T, dir string, l layers) Settings {
	t.Helper()
	in := l.inputs(t)
	in.earned = earned.Load
	s, err := resolve(dir, in)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A confirmed, signed demotion moves an enforce check to monitor, and the
// resolution says so: the source is measured and the change is there to show.
func TestMeasuredDemotionMovesAnEnforceCheckAndSaysSo(t *testing.T) {
	dir, check := presetDir(t, "lockdown"), checkIn(t, "lockdown", Enforce)
	if got := resolveEarned(t, dir, layers{}).Mode(check); got != Enforce {
		t.Fatalf("an unmeasured check is %s", got)
	}
	demoted(t, dir, check)
	s := resolveEarned(t, dir, layers{})
	if s.Mode(check) != Monitor || s.CheckSources[check] != SourceMeasured {
		t.Fatalf("%s is %s from %s after a confirmed demotion", check, s.Mode(check), s.CheckSources[check])
	}
	if c := s.Measured[check]; c.Kind != earned.Demotion || c.Wrong != earned.MinWrong {
		t.Fatalf("the change is not shown: %+v", c)
	}
	for id := range s.Checks {
		if id != check && s.CheckSources[id] == SourceMeasured {
			t.Fatalf("%s moved too", id)
		}
	}
}

// A demotion that is unsigned, edited, or made when no key can verify it falls
// back to the preset: the resolver never lowers a check on an unproven word.
func TestAnUnsignedDemotionLeavesTheCheckAtItsPreset(t *testing.T) {
	check := checkIn(t, "lockdown", Enforce)
	setup := func() (string, earned.State) {
		dir := presetDir(t, "lockdown")
		demoted(t, dir, check)
		st, err := earned.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return dir, st
	}
	rewrite := func(dir string, st earned.State) {
		raw, _ := json.Marshal(st)
		if err := os.WriteFile(filepath.Join(dir, earned.FileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The record's signature removed.
	dir, st := setup()
	d := st.Demotions[check]
	d.Sig = ""
	st.Demotions[check] = d
	rewrite(dir, st)
	if s := resolveEarned(t, dir, layers{}); s.Mode(check) != Enforce || s.CheckSources[check] != SourcePreset {
		t.Fatalf("an unsigned demotion lowered %s to %s", check, s.Mode(check))
	}
	// The record edited after signing.
	dir, st = setup()
	d = st.Demotions[check]
	d.Answers = 6000
	st.Demotions[check] = d
	rewrite(dir, st)
	if s := resolveEarned(t, dir, layers{}); s.Mode(check) != Enforce {
		t.Fatalf("an edited demotion lowered %s to %s", check, s.Mode(check))
	}
	// The key unreachable.
	dir, _ = setup()
	defer approvalsigtest.Unavailable()()
	if s := resolveEarned(t, dir, layers{}); s.Mode(check) != Enforce {
		t.Fatalf("a demotion with no key lowered %s to %s", check, s.Mode(check))
	}
}

// settings.json, the environment and the locks win over a measured change.
func TestLocksAndTheFileWinOverMeasuredChange(t *testing.T) {
	check := checkIn(t, "lockdown", Enforce)
	setup := func() string {
		dir := presetDir(t, "lockdown")
		demoted(t, dir, check)
		return dir
	}
	managed := `{"safety":{"checks":{"` + check + `":"enforce"},"locked":["` + check + `"]}}`
	if s := resolveEarned(t, setup(), layers{managed: managed}); s.Mode(check) != Enforce || s.CheckSources[check] != SourceManaged {
		t.Fatalf("a managed lock lost: %s from %s", s.Mode(check), s.CheckSources[check])
	}
	if s := resolveEarned(t, setup(), layers{locks: []Lock{{Check: check, Mode: Enforce}}}); s.Mode(check) != Enforce || s.CheckSources[check] != SourceServerLock {
		t.Fatalf("a server lock lost: %s from %s", s.Mode(check), s.CheckSources[check])
	}
	if s := resolveEarned(t, setup(), layers{locks: []Lock{{Check: check, Mode: Monitor}}}); s.Mode(check) != Monitor {
		t.Fatalf("a monitor lock changed the mode to %s", s.Mode(check))
	}
	dir := setup()
	writeFile(t, dir, `{"version":1,"preset":"lockdown","checks":{"`+check+`":"enforce"}}`)
	if s := resolveEarned(t, dir, layers{}); s.Mode(check) != Enforce || s.CheckSources[check] != SourceFile {
		t.Fatalf("the file's choice was moved: %s from %s", s.Mode(check), s.CheckSources[check])
	}
	if s := resolveEarned(t, setup(), layers{env: map[string]string{"OPENBOX_SAFETY_MODE_" + upper(check): Enforce}}); s.Mode(check) != Enforce {
		t.Fatalf("the environment lost: %s", s.Mode(check))
	}
}

// earned:false in settings.json pins every check to its preset's mode.
func TestEarnedFalsePinsEveryCheckToItsPresetMode(t *testing.T) {
	dir, check := presetDir(t, "lockdown"), checkIn(t, "lockdown", Enforce)
	demoted(t, dir, check)
	writeSealed(t, dir, `{"version":1,"preset":"lockdown","earned":false}`)
	s := resolveEarned(t, dir, layers{})
	if s.Mode(check) != Enforce || s.CheckSources[check] != SourcePreset || len(s.Measured) != 0 || !s.EarnedOff {
		t.Fatalf("a pinned install moved %s to %s from %s", check, s.Mode(check), s.CheckSources[check])
	}
}

// earned is a sealed switch: earned:false written by hand is ignored, and the
// measured layer keeps applying.
func TestEarnedFalseByHandIsIgnored(t *testing.T) {
	dir, check := presetDir(t, "lockdown"), checkIn(t, "lockdown", Enforce)
	demoted(t, dir, check)
	writeFile(t, dir, `{"version":1,"preset":"lockdown","earned":false}`)
	s := resolveEarned(t, dir, layers{})
	if s.EarnedOff || s.Mode(check) != Monitor || s.CheckSources[check] != SourceMeasured {
		t.Fatalf("hand-written earned:false: %s is %s from %s (earned off %v)", check, s.Mode(check), s.CheckSources[check], s.EarnedOff)
	}
	notesName(t, s, "earned=false ignored", "openbox safety set earned off")
}

// The measured layer never raises a check: every check at Warn under
// Recommended stays at Warn, and an optional pack stays off, with a promotion-worthy history (250 interruptions
// left unmarked past the acceptance week, none marked wrong), in Personal and
// in Cloud mode.
func TestMeasuredHistoryNeverRaisesAWarnCheck(t *testing.T) {
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, ch := range cat.Checks {
		accepted(t, dir, ch.ID, 250)
	}
	for name, l := range map[string]layers{"personal": {standalone: true}, "cloud": {}} {
		t.Run(name, func(t *testing.T) {
			s := resolveEarned(t, dir, l)
			if s.Preset != DefaultPreset {
				t.Fatalf("preset %s, want %s", s.Preset, DefaultPreset)
			}
			for _, ch := range cat.Checks {
				want := Monitor
				if slices.Contains(builtin.Optional, ch.ID) {
					want = Off
				} else if name == "personal" && ch.ID == builtin.CheckClearHarm {
					want = Enforce
				}
				if s.Mode(ch.ID) != want || s.CheckSources[ch.ID] != SourcePreset || s.Measured[ch.ID].Kind != "" {
					t.Errorf("%s is %s from %s (measured %+v)", ch.ID, s.Mode(ch.ID), s.CheckSources[ch.ID], s.Measured[ch.ID])
				}
			}
		})
	}
}

// The recording path end to end through the resolver: interruptions recorded
// per rule, five confirmed marks demote, and a mark that would demote says so
// before anything is written.
func TestRecordedInterruptionsAndMarksMoveTheOwningCheck(t *testing.T) {
	dir := presetDir(t, "lockdown")
	const check = "secret_in_tool_call"
	const rule = check + "/github_token"
	now := time.Now()
	for i := range 7 {
		if _, err := RecordInterruption(dir, rule, fmt.Sprintf("r-%d", i), now, now); err != nil {
			t.Fatal(err)
		}
	}
	if c, err := RecordInterruption(dir, "openbox.no/such-rule", "x", now, now); c != nil || err != nil {
		t.Fatalf("an unknown rule was measured: %+v %v", c, err)
	}
	// Every mark is confirmed (it is a lasting answer); the step-back is not.
	t.Cleanup(approvalsig.SetConfirmer(func(kind, summary string) error {
		if kind == "earned.wrong" {
			return nil
		}
		return &approvalsig.NeedsConfirmation{Kind: kind, Summary: summary}
	}))
	for i := range 4 {
		if res, err := MarkWrong(dir, rule, fmt.Sprintf("r-%d", i), now, now); err != nil || len(res.Changes) != 0 {
			t.Fatalf("mark %d: %+v %v", i, res, err)
		}
	}
	if got, would, _ := WouldDemote(dir, rule, "r-4", now, now); got != check || !would {
		t.Fatalf("the fifth mark does not say it would demote %s: %v", check, would)
	}
	if res, _ := MarkWrong(dir, rule, "r-4", now, now); len(res.Changes) != 0 {
		t.Fatalf("an unconfirmed mark demoted: %+v", res.Changes)
	}
	approvalsigtest.Confirmed(t, false)
	res, err := MarkWrong(dir, rule, "r-5", now, now)
	if err != nil || len(res.Changes) != 1 || res.Changes[0].Check != check || res.Changes[0].Kind != earned.Demotion {
		t.Fatalf("the confirmed mark: %+v %v", res, err)
	}
	if s, _ := Resolve(dir); s.Mode(check) != Monitor || s.CheckSources[check] != SourceMeasured {
		t.Fatalf("%s resolves to %s from %s", check, s.Mode(check), s.CheckSources[check])
	}
	// A pinned check is counted and never moved.
	other := t.TempDir()
	writeFile(t, other, `{"version":1,"checks":{"`+check+`":"enforce"}}`)
	for i := range 8 {
		id := fmt.Sprintf("q-%d", i)
		RecordInterruption(other, rule, id, now, now)
		if res, _ := MarkWrong(other, rule, id, now, now); len(res.Changes) != 0 {
			t.Fatalf("a pinned check moved: %+v", res.Changes)
		}
	}
	if st, _ := earned.Load(other); st.Tally(check, now, true).Wrong != 8 {
		t.Fatalf("the pinned check's marks were not kept: %+v", st)
	}
}

func upper(check string) string {
	out := []byte(check)
	for i, c := range out {
		switch {
		case c >= 'a' && c <= 'z':
			out[i] = c - 32
		case c == '.' || c == '-':
			out[i] = '_'
		}
	}
	return string(out)
}
