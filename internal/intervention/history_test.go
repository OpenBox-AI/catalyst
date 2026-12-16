package intervention

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var historyNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

// testWindow is the product default retention the history tests pin.
const testWindow = 7 * 24 * time.Hour

func testEntry(id, outcome string, at time.Time) Entry {
	return Entry{ID: id, SessionID: "session-1", Provider: "codex", Cause: "constraint,drift", Outcome: outcome,
		QuestionID: "D-123456789ABCDEF0", Policy: "block", ActionKey: strings.Repeat("a", 64), At: at, GoalRevision: 3}
}

func TestAlignmentInterventions(t *testing.T) {
	t.Run("window and redelivery", func(t *testing.T) {
		home := t.TempDir()
		if got, err := Read(home, time.Time{}, historyNow, testWindow); err != nil || len(got) != 0 {
			t.Fatalf("empty history: %v, %v", got, err)
		}
		first := testEntry("block-1", Blocked, historyNow.Add(-25*time.Hour))
		reply := testEntry("reply-1", Resolved, historyNow.Add(-time.Minute))
		reply.Form = "once"
		retry := testEntry("retry-1", Retry, historyNow)
		notified := testEntry("warn-1", Notify, historyNow.Add(-time.Hour))
		notified.Policy = "warn"
		expired := testEntry("expired", Blocked, WindowStart(historyNow, testWindow).Add(-time.Nanosecond))
		fullyExpired := testEntry("fully-expired", Blocked, WindowStart(historyNow, testWindow).Add(-24*time.Hour))
		boundary := testEntry("boundary", Blocked, WindowStart(historyNow, testWindow))
		future := testEntry("future", Blocked, historyNow.Add(time.Nanosecond))
		late := first
		late.At = historyNow
		for _, e := range []Entry{first, reply, retry, notified, expired, fullyExpired, boundary, future, reply, late} {
			if err := Append(home, e); err != nil {
				t.Fatal(err)
			}
		}
		got, err := Read(home, historyNow.Add(-48*time.Hour), historyNow, testWindow)
		if err != nil || !slices.Equal(got, []Entry{first, notified, reply, retry}) {
			t.Fatalf("history = %+v, err %v", got, err)
		}
		got, err = Read(home, historyNow.Add(-24*time.Hour), historyNow, testWindow)
		if err != nil || !slices.Equal(got, []Entry{notified, reply, retry}) {
			t.Fatalf("redelivery was counted in a later window: %+v, %v", got, err)
		}
		got, err = Read(home, time.Time{}, historyNow, testWindow)
		if err != nil || len(got) != 5 || got[0] != boundary {
			t.Fatalf("rolling retention boundary: %+v, %v", got, err)
		}
		if err := Sweep(home, historyNow, testWindow); err != nil {
			t.Fatal(err)
		}
		files, err := os.ReadDir(Dir(home))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.Contains(f.Name(), fullyExpired.At.Format(time.DateOnly)) {
				t.Fatalf("expired daily file was not removed: %s", f.Name())
			}
		}
	})

	t.Run("private valid records survive corrupt rows", func(t *testing.T) {
		home := t.TempDir()
		first := testEntry("good-1", Blocked, historyNow)
		if err := Append(home, first); err != nil {
			t.Fatal(err)
		}
		dir := Dir(home)
		dirInfo, err := os.Stat(dir)
		if err != nil || dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("history dir permissions: %v, %v", dirInfo, err)
		}
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 1 {
			t.Fatalf("expected one daily file: %v, %v", files, err)
		}
		file := filepath.Join(dir, files[0].Name())
		f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		info, err := f.Stat()
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("history file permissions: %v, %v", info, err)
		}
		if _, err := fmt.Fprint(f, "{malformed}\n", strings.Repeat("x", 96<<10), "\n{torn"); err != nil {
			t.Fatal(err)
		}
		f.Close()
		second := testEntry("good-2", Notify, historyNow)
		if err := Append(home, second); err != nil {
			t.Fatal(err)
		}
		bad := second
		bad.ActionKey = "dangerous arbitrary command"
		if err := Append(home, bad); err == nil {
			t.Fatal("stored a raw action key")
		}
		got, err := Read(home, time.Time{}, historyNow, testWindow)
		if err != nil || !slices.Equal(got, []Entry{first, second}) {
			t.Fatalf("malformed rows hid valid history: %+v, %v", got, err)
		}
		if err := Append(file, first); err == nil {
			t.Fatal("append to a path beneath a regular file unexpectedly succeeded")
		}
	})

	t.Run("multi-process append", func(t *testing.T) {
		home := t.TempDir()
		const workers = 4
		cmds := make([]*exec.Cmd, 0, workers)
		for worker := range workers {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAlignmentInterventionAppendProcess$")
			cmd.Env = append(os.Environ(), "OPENBOX_TEST_INTERVENTIONS_HOME="+home, fmt.Sprintf("OPENBOX_TEST_INTERVENTIONS_WORKER=%d", worker))
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			cmds = append(cmds, cmd)
		}
		for _, cmd := range cmds {
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		}
		got, err := Read(home, time.Time{}, historyNow, testWindow)
		if err != nil || len(got) != workers*16 {
			t.Fatalf("concurrent append produced %d entries, err %v", len(got), err)
		}
	})
}

func TestAlignmentInterventionAppendProcess(t *testing.T) {
	home := os.Getenv("OPENBOX_TEST_INTERVENTIONS_HOME")
	if home == "" {
		return
	}
	worker := os.Getenv("OPENBOX_TEST_INTERVENTIONS_WORKER")
	for i := range 16 {
		if err := Append(home, testEntry(fmt.Sprintf("worker-%s-%d", worker, i), Blocked, historyNow)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRetentionFollowsConfiguredWindow(t *testing.T) {
	const day = 24 * time.Hour
	for _, tc := range []struct {
		window time.Duration
		kept   bool
	}{{7 * day, false}, {30 * day, true}} {
		home := t.TempDir()
		old := testEntry("ten-days", Blocked, historyNow.Add(-10*day))
		if err := Append(home, old); err != nil {
			t.Fatal(err)
		}
		got, err := Read(home, time.Time{}, historyNow, tc.window)
		if err != nil || (len(got) == 1) != tc.kept {
			t.Fatalf("%v window: read %+v, err %v; want kept=%v", tc.window, got, err, tc.kept)
		}
		if err := Sweep(home, historyNow, tc.window); err != nil {
			t.Fatal(err)
		}
		names, err := ListFiles(Dir(home), historyNow, 365*day)
		if err != nil || (len(names) == 1) != tc.kept {
			t.Fatalf("%v window: shards after sweep %v, err %v; want kept=%v", tc.window, names, err, tc.kept)
		}
	}
	if got := WindowStart(historyNow, 0); !got.Equal(historyNow.Add(-day)) {
		t.Fatalf("a zero window starts at %v, want one day back", got)
	}
}
