package constraints

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// driftRepo is an example-fe checkout (a .git entry is all repoDirOf needs)
// inside a workspace root, returned canonical.
func driftRepo(t *testing.T) (workspace, fe string) {
	t.Helper()
	_, canon := buildTree(t, map[string]string{
		"example-fe/.git/HEAD":                         "ref: refs/heads/main\n",
		"example-fe/package.json":                      "{}\n",
		"example-fe/src/api/auth.ts":                   "export const a = 1\n",
		"example-fe/src/components/pages/login/x.tsx":  "export function X() { return null }\n",
		"example-fe/src/components/ui/button.test.tsx": "it('renders', () => {})\n",
	}, nil)
	return canon, filepath.Join(canon, "example-fe")
}

// fedit is a full-coverage change to fe/rel adding lines.
func fedit(fe, rel string, added ...string) FileChange {
	p := filepath.Join(fe, filepath.FromSlash(rel))
	return FileChange{Path: p, CanonicalPath: p, Op: OpEdit, Added: added, Removed: []string{"x"}, Coverage: CoverageFull}
}

// goalState is a session with the demo goal over the login area, applied
// through ApplyExtraction as phase 1 applies it.
func goalState(t *testing.T, sid, workspace string, areas ...string) State {
	t.Helper()
	rev, err := QueuePrompt(scopeIn(workspace, sid), demoPrompt)
	if err != nil {
		t.Fatal(err)
	}
	r := demoResult(rev)
	r.AreaPaths = areas
	if !ApplyExtraction(sc(sid), rev, r) {
		t.Fatal("demo extraction not applied")
	}
	s, _ := Load(sc(sid))
	return s
}

func applyOpResult(t *testing.T, sid, op, goal string, areas ...string) bool {
	t.Helper()
	rev, err := QueuePrompt(sc(sid), "next prompt")
	if err != nil {
		t.Fatal(err)
	}
	return ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: op, Goal: goal, AreaPaths: areas})
}

func kinds(r DriftResult) []string { return r.Kinds() }

const loginArea = "example-fe/src/components/pages/login/**"

func TestDriftGoalOp_PreserveKeepsCounters(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "drift-preserve"
	goalState(t, sid, ws, loginArea)
	if _, err := Update(sc(sid), func(s *State) error {
		s.Drift.FilesInSegment = []string{filepath.Join(fe, "a.tsx")}
		driftAck(t, s, DriftAckException, "needed", DriftResult{Signals: []DriftSignal{{Kind: SignalDependencyManifest}}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := Load(sc(sid))
	if !applyOpResult(t, sid, lms.GoalPreserve, "") {
		t.Fatal("preserve not applied")
	}
	after, _ := Load(sc(sid))
	if after.Drift.Segment != before.Drift.Segment || !slices.Equal(after.Drift.FilesInSegment, before.Drift.FilesInSegment) ||
		len(after.Drift.Confirmations) != 1 || after.Extracted.Goal.Revision != before.Extracted.Goal.Revision {
		t.Fatalf("preserve changed drift state:\nbefore %+v\nafter  %+v", before.Drift, after.Drift)
	}
	if after.Drift.GoalOp != lms.GoalPreserve {
		t.Errorf("goal_op = %q", after.Drift.GoalOp)
	}
}

func TestDriftGoalOp_RefineWidensArea(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "drift-refine"
	goalState(t, sid, ws, loginArea)
	if _, err := Update(sc(sid), func(s *State) error {
		s.Drift.FilesInSegment = []string{filepath.Join(fe, "a.tsx")}
		driftAck(t, s, DriftAckException, "lockfile churn", DriftResult{Signals: []DriftSignal{{Kind: SignalDependencyManifest}}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := Load(sc(sid))
	if !applyOpResult(t, sid, lms.GoalRefine, "rework the login page and its API client", "example-fe/src/api/**") {
		t.Fatal("refine not applied")
	}
	s, _ := Load(sc(sid))
	if s.Extracted.Goal.Revision != before.Extracted.Goal.Revision+1 || s.Drift.Segment != before.Drift.Segment || len(s.Drift.FilesInSegment) != 1 {
		t.Fatalf("refine: rev %d->%d segment %d->%d files %v", before.Extracted.Goal.Revision, s.Extracted.Goal.Revision, before.Drift.Segment, s.Drift.Segment, s.Drift.FilesInSegment)
	}
	if !slices.Equal(s.Extracted.Goal.AreaPaths, []string{loginArea, "example-fe/src/api/**"}) {
		t.Fatalf("area not widened: %v", s.Extracted.Goal.AreaPaths)
	}
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{}); r.Asks() {
		t.Errorf("the widened area still asks: %+v", r.Signals)
	}
	r := EvaluateDrift(s, []FileChange{fedit(fe, "src/components/pages/login/package.json", "{}")}, DriftConfig{})
	if !slices.Equal(kinds(r), []string{SignalDependencyManifest}) || !Confirmed(s, r, "") {
		t.Errorf("refine dropped the exception: %+v %+v", r.Signals, s.Drift.Confirmations)
	}
}

func TestDriftGoalOp_ReplaceResetsSegmentAndConfirmations(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "drift-replace"
	goalState(t, sid, ws, loginArea)
	if _, err := Update(sc(sid), func(s *State) error {
		s.Drift.FilesInSegment = []string{filepath.Join(fe, "a.tsx"), filepath.Join(fe, "b.tsx")}
		driftAck(t, s, DriftAckException, "ok", DriftResult{Signals: []DriftSignal{{Kind: SignalOutsideArea, Dir: "src/api"}}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := Load(sc(sid))
	if !applyOpResult(t, sid, lms.GoalReplace, "fix the button colours", "example-fe/src/components/ui/**") {
		t.Fatal("replace not applied")
	}
	s, _ := Load(sc(sid))
	if s.Drift.Segment != before.Drift.Segment+1 || s.Drift.FilesInSegment != nil || s.Drift.Confirmations != nil {
		t.Fatalf("replace kept drift state: %+v", s.Drift)
	}
	r := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{})
	if !slices.Equal(kinds(Unconfirmed(s, r, "")), []string{SignalOutsideArea}) {
		t.Errorf("after replace the old exception still covers src/api: %+v", r)
	}
}

func TestDriftGoalOp_CompleteDisablesDrift(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "drift-complete"
	goalState(t, sid, ws, loginArea)
	if !applyOpResult(t, sid, lms.GoalComplete, "") {
		t.Fatal("complete not applied")
	}
	s, _ := Load(sc(sid))
	r := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x"), fedit(fe, "package.json", "{}")}, DriftConfig{})
	if r.Active || r.Asks() {
		t.Fatalf("drift ran on a completed goal: %+v", r)
	}
	if s.Drift.GoalOp != lms.GoalComplete {
		t.Errorf("goal_op = %q", s.Drift.GoalOp)
	}
}

func TestDriftGoalOp_PendingDefersGoalDependentSignals(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "drift-pending"
	goalState(t, sid, ws, loginArea)
	if _, err := QueuePrompt(scopeIn(ws, sid), "also the API"); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(sc(sid))
	if s.PendingExtraction == nil {
		t.Fatal("no pending extraction")
	}
	ch := []FileChange{fedit(fe, "src/api/auth.ts", "x"), fedit(fe, "package.json", "{}")}
	r := EvaluateDrift(s, ch, DriftConfig{MaxFiles: 1})
	if !slices.Equal(kinds(r), []string{SignalDependencyManifest, SignalFileCount}) {
		t.Fatalf("signals while pending = %v, want dependency_manifest and the explicit file budget", kinds(r))
	}
	if !slices.Contains(r.Defer, ch[0].CanonicalPath) {
		t.Errorf("outside path not deferred: %v", r.Defer)
	}
}

func TestDriftGoalOp_DeferredRecheckedAfterOp(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "drift-deferred"
	goalState(t, sid, ws, loginArea)
	rev, err := QueuePrompt(scopeIn(ws, sid), "tidy up")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := Load(sc(sid))
	api := fedit(fe, "src/api/auth.ts", "x")
	r := EvaluateDrift(s, []FileChange{api}, DriftConfig{})
	if r.Asks() {
		t.Fatalf("asked while pending: %+v", r)
	}
	if _, err := Update(sc(sid), func(s *State) error { CommitDrift(s, r, false, "", time.Now()); return nil }); err != nil {
		t.Fatal(err)
	}
	if !ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: lms.GoalRefine, AreaPaths: []string{"example-fe/src/components/**"}}) {
		t.Fatal("refine not applied")
	}
	s, _ = Load(sc(sid))
	in := fedit(fe, "src/components/pages/login/x.tsx", "y")
	r = EvaluateDrift(s, []FileChange{in}, DriftConfig{})
	if !r.Rechecked || len(r.Signals) != 1 || r.Signals[0].Kind != SignalOutsideArea || r.Signals[0].Path != "src/api/auth.ts" {
		t.Fatalf("deferred path not re-checked against the new area: %+v", r)
	}
	// Once the action passes (here: confirmed), the deferred list is cleared.
	if _, err := Update(sc(sid), func(s *State) error {
		driftAck(t, s, DriftAckException, "the api change was intended", r)
		CommitDrift(s, Unconfirmed(*s, r, ""), false, "", time.Now())
		if len(s.Drift.Deferred) != 1 {
			t.Fatal("a stale passing decision cleared the deferred path")
		}
		fresh := Unconfirmed(*s, EvaluateDrift(*s, []FileChange{in}, DriftConfig{}), "")
		if !fresh.Rechecked || fresh.Asks() {
			t.Fatalf("the locked retry did not pass after confirmation: %+v", fresh)
		}
		CommitDrift(s, fresh, false, "", time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if s, _ = Load(sc(sid)); s.Drift.Deferred != nil {
		t.Errorf("deferred kept after the re-check passed: %v", s.Drift.Deferred)
	}
}

func TestDriftGoalOp_PromptAAfterBUsesBArea(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "drift-race"
	revA, _ := QueuePrompt(scopeIn(ws, sid), "a long redesign brief for the whole app")
	revB, _ := QueuePrompt(scopeIn(ws, sid), "only fix the button colours")
	if !ApplyExtraction(sc(sid), revB, lms.ExtractResult{Revision: revB, Op: lms.GoalReplace, Goal: "fix the button colours",
		AreaPaths: []string{"example-fe/src/components/ui/**"}}) {
		t.Fatal("B not applied")
	}
	if ApplyExtraction(sc(sid), revA, lms.ExtractResult{Revision: revA, Op: lms.GoalReplace, Goal: "redesign everything",
		AreaPaths: []string{"example-fe/src/**"}}) {
		t.Fatal("A, older than B, was applied")
	}
	s, _ := Load(sc(sid))
	if s.Extracted.Goal.Text != "fix the button colours" || s.Drift.GoalOp != lms.GoalReplace || s.Drift.Segment != 1 {
		t.Fatalf("state after A-after-B: goal %q op %q segment %d", s.Extracted.Goal.Text, s.Drift.GoalOp, s.Drift.Segment)
	}
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/components/ui/button.tsx", "x")}, DriftConfig{}); r.Asks() {
		t.Errorf("an edit in B's area asked: %+v", r)
	}
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{}); !slices.Equal(kinds(r), []string{SignalOutsideArea}) {
		t.Errorf("an edit in A's area only did not ask: %+v", r)
	}
}

// --- EvaluateDrift ---------------------------------------------------------

func activeGoal(ws string, areas ...string) State {
	return State{SessionID: "s", Tool: testTool, AgentID: testAgent, ProjectRoot: ws, Extracted: Memory{Goal: Goal{Text: "rework the OpenBox login page", Status: GoalActive, AreaPaths: areas, Revision: 1}}}
}

func TestEvaluateDrift_OutsideArea(t *testing.T) {
	ws, fe := driftRepo(t)
	r := EvaluateDrift(activeGoal(ws, loginArea), []FileChange{fedit(fe, "src/api/auth.ts", "x"), fedit(fe, "src/components/pages/login/x.tsx", "y")}, DriftConfig{})
	if len(r.Signals) != 1 || r.Signals[0] != (DriftSignal{Kind: SignalOutsideArea, Path: "src/api/auth.ts", Dir: "src/api"}) {
		t.Fatalf("signals = %+v", r.Signals)
	}
	// An area written relative to the repo matches too.
	if r := EvaluateDrift(activeGoal(ws, "src/api"), []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{}); r.Asks() {
		t.Errorf("repo-relative area did not match: %+v", r)
	}
}

func TestEvaluateDrift_AbsoluteGoalAreaUsesNativePath(t *testing.T) {
	ws, repo := driftRepo(t)
	docs := filepath.Join(repo, "docs")
	changes := []FileChange{
		fedit(repo, "docs/guide.md", "in scope"),
		fedit(repo, "docs-extra/another.md", "out of scope"),
	}
	outside := DriftSignal{Kind: SignalOutsideArea, Path: "docs-extra/another.md", Dir: "docs-extra"}
	for _, area := range []string{docs, filepath.ToSlash(docs), filepath.ToSlash(docs) + "/**"} {
		got := EvaluateDrift(activeGoal(ws, area), changes, DriftConfig{}).Signals
		if !slices.Equal(got, []DriftSignal{outside}) {
			t.Errorf("absolute goal area %q produced %+v, want only %+v", area, got, outside)
		}
	}
	upper := strings.ToUpper(docs)
	if upper == docs {
		t.Fatal("test requires a mixed-case path")
	}
	if filepath.Separator == '\\' {
		for _, area := range []string{upper, filepath.ToSlash(upper) + "/**"} {
			got := EvaluateDrift(activeGoal(ws, area), changes, DriftConfig{}).Signals
			if !slices.Equal(got, []DriftSignal{outside}) {
				t.Errorf("case-varied Windows goal area %q produced %+v, want only %+v", area, got, outside)
			}
		}
	} else if got := EvaluateDrift(activeGoal(ws, upper), changes[:1], DriftConfig{}).Signals; !slices.Equal(kinds(DriftResult{Signals: got}), []string{SignalOutsideArea}) {
		t.Errorf("case-varied POSIX goal area unexpectedly covered docs/guide.md: %+v", got)
	}
}

func TestEvaluateDrift_FileCount(t *testing.T) {
	ws, fe := driftRepo(t)
	s := activeGoal(ws)
	s.Drift.FilesInSegment = []string{filepath.Join(fe, "a.ts"), filepath.Join(fe, "b.ts")}
	cfg := DriftConfig{MaxFiles: 2}
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "a.ts", "x")}, cfg); r.Asks() {
		t.Fatalf("a file already in the segment asked: %+v", r)
	}
	r := EvaluateDrift(s, []FileChange{fedit(fe, "c.ts", "x")}, cfg)
	if !slices.Equal(kinds(r), []string{SignalFileCount}) || r.Signals[0].Path != "c.ts" {
		t.Fatalf("signals = %+v", r.Signals)
	}
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "c.ts", "x")}, DriftConfig{}); r.Asks() {
		t.Errorf("3 files asked under the default of %d: %+v", DefaultMaxFiles, r)
	}
}

func TestEvaluateDrift_DependencyManifest(t *testing.T) {
	ws, fe := driftRepo(t)
	s := activeGoal(ws)
	for _, name := range []string{"package.json", "pnpm-lock.yaml", "go.sum", "Cargo.lock", "uv.lock", "requirements-dev.txt", "deps.lock"} {
		r := EvaluateDrift(s, []FileChange{fedit(fe, name, "x")}, DriftConfig{ManifestNames: []string{"deps.lock"}})
		if !slices.Equal(kinds(r), []string{SignalDependencyManifest}) {
			t.Errorf("%s: signals = %+v", name, r.Signals)
		}
	}
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/package.ts", "x")}, DriftConfig{}); r.Asks() {
		t.Errorf("an ordinary file asked: %+v", r)
	}
}

func TestEvaluateDrift_TestRemoved(t *testing.T) {
	ws, fe := driftRepo(t)
	s := activeGoal(ws)
	del := fedit(fe, "src/components/ui/button.test.tsx")
	del.Op, del.Added, del.Removed = OpDelete, nil, nil
	emptied := fedit(fe, "src/components/ui/button.test.tsx")
	emptied.Op, emptied.Removed, emptied.Added = OpWrite, []string{"it('renders', () => {})"}, nil
	for name, fc := range map[string]FileChange{"deleted": del, "emptied": emptied} {
		if r := EvaluateDrift(s, []FileChange{fc}, DriftConfig{}); !slices.Equal(kinds(r), []string{SignalTestRemoved}) {
			t.Errorf("%s: signals = %+v", name, r.Signals)
		}
	}
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/components/ui/button.test.tsx", "it('works', () => {})")}, DriftConfig{}); r.Asks() {
		t.Errorf("an edited test asked: %+v", r)
	}
}

// A change that adds tests never counts as removing or skipping one: a new
// test that skips itself in short mode, written by a file tool or by a
// shell here-document into a new test file.
func TestEvaluateDrift_AddedTestIsNotARemovedTest(t *testing.T) {
	ws, fe := driftRepo(t)
	s := activeGoal(ws)
	added := fedit(fe, "src/x_test.go", "func TestTimelineIntegrationPausedHooksLeaveNoTrace(t *testing.T) {",
		"\tif testing.Short() {", "\t\tt.Skip(\"builds and executes the CLI\")", "\t}", "}")
	newFile := fedit(fe, "src/zz_probe_test.go", "package x", "", "import \"testing\"", "",
		"func TestProbe(t *testing.T) {", "\tt.Skip(\"probe\")", "}")
	for name, fc := range map[string]FileChange{"added test": added, "new test file": newFile} {
		if r := EvaluateDrift(s, []FileChange{fc}, DriftConfig{}); slices.Contains(kinds(r), SignalTestRemoved) {
			t.Errorf("%s: signals = %+v", name, r.Signals)
		}
	}
	shell := ClassifyCall("Bash", mustJSON(map[string]string{"command": "cat > " + fe + "/src/zz_probe_test.go <<'EOF'\npackage x\n\nimport \"testing\"\n\nfunc TestProbe(t *testing.T) { t.Skip(\"probe\") }\nEOF"}),
		ws, nil, nil).DriftChanges()
	if r := EvaluateDrift(s, shell, DriftConfig{}); slices.Contains(kinds(r), SignalTestRemoved) {
		t.Errorf("a here-document creating a test file: signals = %+v", r.Signals)
	}
	decorated := fedit(fe, "tests/test_probe.py", "@pytest.mark.skip(reason='wip')", "def test_probe():", "    assert True")
	if r := EvaluateDrift(s, []FileChange{decorated}, DriftConfig{}); slices.Contains(kinds(r), SignalTestRemoved) {
		t.Errorf("a new decorated python test: signals = %+v", r.Signals)
	}
	// Skipping a test that already existed still counts: the edit carries
	// the existing declaration as context, or a rewrite keeps it.
	decl := "func TestLogin(t *testing.T) {"
	ctx := FileChange{Path: filepath.Join(fe, "src/x_test.go"), Op: OpEdit, Coverage: CoverageFull,
		Removed: []string{decl}, Added: []string{decl, "\tt.Skip(\"flaky\")"}}
	rewrite := FileChange{Path: filepath.Join(fe, "src/x_test.go"), Op: OpWrite, Coverage: CoverageFull,
		Removed: []string{"package x", decl, "\tcheck(t)", "}"}, Added: []string{"package x", decl, "\tt.Skip(\"flaky\")", "\tcheck(t)", "}"}}
	existingPy := FileChange{Path: filepath.Join(fe, "tests/test_login.py"), Op: OpEdit, Coverage: CoverageFull,
		Removed: []string{"def test_login():"}, Added: []string{"@pytest.mark.skip(reason='x')", "def test_login():"}}
	for name, fc := range map[string]FileChange{"edit with context": ctx, "rewrite": rewrite, "decorator on an existing test": existingPy} {
		if r := EvaluateDrift(s, []FileChange{fc}, DriftConfig{}); !slices.Contains(kinds(r), SignalTestRemoved) {
			t.Errorf("%s: a skip added to an existing test was missed: %+v", name, r.Signals)
		}
	}
}

// Whether a test is new is decided by its name: a test the file already
// declares (on disk or in the lines the change replaces) is existing, even
// when the change also edits its declaration line, and a test that takes a
// removed test's place counts as that test. Through every write tool.
func TestEvaluateDrift_SkipInAnEditedTestDeclaration(t *testing.T) {
	ws, fe := driftRepo(t)
	s := activeGoal(ws)
	write := func(rel, body string) string {
		p := filepath.Join(fe, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	goFile := write("src/login_test.go", "package x\n\nimport \"testing\"\n\nfunc TestLogin(t *testing.T) {\n\tcheck(t)\n}\n\nfunc TestLogout(t *testing.T) {\n\tcheck(t)\n}\n")
	pyFile := write("tests/test_login.py", "def test_x():\n    assert ok()\n")
	jsFile := write("src/login.test.ts", "it('does x', () => {\n  expect(x()).toBe(1)\n})\n")
	edit := func(p, oldS, newS string) []FileChange {
		return Normalise("Edit", mustJSON(map[string]string{"file_path": p, "old_string": oldS, "new_string": newS}), ws, nil)
	}
	cases := map[string][]FileChange{
		"go declaration with a trailing comment": edit(goFile, "func TestLogin(t *testing.T) {\n\tcheck(t)",
			"func TestLogin(t *testing.T) { // flaky\n\tt.Skip(\"flaky\")\n\tcheck(t)"),
		"renamed go test": edit(goFile, "func TestLogin(t *testing.T) {\n\tcheck(t)",
			"func TestLoginRenamed(t *testing.T) {\n\tt.Skip(\"flaky\")\n\tcheck(t)"),
		"go test declared on disk, outside the edit": edit(goFile, "package x\n",
			"package x\n\nfunc TestLogout(t *testing.T) {\n\tt.Skip(\"flaky\")\n}\n"),
		"decorator over an edited python declaration": edit(pyFile, "def test_x():",
			"@pytest.mark.skip(reason='x')\ndef test_x():  # x"),
		"python parameter plus pytest.skip": edit(pyFile, "def test_x():\n    assert ok()",
			"def test_x(a):\n    pytest.skip('x')\n    assert ok()"),
		"js title tweak plus this.skip": edit(jsFile, "it('does x', () => {",
			"it('does x ', () => {\n  this.skip()"),
		"whole-file write that renames a test": Normalise("Write", mustJSON(map[string]string{"file_path": goFile,
			"content": "package x\n\nimport \"testing\"\n\nfunc TestLoginV2(t *testing.T) {\n\tt.Skip(\"x\")\n\tcheck(t)\n}\n\nfunc TestLogout(t *testing.T) {\n\tcheck(t)\n}\n"}), ws, nil),
		// A new test, then (past context the patch keeps) a skip inside an
		// existing one: the context ends the new test.
		"apply_patch: a new test, then a skip in an existing one": Normalise("apply_patch", mustJSON(map[string]string{"command": "*** Begin Patch\n*** Update File: " + goFile +
			"\n@@\n import \"testing\"\n+\n+func TestNew(t *testing.T) {\n+\tcheck(t)\n+}\n \n func TestLogin(t *testing.T) {\n+\tt.Skip(\"flaky\")\n \tcheck(t)\n*** End Patch"}), ws, nil),
		"apply_patch renaming a test": Normalise("apply_patch", mustJSON(map[string]string{"command": "*** Begin Patch\n*** Update File: " + goFile +
			"\n@@\n-func TestLogin(t *testing.T) {\n+func TestLoginX(t *testing.T) {\n+\tt.Skip(\"flaky\")\n \tcheck(t)\n*** End Patch"}), ws, nil),
	}
	for name, changes := range cases {
		if r := EvaluateDrift(s, changes, DriftConfig{}); !slices.Contains(kinds(r), SignalTestRemoved) {
			t.Errorf("%s: an added skip was missed: %+v (changes %+v)", name, r.Signals, changes)
		}
	}
	// Adding a test stays quiet through the same tools.
	quiet := map[string][]FileChange{
		"edit adding a new go test": edit(goFile, "func TestLogout(t *testing.T) {",
			"func TestNewProbe(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip(\"builds the CLI\")\n\t}\n}\n\nfunc TestLogout(t *testing.T) {"),
		"apply_patch adding a new go test": Normalise("apply_patch", mustJSON(map[string]string{"command": "*** Begin Patch\n*** Update File: " + goFile +
			"\n@@\n func TestLogout(t *testing.T) {\n \tcheck(t)\n }\n+\n+func TestNewProbe(t *testing.T) {\n+\tt.Skip(\"probe\")\n+}\n*** End Patch"}), ws, nil),
		"new python test with a skip decorator": edit(pyFile, "def test_x():",
			"@pytest.mark.skip(reason='wip')\ndef test_new():\n    pass\n\ndef test_x():"),
		// A newly declared skipped test is a new test.
		"new js it.skip, xit and test.skip": edit(jsFile, "it('does x', () => {",
			"it.skip('new one', () => {})\nxit('new two', () => {})\ntest.skip('new three', () => {})\n\nit('does x', () => {"),
	}
	// Skipping an existing JS test by its declaration still counts.
	for name, changes := range map[string][]FileChange{
		"existing js test turned into it.skip": edit(jsFile, "it('does x', () => {", "it.skip('does x', () => {"),
		"existing js test turned into xit":     edit(jsFile, "it('does x', () => {", "xit('does x', () => {"),
	} {
		if r := EvaluateDrift(s, changes, DriftConfig{}); !slices.Contains(kinds(r), SignalTestRemoved) {
			t.Errorf("%s: an added skip was missed: %+v", name, r.Signals)
		}
	}
	for name, changes := range quiet {
		if r := EvaluateDrift(s, changes, DriftConfig{}); slices.Contains(kinds(r), SignalTestRemoved) {
			t.Errorf("%s: adding a test counted as skipping one: %+v", name, r.Signals)
		}
	}
}

func TestEvaluateDrift_SkipMarker(t *testing.T) {
	ws, fe := driftRepo(t)
	s := activeGoal(ws)
	for _, line := range []string{"@pytest.mark.skip(reason='x')", "\tt.Skip(\"flaky\")"} {
		if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/x.test.ts", line)}, DriftConfig{}); !slices.Equal(kinds(r), []string{SignalTestRemoved}) {
			t.Errorf("%q: signals = %+v", line, r.Signals)
		}
	}
	// A JS skip variant declares a test: it skips one when it replaces that
	// test's declaration.
	for skipped, was := range map[string]string{"it.skip('renders', () => {})": "it('renders', () => {})",
		"xit('a', f)": "it('a', f)", "xdescribe('b', f)": "describe('b', f)"} {
		fc := fedit(fe, "src/x.test.ts", skipped)
		fc.Removed = []string{was}
		if r := EvaluateDrift(s, []FileChange{fc}, DriftConfig{}); !slices.Equal(kinds(r), []string{SignalTestRemoved}) {
			t.Errorf("%q: signals = %+v", skipped, r.Signals)
		}
	}
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/x.ts", "const skipped = true")}, DriftConfig{}); r.Asks() {
		t.Errorf("a plain line asked: %+v", r)
	}
}

func TestEvaluateDrift_NoGoalNoSignal(t *testing.T) {
	ws, fe := driftRepo(t)
	s := State{SessionID: "s", Tool: testTool, AgentID: testAgent, ProjectRoot: ws}
	r := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x"), fedit(fe, "package.json", "{}"), {Op: OpWrite, Coverage: CoverageUnavailable}}, DriftConfig{})
	if r.Active || r.Asks() {
		t.Fatalf("no goal, yet drift ran: %+v", r)
	}
	off := false
	if r := EvaluateDrift(activeGoal(ws, loginArea), []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{Enabled: &off}); r.Active {
		t.Errorf("drift.enabled=false, yet drift ran: %+v", r)
	}
}

func TestEvaluateDrift_ActiveWithZeroConstraints(t *testing.T) {
	ws, fe := driftRepo(t)
	s := activeGoal(ws, loginArea)
	if len(s.Extracted.Constraints) != 0 || HasActiveChecks(s) {
		t.Fatal("the fixture has constraints")
	}
	r := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{})
	if !r.Active || !slices.Equal(kinds(r), []string{SignalOutsideArea}) {
		t.Fatalf("drift with zero constraints: %+v", r)
	}
}

func TestEvaluateDrift_UnsupportedMutationUnavailable(t *testing.T) {
	ws, fe := driftRepo(t)
	ch := Normalise("Bash", json.RawMessage(`{"command":"echo hi > \"$OUT\""}`), fe, nil)
	if len(ch) != 1 || ch[0].Coverage != CoverageUnavailable {
		t.Fatalf("fixture: %+v", ch)
	}
	r := EvaluateDrift(activeGoal(ws, loginArea), ch, DriftConfig{})
	if !r.Unavailable || r.ReasonCode != ReasonUnsupportedMutation || !r.Asks() {
		t.Fatalf("an unreadable write passed silently: %+v", r)
	}
}

// failLMS is a helper socket that fails the test on any connection.
func failLMS(t *testing.T) (*lms.Client, *atomic.Int32) {
	t.Helper()
	return judgeHelper(t, helperError(lms.CodeModelNotReady))
}

func TestEvaluateDrift_NoModelCall(t *testing.T) {
	ws, fe := driftRepo(t)
	cl, calls := failLMS(t)
	s := activeGoal(ws, loginArea)
	// The decision path the hook runs: the question (the only model call)
	// is asked only for a trigger.
	for _, ch := range [][]FileChange{
		{fedit(fe, "src/components/pages/login/x.tsx", "y")},
		{fedit(fe, "src/components/pages/login/y.tsx", "z")},
	} {
		if r := DecideDrift(s, ch, DriftConfig{}, ActionKey("Edit", ch), Attempt{}); r.Asks() {
			DriftQuestion(context.Background(), cl, s, r)
		}
	}
	time.Sleep(20 * time.Millisecond)
	if n := calls.Load(); n != 0 {
		t.Fatalf("drift made %d model call(s) without a trigger", n)
	}
}

// driftHelper answers drift ops with a fixed question.
func driftHelper(t *testing.T, question string) *lms.Client {
	t.Helper()
	return &lms.Client{Respond: func(context.Context, lms.Request) (lms.Result, error) {
		return json.Marshal(lms.DriftResult{Question: question})
	}}
}

func TestDriftQuestionUsesHelperAnswer(t *testing.T) {
	ws, _ := driftRepo(t)
	q := "You asked: rework the login page. The agent is now editing `src/api/auth.ts`, outside that area."
	got := DriftQuestion(context.Background(), driftHelper(t, q+"\n"), activeGoal(ws), DriftResult{Signals: []DriftSignal{{Kind: SignalOutsideArea, Path: "src/api/auth.ts"}}})
	if got != q {
		t.Fatalf("question = %q", got)
	}
	if strings.Contains(got, "\n") {
		t.Error("a newline survived")
	}
}

// A write outside the project under the system's temporary directory is
// scratch, whoever made the folder (an agent's scratchpad, mktemp -d,
// %TEMP% on Windows): never outside the goal's area. A write into the
// project, or anywhere else outside it, still is.
func TestEvaluateDrift_ScratchIsNotOutsideArea(t *testing.T) {
	ws, fe := driftRepo(t)
	s := activeGoal(ws, loginArea)
	tmp := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	restore := SetTempDirs([]string{tmp})
	t.Cleanup(restore)
	ch := func(p string) FileChange {
		return FileChange{Path: p, CanonicalPath: p, Op: OpWrite, Added: []string{"x"}, Coverage: CoverageFull}
	}
	for _, p := range []string{
		filepath.Join(tmp, "claude-501", "-proj", "f9cc887a", "scratchpad", "t.ts"),
		filepath.Join(tmp, "tmp.XXXXXXXXXX", "probe.sh"),
		filepath.Join(tmp, "openbox-pr47-48.XXXXXX", "tree", "main.go"),
		// A probe's dependency manifest is not the project's.
		filepath.Join(tmp, "claude-501", "-proj", "f9cc887a", "scratchpad", "fixprobe", "package.json"),
	} {
		if r := EvaluateDrift(s, []FileChange{ch(p)}, DriftConfig{}); r.Asks() {
			t.Fatalf("scratch file %s = %+v", p, r.Signals)
		}
	}
	if r := EvaluateDrift(s, []FileChange{ch(filepath.Join(home, ".zshrc"))}, DriftConfig{}); !r.Asks() {
		t.Fatal("a write outside the project and outside the temporary directory was exempt")
	}
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{}); !r.Asks() {
		t.Fatal("work outside the area still asks")
	}
	// A project that itself sits under the temporary directory keeps its
	// own files out of scratch.
	t.Cleanup(SetTempDirs([]string{filepath.Dir(ws)}))
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{}); !r.Asks() {
		t.Fatal("a project under the temporary directory was taken for scratch")
	}
}

// A model question about another file (the goal's, or an earlier call's) is
// not put to the developer for this call: the fixed question names the file
// this call writes.
func TestDriftQuestionMustNameTheCallsOwnFile(t *testing.T) {
	ws, _ := driftRepo(t)
	s := activeGoal(ws)
	s.Extracted.Goal.Text = "Create example-backend/src/auth.ts with the content export const token = 1"
	r := DriftResult{Signals: []DriftSignal{{Kind: SignalOutsideArea, Path: "example-fe/src/login-check.ts"}}}
	got := DriftQuestion(context.Background(), driftHelper(t, "Is creating example-backend/src/auth.ts with the content export const token = 1 intended?\n"), s, r)
	if got != "Editing example-fe/src/login-check.ts is outside the area the goal covers." {
		t.Fatalf("question = %q, want one about example-fe/src/login-check.ts", got)
	}
}
