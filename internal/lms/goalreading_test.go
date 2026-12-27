package lms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// goalTarget is the target time for six sessions that start together when a
// reading takes 10 seconds: two rounds of readings and some slack.
const goalTarget = 30 * time.Second

type readingOutcome struct {
	session string
	after   time.Duration
	err     error
}

// readGoal schedules one goal reading that takes the given time.
func readGoal(ctx context.Context, s Session, takes time.Duration, done chan<- readingOutcome) {
	asked := time.Now()
	ctx, cancel := context.WithTimeout(ctx, ExtractionLimit)
	defer cancel()
	_, err := schedule(ctx, s, &Operation{Name: SchemaSessionGoal}, func(ctx context.Context, _ func(int) error) (Result, error) {
		select {
		case <-time.After(takes):
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	done <- readingOutcome{s.SessionID, time.Since(asked), err}
}

func readingSession(provider, sid string, revision int) Session {
	s := testSession(sid)
	s.Provider, s.PromptRevision = provider, revision
	return s
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Code != code {
		t.Errorf("error %v, want %s", err, code)
	}
}

// Six sessions start at the same moment and each reading takes 10 seconds, on
// a clock the test advances, so the real limits apply.
func TestSessionsThatStartTogetherAllGetTheirGoal(t *testing.T) {
	const sessions, reading = 6, 10 * time.Second
	for _, provider := range []string{Claude, Codex, Muse} {
		t.Run(provider, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t.Setenv("OPENBOX_HOME", t.TempDir())
				done := make(chan readingOutcome, sessions)
				for i := range sessions {
					go readGoal(t.Context(), readingSession(provider, fmt.Sprint("session-", i+1), 1), reading, done)
				}
				for range sessions {
					got := <-done
					t.Logf("%s: goal after %.1f s, error %v", got.session, got.after.Seconds(), got.err)
					if got.err != nil || got.after > goalTarget {
						t.Errorf("%s waited %s for its goal, error %v", got.session, got.after, got.err)
					}
				}
			})
		})
	}
}

// The same start with real processes: each provider's stand-in takes a
// second to answer and records when it starts and ends.
func TestGoalReadingProcessesRunTogetherUpToTheLimit(t *testing.T) {
	const answer = `{"goal":"Fix login.","constraints":[],"released":[],"review":[],"requirements":[],"areaPaths":[],"nonGoals":[]}`
	for _, provider := range []string{Claude, Codex, Muse} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			events, reply := filepath.Join(dir, "events"), filepath.Join(dir, "reply")
			script := "cat >/dev/null\necho start >>" + strconv.Quote(events) + "\nsleep 1\necho end >>" + strconv.Quote(events) + "\ncat " + strconv.Quote(reply)
			var out []byte
			switch provider {
			case Claude:
				fixtureCLI(t, Claude, script)
				out = []byte(`{"type":"result","subtype":"success","structured_output":` + answer + `}`)
			case Codex:
				fixtureCLI(t, Codex, script)
				message, err := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]string{"type": "agent_message", "text": answer}})
				if err != nil {
					t.Fatal(err)
				}
				out = []byte("{\"type\":\"turn.started\"}\n" + string(message) + "\n{\"type\":\"turn.completed\"}\n")
			case Muse:
				museFixture(t, script, museConfigAbsent)
				out = museStream(t, museSetAnswer(museLines(t, "muse-exec-reply.jsonl"), answer))
			}
			if err := os.WriteFile(reply, out, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), ExtractionLimit)
			defer cancel()
			const sessions = 6
			done := make(chan error, sessions)
			for i := range sessions {
				go func() {
					client := Client{Selection: BuiltinPair(provider)}
					got, err := client.Extract(ctx, readingSession(provider, fmt.Sprint("session-", i), 1),
						ExtractPayload{Schema: SchemaSessionGoal, Revision: 1, Prompts: []string{"Fix login."}})
					if err == nil && got.Goal != "Fix login." {
						err = fmt.Errorf("goal %q", got.Goal)
					}
					done <- err
				}()
			}
			for range sessions {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
			raw, err := os.ReadFile(events)
			if err != nil {
				t.Fatal(err)
			}
			running, peak := 0, 0
			for _, event := range strings.Fields(string(raw)) {
				if event == "start" {
					running++
				} else {
					running--
				}
				peak = max(peak, running)
			}
			if peak < 2 || peak > maxGoalReadings {
				t.Errorf("%d readings ran at once, want 2 to %d", peak, maxGoalReadings)
			}
		})
	}
}

// A foreground check starts at once beside a full set of readings, and it
// does not cancel any of them.
func TestGoalReadingsAndChecksDoNotHoldEachOtherUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Setenv("OPENBOX_HOME", t.TempDir())
		done := make(chan readingOutcome, maxGoalReadings+1)
		for i := range maxGoalReadings + 1 {
			go readGoal(t.Context(), readingSession(Claude, fmt.Sprint(i), 1), 10*time.Second, done)
		}
		time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), DefaultDeadline)
		defer cancel()
		asked := time.Now()
		if _, err := schedule(ctx, testSession("check"), &Operation{Name: FamilyAdjudication}, func(context.Context, func(int) error) (Result, error) {
			if wait := time.Since(asked); wait > time.Second {
				t.Errorf("the check waited %s", wait)
			}
			return nil, nil
		}); err != nil {
			t.Error(err)
		}
		for range maxGoalReadings + 1 {
			if got := <-done; got.err != nil || got.after > 21*time.Second {
				t.Errorf("reading %s: %s, error %v", got.session, got.after, got.err)
			}
		}
	})
}

// Waiting has its own limit, and a reading that starts late still has all of
// its time to read.
func TestWaitingDoesNotUseTheReadingTime(t *testing.T) {
	for _, tc := range []struct {
		name        string
		busy, takes time.Duration
		after       time.Duration
		code        string
	}{
		{"late start, long reading", 25 * time.Second, 55 * time.Second, 80 * time.Second, ""},
		{"late start, reading never ends", 25 * time.Second, time.Hour, 85 * time.Second, CodeTimeout},
		{"no turn", 40 * time.Second, time.Second, ExtractionWait, CodeQueuePressure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t.Setenv("OPENBOX_HOME", t.TempDir())
				busy, done := make(chan readingOutcome, maxGoalReadings), make(chan readingOutcome, 1)
				for i := range maxGoalReadings {
					go readGoal(t.Context(), readingSession(Codex, fmt.Sprint(i), 1), tc.busy, busy)
				}
				time.Sleep(time.Second)
				readGoal(t.Context(), readingSession(Codex, "late", 1), tc.takes, done)
				got := <-done
				if tc.code != "" {
					wantCode(t, got.err, tc.code)
				} else if got.err != nil {
					t.Error(got.err)
				}
				// The late reading was asked for one second after the others.
				if early, late := tc.after-2*time.Second, tc.after+time.Second; got.after < early || got.after > late {
					t.Errorf("ended after %s, want about %s", got.after, tc.after)
				}
				for range maxGoalReadings {
					if b := <-busy; b.err != nil {
						t.Error(b.err)
					}
				}
			})
		})
	}
}

// A newer message in the same session cancels the reading it replaces.
func TestNewerPromptReplacesARunningReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Setenv("OPENBOX_HOME", t.TempDir())
		older, newer := make(chan readingOutcome, 1), make(chan readingOutcome, 1)
		go readGoal(t.Context(), readingSession(Muse, "same", 1), 50*time.Second, older)
		time.Sleep(time.Second)
		go readGoal(t.Context(), readingSession(Muse, "same", 2), 10*time.Second, newer)
		got := <-older
		wantCode(t, got.err, CodeBusy)
		if got.after > 3*time.Second {
			t.Errorf("the replaced reading ran for %s", got.after)
		}
		if got := <-newer; got.err != nil || got.after > 11*time.Second {
			t.Errorf("the newer reading: %s, error %v", got.after, got.err)
		}
	})
}
