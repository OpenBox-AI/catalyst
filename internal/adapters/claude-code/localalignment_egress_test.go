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
)

// The local gate and the acknowledge add nothing to what leaves the Mac: a
// locally denied attempt makes no evaluate call, an ack prompt reaches
// neither the spool nor core, and every key core sees is a key it saw on
// develop. Each subtest runs the alignment demo with local_constraints off
// (the baseline) and on, against the fake core.

const alignAckPrompt = `ack C-2 C-3 exception "backend DTO rename is required"`

// alignLocalOnly are strings that exist only on the Mac: the deny text,
// the constraint texts and the ack reason.
var alignLocalOnly = []string{"OpenBox blocked this change locally", "do not change example-backend", "only work on frontend code", "backend DTO rename is required", "ask the agent to retry"}

type alignEgress struct {
	bodies     [][]byte
	keys       []string
	denyHits   int // core requests made by the first (locally denied) attempt
	ackHits    int // core requests made by the ack prompt
	ackSpooled int // spool lines the ack prompt added
}

func runAlignmentAgainstCore(t *testing.T, capture, local bool) alignEgress {
	t.Helper()
	srv, spool := alignEnv(t)
	t.Setenv(envContentCapture, map[bool]string{true: "1", false: "0"}[capture])
	devconfigtest.SetLocalConstraints(t, local)
	const sid = "egress-align"
	// Catalyst checks session rules independently of the old local switch.
	// A distinct session has the same fixture files without those rules.
	seeded := sid
	if !local {
		seeded += "-control"
	}
	w := seedAlignment(t, seeded)
	legacy := `    <div className="flex min-h-screen items-center justify-center bg-linear-to-br from-[#142b57] via-[#19468f] to-[#1750b6] p-4">`
	var r alignEgress

	before := srv.Hits()
	runHookOut(t, "PreToolUse", w.backendEdit(sid, "toolu_e1"))
	r.denyHits = srv.Hits() - before

	if local {
		seedLegacyPendingFindings(t, w.backendEdit(sid, "toolu_e1"))
	}
	before, spooled := srv.Hits(), spoolLines(t, spool)
	runHookOut(t, "UserPromptSubmit", promptPayload(sid, alignAckPrompt))
	r.ackHits, r.ackSpooled = srv.Hits()-before, spoolLines(t, spool)-spooled

	runHookOut(t, "PreToolUse", w.backendEdit(sid, "toolu_e2"))
	runHookOut(t, "PreToolUse", preToolPayload(sid, w.root, "Edit", "toolu_e3", map[string]string{
		"file_path": w.loginForm, "old_string": legacy, "new_string": strings.Replace(legacy, " p-4", " p-6", 1)}))
	runHookOut(t, "UserPromptSubmit", promptPayload(sid, "continue with the frontend"))

	creds, err := ResolveCredentials()
	if err != nil {
		t.Fatalf("resolve credentials: %v", err)
	}
	cl, err := creds.NewClient(log.New(&bytes.Buffer{}, "", 0))
	if err != nil {
		t.Fatalf("build client: %v", err)
	}
	ad := New(Identity{DeveloperDID: "did:aip:dev"}, spool)
	if _, err := ad.FlushOrSweep(context.Background(), sid, cl); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if n := ad.Spool.PendingCount(sid); n != 0 {
		t.Fatalf("%d events still queued", n)
	}
	keys := map[string]bool{}
	for _, rec := range srv.Inbox() {
		r.bodies = append(r.bodies, rec.Raw)
		var body map[string]any
		if err := json.Unmarshal(rec.Raw, &body); err != nil {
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
		r.keys = append(r.keys, k)
	}
	sort.Strings(r.keys)
	if len(r.bodies) == 0 {
		t.Fatal("core received nothing; the comparison would be vacuous")
	}
	return r
}

func TestLocalAlignmentEgress_Claude(t *testing.T) {
	for _, capture := range []bool{false, true} {
		t.Run(map[bool]string{false: "capture_off", true: "capture_on"}[capture], func(t *testing.T) {
			var baseline, local alignEgress
			t.Run("baseline", func(t *testing.T) { baseline = runAlignmentAgainstCore(t, capture, false) })
			t.Run("local", func(t *testing.T) { local = runAlignmentAgainstCore(t, capture, true) })
			if t.Failed() {
				t.FailNow()
			}
			// Not vacuous: on develop both calls reach core.
			if baseline.denyHits == 0 || baseline.ackHits == 0 {
				t.Fatalf("baseline: denied attempt %d hits, ack %d hits; the scenario does not exercise the gate", baseline.denyHits, baseline.ackHits)
			}
			if local.denyHits != 0 {
				t.Errorf("the locally denied attempt made %d evaluate call(s)", local.denyHits)
			}
			if local.ackHits != 0 || local.ackSpooled != 0 {
				t.Errorf("the ack prompt reached core %d time(s) and the spool %d time(s)", local.ackHits, local.ackSpooled)
			}
			if !slices.Equal(baseline.keys, local.keys) {
				t.Errorf("request keys differ with local constraints on:\n baseline %q\n local    %q", baseline.keys, local.keys)
			}
			for i, b := range local.bodies {
				for _, s := range alignLocalOnly {
					if bytes.Contains(b, []byte(s)) {
						t.Errorf("request %d carries %q", i, s)
					}
				}
			}
			if capture && !bytes.Contains(bytes.Join(baseline.bodies, nil), []byte("backend DTO rename is required")) {
				t.Error("capture on, yet the baseline ack prompt never reached core; the absence check is vacuous")
			}
		})
	}
}
