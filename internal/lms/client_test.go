package lms

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func testSession(sid string) Session {
	return Session{Provider: Claude, AgentID: "agent-test", CheckoutKey: CheckoutKey("/work/example-fe"), SessionID: sid}
}
func fixtureCLI(t *testing.T, provider, body string) string {
	t.Helper()
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	dir := t.TempDir()
	t.Setenv("OPENBOX_HOME", dir)
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("ANTHROPIC_API_KEY", "dummy-fixture")
	name := "claude"
	if provider == Codex {
		name = "codex"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

const question = "Should login.go be part of this goal?"

func driftFixture(t *testing.T, provider string) *Client {
	t.Helper()
	out := `{"type":"result","subtype":"success","result":"` + question + `","model":"fixture-served"}`
	if provider == Codex {
		out = strings.Join([]string{`{"type":"thread.started"}`, `{"type":"turn.started"}`, `{"type":"item.completed","item":{"type":"agent_message","text":"` + question + `"}}`, `{"type":"turn.completed","usage":{"input_tokens":3}}`}, "\n")
	}
	fixtureCLI(t, provider, "cat >/dev/null\nprintf '%s\n' '"+out+"'")
	return &Client{Selection: BuiltinPair(provider)}
}
func TestClientExecutesIsolatedProvider(t *testing.T) {
	for _, p := range []string{Claude, Codex} {
		t.Run(p, func(t *testing.T) {
			cl := driftFixture(t, p)
			res, err := cl.Do(t.Context(), testSession("s"), OpDrift, DriftPayload{Goal: "Fix login", Signals: []string{"file_count"}, Paths: []string{"login.go"}})
			if err != nil {
				t.Fatal(err)
			}
			var d DriftResult
			if err := json.Unmarshal(res, &d); err != nil || d.Question != question {
				t.Fatalf("%s %v", res, err)
			}
		})
	}
}

func TestCodexExtractFinishesOnCompletedTurn(t *testing.T) {
	const answer = `{"goal":"Fix login.","constraints":[],"released":[],"review":[],"requirements":[],"areaPaths":[],"nonGoals":[]}`
	message, err := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]string{"type": "agent_message", "text": answer}})
	if err != nil {
		t.Fatal(err)
	}
	const start = `{"type":"turn.started","model":"fixture-model"}`
	const end = `{"type":"turn.completed","usage":{"input_tokens":3}}`
	for _, tc := range []struct {
		name, events, after, wantError string
	}{
		{"slow shutdown", start + "\n" + string(message) + "\n" + end, "exec sleep 30", ""},
		{"unfinished turn", start + "\n" + string(message), "exec sleep 30", CodeTimeout},
		{"missing answer", start + "\n" + end, "", CodeUnparseable},
		{"unexpected tool", start + "\n" + `{"type":"item.completed","item":{"type":"command_execution"}}` + "\n" + string(message) + "\n" + end, "", CodeUnparseable},
		{"trailing event", start + "\n" + string(message) + "\n" + end + "\n" + start, "", CodeUnparseable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixtureCLI(t, Codex, "cat >/dev/null\nprintf '%s\\n' '"+tc.events+"'\n"+tc.after)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			client := Client{Selection: BuiltinPair(Codex)}
			session := testSession("delayed-exit")
			session.Provider = Codex
			goal, err := client.Extract(ctx, session, ExtractPayload{Schema: SchemaSessionGoal, Revision: 1, Prompts: []string{"Fix login."}})
			if tc.wantError != "" {
				var failure *Error
				if !errors.As(err, &failure) || failure.Code != tc.wantError {
					t.Fatalf("want %s, got %v", tc.wantError, err)
				}
				return
			}
			if err != nil || goal.Goal != "Fix login." || goal.Revision != 1 {
				t.Fatalf("goal %+v, error %v", goal, err)
			}
			if use := client.LastInvocation(); use.Served != "fixture-model" || string(use.Usage) != `{"input_tokens":3}` {
				t.Fatalf("missing turn metadata: %+v", use)
			}
		})
	}
}

func TestCodexTurnOutputHandlesSplitLines(t *testing.T) {
	stops := 0
	output := &limitedOutput{limit: MaxLineBytes}
	stream := codexTurnOutput{output: output, stop: func() { stops++ }}
	parts := []string{
		`{"type":"item.completed","item":{"type":"agent_message","text":"turn.completed"}}` + "\n",
		`{"type":"turn.`, `completed"}`,
	}
	for _, part := range parts {
		_, _ = stream.Write([]byte(part))
		if stops != 0 {
			t.Fatal("stopped before the terminal event line was complete")
		}
	}
	const tail = "\ntrailing data\n"
	_, _ = stream.Write([]byte(tail))
	if stops != 1 || output.String() != strings.Join(parts, "")+tail {
		t.Fatalf("stopped %d times, retained %q", stops, output.String())
	}
}

func TestPrivateNeverDispatches(t *testing.T) {
	cl := Client{Respond: func(context.Context, Request) (Result, error) {
		t.Fatal("private evidence dispatched")
		return nil, nil
	}}
	_, err := cl.Do(WithPrivate(t.Context(), true), testSession("s"), OpDrift, DriftPayload{})
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeModelNotReady {
		t.Fatalf("%v", err)
	}
}
func TestQueueWaitAndRunHaveDistinctErrors(t *testing.T) {
	// Advance deadlines only once the queue and dispatch goroutines are blocked.
	synctest.Test(t, func(t *testing.T) {
		t.Setenv("OPENBOX_HOME", t.TempDir())
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		held, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			_, e := schedule(ctx, testSession("held"), &Operation{Name: "batch"}, func(context.Context, func(int) error) (Result, error) { close(held); <-release; return nil, nil })
			done <- e
		}()
		<-held
		expires, stop := context.WithTimeout(ctx, 50*time.Millisecond)
		_, err := schedule(expires, testSession("wait"), &Operation{Name: "drift"}, func(context.Context, func(int) error) (Result, error) {
			t.Error("dispatched expired work")
			return nil, nil
		})
		stop()
		close(release)
		if e := <-done; e != nil {
			t.Fatal(e)
		}
		var e *Error
		if !errors.As(err, &e) || e.Code != CodeQueuePressure {
			t.Fatalf("queued: %v", err)
		}
		expires, stop = context.WithTimeout(ctx, 50*time.Millisecond)
		defer stop()
		_, err = schedule(expires, testSession("run"), &Operation{Name: "batch"}, func(c context.Context, _ func(int) error) (Result, error) { <-c.Done(); return nil, c.Err() })
		if !errors.As(err, &e) || e.Code != CodeTimeout {
			t.Fatalf("running: %v", err)
		}
	})
}
