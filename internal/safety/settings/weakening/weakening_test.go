package weakening

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestMain(m *testing.M) { approvalsigtest.Main(m) }

func body(t *testing.T, f Fields) []byte {
	t.Helper()
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The reseal rule allows exactly a stricter value of the same key in the
// same file under the same epoch at a later generation.
func TestResealRuleAllowsOnlyAStricterValueForward(t *testing.T) {
	old := Fields{Scope: "/h/settings.json", Key: "checks.x", Value: "off", Epoch: strings.Repeat("a", 32), Gen: 3}
	ok := old
	ok.Value, ok.Gen = "monitor", 4
	if err := resealRule(body(t, old), body(t, ok)); err != nil {
		t.Fatalf("off to monitor forward: %v", err)
	}
	bad := map[string]func(*Fields){
		"same value":    func(f *Fields) { f.Value = "off" },
		"looser value":  func(f *Fields) { f.Key, f.Value = "preset", "relaxed" },
		"other key":     func(f *Fields) { f.Key = "checks.y" },
		"other file":    func(f *Fields) { f.Scope = "/other/settings.json" },
		"other epoch":   func(f *Fields) { f.Epoch = strings.Repeat("b", 32) },
		"same gen":      func(f *Fields) { f.Gen = 3 },
		"earlier gen":   func(f *Fields) { f.Gen = 2 },
		"unknown value": func(f *Fields) { f.Value = "sometimes" },
	}
	for name, mutate := range bad {
		n := ok
		mutate(&n)
		if name == "looser value" {
			o := old
			o.Key, o.Value = "preset", "recommended"
			if resealRule(body(t, o), body(t, n)) == nil {
				t.Errorf("%s was allowed", name)
			}
			continue
		}
		if resealRule(body(t, old), body(t, n)) == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	if resealRule(body(t, old), []byte(`{"scope":"x","key":"checks.x","value":"monitor","epoch":"e","gen":4,"extra":1}`)) == nil {
		t.Error("a body with an unknown field was allowed")
	}
}

// approvalsig's in-process Reseal applies the registered rule.
func TestApprovalsigResealUsesTheRule(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	old := Fields{Scope: "/h/settings.json", Key: "checks.x", Value: "off", Epoch: strings.Repeat("a", 32), Gen: 1}
	sig, err := approvalsig.SealConfirmed(Kind, old, "test")
	if err != nil {
		t.Fatal(err)
	}
	n := old
	n.Value, n.Gen = "monitor", 2
	if _, err := approvalsig.Reseal(Kind, old, sig, n); err != nil {
		t.Fatalf("stricter reseal: %v", err)
	}
	n.Value = "off"
	if _, err := approvalsig.Reseal(Kind, old, sig, n); !errors.Is(err, approvalsig.ErrResealRefused) {
		t.Fatalf("same-value reseal = %v, want refused", err)
	}
}

func TestDescribeReadsTheRecord(t *testing.T) {
	msg, err := approvalsig.Message(Kind, Fields{Scope: "/h/dev.json", Key: "secret_detection", Value: "false", Epoch: strings.Repeat("a", 32), Gen: 1})
	if err != nil {
		t.Fatal(err)
	}
	got, err := approvalsig.Describe(msg)
	if err != nil || !strings.Contains(got, "Turn local secret detection off") || !strings.Contains(got, "/h/dev.json") {
		t.Fatalf("Describe = %q, %v", got, err)
	}
	for key, want := range map[string]string{"checks.x": "Turn check x off", "preset": "Lower the safety preset to off"} {
		if s := Summary(key, "off"); s != want {
			t.Errorf("Summary(%s) = %q", key, s)
		}
	}
}

func TestDocAdvanceIsMonotonicAndBounded(t *testing.T) {
	d := Doc{}
	if err := d.Advance("/a", []string{"k", "k"}); err != nil {
		t.Fatal(err)
	}
	e := d["/a"].Epoch
	if len(e) != 32 || d["/a"].Gens["k"] != 2 {
		t.Fatalf("after two advances: %+v", d)
	}
	if err := d.Advance("/a", nil); err != nil || d["/a"].Epoch != e {
		t.Fatalf("an advance changed the epoch: %+v %v", d, err)
	}
	if err := d.Check(); err != nil {
		t.Fatal(err)
	}
	big := Doc{}
	for i := 0; i < maxScopes; i++ {
		if err := big.Advance(filepath.Join("/s", string(rune('a'+i%26)), strings.Repeat("x", i)), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := big.Advance("/one-more", nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("past the scope bound = %v", err)
	}
	if _, err := DecodeDoc([]byte(`{"/a":{"epoch":"short"}}`)); err == nil {
		t.Fatal("a doc with a malformed epoch decoded")
	}
}

// A file store survives a process (it is a file) and starts empty.
func TestFileStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	s := FileStore{Path: func() (string, error) { return path, nil }}
	if d, err := s.Read(); err != nil || len(d) != 0 {
		t.Fatalf("empty store: %v %v", d, err)
	}
	if _, err := s.Advance("/a", []string{"k"}); err != nil {
		t.Fatal(err)
	}
	d, err := s.Read()
	if err != nil || d["/a"].Gens["k"] != 1 {
		t.Fatalf("after advance: %+v %v", d, err)
	}
}
