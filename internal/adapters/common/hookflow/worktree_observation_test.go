package hookflow

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func BenchmarkScanWorktree(b *testing.B) {
	root := constraints.Canonical(b.TempDir())
	old := time.Now().Add(-time.Hour)
	for i := range 4000 {
		path := filepath.Join(root, fmt.Sprintf("file-%04d", i))
		if err := os.WriteFile(path, []byte("fixture\n"), 0600); err != nil {
			b.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			b.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			b.Fatalf("%v: %s", err, out)
		}
	}
	for _, name := range []string{"cold", "warm"} {
		b.Run(name, func(b *testing.B) {
			benchmarkSnapshot(b, root, name == "cold", 4000)
		})
	}
}

func BenchmarkCheckoutSnapshot(b *testing.B) {
	root := os.Getenv("OPENBOX_BENCH_CHECKOUT")
	if root == "" {
		b.Skip("set OPENBOX_BENCH_CHECKOUT to a checkout")
	}
	benchmarkSnapshot(b, constraints.Canonical(root), false, 0)
}

func benchmarkSnapshot(b *testing.B, root string, cold bool, count int) {
	b.Setenv("OPENBOX_HOME", b.TempDir())
	dir, err := worktreeObservationDir()
	if err != nil {
		b.Fatal(err)
	}
	// A cold real checkout can exceed the shared read budget. Prime the stamp
	// cache separately, then require every timed warm sample to be complete.
	if count == 0 {
		scanWorktree(context.Background(), root, false)
	}
	pathCount := count
	measuredCount := -1
	scan := func() {
		snap := scanWorktree(context.Background(), root, false)
		if pathCount == 0 {
			pathCount = len(snap.Files)
		}
		if len(snap.Files) == 0 || len(snap.Files) != pathCount || snap.Gap != "" {
			b.Fatalf("snapshot paths=%d gap=%s", len(snap.Files), snap.Gap)
		}
		b.ReportMetric(float64(len(snap.Files)), "paths")
		measured := 0
		for _, file := range snap.Files {
			if file.Digest != "" {
				measured++
			}
		}
		if measuredCount < 0 {
			measuredCount = measured
		} else if measured != measuredCount {
			b.Fatalf("digests=%d want %d", measured, measuredCount)
		}
		b.ReportMetric(float64(measured), "digests")
		b.ReportMetric(float64(len(snap.Files)-measured), "incomplete")
	}
	scan()
	samples := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if cold {
			b.StopTimer()
			if err := os.RemoveAll(dir); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
		}
		start := time.Now()
		scan()
		samples = append(samples, time.Since(start))
	}
	b.StopTimer()
	slices.Sort(samples)
	b.ReportMetric(float64(samples[(len(samples)-1)/2].Nanoseconds())/1e6, "ms/p50")
	b.ReportMetric(float64(samples[(len(samples)*95+99)/100-1].Nanoseconds())/1e6, "ms/p95")
}

func queuePostJudgement(logger *log.Logger, scope constraints.Scope, cwd, tool string, input json.RawMessage, toolUseID string) {
	queueToolJudgement(logger, scope, cwd, tool, input, toolUseID, "", "", nil, nil)
}

func scanFixture(t *testing.T, stamp time.Time) (string, string) {
	t.Helper()
	f := newPerCall(t)
	gitIn(t, f.root, "init", "-q")
	path := filepath.Join(f.root, "notes")
	if err := os.WriteFile(path, []byte("MARKER-7f3a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	return f.root, path
}

func TestScanMeasuresLargeFileWithoutRetainingItsContents(t *testing.T) {
	root, path := scanFixture(t, time.Now())
	for _, tail := range []string{" ", "\n"} {
		content := strings.Repeat("x", maxObservedFile) + tail
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		snapshot := scanWorktree(t.Context(), root, true)
		file := snapshot.Files["notes"]
		if snapshot.Gap != "" || file.Digest != fmt.Sprintf("%x", sha256.Sum256([]byte(content))) || file.Text != nil {
			t.Fatalf("gap=%q, digest=%q, retained text=%t", snapshot.Gap, file.Digest, file.Text != nil)
		}
	}
	if err := os.Truncate(path, maxObservedRead+1); err != nil {
		t.Fatal(err)
	}
	snapshot := scanWorktree(t.Context(), root, true)
	if file := snapshot.Files["notes"]; snapshot.Gap == "" || file.Digest != "" || file.Text != nil {
		t.Fatal("file over total read budget was accepted")
	}
}

func TestScanComparesExactSmallFileBytesAcrossCacheUpgrade(t *testing.T) {
	root, path := scanFixture(t, time.Now())
	if err := os.WriteFile(path, []byte("notes "), 0600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	first := scanWorktree(t.Context(), root, false)
	stamps, cache := loadWorktreeStamps(root)
	legacy := stamps["notes"]
	legacy.Digest = constraints.TextHash("notes ")
	stamps["notes"] = legacy
	raw, err := json.Marshal(stamps) // The old on-disk format was a bare map.
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(cache, raw, 0600); err != nil {
		t.Fatal(err)
	}
	upgraded := scanWorktree(t.Context(), root, false)
	if got := upgraded.Files["notes"].Digest; got != fmt.Sprintf("%x", sha256.Sum256([]byte("notes "))) || got != first.Files["notes"].Digest {
		t.Fatalf("legacy normalized digest reused: %q", got)
	}
	if err = os.WriteFile(path, []byte("notes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	after := scanWorktree(t.Context(), root, false)
	if sameWorktreeFile(upgraded.Files["notes"], after.Files["notes"]) {
		t.Fatal("missed same-size whitespace-only edit")
	}
}

func TestLegacyWorktreeWindowKeepsMembershipWithoutClaimingChangedPaths(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	in := WorktreeTool{Scope: f.scope, Thread: "thread", Agent: "agent", Cwd: f.root, ID: "upgrade", Tool: "Bash",
		Input: json.RawMessage(`{"command":"cat a.txt"}`)}
	BeginWorktreeObservation(t.Context(), in, ApplyResult{WriteState: "empty"})
	dir, err := worktreeObservationDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, constraints.TextHash(f.root)+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var legacy worktreeRegistry
	if err = json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy.Version = 1
	file := legacy.Active.Before.Files["a.txt"]
	file.Digest = constraints.TextHash("uncommitted work\n")
	legacy.Active.Before.Files["a.txt"] = file
	raw, err = json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	got := FinishWorktreeObservation(t.Context(), in, false)
	if got.Outcome != "unavailable" || len(got.Changes) != 0 || got.Window == nil || !slices.Equal(got.Window.Members, []string{in.ID}) {
		t.Fatalf("upgraded open window: %+v", got)
	}
}

func TestIncompleteBaselineDoesNotCaptureTextForUncomparablePaths(t *testing.T) {
	root, _ := scanFixture(t, time.Now())
	before := &worktreeSnapshot{Gap: "snapshot_deadline"}
	after := scanWorktreeWithBaseline(t.Context(), root, true, before)
	f := after.Files["notes"]
	if after.Gap != "" || f.Digest == "" || f.Text != nil {
		t.Fatalf("after gap=%q, digest=%q, unnecessary retained text=%t", after.Gap, f.Digest, f.Text != nil)
	}
	if changes, _ := compareWorktree(root, before, after); len(changes) != 0 {
		t.Fatalf("unlisted baseline path became a change: %v", changes)
	}
}

func TestScanSkipsUnchangedFiles(t *testing.T) {
	root, _ := scanFixture(t, time.Now().Add(-time.Hour))
	// File change time is filesystem-owned and cannot be backdated with Chtimes.
	time.Sleep(2 * time.Second)
	read := readWorktreeBytes
	t.Cleanup(func() { readWorktreeBytes = read })
	calls := 0
	readWorktreeBytes = func(r *os.Root, p string, n int64) ([]byte, error) {
		calls++
		return read(r, p, n)
	}
	first := scanWorktree(t.Context(), root, false)
	second := scanWorktree(t.Context(), root, false)
	if calls != 1 || first.Files["notes"].Digest == "" || first.Files["notes"].Digest != second.Files["notes"].Digest {
		t.Fatalf("two scans made %d reads, want one with identical digests", calls)
	}
}

func TestScanRecapturesRecentlyChangedFileForNextShellBaseline(t *testing.T) {
	root, path := scanFixture(t, time.Now())
	before := scanWorktree(t.Context(), root, true)
	if err := os.WriteFile(path, []byte("recent change"), 0600); err != nil {
		t.Fatal(err)
	}
	after := scanWorktreeWithBaseline(t.Context(), root, true, before)
	if after.Files["notes"].Digest == before.Files["notes"].Digest {
		t.Fatal("first edit was missed")
	}
	time.Sleep(2 * time.Second)
	next := scanWorktree(t.Context(), root, true)
	if f := next.Files["notes"]; f.Text == nil || *f.Text != "recent change" {
		t.Fatalf("next baseline lost the before-text for a recently changed file: %s", f.Reason)
	}
}

func TestObservedShellDeletionRecapturesNamedWarmFile(t *testing.T) {
	f := newPerCall(t)
	gitIn(t, f.root, "init", "-q")
	for _, path := range []string{"scratch", "unrelated"} {
		if err := os.WriteFile(filepath.Join(f.root, path), []byte("last native edit"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(2 * time.Second) // Filesystem-owned change time must clear the stamp uncertainty interval.
	if snap := scanWorktree(t.Context(), f.root, true); snap.Gap != "" {
		t.Fatal(snap.Gap)
	}
	read := readWorktreeBytes
	t.Cleanup(func() { readWorktreeBytes = read })
	var reads []string
	readWorktreeBytes = func(root *os.Root, path string, n int64) ([]byte, error) {
		reads = append(reads, path)
		return read(root, path, n)
	}
	in := WorktreeTool{Scope: f.scope, Thread: "thread", Agent: "agent", Cwd: f.root, ID: "remove-scratch", Tool: "Bash",
		Input: json.RawMessage(`{"command":"rm -- scratch"}`), Capture: true}
	BeginWorktreeObservation(t.Context(), in, ApplyResult{WriteState: "empty"})
	if err := os.Remove(filepath.Join(f.root, "scratch")); err != nil {
		t.Fatal(err)
	}
	effect := FinishWorktreeObservation(t.Context(), in, false)
	if effect.Outcome != "verified" || len(effect.Changes) != 1 || effect.Changes[0].Op != constraints.OpDelete ||
		!slices.Equal(effect.Changes[0].Removed, []string{"last native edit"}) || !slices.Equal(reads, []string{"scratch"}) {
		t.Fatalf("warm deletion: outcome=%s changes=%+v reads=%v", effect.Outcome, effect.Changes, reads)
	}
}

func TestShellCaptureTargetsUseLiteralWritesInNativeWorkdir(t *testing.T) {
	root := constraints.Canonical(t.TempDir())
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ tool, input string }{
		{"Bash", `{"command":"cd sub && rm -- scratch"}`},
		{"exec_command", `{"cmd":"rm -- scratch","workdir":"sub"}`},
		{"bash", `{"command":"rm -- scratch","workdir":"sub"}`},
	} {
		got := shellCapturePlan(WorktreeTool{Tool: tc.tool, Cwd: root, Input: json.RawMessage(tc.input)}).targets
		if !slices.Equal(got, []string{filepath.Join(sub, "scratch")}) {
			t.Errorf("%s capture targets %v", tc.tool, got)
		}
	}
	for _, command := range []string{"cat scratch", "rm *.tmp", `rm "$scratch"`} {
		input, _ := json.Marshal(map[string]string{"command": command})
		if paths := shellCapturePlan(WorktreeTool{Tool: "Bash", Cwd: root, Input: input}).targets; len(paths) != 0 {
			t.Errorf("%s yielded targets %v", command, paths)
		}
	}
}

func TestScanRereadsSameTickEdit(t *testing.T) {
	stamp := time.Now()
	root, path := scanFixture(t, stamp)
	first := scanWorktree(t.Context(), root, false)
	if err := os.WriteFile(path, []byte("MARKER-8f3a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	second := scanWorktree(t.Context(), root, false)
	if sameWorktreeFile(first.Files["notes"], second.Files["notes"]) {
		t.Fatal("missed same-tick edit")
	}
}

func TestScanDetectsRestoredMtimeWithNewInode(t *testing.T) {
	stamp := time.Now().Add(-time.Hour)
	root, path := scanFixture(t, stamp)
	first := scanWorktree(t.Context(), root, false)
	replacement := filepath.Join(root, "replacement")
	if err := os.WriteFile(replacement, []byte("MARKER-9f3a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	second := scanWorktree(t.Context(), root, false)
	if sameWorktreeFile(first.Files["notes"], second.Files["notes"]) {
		t.Fatal("missed replacement with restored size and timestamp")
	}
}

func TestScanDetectsSameFileWithRestoredModificationTime(t *testing.T) {
	stamp := time.Now().Add(-time.Hour)
	root, path := scanFixture(t, stamp)
	time.Sleep(2 * time.Second)
	first := scanWorktree(t.Context(), root, false)
	if err := os.WriteFile(path, []byte("MARKER-8f3a"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	second := scanWorktree(t.Context(), root, false)
	if first.Files["notes"].Digest == second.Files["notes"].Digest {
		t.Fatal("content changed while file identity, size and modification time stayed the same")
	}
}

func TestScanRejectsContentChangedWhileReading(t *testing.T) {
	stamp := time.Now().Add(-time.Hour)
	root, path := scanFixture(t, stamp)
	read := readWorktreeBytes
	t.Cleanup(func() { readWorktreeBytes = read })
	readWorktreeBytes = func(dir *os.Root, rel string, limit int64) ([]byte, error) {
		b, err := read(dir, rel, limit)
		if err == nil && rel == "notes" {
			if err = os.WriteFile(path, []byte("MARKER-8f3a"), 0600); err == nil {
				err = os.Chtimes(path, stamp, stamp)
			}
		}
		return b, err
	}
	file := scanWorktree(t.Context(), root, true).Files["notes"]
	if file.Digest != "" || file.Text != nil || file.Reason != "file_changed_during_snapshot" {
		t.Fatalf("unstable file accepted: %s", file.Reason)
	}
}

func TestShellCompletionSettlesEveryAvailableCheckoutAfterFirstScanDeadline(t *testing.T) {
	for _, mode := range []string{"all unlocked", "second stays busy", "second unlocks during grace and third stays busy"} {
		t.Run(mode, func(t *testing.T) {
			f := newPerCall(t)
			var roots, commands []string
			stripes := make(map[string]bool)
			for i := 0; len(roots) < 3; i++ {
				name := fmt.Sprintf("checkout-%d", i)
				root := filepath.Join(f.root, name)
				stripe := constraints.TextHash(root)[:2]
				if stripes[stripe] {
					continue
				}
				stripes[stripe] = true
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
				gitIn(t, root, "init", "-q")
				if err := os.WriteFile(filepath.Join(root, "notes"), []byte("before"), 0600); err != nil {
					t.Fatal(err)
				}
				roots = append(roots, root)
				commands = append(commands, "git -C "+name+" status")
			}
			sortRegistryRoots(roots)
			raw, _ := json.Marshal(map[string]string{"command": strings.Join(commands, " && ")})
			in := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "Bash", ID: "multi", Input: raw}
			BeginWorktreeObservation(t.Context(), in, ApplyResult{WriteState: "empty"})
			for _, root := range roots {
				if err := os.WriteFile(filepath.Join(root, "notes"), []byte("after"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			dir, err := worktreeObservationDir()
			if err != nil {
				t.Fatal(err)
			}
			hold := func(index int) func() error {
				t.Helper()
				lock := worktreeObservationLock(dir, constraints.TextHash(roots[index]))
				if acquired, err := lock.TryLock(); err != nil || !acquired {
					t.Fatalf("hold registry %d: %t, %v", index, acquired, err)
				}
				t.Cleanup(func() { lock.Close() })
				return lock.Unlock
			}
			var releaseDuringGrace, releaseAfter func() error
			busyIndex := -1
			switch mode {
			case "second stays busy":
				busyIndex, releaseAfter = 1, hold(1)
			case "second unlocks during grace and third stays busy":
				releaseDuringGrace = hold(1)
				busyIndex, releaseAfter = 2, hold(2)
			}

			var first WorktreeEffect
			reads := 0
			synctest.Test(t, func(t *testing.T) {
				read := readWorktreeBytes
				defer func() { readWorktreeBytes = read }()
				readWorktreeBytes = func(root *os.Root, path string, limit int64) ([]byte, error) {
					reads++
					time.Sleep(observationDeadline + time.Millisecond)
					return read(root, path, limit)
				}
				if releaseDuringGrace != nil {
					released := make(chan struct{})
					defer func() { <-released }()
					go func() {
						defer close(released)
						time.Sleep(observationDeadline + observationClose/2)
						if err := releaseDuringGrace(); err != nil {
							t.Error(err)
						}
					}()
				}
				start := time.Now()
				first = FinishWorktreeObservation(t.Context(), in, false)
				want := observationDeadline + time.Millisecond
				if busyIndex >= 0 {
					want = observationDeadline + observationClose
				}
				if elapsed := time.Since(start); elapsed != want {
					t.Fatalf("multi-checkout terminal settlement elapsed %s, want %s", elapsed, want)
				}
			})

			effects := append([]WorktreeEffect{first}, first.Additional...)
			if len(effects) != len(roots) || reads != 1 {
				t.Fatalf("checkout effects=%d, content reads=%d", len(effects), reads)
			}
			for i, effect := range effects {
				key := constraints.TextHash(roots[i])
				_, statErr := os.Stat(filepath.Join(dir, key+".json"))
				if i == busyIndex {
					if effect.Window != nil || effect.Outcome != "unavailable" || effect.Reason != "observation_state" || statErr != nil {
						t.Fatalf("claimed a busy registry: %+v (%v)", effect, statErr)
					}
					continue
				}
				if effect.Window == nil || !slices.Equal(effect.Window.Members, []string{in.ID}) ||
					effect.Reason != "snapshot_deadline" || (effect.Outcome != "partial" && effect.Outcome != "unavailable") ||
					!errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("lost terminal membership or claimed complete measurement: %+v (%v)", effect, statErr)
				}
			}
			if releaseAfter != nil {
				if err := releaseAfter(); err != nil {
					t.Fatal(err)
				}
				MarkMissingWorktreeResults(t.Context(), TraceActivity{}, f.scope, false)
				key := constraints.TextHash(roots[busyIndex])
				if _, err := os.Stat(filepath.Join(dir, key+".json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("turn-end failed to settle pending member: %v", err)
				}
			}
		})
	}
}

func TestCarriedShellRequiresMatchingInputAndPreservesBackgroundWork(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	in := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "Bash", ID: "carried", Input: json.RawMessage(`{"command":"pwd"}`)}
	err := editWorktreeRegistry(t.Context(), constraints.TextHash(f.root), func(reg *worktreeRegistry, _ time.Time) bool {
		reg.Checkout = f.root
		reg.Carry = []windowMember{{Key: in.key(), ID: in.ID, Session: f.scope.Key(), Fingerprint: in.fingerprint(), At: time.Now()}}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	mismatch := in
	mismatch.Input = json.RawMessage(`{"command":"ls"}`)
	if got := FinishWorktreeObservation(t.Context(), mismatch, false); got.Reason != "input_mismatch" {
		t.Fatalf("mismatched post settled carried work: %+v", got)
	}
	in.InProgress = true
	FinishWorktreeObservation(t.Context(), in, false)
	next := in
	next.ID, next.InProgress = "next", false
	BeginWorktreeObservation(t.Context(), next, ApplyResult{WriteState: "empty"})
	got := FinishWorktreeObservation(t.Context(), next, false)
	if got.Outcome != "partial" || got.Window == nil || !slices.Contains(got.Window.Gaps, "background_member") {
		t.Fatalf("lost ongoing carried shell: %+v", got)
	}
}

func TestFailedWorktreeRegistrationIsTraceable(t *testing.T) {
	f := newPerCall(t)
	gitIn(t, f.root, "init", "-q")
	dir := withTraceDir(t)
	activity := NewTraceActivity("codex", "PreToolUse")
	ctx := WithTraceActivity(t.Context(), activity)
	stateDir, err := worktreeObservationDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	// A damaged registry cannot accept a new member.
	path := filepath.Join(stateDir, constraints.TextHash(f.root)+".json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	tool := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "Bash", ID: "observed", Input: json.RawMessage(`{"command":"git status"}`)}
	BeginWorktreeObservation(ctx, tool, ApplyResult{WriteState: "empty"})
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == "worktree.registration" })
	if err != nil || len(rows) != 1 {
		t.Fatalf("registration failure: %d records, err=%v", len(rows), err)
	}
	r := rows[0]
	if r.HookInvocationID != activity.InvocationID || r.Outcome != "unavailable" ||
		r.Detail["phase"] != "member" || r.Detail["reason"] != "observation_state" || len(r.Detail) != 2 {
		t.Fatalf("unexpected registration record: %+v", r)
	}
}

func TestScanTraceRecordsCompleteAndPartialTimings(t *testing.T) {
	root, _ := scanFixture(t, time.Now())
	dir := withTraceDir(t)
	ctx := WithTraceActivity(t.Context(), NewTraceActivity("codex", "PreToolUse"))
	if snap := scanWorktree(ctx, root, false); snap.Gap != "" {
		t.Fatal(snap.Gap)
	}
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	scanWorktree(expired, root, false)
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == "worktree.snapshot" })
	if err != nil || len(rows) != 2 {
		t.Fatalf("snapshot timing count=%d err=%v", len(rows), err)
	}
	for _, row := range rows {
		if row.Detail["elapsed_ms"] == nil || row.Detail["paths"] == nil {
			t.Fatalf("timing fields missing: %v", row.Detail)
		}
		phases, ok := row.Detail["phases_ms"].(map[string]any)
		if !ok || phases["git"] == nil || row.Detail["budget_ms"] == nil {
			t.Fatalf("missing snapshot phase timing: %v", row.Detail)
		}
		for phase, value := range phases {
			switch phase {
			case "open", "git", "redactor", "prepare", "measure", "save_cache", "retain_text":
			default:
				t.Fatalf("unexpected timing phase: %v", phase)
			}
			if ms, ok := value.(float64); !ok || ms < 0 {
				t.Fatalf("invalid timing: %v", value)
			}
		}
		switch row.Outcome {
		case "complete":
			if len(row.Detail) != 4 || row.Detail["paths"] != float64(1) {
				t.Fatalf("unexpected complete timing fields: %v", row.Detail)
			}
		case "partial":
			if len(row.Detail) != 5 || row.Detail["reason"] != "snapshot_deadline" {
				t.Fatalf("unexpected partial timing fields: %v", row.Detail)
			}
		default:
			t.Fatal(row.Outcome)
		}
	}
}

func TestScanDeadlineReason(t *testing.T) {
	root, _ := scanFixture(t, time.Now())
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if snap := scanWorktree(ctx, root, false); snap.Gap != "snapshot_deadline" {
		t.Fatalf("deadline gap = %q", snap.Gap)
	}
}

func TestScanDeadlineDistinguishesMeasurementFromStampCache(t *testing.T) {
	for _, phase := range []string{"measure", "save_cache"} {
		t.Run(phase, func(t *testing.T) {
			root, _ := scanFixture(t, time.Now())
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), observationDeadline)
				defer cancel()
				if phase == "measure" {
					read := readWorktreeBytes
					defer func() { readWorktreeBytes = read }()
					readWorktreeBytes = func(root *os.Root, path string, n int64) ([]byte, error) {
						<-ctx.Done()
						return read(root, path, n)
					}
				} else {
					save := persistWorktreeStamps
					defer func() { persistWorktreeStamps = save }()
					persistWorktreeStamps = func(path string, stamps map[string]worktreeStamp) {
						<-ctx.Done()
						save(path, stamps)
					}
				}
				snap := scanWorktree(ctx, root, false)
				if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
					t.Fatal("deadline was not exercised")
				}
				if phase == "measure" {
					if snap.Gap != "snapshot_deadline" {
						t.Fatalf("late measurement gap = %q", snap.Gap)
					}
				} else if snap.Gap != "" || snap.Files["notes"].Digest != worktreeBytesDigest([]byte("MARKER-7f3a")) || snap.Files["notes"].Text != nil {
					t.Fatalf("completed measurement lost during stamp write: %+v", snap)
				}
			})
		})
	}
}

func TestStampCacheHoldsNoText(t *testing.T) {
	root, _ := scanFixture(t, time.Now().Add(-time.Hour))
	snap := scanWorktree(t.Context(), root, true)
	if snap.Files["notes"].Text == nil {
		t.Fatal("fixture did not capture text")
	}
	dir, _ := worktreeObservationDir()
	path := filepath.Join(dir, "stamps-"+constraints.TextHash(root)+".json")
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "MARKER-7f3a") {
		t.Fatalf("cache missing or contained file text: %v", err)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("cache permissions: %v, %v", info, err)
	}
}

func TestScanReusesOnlyPreviouslyRetainedText(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	root, _ := scanFixture(t, old)
	private := filepath.Join(root, "private")
	if err := os.WriteFile(private, []byte("AKIA"+strings.Repeat("Q", 16)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(private, old, old); err != nil {
		t.Fatal(err)
	}
	first := scanWorktree(t.Context(), root, true)
	second := scanWorktreeWithBaseline(t.Context(), root, true, first)
	off := scanWorktreeWithBaseline(t.Context(), root, false, first)
	if first.Files["private"].Reason != "sensitive_content" || second.Files["private"].Text != nil ||
		second.Files["notes"].Text == nil || *second.Files["notes"].Text != "MARKER-7f3a" || off.Files["notes"].Text != nil {
		t.Fatal("cached scan did not preserve capture and redaction boundaries")
	}
}

func TestNamedWarmFileRespectsCaptureAndRedaction(t *testing.T) {
	root, path := scanFixture(t, time.Now())
	if err := os.WriteFile(path, []byte("AKIA"+strings.Repeat("Q", 16)), 0600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	scanWorktree(t.Context(), root, false)
	off := scanWorktreeSnapshot(t.Context(), root, false, nil, worktreeCapturePlan{targets: []string{path}}).Files["notes"]
	on := scanWorktreeSnapshot(t.Context(), root, true, nil, worktreeCapturePlan{targets: []string{path}}).Files["notes"]
	if off.Text != nil || off.Reason != "content_capture_off" || on.Text != nil || on.Reason != "sensitive_content" {
		t.Fatalf("sensitive named target: capture off=%q on=%q", off.Reason, on.Reason)
	}
}

func TestScanRejectsCachedFileThroughSymlinkParent(t *testing.T) {
	f := newPerCall(t)
	gitIn(t, f.root, "init", "-q")
	branch := filepath.Join(f.root, "folder")
	if err := os.Mkdir(branch, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(branch, "notes")
	if err := os.WriteFile(path, []byte("inside"), 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	gitIn(t, f.root, "add", "folder/notes")
	prior := scanWorktree(t.Context(), f.root, true)
	other := filepath.Join(f.root, "other")
	if err := os.Rename(branch, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, branch); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
			t.Skipf("symlink privilege unavailable: %v", err)
		}
		t.Fatal(err)
	}
	snap := scanWorktreeWithBaseline(t.Context(), f.root, true, prior)
	if f := snap.Files[filepath.Join("folder", "notes")]; f.Reason != "unverified_parent" || f.Text != nil || f.Digest != "" {
		t.Fatal("reused evidence through a symlinked ancestor")
	}
}

func TestScanDeadlineDoesNotInventChanges(t *testing.T) {
	full := &worktreeSnapshot{Files: map[string]worktreeFile{"notes": {Size: 23}}}
	partial := &worktreeSnapshot{Gap: "snapshot_deadline"}
	for _, pair := range [][2]*worktreeSnapshot{{full, partial}, {partial, full}} {
		if changes, _ := compareWorktree(t.TempDir(), pair[0], pair[1]); len(changes) != 0 {
			t.Fatal("incomplete listing synthesized a file change")
		}
	}
}

func TestScanRejectsParentReplacedDuringMeasurement(t *testing.T) {
	f := newPerCall(t)
	gitIn(t, f.root, "init", "-q")
	parent := filepath.Join(f.root, "folder")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(parent, p), []byte(p), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := readWorktreeBytes
	t.Cleanup(func() { readWorktreeBytes = read })
	changed := false
	readWorktreeBytes = func(r *os.Root, p string, limit int64) ([]byte, error) {
		data, err := read(r, p, limit)
		if !changed {
			changed = true
			if e := os.Rename(parent, filepath.Join(f.root, "moved")); e != nil {
				t.Fatal(e)
			}
			if e := os.Mkdir(parent, 0700); e != nil {
				t.Fatal(e)
			}
		}
		return data, err
	}
	if got := scanWorktree(t.Context(), f.root, false).Gap; got != "path_listing_unavailable" {
		t.Fatalf("replaced parent gap = %q", got)
	}
}

func TestObservedWorktreeChangesUseDirtyBaselineAndPreserveOperations(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	ctx := context.Background()
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.root, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("moved.txt", "move me\n")
	write("removed.txt", "delete me\n")
	if err := os.Chmod(filepath.Join(f.root, "a.txt"), 0600); err != nil {
		t.Fatal(err)
	}
	in := WorktreeTool{Scope: f.scope, Thread: "thread", Agent: "agent", Cwd: f.root, ID: "real-call", Tool: "Bash",
		Input: json.RawMessage(`{"command":"run the intended command"}`), Capture: true}
	BeginWorktreeObservation(ctx, in, ApplyResult{WriteState: "empty"})
	write("a.txt", "replacement\n")
	write("new.txt", "created\n")
	if err := os.Rename(filepath.Join(f.root, "moved.txt"), filepath.Join(f.root, "renamed.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.root, "removed.txt")); err != nil {
		t.Fatal(err)
	}
	result := FinishWorktreeObservation(ctx, in, false)
	if result.Outcome != "verified" || len(result.Changes) != 4 {
		t.Fatalf("unexpected changes: %+v", result)
	}
	edit, create, deletion, rename := result.Changes[0], result.Changes[1], result.Changes[2], result.Changes[3]
	if edit.Op != constraints.OpEdit || !slices.Equal(edit.Removed, []string{"uncommitted work"}) ||
		!slices.Equal(edit.Added, []string{"replacement"}) {
		t.Fatalf("edit missed the dirty baseline: %+v", edit)
	}
	if create.Op != constraints.OpWrite || deletion.Op != constraints.OpDelete || rename.Op != constraints.OpRename ||
		filepath.Base(rename.OldPath) != "moved.txt" || filepath.Base(rename.Path) != "renamed.txt" {
		t.Fatalf("unexpected create, remove, rename: %+v %+v %+v", create, deletion, rename)
	}
}

func TestColdReadOnlyShellMeasuresUnexpectedEdits(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	in := WorktreeTool{Scope: f.scope, Thread: "thread", Agent: "agent", Cwd: f.root, ID: "inspect", Tool: "Bash",
		Input: json.RawMessage(`{"command":"cat a.txt"}`), Capture: true}
	BeginWorktreeObservation(t.Context(), in, ApplyResult{WriteState: "empty"})
	if err := os.WriteFile(filepath.Join(f.root, "a.txt"), []byte("changed during read"), 0600); err != nil {
		t.Fatal(err)
	}
	effect := FinishWorktreeObservation(t.Context(), in, false)
	if effect.Outcome != "verified" || len(effect.Changes) != 1 ||
		!slices.Equal(effect.Changes[0].Removed, []string{"uncommitted work"}) ||
		!slices.Equal(effect.Changes[0].Added, []string{"changed during read"}) {
		t.Fatalf("unexpected write during a cold read: %+v", effect)
	}
}

func TestColdReadKeepsCompleteDigestProofWhenOptionalFilteringTimesOut(t *testing.T) {
	for _, op := range []string{"no-change", "unexpected-edit"} {
		t.Run(op, func(t *testing.T) {
			f := newPerCall(t)
			gitRepoWithEdit(t, f.root)
			last := filepath.Join(f.root, "z-final")
			if err := os.WriteFile(last, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			gitIn(t, f.root, "add", "z-final")
			in := WorktreeTool{Scope: f.scope, Thread: "thread", Agent: "agent", Cwd: f.root, ID: "inspect", Tool: "Bash",
				Input: json.RawMessage(`{"command":"cat a.txt"}`), Capture: true}
			ctx, cancel := context.WithTimeout(t.Context(), observationDeadline)
			defer cancel()
			filter := retainedWorktreeText
			t.Cleanup(func() { retainedWorktreeText = filter })
			reached := false
			retainedWorktreeText = func(redactor *decision.Redactor, text string) (*string, string) {
				reached = true
				<-ctx.Done()
				return filter(redactor, text)
			}
			BeginWorktreeObservation(ctx, in, ApplyResult{WriteState: "empty"})
			retainedWorktreeText = filter
			if !reached {
				t.Fatal("deadline expired before optional filtering")
			}
			if op == "unexpected-edit" {
				if err := os.WriteFile(last, []byte("edited"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			effect := FinishWorktreeObservation(t.Context(), in, false)
			if op == "no-change" {
				if effect.Outcome != "no_change" || effect.Reason != "" {
					t.Fatalf("completed digests: outcome=%s reason=%s", effect.Outcome, effect.Reason)
				}
			} else if effect.Outcome != "partial" || len(effect.Changes) != 1 ||
				effect.Changes[0].Reason != "content_unavailable" || effect.Changes[0].Coverage != constraints.CoveragePathOnly {
				t.Fatalf("missing before-text: %+v", effect)
			}
		})
	}
}

func TestColdReadFiltersSensitiveTextBeforePublishingBaseline(t *testing.T) {
	root, path := scanFixture(t, time.Now())
	if err := os.WriteFile(path, []byte("AKIA"+strings.Repeat("Q", 16)), 0600); err != nil {
		t.Fatal(err)
	}
	snap := scanWorktreeSnapshot(t.Context(), root, true, nil, worktreeCapturePlan{readOnly: true})
	file := snap.Files["notes"]
	if file.Digest == "" || file.Text != nil || file.Reason != "sensitive_content" {
		t.Fatalf("cold read: digest=%q retained=%v reason=%q", file.Digest, file.Text != nil, file.Reason)
	}
}

func TestColdReadPrioritizesDigestsWhenScanIsInterrupted(t *testing.T) {
	root, _ := scanFixture(t, time.Now())
	if err := os.WriteFile(filepath.Join(root, "z-marker"), []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	read := readWorktreeBytes
	t.Cleanup(func() { readWorktreeBytes = read })
	readWorktreeBytes = func(r *os.Root, path string, size int64) ([]byte, error) {
		if path == "z-marker" {
			cancel()
		}
		return read(r, path, size)
	}
	snap := scanWorktreeSnapshot(ctx, root, true, nil, worktreeCapturePlan{readOnly: true})
	file := snap.Files["notes"]
	if file.Digest == "" || file.Text != nil || file.Reason != "content_unavailable" {
		t.Fatalf("interrupted scan: digest=%q retained=%v reason=%q", file.Digest, file.Text != nil, file.Reason)
	}
}

func TestObservedWorktreeDoesNotLendABaselineToAnotherNativeCall(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	ctx := context.Background()
	res := ApplyResult{WriteState: "empty"}
	in := WorktreeTool{Scope: f.scope, Thread: "thread", Agent: "first", Cwd: f.root, ID: "same", Tool: "Bash", Input: json.RawMessage(`{"command":"touch notes"}`)}
	BeginWorktreeObservation(ctx, in, res)
	borrower := in
	borrower.Agent = "second"
	if result := FinishWorktreeObservation(ctx, borrower, false); result.Reason != "missing_baseline" {
		t.Fatalf("second agent got first agent's baseline: %+v", result)
	}
	BeginWorktreeObservation(ctx, borrower, res)
	if err := os.WriteFile(filepath.Join(f.root, "notes"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if result := FinishWorktreeObservation(ctx, in, false); result.Outcome != "" {
		t.Fatalf("first completion closed the window: %+v", result)
	}
	result := FinishWorktreeObservation(ctx, borrower, false)
	if len(result.Changes) != 1 || result.Window == nil || result.Window.Single || len(result.Window.Members) != 2 {
		t.Fatalf("last completion did not publish a group comparison: %+v", result)
	}
}

func TestObservedWorktreeJudgesActualWritesAgainstStagedGoal(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	setGoal(t, f)
	ctx := WithProviderToolIdentity(context.Background(), "thread", "agent")
	logger := log.New(io.Discard, "", 0)
	command := json.RawMessage(`{"command":"cat a.txt"}`)
	in := WorktreeTool{Scope: f.scope, Thread: "thread", Agent: "agent", Cwd: f.root, ID: "read-shaped", Tool: "Bash", Input: command, Capture: true}
	// The applicable rule can only be known once the file path is observed.
	rules := []orgconstraints.Rule{rule("restricted", "protected notes", map[string]any{"engine": "judge", "criterion": "Notes must explain their purpose"}, "hidden/**")}
	PerCallGate(ctx, io.Discard, logger, PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: in.Tool,
		Input: in.Input, ToolUseID: in.ID, Rules: rules})
	BeginWorktreeObservation(ctx, in, ApplyResult{WriteState: "empty"})
	if err := os.Mkdir(filepath.Join(f.root, "hidden"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "hidden", "a.txt"), []byte("observed output"), 0600); err != nil {
		t.Fatal(err)
	}
	var req constraints.BatchRequest
	t.Cleanup(SetPerCallJudge(func(_ context.Context, _ *lms.Client, _ constraints.State, input constraints.BatchRequest) constraints.BatchVerdicts {
		req = input
		return constraints.BatchVerdicts{Goal: &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: constraints.TextOK}}
	}))
	ObserveWorktreeToolResult(FinishWorktreeObservation(ctx, in, false), logger, TraceActivity{}, in, f.scope, rules, false, nil, false, nil)
	if !req.Changing || req.Goal != "Fix the login page" || len(req.Items) != 1 || req.Items[0].ID != "restricted" ||
		!strings.Contains(req.Action, "hidden/a.txt") || !strings.Contains(req.Action, "+ observed output") {
		t.Fatalf("judge got intent without the actual effect, goal, or rule: %+v", req)
	}
}

func TestObservedWorktreeCaptureOffRetainsPathsOnly(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	ctx := context.Background()
	in := WorktreeTool{Scope: f.scope, Thread: "thread", Cwd: f.root, ID: "private", Tool: "Bash",
		Input: json.RawMessage(`{"command":"edit a.txt"}`)}
	BeginWorktreeObservation(ctx, in, ApplyResult{WriteState: "empty"})
	dir, err := worktreeObservationDir()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(filepath.Join(dir, constraints.TextHash(f.root)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), "uncommitted work") {
		t.Fatal("capture-off registry stored before-text")
	}
	if err := os.WriteFile(filepath.Join(f.root, "a.txt"), []byte("private replacement\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result := FinishWorktreeObservation(ctx, in, false)
	if result.Outcome != "partial" || result.pathGap || result.Reason != "content_capture_off" ||
		len(result.Changes) != 1 || result.Changes[0].Coverage != constraints.CoveragePathOnly {
		t.Fatalf("capture-off result lost or overclaimed evidence: %+v", result)
	}
}

func TestObservedWorktreeKeepsSeparateDiffRuns(t *testing.T) {
	before := "keep\nold A\nuntouched\nold B\nend\n"
	after := "keep\nnew A\nuntouched\nnew B\nend\n"
	change := constraints.ObservedChange("/repo/a.txt", "", constraints.OpEdit, "", before, after)
	if change.Coverage != constraints.CoverageFull ||
		!slices.Equal(change.Removed, []string{"old A", "old B"}) ||
		!slices.Equal(change.Added, []string{"new A", "new B"}) {
		t.Fatalf("unchanged context joined the diff: %+v", change)
	}
}

func TestObservedWorktreeTracksSymlinkRetargetWithoutReadingEitherTarget(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	outside := t.TempDir()
	before := filepath.Join(outside, "first.txt")
	after := filepath.Join(outside, "other.txt")
	for _, target := range []string{before, after} {
		if err := os.WriteFile(target, []byte("outside worktree content"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(f.root, "pointer.txt")
	const windowsPrivilegeNotHeld = syscall.Errno(1314)
	if err := os.Symlink(before, link); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, windowsPrivilegeNotHeld) {
			t.Skipf("Windows denied symlink creation privilege: %v", err)
		}
		t.Fatal(err)
	}
	gitIn(t, f.root, "-c", "core.symlinks=true", "add", "--", "pointer.txt")
	ctx := context.Background()
	in := WorktreeTool{Scope: f.scope, Thread: "thread", Cwd: f.root, ID: "retarget", Tool: "Bash",
		Input: json.RawMessage(`{"command":"retarget pointer.txt"}`), Capture: true}
	BeginWorktreeObservation(ctx, in, ApplyResult{WriteState: "empty"})
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(after, link); err != nil {
		t.Fatal(err)
	}
	result := FinishWorktreeObservation(ctx, in, false)
	if result.Outcome != "partial" || result.Reason != "symlink_target" || result.pathGap || len(result.Changes) != 1 {
		t.Fatalf("retargeted link lacked path coverage: %+v", result)
	}
	change := result.Changes[0]
	if change.Path != link || change.CanonicalPath != link || change.Op != constraints.OpEdit ||
		change.Coverage != constraints.CoveragePathOnly || len(change.Added)+len(change.Removed) != 0 {
		t.Fatalf("expected evidence about the link entry alone: %+v", change)
	}
}

func TestObservedWorktreeIdenticalRetainedTextCannotHideChangedBytes(t *testing.T) {
	text := "identical retained text"
	before := &worktreeSnapshot{Files: map[string]worktreeFile{"a.txt": {Digest: "different old bytes", Text: &text}}}
	after := &worktreeSnapshot{Files: map[string]worktreeFile{"a.txt": {Digest: "different new bytes", Text: &text}}}
	changes, capped := compareWorktree(t.TempDir(), before, after)
	if capped || len(changes) != 1 || changes[0].Coverage != constraints.CoveragePathOnly || changes[0].Reason != "redacted_content_gap" {
		t.Fatalf("different digests with matching retained text lacked a redaction gap: %+v", changes)
	}
}

func TestPostHookRecordsClosedMembersBeforeRuleLookup(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	dir := withTraceDir(t)
	a := NewTraceActivity(f.scope.Provider, "PostToolUse").WithScope(f.scope)
	ctx := WithTraceActivity(t.Context(), a)
	tool := WorktreeTool{Scope: f.scope, Thread: "thread", Cwd: f.root, ID: "observed-shell", Tool: "Bash", Input: json.RawMessage(`{"command":"pwd"}`)}
	BeginWorktreeObservation(ctx, tool, ApplyResult{WriteState: "empty"})
	members := func() int {
		rows, _, err := trace.Read(dir, func(r trace.Record) bool {
			return r.Stage == "goal.worktree_member" && r.Detail["tool_use_id"] == tool.ID
		})
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	load := func() []orgconstraints.Rule {
		if got := members(); got != 1 {
			t.Errorf("members recorded before rule lookup = %d, want 1", got)
		}
		return nil
	}
	closed := FinishWorktreeObservation(ctx, tool, false)
	ObserveWorktreeToolResult(closed, log.New(io.Discard, "", 0), a, tool, f.scope, load(), false, nil, false, nil)
	if got := members(); got != 1 {
		t.Errorf("members after evaluation = %d, want 1", got)
	}
}

// A file whose text was not read decides a rule about paths, and leaves a
// rule about text open until the file is as it was committed.
func TestLateRuleCheckOfAFileTooLargeToRead(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "large.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	large := strings.Repeat("large\n", 100<<10)
	write(large)
	git("init", "-q")
	git("add", "large.json")
	git("commit", "-qm", "base")
	late := constraints.LateRuleCheck{Key: "k", Rule: "r", Root: root, Base: git("rev-parse", "HEAD")}
	// A submodule replaced by an empty file is a change.
	git("update-index", "--add", "--cacheinfo", "160000,"+late.Base+",sub")
	git("commit", "-qm", "submodule")
	sub := late
	sub.Base = git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "sub"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if change, err := changeSince(t.Context(), sub, constraints.LatePath{Path: "sub"}); err != nil || change == nil {
		t.Errorf("replaced submodule: %+v %v", change, err)
	}
	git("reset", "-q", "--hard", late.Base)
	// Without a baseline only the check of the checkout that lacks it is open.
	for checkout, want := range map[string]int{root: 1, "/other": 0, "": 1} {
		effect := WorktreeEffect{Outcome: "unavailable", Reason: "missing_baseline", root: checkout}
		state := constraints.State{LateChecks: []constraints.LateRuleCheck{{Key: constraints.LateKey("call"), Rule: "r", Root: root}}}
		if lines := effect.settleLate(&state, WorktreeTool{ID: "call"}, nil, nil); len(lines) != want || len(state.LateChecks) != 1 {
			t.Errorf("checkout %q: %q, owed %d", checkout, lines, len(state.LateChecks))
		}
	}
	check := func(expr string) (broken, known bool) {
		breaks, err := breaksNow(t.Context(), constraints.Scope{Checkout: root}, constraints.State{}, late, constraints.ActiveRule{UID: "r", Expr: expr, Method: constraints.MethodExact})
		return len(breaks) > 0, err == nil
	}
	write(large + "password\n")
	for _, tc := range []struct {
		expr          string
		broken, known bool
	}{
		{`changed("large.json")`, true, true},
		{`changed("large.json") && changed("other.json")`, false, true},
		{`added_matches("large.json", "password")`, false, false},
	} {
		if broken, known := check(tc.expr); broken != tc.broken || known != tc.known {
			t.Errorf("%s: broken %t known %t", tc.expr, broken, known)
		}
	}
	write(large)
	late.Paths = []constraints.LatePath{{Path: "large.json", Before: worktreeBytesDigest([]byte("broken before"))}}
	if broken, known := check(`added_matches("large.json", "password")`); broken || !known {
		t.Errorf("as committed: broken %t known %t", broken, known)
	}
}
