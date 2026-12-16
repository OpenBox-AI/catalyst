package proxy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

const plantedKey = "AKIAZ7QX3M5T2K9PLW4R"

var monitorOn = Switches{Enabled: true}

func newSecretCheck(t testing.TB) (*SecretCheck, *int) {
	t.Helper()
	useDeviceKey(t, testKeyHex)
	passes := new(int)
	return &SecretCheck{
		Sessions:    NewStore(MaxSessions, MaxDigests),
		Detect:      func(s string) []secrets.Hit { *passes++; return secrets.Detect(s) },
		Fingerprint: store.Fingerprint,
		Now:         func() time.Time { return time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC) },
	}, passes
}

func userMsg(text string) Message {
	return Message{Digest: Digest([]byte("u:" + text)), Role: "user", Parts: []Part{{Kind: KindUserText, Text: text}}}
}

func delta(ms ...Message) Delta {
	d := Delta{New: ms}
	for _, m := range ms {
		d.Digests = append(d.Digests, m.Digest)
	}
	return d
}

func rc(sw Switches) RequestContext {
	return RequestContext{Provider: "claude-code", RequestID: "0123456789abcdef", Switches: sw}
}

func TestSecretMonitor_UserTextWatched(t *testing.T) {
	c, _ := newSecretCheck(t)
	recs, dec := c.Check("sess-1", delta(userMsg("deploy with "+plantedKey+" please")), rc(monitorOn))
	if dec.Hold || len(recs) != 1 {
		t.Fatalf("records %d hold %v", len(recs), dec.Hold)
	}
	r := recs[0]
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	s := r.Safety
	if s["rule_id"] != "secret_in_prompt" || s["checkpoint"] != "ai_request" || s["outcome"] != "watched" ||
		s["source"] != "proxy" || s["mode"] != "monitor" || r.Provider != "claude-code" || r.SessionRef != "sess-1" {
		t.Fatalf("record = %+v", r)
	}
	if recs, _ := c.Check("sess-1", delta(userMsg("nothing secret here")), rc(monitorOn)); len(recs) != 0 {
		t.Fatalf("a clean message recorded %d", len(recs))
	}
}

func TestSecretMonitor_ToolResultWatched(t *testing.T) {
	c, _ := newSecretCheck(t)
	m := Message{Digest: "d1", Role: "user", Parts: []Part{{Kind: KindToolResult, Text: "aws_access_key_id = " + plantedKey, ToolName: "Read", ToolUseID: "toolu_1"}}}
	recs, dec := c.Check("sess-1", delta(m), rc(Switches{Enabled: true, SecretEnforce: true}))
	if len(recs) != 1 || dec.Hold {
		t.Fatalf("records %d hold %v (a tool result is never held)", len(recs), dec.Hold)
	}
	s := recs[0].Safety
	if s["rule_id"] != "secret_in_tool_result" || s["checkpoint"] != "tool_result" || s["tool"] != "Read" || s["outcome"] != "watched" {
		t.Fatalf("record = %+v", s)
	}
}

func TestSecretMonitor_FindingHasNoMatchText(t *testing.T) {
	c, _ := newSecretCheck(t)
	long := strings.Repeat("filler ", 8000) + plantedKey
	recs, _ := c.Check("sess-1", delta(userMsg("key "+plantedKey), userMsg(long)), rc(monitorOn))
	if len(recs) == 0 {
		t.Fatal("no records")
	}
	b, _ := json.Marshal(recs)
	if strings.Contains(string(b), plantedKey) || strings.Contains(string(b), "AKIAZ7QX") {
		t.Fatalf("a record carries match text: %s", b)
	}
}

func TestSecretMonitor_DedupeKeyEqualsHookKey(t *testing.T) {
	v := loadRefVectors(t).Vectors[0] // the claude-code carrier vector
	c, _ := newSecretCheck(t)
	ref, hookless := SessionRef(v.Provider, carrier(v.Headers), Parsed{})
	if hookless || ref != v.SessionRef {
		t.Fatalf("ref %q", ref)
	}
	prompt := "use " + plantedKey + " for the deploy"
	recs, _ := c.Check(ref, delta(userMsg(prompt)), rc(monitorOn))
	if len(recs) != 1 {
		t.Fatalf("records = %d", len(recs))
	}
	// The hook's prompt check on the same text, fingerprinted with the same
	// device key, gives the same (session_ref, rule, fingerprint) key.
	hook := (&secrets.PromptCheck{Fingerprint: check.Fingerprinter(store.Fingerprint)}).Evaluate(context.Background(), check.Input{Prompt: prompt})
	if len(hook) != 1 || hook[0].Fingerprint == "" {
		t.Fatalf("hook results = %+v", hook)
	}
	if want := store.DedupeKey(v.SessionRef, hook[0].Check, hook[0].Fingerprint); recs[0].DedupeKey != want {
		t.Fatalf("dedupe_key %s, hook key %s", recs[0].DedupeKey, want)
	}
	if recs[0].Safety["fingerprint"] != hook[0].Fingerprint || recs[0].Safety["key_id"] != hook[0].KeyID {
		t.Fatal("fingerprint and key_id must equal the hook's")
	}
}

func TestSecretMonitor_RepeatSuppressedInSession(t *testing.T) {
	c, _ := newSecretCheck(t)
	if recs, _ := c.Check("sess-1", delta(userMsg("first "+plantedKey)), rc(monitorOn)); len(recs) != 1 {
		t.Fatal("first sighting must be recorded")
	}
	if recs, _ := c.Check("sess-1", delta(userMsg("again "+plantedKey)), rc(monitorOn)); len(recs) != 0 {
		t.Fatalf("the same secret in the same session recorded %d more", len(recs))
	}
	if recs, _ := c.Check("sess-2", delta(userMsg("again "+plantedKey)), rc(monitorOn)); len(recs) != 1 {
		t.Fatal("another session records its own")
	}
}

func TestSecretMonitor_OneDetectionPassPerMessage(t *testing.T) {
	c, passes := newSecretCheck(t)
	m := userMsg("token " + plantedKey)
	for i := 0; i < 3; i++ {
		c.Check("sess-1", delta(m), rc(monitorOn))
	}
	if *passes != 1 {
		t.Fatalf("detection passes = %d, want 1", *passes)
	}
	long := userMsg(strings.Repeat("x", 50<<10))
	*passes = 0
	recs, _ := c.Check("sess-1", delta(long), rc(monitorOn))
	if *passes != 2 || len(recs) != 0 {
		t.Fatalf("a long part is scanned head and tail once each: passes %d", *passes)
	}
	tail := userMsg(strings.Repeat("y", 50<<10) + " " + plantedKey)
	recs, _ = c.Check("sess-tail", delta(tail), rc(monitorOn))
	if len(recs) != 1 || recs[0].Safety["truncated"] != true {
		t.Fatalf("a key in the tail window is found and marked truncated: %+v", recs)
	}
}

func TestSecretEnforce_OffByDefault(t *testing.T) {
	c, _ := newSecretCheck(t)
	_, dec := c.Check("sess-1", delta(userMsg("k "+plantedKey)), rc(Switches{Enabled: true}))
	if dec.Hold || dec.Reason != "" {
		t.Fatalf("decision %+v with the switch off", dec)
	}
}

func TestSecretEnforce_DecidesHoldWithRewindText(t *testing.T) {
	c, _ := newSecretCheck(t)
	recs, dec := c.Check("sess-1", delta(userMsg("k "+plantedKey)), rc(Switches{Enabled: true, SecretEnforce: true}))
	if !dec.Hold || len(recs) != 1 || recs[0].Safety["outcome"] != "watched" {
		t.Fatalf("decision %+v records %+v", dec, recs)
	}
	for _, want := range []string{"held on\nyour Mac", "a new message carries a secret (", "Nothing was sent to the AI provider",
		"rewind past it (Esc Esc or /rewind)", "/clear", "Secret in model request to Warn in Settings → Safety Checks (openbox safety set proxy_secret_hold monitor)"} {
		if !strings.Contains(dec.Reason, want) {
			t.Fatalf("reason lacks %q:\n%s", want, dec.Reason)
		}
	}
}

func TestSecretEnforce_RetryOfHeldMessageHeldAgain(t *testing.T) {
	c, _ := newSecretCheck(t)
	sw := Switches{Enabled: true, SecretEnforce: true}
	held := userMsg("k " + plantedKey)
	_, first := c.Check("sess-1", delta(held), rc(sw))
	// The retry carries the held message as history plus a new turn.
	retry := Delta{New: []Message{userMsg("please continue")}, Digests: []string{held.Digest, userMsg("please continue").Digest}}
	_, again := c.Check("sess-1", retry, rc(sw))
	if !first.Hold || !again.Hold || again.Reason != first.Reason {
		t.Fatalf("first %+v again %+v", first, again)
	}
}

func TestSecretEnforce_RewoundRequestForwards(t *testing.T) {
	c, _ := newSecretCheck(t)
	sw := Switches{Enabled: true, SecretEnforce: true}
	c.Check("sess-1", delta(userMsg("k "+plantedKey)), rc(sw))
	_, dec := c.Check("sess-1", delta(userMsg("a different question")), rc(sw))
	if dec.Hold {
		t.Fatal("a request without the held message forwards")
	}
}

func TestSecretSwitch_ModeOffSkipsCheck(t *testing.T) {
	c, passes := newSecretCheck(t)
	sw := Switches{Enabled: true, Modes: map[string]string{CheckSecretInPrompt: "off"}}
	recs, _ := c.Check("sess-1", delta(userMsg("k "+plantedKey)), rc(sw))
	if len(recs) != 0 || *passes != 0 {
		t.Fatalf("an off check recorded %d after %d passes", len(recs), *passes)
	}
}

func TestSecretSwitch_SwitchOffNeverHolds(t *testing.T) {
	c, _ := newSecretCheck(t)
	c.Check("sess-1", delta(userMsg("k "+plantedKey)), rc(Switches{Enabled: true, SecretEnforce: true}))
	retry := Delta{Digests: []string{userMsg("k " + plantedKey).Digest}}
	if _, dec := c.Check("sess-1", retry, rc(Switches{Enabled: true})); dec.Hold {
		t.Fatal("turning the switch off releases every hold")
	}
	// A secret watched while the switch was off is not held once it is on.
	c.Check("sess-2", delta(userMsg("w "+plantedKey)), rc(Switches{Enabled: true}))
	if _, dec := c.Check("sess-2", delta(userMsg("x "+plantedKey)), rc(Switches{Enabled: true, SecretEnforce: true})); dec.Hold {
		t.Fatal("an already watched secret is not held")
	}
}

// The record constants follow the shipped catalogue (byte-identical to the
// plan's fixture), read as data: the relay never imports the catalogue.
func TestSecretRecord_MatchesCatalogue(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "builtin", "catalogue", "checks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Version int `json:"version"`
		Checks  []struct {
			ID, Category, Severity string
		} `json:"checks"`
	}
	if err := json.Unmarshal(b, &cat); err != nil {
		t.Fatal(err)
	}
	if want := "builtin-" + itoa(cat.Version); corpusVersion != want {
		t.Fatalf("corpus_version %q, want %q", corpusVersion, want)
	}
	found := 0
	for _, ch := range cat.Checks {
		if ch.ID == CheckSecretInPrompt || ch.ID == CheckSecretInToolResult {
			found++
			if ch.Category != secretCategory || ch.Severity != secretSeverity {
				t.Fatalf("%s: %s/%s", ch.ID, ch.Category, ch.Severity)
			}
		}
	}
	if found != 2 {
		t.Fatalf("catalogue has %d of the two secret checks", found)
	}
}
