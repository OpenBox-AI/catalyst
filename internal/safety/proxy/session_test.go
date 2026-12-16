package proxy

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// useDeviceKey installs key (hex) as this process's device key.
func useDeviceKey(t testing.TB, keyHex string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "device.key"), []byte(keyHex+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureDevice(dir); err != nil {
		t.Fatal(err)
	}
}

const testKeyHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

func msgs(texts ...string) Parsed {
	var p Parsed
	for i, s := range texts {
		role := "user"
		kind := KindUserText
		if i%2 == 1 {
			role, kind = "assistant", KindAssistantText
		}
		p.Messages = append(p.Messages, Message{Digest: Digest([]byte(role + ":" + s)), Role: role, Parts: []Part{{Kind: kind, Text: s}}})
	}
	return p
}

func texts(ms []Message) []string {
	var out []string
	for _, m := range ms {
		for _, p := range m.Parts {
			out = append(out, p.Text)
		}
	}
	return out
}

func TestSkip_FiftyTurnEnqueuesOnlyNewTurn(t *testing.T) {
	full := parseFixture(t, ShapeMessages, "messages-50turn.json")
	prev := full
	prev.Messages = full.Messages[:len(full.Messages)-2]
	s := NewStore(256, 4096)
	first := s.Select("sess-1", prev)
	if !first.Cold {
		t.Fatal("an unknown session with history must start cold")
	}
	d := s.Select("sess-1", full)
	if d.Cold || len(d.New) != 1 || !strings.HasPrefix(d.New[0].Parts[0].Text, "Turn 50: ") {
		t.Fatalf("new = %v cold %v", texts(d.New), d.Cold)
	}
	if again := s.Select("sess-1", full); len(again.New) != 0 {
		t.Fatalf("a retry of the same request must be all seen: %v", texts(again.New))
	}
}

func TestSkip_CompactionRescansOnlyUnseen(t *testing.T) {
	full := parseFixture(t, ShapeMessages, "messages-50turn.json")
	compacted := parseFixture(t, ShapeMessages, "messages-compacted.json")
	s := NewStore(256, 4096)
	s.Select("sess-c", full)
	d := s.Select("sess-c", compacted)
	got := texts(d.New)
	if len(got) != 2 || !strings.HasPrefix(got[0], "This session is being continued") || !strings.HasPrefix(got[1], "Turn 51 after compaction") {
		t.Fatalf("new after compaction = %q", got)
	}
}

func TestSkip_ForkRescansOnlyUnseen(t *testing.T) {
	full := parseFixture(t, ShapeMessages, "messages-50turn.json")
	forked := parseFixture(t, ShapeMessages, "messages-forked.json")
	s := NewStore(256, 4096)
	s.Select("sess-f", full)
	d := s.Select("sess-f", forked)
	if got := texts(d.New); len(got) != 1 || got[0] != "Fork turn: try the other approach." {
		t.Fatalf("new on the fork = %q", got)
	}
}

func TestSkip_SystemAndToolsHashedSeparately(t *testing.T) {
	p := parseFixture(t, ShapeMessages, "tools-poisoned.json")
	s := NewStore(256, 4096)
	d := s.Select("sess-t", p)
	if !d.ToolsChanged || d.SystemChanged {
		t.Fatalf("first request: tools %v system %v", d.ToolsChanged, d.SystemChanged)
	}
	if d = s.Select("sess-t", p); d.ToolsChanged || d.SystemChanged {
		t.Fatal("unchanged tools and system must not be reported")
	}
	q := p
	q.ToolsDigest = "other"
	if d = s.Select("sess-t", q); !d.ToolsChanged || d.SystemChanged || len(d.New) != 0 {
		t.Fatalf("tools change only: %+v", d)
	}
	q.System, q.SystemDigest = &Part{Kind: KindSystemText, Text: "new"}, "sys2"
	if d = s.Select("sess-t", q); d.ToolsChanged || !d.SystemChanged || len(d.New) != 0 {
		t.Fatalf("system change only: %+v", d)
	}
}

func TestSkip_LRUEvictsOldestSession(t *testing.T) {
	s := NewStore(2, 4096)
	p := msgs("hello")
	s.Select("a", p)
	s.Select("b", p)
	s.Select("a", p) // a is now the most recent
	s.Select("c", p) // evicts b
	if s.Len() != 2 {
		t.Fatalf("sessions = %d", s.Len())
	}
	if d := s.Select("a", p); len(d.New) != 0 {
		t.Fatal("a must still be remembered")
	}
	if d := s.Select("b", p); len(d.New) != 1 {
		t.Fatal("b must have been evicted")
	}
	small := NewStore(4, 4)
	small.Select("x", msgs("1", "a1", "2", "a2", "3"))
	small.Select("x", msgs("1", "a1", "2", "a2", "3", "a3", "4"))
	if n := small.digests("x"); n > 4 {
		t.Fatalf("a session over its digest bound keeps %d", n)
	}
}

func TestSkip_UnattributedUsesKeyedConversationRef(t *testing.T) {
	useDeviceKey(t, testKeyHex)
	p := msgs("Add a unit test for the parser.")
	p.System = &Part{Kind: KindSystemText, Text: "You are Claude Code, a coding agent."}
	ref, hookless := SessionRef("claude-code", "", p)
	if !hookless || !strings.HasPrefix(ref, "conv-") || len(ref) != len("conv-")+16 {
		t.Fatalf("ref %q hookless %v", ref, hookless)
	}
	if !store.ValidSessionRef(ref) {
		t.Fatalf("%q is not a valid session ref", ref)
	}
	sysSum, firstSum := Digest([]byte(p.System.Text)), Digest([]byte("Add a unit test for the parser."))
	if strings.Contains(ref, sysSum[:16]) || strings.Contains(ref, firstSum[:16]) {
		t.Fatal("the conversation ref must be keyed, not a plain content hash")
	}
	useDeviceKey(t, strings.Repeat("ab", 32))
	other, _ := SessionRef("claude-code", "", p)
	if other == ref {
		t.Fatal("a different device key must give a different ref")
	}
	s := NewStore(256, 4096)
	s.Select(ref, p)
	if d := s.Select(other, p); len(d.New) != 1 {
		t.Fatal("refs must key separate sessions")
	}
}

func TestSkip_ResponsesDeltaAllNew(t *testing.T) {
	p := parseFixture(t, ShapeResponses, "responses-delta.json")
	s := NewStore(256, 4096)
	d := s.Select("codex-1", p)
	if d.Cold || len(d.New) != 2 {
		t.Fatalf("delta: cold %v new %v", d.Cold, texts(d.New))
	}
	if d = s.Select("codex-1", p); len(d.New) != 2 {
		t.Fatal("with previous_response_id every message in the request is new")
	}
}

type refVectors struct {
	Vectors []struct {
		Name         string            `json:"name"`
		Headers      map[string]string `json:"headers"`
		Provider     string            `json:"provider"`
		SessionRef   string            `json:"session_ref"`
		File         string            `json:"file"`
		RuleID       string            `json:"rule_id"`
		Fingerprint  string            `json:"fingerprint"`
		DedupeKey    string            `json:"dedupe_key"`
		Source       string            `json:"source"`
		Locator      string            `json:"locator"`
		FindingID    string            `json:"finding_id"`
		DeviceKey    string            `json:"device_key"`
		System       string            `json:"system"`
		FirstMessage string            `json:"first_message"`
	} `json:"vectors"`
}

// loadRefVectors reads the session-ref vectors (byte-identical to the plan's
// fixture) that the hook and the relay both reproduce.
func loadRefVectors(t testing.TB) refVectors {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "store", "testdata", "session-ref-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v refVectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Vectors) != 3 {
		t.Fatalf("vectors = %d", len(v.Vectors))
	}
	return v
}

// carrier is the carrier-header value the lane's attribution would pass.
func carrier(h map[string]string) string {
	for _, k := range []string{"X-Claude-Code-Session-Id", "X-Client-Request-Id"} {
		if v, ok := h[k]; ok {
			return v
		}
	}
	return ""
}

func TestSessionRef_Vectors(t *testing.T) {
	for _, v := range loadRefVectors(t).Vectors {
		t.Run(v.Name, func(t *testing.T) {
			key := v.DeviceKey
			if key == "" {
				key = testKeyHex
			}
			useDeviceKey(t, key)
			p := msgs(v.FirstMessage)
			if v.System != "" {
				p.System = &Part{Kind: KindSystemText, Text: v.System}
			}
			ref, hookless := SessionRef(v.Provider, carrier(v.Headers), p)
			if ref != v.SessionRef || hookless != (v.Provider == "other") {
				t.Fatalf("ref %q hookless %v, want %q", ref, hookless, v.SessionRef)
			}
			if got := ProviderFor(v.Provider, hookless); got != v.Provider {
				t.Fatalf("provider %q, want %q", got, v.Provider)
			}
			if f, _ := filepath.Rel("/s", store.FindingsFile("/s", ref)); f != v.File {
				t.Fatalf("file %q, want %q", f, v.File)
			}
			if k := store.DedupeKey(ref, v.RuleID, v.Fingerprint); k != v.DedupeKey {
				t.Fatalf("dedupe_key %q, want %q", k, v.DedupeKey)
			}
			if id := store.FindingID(ref, v.Source, v.RuleID, v.Fingerprint, v.Locator); id != v.FindingID {
				t.Fatalf("finding_id %q, want %q", id, v.FindingID)
			}
		})
	}
}

func TestSessionRef_NeverProviderPrefixed(t *testing.T) {
	useDeviceKey(t, testKeyHex)
	for _, c := range []struct{ provider, id string }{
		{"claude-code", "5f0c1e2a-7b3d-4c8e-9a1f-2d6b8e0c4a71"},
		{"codex", "019a4f2e-codex-req-7"},
		{"claude-code", "claude-code:abc"},
		{"codex", strings.Repeat("x", 129)},
		{"claude-code", ".."},
	} {
		ref, _ := SessionRef(c.provider, c.id, msgs("hi"))
		if strings.Contains(ref, ":") || strings.HasPrefix(ref, c.provider) || !store.ValidSessionRef(ref) {
			t.Fatalf("SessionRef(%q, %q) = %q", c.provider, c.id, ref)
		}
	}
	if _, err := hex.DecodeString(testKeyHex); err != nil {
		t.Fatal(err)
	}
}
