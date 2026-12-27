package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// catalystChatLabel reads the action label a Catalyst chat question asks the
// developer to answer.
var catalystChatLabel = regexp.MustCompile(`\bAction ([0-9]+):[^\n]*Allow once`)

const catalystEgressSentinel = "obx-capture-off-sentinel-7f3a9c"

// catalystEgress is what one Catalyst session sent to OpenBox and what it
// gave the on-device judge.
type catalystEgress struct {
	wire   []string // every request to OpenBox: route, headers and body
	spool  [][]byte // every spooled event and spool file a later flush ships
	judged []string // every state the on-device judge was given
}

// With content capture off, the content Catalyst reads on this machine (the
// action a judged rule holds, the chat question about it, a hard block's
// request for the out-of-band confirmation, and the action released after
// the developer's answer) must never reach OpenBox: not on any request the
// hook's client sends, and not in the spool a later flush ships. Catalyst
// itself still reads it: the on-device judge is given the action. The same
// session with capture on is the control that shows the recorder sees the
// content when it is sent.
func TestCatalystCaptureOffSentinel(t *testing.T) {
	on := runCatalystEgressSession(t, true)
	if !containsSentinel(on.wire) {
		t.Fatal("with capture on, no request carried the action's content, so the recorder proves nothing")
	}
	off := runCatalystEgressSession(t, false)
	if !containsSentinel(off.judged) {
		t.Fatalf("the on-device judge never read the action with capture off: %q", off.judged)
	}
	for i, body := range off.wire {
		if strings.Contains(body, catalystEgressSentinel) {
			t.Errorf("request #%d to OpenBox carries the action's content with capture off", i)
		}
	}
	for i, line := range off.spool {
		if bytes.Contains(line, []byte(catalystEgressSentinel)) {
			t.Errorf("spooled item #%d carries the action's content with capture off", i)
		}
	}
}

func containsSentinel(items []string) bool {
	return strings.Contains(strings.Join(items, "\n"), catalystEgressSentinel)
}

// runCatalystEgressSession plays one Claude Code session through the real
// hook against a fake OpenBox core: a judged session rule holds a command
// and asks in chat, the developer's answer releases its retry, and a write
// to the OpenBox home is a hard block whose answer starts the out-of-band
// confirmation. The session then ends, which flushes the spool.
func runCatalystEgressSession(t *testing.T, capture bool) catalystEgress {
	t.Helper()
	const sid = "catalyst-capture-sentinel"
	var got catalystEgress
	var mu sync.Mutex
	fake := fakecore.New(t, fakecore.Script{})
	target, err := url.Parse(fake.URL())
	if err != nil {
		t.Fatal(err)
	}
	// Every request the hook sends to OpenBox, whatever its route, passes
	// through this recorder before the fake core answers it.
	proxy := httputil.NewSingleHostReverseProxy(target)
	recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		got.wire = append(got.wire, r.URL.String()+"\n"+fmt.Sprint(r.Header)+"\n"+string(raw))
		mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		proxy.ServeHTTP(w, r)
	}))
	defer recorder.Close()

	dir := t.TempDir()
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	spool := filepath.Join(dir, "spool")
	posture := "0"
	if capture {
		posture = "1"
	}
	evalEnv(t, fake, dir, spool, fakecore.Posture{ContentCapture: posture})
	t.Setenv(devconfig.EnvBaseURL, recorder.URL)
	// The OpenBox home sits apart from HOME, as a test home the judge fixture
	// accepts rather than the account's own.
	t.Setenv(devconfig.EnvHome, filepath.Join(dir, "openbox-home"))
	t.Setenv("OPENBOX_TRACE_DIR", filepath.Join(dir, "trace"))
	managed := filepath.Join(dir, "managed-catalyst.json")
	writeAcceptanceFixture(t, managed, `{"local_constraints":{"autonomous_judging":false,"enabled":true,"action":"notify"},"locked":["local_constraints"]}`, 0o600)
	t.Setenv(devconfig.EnvManagedConfig, managed)
	if v, err := devconfig.ResolveContentCaptureFor("claude-code"); err != nil || v != capture {
		t.Fatalf("content capture = %t (%v), want %t", v, err, capture)
	}

	// The on-device judge records what it is given and answers that the
	// action breaks the session rule.
	scorer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ State, Question string }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		got.judged = append(got.judged, q.State)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"answer": "violating", "probabilities": map[string]float64{"compliant": 0.01, "violating": 0.98, "insufficient": 0.01}})
	}))
	defer scorer.Close()
	if err := lms.SaveInference(lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, scorer.URL+"/v1/score"))}); err != nil {
		t.Fatal(err)
	}

	answer := errNoOutOfBandConfirm
	started, _ := confirmSeams(t, &answer)
	defer hookflow.SetSessionProbeForTest(map[string]string{"CLAUDE_CODE_SESSION_ATTENDED": "1"})()
	bindProviderForTest(t, "claude-code")
	repo := filepath.Join(dir, "repo")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if _, err := constraints.Update(goalScope(t, sid, repo), func(s *constraints.State) error {
		s.Accepted.Constraints = []constraints.Constraint{{ID: "C-1", UID: "notes-unchanged", Revision: 1,
			Text: "Do not write to notes.txt.", Check: &constraints.Check{Kind: constraints.KindJudged}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	preToolUse := func(id, tool string, input map[string]string) string {
		raw, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": sid, "cwd": repo,
			"permission_mode": "default", "tool_name": tool, "tool_use_id": id, "tool_input": input})
		return runHookStdin(t, "PreToolUse", string(raw))
	}
	reply := func(out string) string {
		t.Helper()
		m := catalystChatLabel.FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("no chat question to answer: %s", out)
		}
		raw, _ := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": repo,
			"prompt_id": "reply-" + m[1], "prompt": "Action " + m[1] + ": Allow once"})
		return runHookStdin(t, "UserPromptSubmit", string(raw))
	}

	// A judged session rule holds the action. The write would lose content that
	// nothing keeps, so the agent asks the developer in chat.
	writeAcceptanceFixture(t, filepath.Join(repo, "notes.txt"), "unsaved\n", 0o600)
	write := map[string]string{"command": "printf '%s\\n' '" + catalystEgressSentinel + "' > notes.txt"}
	if first := preToolUse("toolu_corrected", "Bash", write); !strings.Contains(first, hookflowtest.OnlyCorrected) {
		t.Fatalf("the first hold is not a correction: %s", first)
	}
	held := preToolUse("toolu_hold", "Bash", write)
	if !strings.Contains(held, `"permissionDecision":"deny"`) || !catalystChatLabel.MatchString(held) {
		t.Fatalf("the judged rule did not hold the action for a chat question: %s", held)
	}
	// The developer's chat answer releases the exact retry.
	reply(held)
	if retried := preToolUse("toolu_retry", "Bash", write); strings.Contains(retried, `"permissionDecision":"deny"`) {
		t.Fatalf("the answered hold was not released: %s", retried)
	}
	// Self-protection is a hard block: its chat question asks for the
	// out-of-band confirmation, and the answer starts one.
	blocked := preToolUse("toolu_block", "Write", map[string]string{
		"file_path": filepath.Join(os.Getenv(devconfig.EnvHome), "rules.yaml"), "content": "version: 1\n# " + catalystEgressSentinel + "\nrules: []\n"})
	if !strings.Contains(blocked, "which OpenBox opens outside the chat after that reply") {
		t.Fatalf("the self-protection block did not ask for the out-of-band confirmation: %s", blocked)
	}
	wantPendingConfirmation(t, reply(blocked), *started)
	runHookStdin(t, "SessionEnd", fmt.Sprintf(`{"hook_event_name":"SessionEnd","session_id":%q,"cwd":%q,"reason":"other"}`, sid, repo))

	if len(fake.Inbox()) == 0 {
		t.Fatal("nothing reached the fake core; an absence would prove nothing")
	}
	got.spool = fakecore.SpoolLines(spool)
	files, _ := filepath.Glob(filepath.Join(spool, "*"))
	for _, f := range files {
		if raw, err := os.ReadFile(f); err == nil {
			got.spool = append(got.spool, raw)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	return catalystEgress{wire: slices.Clone(got.wire), spool: got.spool, judged: slices.Clone(got.judged)}
}
