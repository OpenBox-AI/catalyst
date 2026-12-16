package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The local goal and constraint memory adds no field to anything that
// leaves the Mac. Each test runs the demo session twice against the fake
// core, once with local_constraints off (the develop baseline) and once on,
// and compares what core received.

// goalStrings are what the extraction produced; with content capture off
// none of them may reach core in any form.
var goalStrings = []string{
	"rework the OpenBox login page",
	"follow the OpenBox design system",
	"do not change example-backend",
	"only work on frontend code",
}

// renderMarker is in every rendered block and in nothing else.
const renderMarker = "OpenBox session goal"

type egressCapture struct {
	bodies   [][]byte
	keys     []string // top-level and metadata keys, sorted, de-duplicated
	stdoutOK bool     // the /clear SessionStart re-told the goal
}

// runDemoAgainstCore drives the demo: a prompt, its extraction (applied as
// the detached child would), /clear, a question in the new session, then
// SessionEnd, and drains every queued event to core.
func runDemoAgainstCore(t *testing.T, capture, local bool) egressCapture {
	t.Helper()
	findingsEnv(t, false)
	isolateConfig(t)
	spoolDir := t.TempDir()
	t.Setenv("OPENBOX_SPOOL_DIR", spoolDir)
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	url, srv := serveEvaluate(t, `{"verdict":"allow"}`, 200, 0)
	evalCreds(t, url)
	t.Setenv(envContentCapture, map[bool]string{true: "1", false: "0"}[capture])
	devconfigtest.SetLocalConstraints(t, local)

	const oldSID, newSID = "egress-old", "egress-new"
	var cap egressCapture
	runHookOut(t, "SessionStart", sessionStartPayload(oldSID, "startup"))
	runHookOut(t, "UserPromptSubmit", promptPayload(oldSID, demoPrompt))
	if local {
		s, _ := constraints.Load(goalScopeOf(t, oldSID))
		rev := s.PromptRevision
		if !constraints.ApplyExtraction(goalScopeOf(t, oldSID), rev, lms.ExtractResult{
			Revision: rev, Op: lms.GoalReplace, Goal: goalStrings[0], NewConstraints: goalStrings[1:],
		}) {
			t.Fatal("extraction not applied")
		}
	}
	runHookOut(t, "UserPromptSubmit", promptPayload(oldSID, "OpenBox continue after clear"))
	runHookOut(t, "SessionEnd", sessionEndPayload(oldSID, "clear"))
	out := runHookOut(t, "SessionStart", sessionStartPayload(newSID, "clear"))
	cap.stdoutOK = strings.Contains(out, goalStrings[1])
	runHookOut(t, "UserPromptSubmit", promptPayload(newSID, "What are you working on and what must you not do?"))
	runHookOut(t, "SessionEnd", sessionEndPayload(newSID, "other"))

	creds, err := ResolveCredentials()
	if err != nil {
		t.Fatalf("resolve credentials: %v", err)
	}
	cl, err := creds.NewClient(log.New(&bytes.Buffer{}, "", 0))
	if err != nil {
		t.Fatalf("build client: %v", err)
	}
	ad := New(Identity{DeveloperDID: "did:aip:dev"}, spoolDir)
	for _, sid := range []string{oldSID, newSID} {
		if _, err := ad.FlushOrSweep(context.Background(), sid, cl); err != nil {
			t.Fatalf("flush %s: %v", sid, err)
		}
		if n := ad.Spool.PendingCount(sid); n != 0 {
			t.Fatalf("%d events for %s still queued", n, sid)
		}
	}

	keys := map[string]bool{}
	for _, r := range srv.Inbox() {
		cap.bodies = append(cap.bodies, r.Raw)
		var body map[string]any
		if err := json.Unmarshal(r.Raw, &body); err != nil {
			t.Fatalf("request body is not JSON: %v", err)
		}
		for k := range body {
			keys[k] = true
		}
		if md, ok := body["metadata"].(map[string]any); ok {
			for k := range md {
				keys["metadata."+k] = true
			}
		}
	}
	for k := range keys {
		cap.keys = append(cap.keys, k)
	}
	sort.Strings(cap.keys)
	if len(cap.bodies) == 0 {
		t.Fatal("core received nothing; the comparison would be vacuous")
	}
	return cap
}

func compareEgress(t *testing.T, capture bool) (baseline, local egressCapture) {
	t.Helper()
	t.Run("baseline", func(t *testing.T) { baseline = runDemoAgainstCore(t, capture, false) })
	t.Run("local", func(t *testing.T) { local = runDemoAgainstCore(t, capture, true) })
	if t.Failed() {
		t.FailNow()
	}
	if !local.stdoutOK {
		t.Fatal("the local run did not re-tell the goal after /clear; the scenario did not exercise the feature")
	}
	if !slices.Equal(baseline.keys, local.keys) {
		t.Errorf("request keys differ with local constraints on:\n baseline %q\n local    %q", baseline.keys, local.keys)
	}
	if len(baseline.bodies) != len(local.bodies) {
		t.Errorf("core received %d requests with local constraints on, %d without", len(local.bodies), len(baseline.bodies))
	}
	for i, b := range local.bodies {
		if bytes.Contains(b, []byte(renderMarker)) || bytes.Contains(b, []byte("openbox session show")) {
			t.Errorf("request %d carries the re-injected block", i)
		}
	}
	return baseline, local
}

func TestLocalModeEgress_CaptureOff(t *testing.T) {
	_, local := compareEgress(t, false)
	for i, b := range local.bodies {
		for _, s := range goalStrings {
			if bytes.Contains(bytes.ToLower(b), []byte(strings.ToLower(s))) {
				t.Errorf("request %d carries %q with content capture off", i, s)
			}
		}
	}
}

// With capture on, prompts already travel in the existing content fields
// (that is the baseline, not new egress); the key sets must still match and
// the extracted goal and constraints, which are the hook's own words, must
// not appear beyond what the prompt itself carried.
func TestLocalModeEgress_CaptureOn(t *testing.T) {
	baseline, local := compareEgress(t, true)
	count := func(c egressCapture, s string) int {
		n := 0
		for _, b := range c.bodies {
			n += bytes.Count(b, []byte(s))
		}
		return n
	}
	// The demo prompt itself contains this phrase: seeing it proves capture
	// was really on, so the equal counts below are not vacuous.
	if count(baseline, goalStrings[3]) == 0 {
		t.Fatal("capture on, yet the prompt text never reached core")
	}
	for _, s := range goalStrings {
		if got, want := count(local, s), count(baseline, s); got != want {
			t.Errorf("%q appears %d times with local constraints on, %d without", s, got, want)
		}
	}
}
