package rulechoice

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

var reminder = Setting{Mode: "reminder", Moment: "first_change"}
var all = Setting{Mode: "enforcement", Scope: "all"}
var limited = Setting{Mode: "enforcement", Scope: "changes", Commands: []string{"git push"}}

func TestProposalFromClass(t *testing.T) {
	for _, tc := range []struct {
		class    string
		prefixes []string
		want     Setting
	}{
		{"workflow", nil, Setting{Mode: "reminder", Moment: "every_prompt"}},
		{"action", []string{"gh pr create"}, Setting{Mode: "enforcement", Scope: "all", Commands: []string{"gh pr create"}}},
		{"unclear", nil, all}, {"", nil, Setting{}}, {"bogus", nil, Setting{}},
	} {
		if got := ProposalFromClass(tc.class, tc.prefixes); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: %+v", tc.class, got)
		}
	}
}

func fixture(t *testing.T) (string, Choice) {
	t.Helper()
	home := t.TempDir()
	t.Cleanup(approvalsigtest.Use())
	t.Cleanup(weakening.SetStore(weakening.FileStore{Path: func() (string, error) { return filepath.Join(home, weakening.FileName), nil }}))
	return home, Choice{Source: "/project/rules.yaml", Rule: "repo:rule", TextHash: ruleclass.TextHash("rule wording"), Setting: reminder, ChosenAt: time.Now().UTC()}
}
func TestChoiceRoundTrip(t *testing.T) {
	h, c := fixture(t)
	approvalsigtest.Confirmed(t, false)
	second := c
	second.Rule = "user:second"
	second.Setting = limited
	for _, x := range []Choice{c, second} {
		if err := Put(t.Context(), h, x); err != nil {
			t.Fatal(err)
		}
	}
	s := Load(h)
	for _, x := range []Choice{c, second} {
		got, ok := s.Lookup(x.Source, x.Rule)
		if !ok || !reflect.DeepEqual(got, x) {
			t.Fatalf("lookup %v = %+v, %v", x.Rule, got, ok)
		}
	}
}

func TestDamagedChoicePreservesUntouchedProposal(t *testing.T) {
	h, c := fixture(t)
	approvalsigtest.Confirmed(t, false)
	if err := Put(t.Context(), h, c); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h, FileName), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	s := Load(h)
	if e := s.Resolve(c.Source, c.Rule, c.TextHash, reminder); e.Mode != "enforcement" || !e.Reconfirm {
		t.Fatal(e)
	}
	if e := s.Resolve(c.Source, "repo:untouched", c.TextHash, reminder); e.From != "proposal" || e.Reconfirm || e.Mode != "reminder" {
		t.Fatal(e)
	}
}

func TestCurrentSealBindsEveryChoiceField(t *testing.T) {
	h, c := fixture(t)
	approvalsigtest.Confirmed(t, false)
	c.Setting = all
	if err := Put(t.Context(), h, c); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(h, FileName)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	altered := bytes.Replace(raw, []byte(`"scope": "all"`), []byte(`"scope": "changes"`), 1)
	if bytes.Equal(raw, altered) {
		t.Fatal("test did not change a field")
	}
	if err = os.WriteFile(p, altered, 0600); err != nil {
		t.Fatal(err)
	}
	if e := Load(h).Resolve(c.Source, c.Rule, c.TextHash, reminder); e.Mode != "enforcement" || e.Scope != "all" || !e.Reconfirm {
		t.Fatal(e)
	}
}

func TestConfirmedResetBindsSuggestion(t *testing.T) {
	h, c := fixture(t)
	approvalsigtest.Confirmed(t, false)
	if err := Reset(t.Context(), h, c.Source, c.Rule, c.TextHash, all); err != nil {
		t.Fatal(err)
	}
	if e := Load(h).Resolve(c.Source, c.Rule, c.TextHash, reminder); e.Mode != "enforcement" || !e.Reconfirm {
		t.Fatal(e)
	}
	p := filepath.Join(h, FileName)
	before, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	approvalsigtest.Confirmed(t, true)
	if err := Reset(t.Context(), h, c.Source, c.Rule, c.TextHash, reminder); !errors.Is(err, approvalsigtest.ErrDeclined) {
		t.Fatal(err)
	}
	after, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("decline changed choice", err)
	}
	if e := Load(h).Resolve(c.Source, c.Rule, c.TextHash, all); e.From != "proposal" || e.Reconfirm {
		t.Fatal(e)
	}
}
func TestResolveChoiceWins(t *testing.T) {
	_, c := fixture(t)
	got := Resolve(&c, c.TextHash, limited)
	if got.From != "choice" || !reflect.DeepEqual(got.Setting, reminder) {
		t.Fatal(got)
	}
}
func TestResolveTextChangedFallsBack(t *testing.T) {
	_, c := fixture(t)
	got := Resolve(&c, "changed", all)
	if got.From != "proposal" || !reflect.DeepEqual(got.Setting, all) || !got.Reconfirm {
		t.Fatal(got)
	}
	c.Setting = limited
	got = Resolve(&c, "changed", reminder)
	if !got.Reconfirm || !reflect.DeepEqual(got.Setting, all) {
		t.Fatal(got)
	}
}
func TestResolveNoChoice(t *testing.T) {
	if Resolve(nil, "", reminder).From != "proposal" || Resolve(nil, "", Setting{}).From != "none" {
		t.Fatal("wrong proposal source")
	}
}
func TestInvalidSettingsResolveAsAbsent(t *testing.T) {
	_, c := fixture(t)
	for _, s := range []Setting{{Mode: "reminder", Moment: "every_prompt", Scope: "all"}, {Mode: "enforcement", Scope: "changes", Moment: "first_change"}, {Mode: "no"}, {Mode: "reminder", Moment: "command"}, {Mode: "enforcement", Scope: "all", Commands: []string{"a", "b", "c", "d", "e"}}, {Mode: "reminder", Moment: "every_prompt", Commands: []string{"c"}}} {
		c.Setting = s
		if Valid(s) || Resolve(&c, c.TextHash, all).From == "choice" {
			t.Fatal(s)
		}
	}
}
func TestDamagedFileIsEmptyAndNotOverwritten(t *testing.T) {
	h, c := fixture(t)
	approvalsigtest.Confirmed(t, false)
	for _, bad := range []string{`{"version":99}`, "not json"} {
		p := filepath.Join(h, FileName)
		if err := os.WriteFile(p, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, ok := Load(h).Lookup(c.Source, c.Rule); ok || Put(t.Context(), h, c) == nil {
			t.Fatal("accepted damaged store")
		}
		raw, err := os.ReadFile(p)
		if err != nil || string(raw) != bad {
			t.Fatal("changed damaged store")
		}
	}
}
func TestChoiceSurvivesPromptVersion(t *testing.T) {
	h, c := fixture(t)
	approvalsigtest.Confirmed(t, false)
	if err := Put(t.Context(), h, c); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Setting{reminder, all} {
		if got := Load(h).Resolve(c.Source, c.Rule, c.TextHash, p); got.From != "choice" {
			t.Fatal(got)
		}
	}
}

func TestResetWithoutCompiledSuggestion(t *testing.T) {
	h, c := fixture(t)
	approvalsigtest.Confirmed(t, false)
	c.Setting = Setting{}
	if err := Put(t.Context(), h, c); err == nil {
		t.Fatal("accepted an empty explicit choice")
	}
	if err := Reset(t.Context(), h, c.Source, c.Rule, c.TextHash, Setting{}); err != nil {
		t.Fatal(err)
	}
	s := Load(h)
	if e := s.Resolve(c.Source, c.Rule, c.TextHash, Setting{}); e.From != "none" || e.Reconfirm {
		t.Fatal(e)
	}
	if e := s.Resolve(c.Source, c.Rule, c.TextHash, reminder); e.Mode != "enforcement" || !e.Reconfirm {
		t.Fatal(e)
	}
}
func TestConfirmedChoiceAndReset(t *testing.T) {
	h, c := fixture(t)
	ctx := t.Context()
	if err := Put(ctx, h, c); !errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		t.Fatalf("no confirmation: %v", err)
	}
	approvalsigtest.Confirmed(t, false)
	if err := Put(ctx, h, c); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(h, FileName)
	older, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	c.Setting = all
	if err := Put(ctx, h, c); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{older, bytes.ReplaceAll(older, []byte("first_change"), []byte("every_prompt")), []byte("bad"), nil} {
		if bad == nil {
			err = os.Remove(p)
		} else {
			err = os.WriteFile(p, bad, 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := Load(h).Resolve(c.Source, c.Rule, c.TextHash, reminder); got.Mode != "enforcement" || got.Scope != "all" {
			t.Fatalf("damaged, stale or deleted: %+v", got)
		}
	}
	restore := approvalsig.SetConfirmer(nil)
	err = Reset(ctx, h, c.Source, c.Rule, c.TextHash, reminder)
	restore()
	if !errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		t.Fatalf("reset without confirm: %v", err)
	}
	if err = Reset(ctx, h, c.Source, c.Rule, c.TextHash, reminder); err != nil {
		t.Fatal(err)
	}
	if got := Load(h).Resolve(c.Source, c.Rule, c.TextHash, reminder); got.From != "proposal" || got.Mode != "reminder" {
		t.Fatal(got)
	}
}

func TestMoreThanOneScopeOfAuthenticatedChoices(t *testing.T) {
	home, c := fixture(t)
	approvalsigtest.Confirmed(t, false)
	choices := make([]Choice, 260)
	for i := range choices {
		item := c
		item.Source = filepath.Join(home, fmt.Sprintf("repo-%02d", i%17), "rules.yaml")
		item.Rule = fmt.Sprintf("repo:rule-%d", i)
		item.Setting = all
		choices[i] = item
		if err := Put(t.Context(), home, item); err != nil {
			t.Fatalf("choice %d: %v", i+1, err)
		}
	}
	snapshot := Load(home)
	for _, item := range choices {
		if got, ok := snapshot.Lookup(item.Source, item.Rule); !ok || got.Setting.Mode != "enforcement" {
			t.Fatalf("missing %s", item.Rule)
		}
	}
	last := choices[len(choices)-1]
	path := filepath.Join(home, FileName)
	older, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = Reset(t.Context(), home, last.Source, last.Rule, last.TextHash, reminder); err != nil {
		t.Fatal(err)
	}
	if got := Load(home).Resolve(last.Source, last.Rule, last.TextHash, reminder); got.From != "proposal" || got.Reconfirm {
		t.Fatalf("reset: %+v", got)
	}
	for _, damage := range []string{"restore", "corrupt", "remove"} {
		switch damage {
		case "restore":
			err = os.WriteFile(path, older, 0600)
		case "corrupt":
			err = os.WriteFile(path, []byte("{"), 0600)
		case "remove":
			err = os.Remove(path)
		}
		if err != nil {
			t.Fatal(err)
		}
		s := Load(home)
		if got := s.Resolve(last.Source, last.Rule, last.TextHash, reminder); !got.Reconfirm || got.Mode != "enforcement" {
			t.Fatalf("%s overflow = %+v", damage, got)
		}
		first := choices[0]
		if got := s.Resolve(first.Source, first.Rule, first.TextHash, reminder); got.Mode != "enforcement" {
			t.Fatalf("%s legacy = %+v", damage, got)
		}
		if got := s.Resolve(last.Source, "repo:never-chosen", last.TextHash, reminder); got.Mode != "reminder" || got.Reconfirm {
			t.Fatalf("%s untouched = %+v", damage, got)
		}
	}
}

type countedScopeReader struct {
	weakening.FileStore
	reads  map[string]int
	broken string
}

func (s *countedScopeReader) ReadScope(scope string) (weakening.Generations, error) {
	s.reads[scope]++
	if scope == s.broken {
		return weakening.Generations{}, errors.New("protected scope unavailable")
	}
	doc, err := s.Read()
	return doc[scope], err
}

// The generation backend never evicts keys, even when unrelated consumers
// have used every remaining scope. An existing key can still be updated.
func TestChoiceOverflowExhaustionAndReadIsolation(t *testing.T) {
	home, c := fixture(t)
	approvalsigtest.Confirmed(t, false)
	store := &countedScopeReader{FileStore: weakening.FileStore{Path: func() (string, error) { return filepath.Join(home, weakening.FileName), nil }}, reads: map[string]int{}}
	t.Cleanup(weakening.SetStore(store))
	c.Setting = all
	if err := Put(t.Context(), home, c); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, FileName)
	var keys []string
	for i := 1; i < primaryKeys; i++ {
		keys = append(keys, fmt.Sprintf("existing-%d", i))
	}
	if _, err := weakening.AdvanceScope(path, keys); err != nil {
		t.Fatal(err)
	}
	other := c
	other.Rule = "repo:overflow"
	if err := Put(t.Context(), home, other); err != nil {
		t.Fatal(err)
	}
	primary, err := weakening.ReadScope(path)
	if err != nil {
		t.Fatal(err)
	}
	bucket, _ := overflowIndex(primary, key(other.Source, other.Rule))
	store.broken = overflowScope(path, bucket)
	clear(store.reads)
	snap := Load(home)
	if got := snap.Resolve(c.Source, c.Rule, c.TextHash, reminder); got.From != "choice" {
		t.Fatal(got)
	}
	for i := 0; i < 3; i++ {
		if got := snap.Resolve(other.Source, other.Rule, other.TextHash, reminder); !got.Reconfirm || got.Mode != "enforcement" {
			t.Fatal(got)
		}
	}
	if len(store.reads) != 2 || store.reads[path] != 1 || store.reads[store.broken] != 1 {
		t.Fatalf("scope reads: %v", store.reads)
	}
	store.broken = ""
	for i := 2; i < 64; i++ {
		if _, err := weakening.AdvanceScope(fmt.Sprintf("unrelated-scope-%d", i), nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; ; i++ {
		other.Rule = fmt.Sprintf("repo:new-%d", i)
		index, _ := overflowIndex(primary, key(other.Source, other.Rule))
		if index != bucket {
			break
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = Put(t.Context(), home, other); err == nil {
		t.Fatal("overflow wrote after the backend reached its scope limit")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed write changed choices", err)
	}
	if err = Reset(t.Context(), home, c.Source, c.Rule, c.TextHash, reminder); err != nil {
		t.Fatal(err)
	}
	if got := Load(home).Resolve(c.Source, c.Rule, c.TextHash, reminder); got.From != "proposal" || got.Reconfirm {
		t.Fatal(got)
	}
}
