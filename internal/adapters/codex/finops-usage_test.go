package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

func TestFinopsRolloutCumulativeBaselineCacheAndReasoning(t *testing.T) {
	prefix := `{"type":"turn_context","payload":{"model":"gpt-5","turn_id":"turn_1"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":20,"reasoning_output_tokens":10,"total_tokens":120}}}}
`
	units, cursor := parseFinopsRollout([]byte(prefix), hookflow.FinopsSourceCursor{Anchor: true})
	if len(units) != 0 || *cursor.Baseline.Input != 100 {
		t.Fatal("anchor must not import history")
	}
	cursor.Anchor = false
	suffix := `{"type":"response_item","payload":{"type":"reasoning","encrypted_content":"PRIVATE_CANARY","summary":[{"text":"PRIVATE_CANARY"}]}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":160,"cached_input_tokens":60,"output_tokens":35,"reasoning_output_tokens":15,"total_tokens":195}}}}
`
	units, next := parseFinopsRollout([]byte(prefix+suffix), cursor)
	if len(units) != 1 {
		t.Fatalf("units=%d", len(units))
	}
	u := units[0]
	if *u.Raw.Input != 60 || *u.Raw.CacheRead != 20 || *u.Raw.Output != 15 || *u.Raw.Reasoning != 5 || *u.Raw.Total != 75 || u.Raw.CacheWrite != nil {
		t.Fatalf("bad delta %+v", u.Raw)
	}
	if u.Model != "gpt-5" || u.TurnID != "turn_1" || u.CacheSemantics != "subset" {
		t.Fatal("native provenance lost")
	}
	if next.Offset != int64(len(prefix+suffix)) {
		t.Fatal("offset")
	}
	encoded, _ := json.Marshal(units)
	if strings.Contains(string(encoded), "PRIVATE_CANARY") {
		t.Fatal("reasoning retained")
	}
	again, _ := parseFinopsRollout([]byte(prefix+suffix), next)
	if len(again) != 0 {
		t.Fatal("replay inflated usage")
	}
}

func TestFinopsRolloutResetAndMixedModelRemainUnpriced(t *testing.T) {
	base := hookflow.FinopsSourceCursor{Model: "gpt-5", Baseline: finops.Tokens{Input: finops.Ptr(100), Output: finops.Ptr(20), Total: finops.Ptr(120)}}
	raw := []byte(`{"type":"turn_context","payload":{"model":"gpt-5-mini"}}
{"type":"event_msg","payload":{"info":{"total_token_usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}}
{"type":"event_msg","payload":{"info":{"total_token_usage":{"input_tokens":15,"output_tokens":5,"total_tokens":20}}}}
`)
	units, _ := parseFinopsRollout(raw, base)
	if len(units) != 2 || units[0].Overlap != "cumulative_reset" || units[0].Raw.Total != nil || units[0].Model != "mixed" {
		t.Fatalf("reset guessed usage: %+v", units)
	}
	if *units[1].Raw.Total != 8 || units[1].Model != "gpt-5-mini" {
		t.Fatal("new baseline not used")
	}
}

func TestFinopsRolloutRepeatedSnapshotAndPartialTail(t *testing.T) {
	same := `{"type":"event_msg","payload":{"info":{"total_token_usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}}` + "\n"
	raw := []byte(same + same + `{"type":"event_msg"`)
	units, next := parseFinopsRollout(raw, hookflow.FinopsSourceCursor{})
	if len(units) != 1 || next.Offset != int64(2*len(same)) {
		t.Fatalf("duplicate/partial: %d %d", len(units), next.Offset)
	}
}

func TestFinopsRolloutNewSessionFirstCounterAndReplacement(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvFinops, "1")
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err = store.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	raw := `{"type":"session_meta","payload":{"id":"session-native"}}` + "\n"
	write := func() {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	ev := &HookEvent{SessionID: "session-native", Cwd: t.TempDir(), Source: "startup", TranscriptPath: path}
	collectFinopsHook(HookSessionStart, ev)
	drainFinopsTestCollections(t, store)
	ev.TurnID = "turn-native"
	collectFinopsHook(HookUserPromptSubmit, ev)
	drainFinopsTestCollections(t, store)
	counter := func(input, output int) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":20,"output_tokens":%d,"reasoning_output_tokens":2,"total_tokens":%d}}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), input, output, input+output)
	}
	raw += `{"type":"turn_context","payload":{"turn_id":"turn-native","model":"gpt-5"}}` + "\n" + counter(100, 10)
	write()
	collectFinopsHook(HookStop, ev)
	drainFinopsTestCollections(t, store)
	check := func(want int64) {
		t.Helper()
		got, err := store.Summary(finops.Query{})
		if err != nil || got.Coding.Tokens.Total == nil || *got.Coding.Tokens.Total != want {
			t.Fatalf("expected %d: %+v %v", want, got, err)
		}
	}
	check(110)
	collectFinopsHook(HookStop, ev)
	drainFinopsTestCollections(t, store)
	check(110)
	// Same bytes and size, different file identity: establish a new baseline.
	replacement := path + ".replacement"
	if err := os.WriteFile(replacement, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	collectFinopsHook(HookStop, ev)
	drainFinopsTestCollections(t, store)
	check(110)
	raw += counter(140, 15)
	write()
	collectFinopsHook(HookStop, ev)
	drainFinopsTestCollections(t, store)
	check(155)
	receipt, err := store.Receipt(finops.Query{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, unit := range receipt.Units {
		if unit.Accounting == "additive" && unit.TurnID != "turn-native" {
			t.Fatal("native turn identity lost")
		}
	}
}

// rolloutChat is a made-up Codex chat whose events come from several folders.
type rolloutChat struct {
	t       *testing.T
	store   *finops.Store
	path    string
	calls   int
	waiting bool // leave queued work unread
}

func newRolloutChat(t *testing.T) *rolloutChat {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvFinops, "1")
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = store.Ensure(); err != nil {
		t.Fatal(err)
	}
	c := &rolloutChat{t: t, store: store, path: filepath.Join(t.TempDir(), "rollout.jsonl")}
	c.write(`{"type":"session_meta","payload":{"id":"chat"}}` + "\n")
	return c
}

func (c *rolloutChat) write(text string) {
	c.t.Helper()
	f, err := os.OpenFile(c.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString(text)
		f.Close()
	}
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c *rolloutChat) hook(hook HookName, folder, source string) {
	c.t.Helper()
	collectFinopsHook(hook, &HookEvent{SessionID: "chat", Cwd: folder, Source: source, TranscriptPath: c.path, TurnID: fmt.Sprint("turn-", c.calls)})
	if !c.waiting {
		drainFinopsTestCollections(c.t, c.store)
	}
}

// call writes one call of 110 tokens.
func (c *rolloutChat) call() {
	c.t.Helper()
	c.calls++
	c.write(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":%d,"reasoning_output_tokens":0,"total_tokens":%d}}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), 100*c.calls, 10*c.calls, 110*c.calls))
}

// turn makes one call in folder.
func (c *rolloutChat) turn(folder string) {
	c.t.Helper()
	c.hook(HookUserPromptSubmit, folder, "")
	c.call()
	c.hook(HookStop, folder, "")
}

// counted is how many calls each folder's project has.
func (c *rolloutChat) counted() map[string]int {
	c.t.Helper()
	receipt, err := c.store.Receipt(finops.Query{Limit: 200})
	if err != nil {
		c.t.Fatal(err)
	}
	out := map[string]int{}
	for _, u := range receipt.Units {
		if u.Accounting == "additive" && u.Tokens.Total != nil {
			if *u.Tokens.Total != 110 {
				c.t.Errorf("a call of %d tokens", *u.Tokens.Total)
			}
			out[u.Checkout]++
		}
	}
	return out
}

func (c *rolloutChat) want(calls map[string]int) {
	c.t.Helper()
	resolved := map[string]int{}
	for folder, n := range calls {
		real, err := filepath.EvalSymlinks(folder)
		if err != nil {
			c.t.Fatal(err)
		}
		resolved[real] = n
	}
	if got := c.counted(); fmt.Sprint(got) != fmt.Sprint(resolved) {
		c.t.Fatalf("counted %v, want %v", got, resolved)
	}
}

// One chat continued in another folder and back keeps one position in its
// file, so each call counts once, where it was made.
func TestFinopsRolloutCountsOnceAcrossFolders(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, waiting := range []bool{false, true} {
		t.Run(fmt.Sprint("waiting ", waiting), func(t *testing.T) {
			c := newRolloutChat(t)
			c.waiting = waiting
			c.hook(HookSessionStart, a, "startup")
			c.turn(a)
			c.hook(HookSessionStart, b, "resume")
			c.turn(b)
			c.turn(b)
			c.turn(a)
			c.turn(b)
			c.turn(a)
			drainFinopsTestCollections(t, c.store)
			c.want(map[string]int{a: 3, b: 3})
		})
	}
}

// An event that failed at first and runs after a later one from another folder
// finds its calls read already.
func TestFinopsRolloutLateEventCountsNothingAgain(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	c := newRolloutChat(t)
	c.hook(HookSessionStart, a, "startup")
	c.waiting = true
	c.turn(a)
	status, err := c.store.Status()
	if err != nil {
		t.Fatal(err)
	}
	late, err := c.store.PendingCollections(status.Epoch, 10)
	if err != nil || len(late) == 0 {
		t.Fatalf("queued %d %v", len(late), err)
	}
	for _, req := range late {
		if err = c.store.CompleteCollection(status.Epoch, req.ID); err != nil {
			t.Fatal(err)
		}
	}
	c.waiting = false
	c.turn(b)
	for _, req := range late {
		if err = ProcessFinopsCollection(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	c.turn(b)
	got := 0
	for _, n := range c.counted() {
		got += n
	}
	if got != 3 {
		t.Fatalf("counted %d calls, want 3", got)
	}
}

// A subagent's events can name the chat's own file. It starts at the end of
// it, and the chat's calls stay the chat's.
func TestFinopsSubagentDoesNotTakeOverTheChatsPosition(t *testing.T) {
	c := newRolloutChat(t)
	a := t.TempDir()
	c.hook(HookSessionStart, a, "startup")
	c.waiting = true // the chat's calls are in the file, not yet read
	c.turn(a)
	c.waiting = false
	collectFinopsHook(HookSubagentStop, &HookEvent{SessionID: "chat", AgentID: "agent-1", Cwd: a, TranscriptPath: c.path})
	drainFinopsTestCollections(t, c.store)
	c.turn(a)
	c.want(map[string]int{a: 2})
}

// position stores what an earlier version kept after reading the file as it is
// now in some folder, with one call it had recorded there.
func (c *rolloutChat) position(name, agent string) {
	c.t.Helper()
	status, err := c.store.Status()
	if err != nil {
		c.t.Fatal(err)
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		c.t.Fatal(err)
	}
	identity, err := hookflow.FinopsSourceIdentity(c.path)
	if err != nil {
		c.t.Fatal(err)
	}
	_, cursor := parseFinopsRollout(raw, hookflow.FinopsSourceCursor{Anchor: true})
	sum := sha256.Sum256(raw)
	cursor.Generation, cursor.FileIdentity, cursor.PrefixHash = 1, identity, hex.EncodeToString(sum[:])
	encoded, _ := json.Marshal(cursor)
	key, now := strings.Repeat(name, 64), time.Now().UTC()
	call := finops.Observation{ID: "call-" + name, Epoch: status.Epoch, Provider: "codex", Project: "project-" + name, Checkout: name, SessionID: "chat", ParentID: agent, Lane: "hook", SourceID: key, Granularity: "window", Purpose: "coding", Evidence: "metadata_only", SourceTime: now, ObservedAt: now, CacheSemantics: "subset",
		Raw: finops.Tokens{Input: finops.Ptr(100), Output: finops.Ptr(10), Total: finops.Ptr(110)}}
	if err = c.store.UpdateSource(finops.SourceUpdate{Epoch: status.Epoch, Key: key, Cursor: encoded, Observations: []finops.Observation{call}}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *rolloutChat) total() int {
	c.t.Helper()
	total := 0
	for _, n := range c.counted() {
		total += n
	}
	return total
}

// A ledger of an earlier version has a position for every folder. The chat goes
// on from the furthest that is its own, and the earlier ones are switched off.
func TestFinopsRolloutUpdatesAPositionPerFolder(t *testing.T) {
	c := newRolloutChat(t)
	a, b, d := t.TempDir(), t.TempDir(), t.TempDir()
	c.call()
	c.position("a", "")
	c.call()
	c.position("b", "")
	c.call() // made before the update, and not read yet
	c.position("c", "another-agent")
	c.hook(HookStop, d, "")
	got := c.counted()
	real, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	if got["a"] != 1 || got["b"] != 1 || got[real] != 1 {
		t.Fatalf("counted %v", got)
	}
	states, err := c.store.Sources()
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states {
		var cursor hookflow.FinopsSourceCursor
		if err = json.Unmarshal(state.Cursor, &cursor); err != nil {
			t.Fatal(err)
		}
		if own := strings.Trim(state.Key, "ab") == ""; own != cursor.Disabled {
			t.Errorf("position %.4s: switched off %v", state.Key, cursor.Disabled)
		}
	}
	c.turn(a)
	c.turn(b)
	if c.total() != 6 {
		t.Fatalf("counted %v", c.counted())
	}
}

// A note for usage that was skipped for good stays, also when a later note of
// the same day is withdrawn.
func TestFinopsUnreadableKeepsANoteForSkippedUsage(t *testing.T) {
	c := newRolloutChat(t)
	a := t.TempDir()
	moved := c.path + ".moved"
	hide := func() {
		t.Helper()
		if err := os.Rename(c.path, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, c.path); err != nil {
			t.Skip(err)
		}
		c.hook(HookStop, a, "")
		if err := os.Remove(c.path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(moved, c.path); err != nil {
			t.Fatal(err)
		}
	}
	c.call()
	hide()
	c.turn(a) // starts at the end of the file, so the first call is skipped
	hide()
	c.turn(a)
	summary, err := c.store.Summary(finops.Query{})
	if err != nil || summary.Coverage.Reasons[hookflow.FinopsSourceUnreadable] != 1 || c.total() != 2 {
		t.Fatalf("reasons %v, %d calls %v", summary.Coverage.Reasons, c.total(), err)
	}
}

// A model change and the usage after it can be far apart in the file.
func TestFinopsRolloutModelChangeAcrossPieces(t *testing.T) {
	c := newRolloutChat(t)
	a := t.TempDir()
	c.hook(HookSessionStart, a, "startup")
	c.write(`{"type":"turn_context","payload":{"model":"gpt-5"}}` + "\n")
	c.turn(a)
	c.write(`{"type":"turn_context","payload":{"model":"gpt-5-mini"}}` + "\n")
	for range 5 {
		c.write(`{"type":"response_item","payload":{"output":"` + strings.Repeat("x", 2<<20) + `"}}` + "\n")
	}
	c.call()
	c.hook(HookStop, a, "")
	receipt, err := c.store.Receipt(finops.Query{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	models := map[string]int{}
	for _, u := range receipt.Units {
		models[u.Model]++
	}
	if models["gpt-5"] != 1 || models["mixed"] != 1 {
		t.Fatalf("models %v", models)
	}
}

// An event from before the update that runs after it, behind the earlier
// version's position, does not start the chat again there.
func TestFinopsRolloutLateEventAfterAnUpdate(t *testing.T) {
	c := newRolloutChat(t)
	a := t.TempDir()
	c.call()
	c.waiting = true
	c.hook(HookStop, a, "")
	c.call()
	c.position("a", "")
	c.waiting = false
	c.turn(a) // the waiting event runs first
	if c.total() != 2 {
		t.Fatalf("counted %v", c.counted())
	}
}

// The note goes away too when the first read after an update failed.
func TestFinopsUnreadableAfterAnUpdateIsWithdrawn(t *testing.T) {
	c := newRolloutChat(t)
	a := t.TempDir()
	c.call()
	c.position("a", "")
	moved := c.path + ".moved"
	if err := os.Rename(c.path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, c.path); err != nil {
		t.Skip(err)
	}
	c.hook(HookStop, a, "")
	for _, want := range []int{1, 0} {
		summary, err := c.store.Summary(finops.Query{})
		if err != nil || summary.Coverage.Reasons[hookflow.FinopsSourceUnreadable] != want {
			t.Fatalf("reasons %v, want %d %v", summary.Coverage.Reasons, want, err)
		}
		if want == 0 {
			break
		}
		if err = os.Remove(c.path); err != nil {
			t.Fatal(err)
		}
		if err = os.Rename(moved, c.path); err != nil {
			t.Fatal(err)
		}
		c.turn(a)
	}
	if c.total() != 2 {
		t.Fatalf("counted %v", c.counted())
	}
}

// A chat's file has no size limit: calls after 64 MiB count once.
func TestFinopsRolloutCountsPastSixtyFourMiB(t *testing.T) {
	c := newRolloutChat(t)
	a := t.TempDir()
	c.hook(HookSessionStart, a, "startup")
	c.turn(a)
	line := `{"type":"response_item","payload":{"type":"function_call_output","output":"` + strings.Repeat("x", 1<<20) + `"}}` + "\n"
	for range 33 {
		c.write(line)
	}
	c.turn(a)
	for range 33 {
		c.write(line)
	}
	c.turn(a)
	c.turn(a)
	c.want(map[string]int{a: 4})
	summary, err := c.store.Summary(finops.Query{})
	if err != nil || summary.Coverage.SourceGaps != 0 {
		t.Fatalf("gaps %d %v", summary.Coverage.SourceGaps, err)
	}
	if info, err := os.Stat(c.path); err != nil || info.Size() <= 64<<20 {
		t.Fatal("the file is too small for this test")
	}
}

// Costs says that usage is missing while a file can't be read, and stops
// saying so once it was read after all.
func TestFinopsUnreadableRolloutIsDisclosedUntilRead(t *testing.T) {
	c := newRolloutChat(t)
	a, b := t.TempDir(), t.TempDir()
	c.hook(HookSessionStart, a, "startup")
	c.turn(a)
	missing := func() int {
		summary, err := c.store.Summary(finops.Query{})
		if err != nil {
			t.Fatal(err)
		}
		return summary.Coverage.Reasons[hookflow.FinopsSourceUnreadable]
	}
	if missing() != 0 {
		t.Fatal("a readable file was called unreadable")
	}
	// A link is refused, like a file this user may not open.
	moved := c.path + ".moved"
	if err := os.Rename(c.path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, c.path); err != nil {
		t.Skip(err)
	}
	c.turn(a)
	c.turn(a)
	if missing() != 1 {
		t.Fatalf("%d markers, want one for the day", missing())
	}
	c.want(map[string]int{a: 1})
	if err := os.Remove(c.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, c.path); err != nil {
		t.Fatal(err)
	}
	c.hook(HookStop, a, "")
	if missing() != 0 {
		t.Fatal("still called missing after it was read")
	}
	c.turn(b)
	c.want(map[string]int{a: 3, b: 1})
	// Unreadable again on the same day.
	if err := os.Rename(c.path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, c.path); err != nil {
		t.Fatal(err)
	}
	c.turn(b)
	if missing() != 1 {
		t.Fatal("missing usage was not disclosed the second time")
	}
}

// Only a step that is known to be one request can take a price by prompt size.
func TestFinopsRolloutMarksAStepOfOneRequest(t *testing.T) {
	step := func(input, last int) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"info":{"total_token_usage":{"input_tokens":%d,"output_tokens":5,"total_tokens":%d},"last_token_usage":{"input_tokens":%d,"output_tokens":5,"total_tokens":%d}}}}`+"\n", input, input+5, last, last+5)
	}
	units, _ := parseFinopsRollout([]byte(step(300000, 300000)+step(700000, 200000)), hookflow.FinopsSourceCursor{Baseline: finops.Tokens{Input: finops.Ptr(0), Output: finops.Ptr(0), Total: finops.Ptr(0)}})
	if len(units) != 2 || units[0].Evidence != finops.EvidenceSingleRequest || units[1].Evidence == finops.EvidenceSingleRequest {
		t.Fatalf("units %+v", units)
	}
}

func drainFinopsTestCollections(t *testing.T, store *finops.Store) {
	t.Helper()
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	requests, err := store.PendingCollections(status.Epoch, 128)
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range requests {
		if err = ProcessFinopsCollection(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if err = store.CompleteCollection(status.Epoch, req.ID); err != nil {
			t.Fatal(err)
		}
	}
}
