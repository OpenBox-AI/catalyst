package constraints

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// judgeHelper is a fake helper on a real socket answering judge ops with
// answer(req); it counts the calls.
func judgeHelper(t *testing.T, answer func(lms.Request) lms.Response) (*lms.Client, *atomic.Int32) {
	t.Helper()
	n := new(atomic.Int32)
	return &lms.Client{Respond: func(ctx context.Context, req lms.Request) (lms.Result, error) {
		n.Add(1)
		done := make(chan lms.Response, 1)
		go func() { done <- answer(req) }()
		select {
		case resp := <-done:
			if resp.Error != nil {
				return nil, resp.Error
			}
			return lms.Result(resp.Result), nil
		case <-ctx.Done():
			return nil, &lms.Error{Code: lms.CodeTimeout}
		}
	}}, n
}

func verdict(v string) func(lms.Request) lms.Response {
	return func(lms.Request) lms.Response {
		r, _ := json.Marshal(lms.JudgeResult{Verdict: v, Reason: "a sentence"})
		return lms.Response{OK: true, Result: r}
	}
}

func helperError(code string) func(lms.Request) lms.Response {
	return func(lms.Request) lms.Response { return lms.Response{Error: &lms.Error{Code: code}} }
}

var (
	enforce = Eligibility{Verdict: VerdictEnforce, Evidence: "component-reuse-m3plus-27.0.json"}
	advise  = Eligibility{Verdict: VerdictAdvise, Reason: EligAgentDraft}
)

const newButtonSrc = "export function NewButton({ label, onClick }: { label: string; onClick: () => void }) {\n" +
	"  return <button onClick={onClick}>{label}</button>\n}"

// reuseFixture is a repo root, an index holding Button (and NewButton
// itself, as after a PostToolUse refresh), and a session state.
func reuseFixture(t *testing.T) (root string, idx Index, s State) {
	t.Helper()
	root = t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	idx = Index{Components: []Component{
		{Name: "Button", Path: "src/components/Button.tsx", Props: []string{"asChild", "className", "size", "variant"}},
		{Name: "NewButton", Path: "src/components/NewButton.tsx", Props: []string{"label", "onClick"}},
		{Name: "Card", Path: "src/components/Card.tsx", Props: []string{"title"}},
	}}
	return root, idx, State{SessionID: "judged-sess", Tool: testTool, AgentID: testAgent, ProjectRoot: root}
}

func newComponent(root, rel, src string) []FileChange {
	p := filepath.Join(root, filepath.FromSlash(rel))
	return []FileChange{{Path: p, CanonicalPath: p, Op: OpWrite, Added: strings.Split(src, "\n"), Coverage: CoverageFull}}
}

func runReuse(t *testing.T, s State, root string, idx Index, cl *lms.Client, elig Eligibility, ch []FileChange) Finding {
	t.Helper()
	return RunJudged(context.Background(), ReuseCheck(s, root), ch, idx, cl, elig)
}

func TestRunJudged_NoTrigger(t *testing.T) {
	root, idx, s := reuseFixture(t)
	cl, calls := judgeHelper(t, verdict("FAIL"))
	for _, ch := range [][]FileChange{
		newComponent(root, "src/lib/util.ts", "export const util = 1"),
		newComponent(root, "src/pages/home.tsx", "const local = 1"),
	} {
		if f := runReuse(t, s, root, idx, cl, enforce, ch); f.Result != ResultPass || f.Reason != JudgedNoTrigger {
			t.Errorf("%s: %+v", ch[0].Path, f)
		}
	}
	if calls.Load() != 0 {
		t.Error("the judge ran without a trigger")
	}
}

func TestRunJudged_BelowThreshold(t *testing.T) {
	root, idx, s := reuseFixture(t)
	cl, calls := judgeHelper(t, verdict("FAIL"))
	f := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/IconBadge.tsx", "export function IconBadge({ title }: P) { return null }"))
	if f.Result != ResultPass || f.Reason != JudgedNoCandidate || calls.Load() != 0 {
		t.Fatalf("%+v, %d judge calls", f, calls.Load())
	}
}

func TestRunJudged_Pass(t *testing.T) {
	root, idx, s := reuseFixture(t)
	cl, calls := judgeHelper(t, verdict("PASS"))
	f := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", newButtonSrc))
	if f.Result != ResultPass || f.Reason != JudgedPass || calls.Load() != 1 {
		t.Fatalf("%+v, %d judge calls", f, calls.Load())
	}
}

func TestRunJudged_FailEnforce(t *testing.T) {
	root, idx, s := reuseFixture(t)
	var got lms.JudgePayload
	cl, _ := judgeHelper(t, func(req lms.Request) lms.Response {
		_ = json.Unmarshal(req.Payload, &got)
		return verdict("FAIL")(req)
	})
	f := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", newButtonSrc))
	if f.Result != ResultViolation || f.Reason != JudgedFail || f.Match != "Reuse `Button` (src/components/Button.tsx)?" {
		t.Fatalf("%+v", f)
	}
	if len(f.Fingerprint) != 64 || strings.ToLower(f.Fingerprint) != f.Fingerprint {
		t.Errorf("fingerprint %q is not 64 lowercase hex", f.Fingerprint)
	}
	for _, c := range got.Candidates {
		if c.Path == "src/components/NewButton.tsx" {
			t.Errorf("the judged file was its own candidate: %+v", got.Candidates)
		}
	}
	if got.RuleText != ReuseRuleText || !strings.Contains(got.Hunk, "NewButton") {
		t.Errorf("payload = %+v", got)
	}
	var st State
	f2, deny := RecordJudged(&st, f, enforce, Attempt{ID: "toolu_1", Fingerprint: "fp"}, time.Now())
	if !deny || st.Judged.Pending == nil || st.Judged.Verdict != VerdictEnforce || f2.ID == "" {
		t.Fatalf("an enforced violation did not deny: %+v %+v", f2, st.Judged)
	}
}

func TestRunJudged_FailAdvise(t *testing.T) {
	root, idx, s := reuseFixture(t)
	cl, _ := judgeHelper(t, verdict("FAIL"))
	f := runReuse(t, s, root, idx, cl, advise, newComponent(root, "src/components/NewButton.tsx", newButtonSrc))
	if f.Result != ResultAdvisory || f.Reason != JudgedFail {
		t.Fatalf("%+v", f)
	}
	var st State
	a := Attempt{ID: "toolu_2", Fingerprint: "fp2"}
	if _, deny := RecordJudged(&st, f, advise, a, time.Now()); deny {
		t.Fatal("advise evidence denied")
	}
	if st.Interruptions.Total != 0 {
		t.Error("an advisory finding counted as an interruption")
	}
	notes := TakeAdvisory(&st, Attempt{ID: "toolu_2"})
	if len(notes) != 1 || !strings.Contains(notes[0], "Reuse `Button` (src/components/Button.tsx)?") {
		t.Fatalf("advisory notes = %q", notes)
	}
	if TakeAdvisory(&st, a) != nil {
		t.Error("a note was delivered twice")
	}
}

func TestRunJudged_UnsureUnavailable(t *testing.T) {
	root, idx, s := reuseFixture(t)
	cl, _ := judgeHelper(t, verdict("UNSURE"))
	f := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", newButtonSrc))
	if f.Result != ResultUnavailable || f.Reason != JudgedUnsure {
		t.Fatalf("%+v", f)
	}
	for _, code := range []string{lms.CodeRefusal, lms.CodeGuardrail} {
		cl, _ := judgeHelper(t, helperError(code))
		if f := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", newButtonSrc)); f.Result != ResultUnavailable || f.Reason != lms.CodeRefusal {
			t.Errorf("%s: %+v", code, f)
		}
	}
}

func TestRunJudged_TimeoutUnavailable(t *testing.T) {
	root, idx, s := reuseFixture(t)
	slow, _ := judgeHelper(t, func(req lms.Request) lms.Response {
		time.Sleep(300 * time.Millisecond)
		return verdict("FAIL")(req)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	f := RunJudged(ctx, ReuseCheck(s, root), newComponent(root, "src/components/NewButton.tsx", newButtonSrc), idx, slow, enforce)
	if f.Result != ResultUnavailable || f.Reason != lms.CodeTimeout {
		t.Fatalf("client deadline: %+v", f)
	}
	cl, _ := judgeHelper(t, helperError(lms.CodeTimeout))
	if f := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", newButtonSrc)); f.Result != ResultUnavailable || f.Reason != lms.CodeTimeout {
		t.Fatalf("model timeout: %+v", f)
	}
}

func TestRunJudged_QueuePressureUnavailable(t *testing.T) {
	root, idx, s := reuseFixture(t)
	cl, _ := judgeHelper(t, helperError(lms.CodeQueuePressure))
	f := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", newButtonSrc))
	if f.Result != ResultUnavailable || f.Reason != lms.CodeQueuePressure {
		t.Fatalf("%+v", f)
	}
}

func TestRunJudged_MissingHelper(t *testing.T) {
	root, idx, s := reuseFixture(t)
	absent := &lms.Client{Selection: lms.Selection{Reason: "test provider unavailable"}}
	for name, cl := range map[string]*lms.Client{"provider unavailable": absent, "no client": nil} {
		reason := JudgedNoHelper
		if cl != nil {
			reason = lms.CodeModelNotReady
		}
		if f := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", newButtonSrc)); f.Result != ResultUnavailable || f.Reason != reason {
			t.Errorf("%s: %+v", name, f)
		}
	}
	if got := judgeErrorCode(lms.Unavailable{Code: lms.UnavailablePeerRejected}); got != JudgedPeerUnverified {
		t.Errorf("peer rejected maps to %q", got)
	}
}

func TestRunJudged_DeterministicOnlySkipsJudge(t *testing.T) {
	root, idx, s := reuseFixture(t)
	cl, calls := judgeHelper(t, verdict("FAIL"))
	elig := Eligibility{Verdict: VerdictDeterministicOnly, Evidence: "x.json", Reason: EligAllUnsure}
	f := runReuse(t, s, root, idx, cl, elig, newComponent(root, "src/components/NewButton.tsx", newButtonSrc))
	if f.Result != ResultPass || f.Reason != JudgedDeterministicOnly || calls.Load() != 0 {
		t.Fatalf("%+v, %d judge calls", f, calls.Load())
	}
	var st State
	RecordJudged(&st, f, elig, Attempt{ID: "a"}, time.Now())
	if st.Judged == nil || st.Judged.Verdict != VerdictDeterministicOnly {
		t.Errorf("session state does not say deterministic-only: %+v", st.Judged)
	}
}

// judgedAttempt runs one judged action the way the gate does: the judge
// outside the lock, then the record and the count under Update.
func judgedAttempt(t *testing.T, sid, root string, idx Index, cl *lms.Client, n int) (Finding, bool) {
	t.Helper()
	s, _ := Load(sc(sid))
	src := newButtonSrc + "\n// variant " + string(rune('a'+n))
	f := RunJudged(context.Background(), ReuseCheck(s, root), newComponent(root, "src/components/NewButton.tsx", src), idx, cl, enforce)
	var deny bool
	if _, err := Update(sc(sid), func(st *State) error {
		f, deny = RecordJudged(st, f, enforce, Attempt{ID: "toolu_" + string(rune('a'+n)), Fingerprint: "fp" + string(rune('a'+n))}, time.Now())
		if deny {
			CountInterruption(st, CauseJudged)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f, deny
}

func TestRunJudged_FindingsPastTheCapRespectCap(t *testing.T) {
	isolate(t)
	root, idx, _ := reuseFixture(t)
	cl, calls := judgeHelper(t, verdict("FAIL"))
	const sid = "judged-cap"
	denies := 0
	var last Finding
	for i := 0; i <= JudgedCap; i++ {
		f, deny := judgedAttempt(t, sid, root, idx, cl, i)
		if deny {
			denies++
		}
		last = f
	}
	s, _ := Load(sc(sid))
	if denies != JudgedCap || s.Interruptions.Judged != JudgedCap || s.Interruptions.Total != JudgedCap {
		t.Fatalf("denies %d, interruptions %+v; want %d", denies, s.Interruptions, JudgedCap)
	}
	if last.Result != ResultCapped || calls.Load() != JudgedCap {
		t.Fatalf("one past the cap: %+v after %d judge calls", last, calls.Load())
	}
}

func TestRunJudged_ConcurrentAsksAtomicCap(t *testing.T) {
	isolate(t)
	root, idx, _ := reuseFixture(t)
	cl, _ := judgeHelper(t, verdict("FAIL"))
	const sid = "judged-race"
	if _, err := Update(sc(sid), func(s *State) error {
		s.Interruptions = Interruptions{Total: JudgedCap - 1, Judged: JudgedCap - 1, ByCause: map[string]int{CauseJudged: JudgedCap - 1}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var denies atomic.Int32
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, deny := judgedAttempt(t, sid, root, idx, cl, i); deny {
				denies.Add(1)
			}
		}(i)
	}
	wg.Wait()
	s, _ := Load(sc(sid))
	if denies.Load() != 1 || s.Interruptions.Judged != JudgedCap {
		t.Fatalf("two simultaneous asks one below the cap: %d denies, judged count %d", denies.Load(), s.Interruptions.Judged)
	}
}

func TestRunJudged_ChangedContentNewFingerprint(t *testing.T) {
	root, idx, s := reuseFixture(t)
	cl, _ := judgeHelper(t, verdict("FAIL"))
	a := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", newButtonSrc))
	again := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", newButtonSrc+"  "))
	b := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", strings.Replace(newButtonSrc, "<button", "<button type=\"button\"", 1)))
	if a.Fingerprint == "" || a.Fingerprint != again.Fingerprint {
		t.Fatalf("trailing whitespace changed the fingerprint: %q vs %q", a.Fingerprint, again.Fingerprint)
	}
	if a.Fingerprint == b.Fingerprint {
		t.Fatal("changed content kept the fingerprint")
	}
	s.Suppressions = []Suppression{signed(t, s, Suppression{ConstraintUID: ReuseUID, CheckKind: KindJudged, Path: a.Path, Fingerprint: a.Fingerprint})}
	if f := runReuse(t, s, root, idx, cl, enforce, newComponent(root, "src/components/NewButton.tsx", strings.Replace(newButtonSrc, "<button", "<button type=\"button\"", 1))); f.Result != ResultViolation {
		t.Errorf("a suppression of the old content covered the new: %+v", f)
	}
}

func TestRunJudged_Suppressed(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	root, idx, s := reuseFixture(t)
	cl, calls := judgeHelper(t, verdict("FAIL"))
	ch := newComponent(root, "src/components/NewButton.tsx", newButtonSrc)
	first := runReuse(t, s, root, idx, cl, enforce, ch)
	// The developer answers `ack reuse exception`: that component passes.
	st := State{SessionID: s.SessionID, Tool: s.Tool, AgentID: s.AgentID, ProjectRoot: s.ProjectRoot}
	RecordJudged(&st, first, enforce, Attempt{ID: "toolu_s", Fingerprint: "fps"}, time.Now())
	if line := reuseAck(t, &st, ReuseAckException, "NewButton has a different focus ring"); !strings.Contains(line, "retry") {
		t.Fatalf("ack line = %q", line)
	}
	before := calls.Load()
	f := runReuse(t, st, root, idx, cl, enforce, ch)
	if f.Result != ResultSuppressed || calls.Load() != before {
		t.Fatalf("%+v after %d more judge calls", f, calls.Load()-before)
	}
}
