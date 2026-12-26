package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestLMSVerbStatus(t *testing.T) {
	isolateHome(t)
	providerFixture(t, modelState(lms.Claude, lms.StateAvailable, ""), modelState(lms.Codex, lms.CodeModelNotReady, "run codex login"))
	a, out, _ := testApp(nil)
	if code := a.run([]string{"lms", "status"}); code != exitOK || !strings.Contains(out.String(), "run codex login") || !strings.Contains(out.String(), "claude-sonnet-5-5 (low)") {
		t.Fatalf("code %d: %s", code, out)
	}
	a, _, errb := testApp(nil)
	if code := a.run([]string{"lms", "bogus"}); code != exitError || !strings.Contains(errb.String(), "status") {
		t.Fatalf("code %d: %s", code, errb)
	}
}

func TestLMSStatusWithoutInstalledProviders(t *testing.T) {
	isolateHome(t)
	signInProviders(t, nil)
	a, out, errb := testApp(nil)
	if code := a.run([]string{"lms", "status", "--json"}); code != exitOK {
		t.Fatalf("lms status exit %d: %s", code, errb)
	}
	doc := requireMachineLines(t, out.String())[0]
	rows, ok := doc["providers"].([]any)
	if !ok || len(rows) != 0 || doc["available"] != false {
		t.Fatalf("expected an empty provider list and available=false, got %v", doc)
	}
}

func TestLMSDetachedClassificationWaitsInSharedQueueAndPersists(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	home := isolateHome(t)
	fixtureDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", fixtureDir)
	executable := filepath.Join(fixtureDir, "claude")
	t.Setenv("CLAUDE_BIN", executable)
	const provider = `#!/bin/sh
set -eu
case "$(cat)" in
  "Rule: Keep the examples.")
    printf '%s\n' '{"type":"result","subtype":"success","structured_output":{"cannotExpress":true,"nodes":[],"examples":[],"explanation":"Judge each action.","applicability":"unclear","subject":"unspecified","commandTriggers":[]}}'
    ;;
  *"Hold the inference slot."*)
    while [ ! -f "$CLAUDE_CONFIG_DIR/release" ]; do sleep 0.02; done
    printf '%s\n' '{"type":"result","subtype":"success","structured_output":{"attempt":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","verdicts":[{"id":"1","result":"flagged","verdict":"ALLOW","reason":"Reviewed."}]}}'
    ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(executable, []byte(provider), 0700); err != nil {
		t.Fatal(err)
	}
	scope := goalScope(t, "queue-classification", t.TempDir())
	rev, err := constraints.QueuePrompt(scope, "Review the docs. Keep the examples.")
	if err != nil {
		t.Fatal(err)
	}
	if !constraints.ApplyExtraction(scope, rev, lms.ExtractResult{
		Revision: rev, Op: lms.GoalReplace, Goal: "Review the docs",
		NewConstraints: []string{"Keep the examples."},
	}) {
		t.Fatal("extraction did not apply")
	}

	type queuedCall struct {
		Priority int
		Running  bool
		Expires  time.Time
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	waitFor := func(match func([]queuedCall) bool) []queuedCall {
		t.Helper()
		var calls []queuedCall
		for ctx.Err() == nil {
			raw, err := os.ReadFile(filepath.Join(home, "inference-queue", "queue.json"))
			if os.IsNotExist(err) {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &calls); err != nil {
				t.Fatal(err)
			}
			if match(calls) {
				return calls
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("expected inference queue state, last observed %+v", calls)
		return nil
	}

	session := lms.Session{Provider: scope.Provider, AgentID: scope.AgentID, CheckoutKey: lms.CheckoutKey(scope.Checkout), SessionID: scope.SessionID}
	client := &lms.Client{Selection: lms.BuiltinPair(lms.Claude)}
	judgeDone := make(chan struct{})
	var judgeErr error
	go func() {
		defer close(judgeDone)
		_, judgeErr = client.Do(ctx, session, lms.OpJudge, lms.JudgePayload{
			Family: lms.FamilyAdjudication, Adjudication: &lms.AdjudicationInput{Attempt: strings.Repeat("a", 64), Action: "fixture change", Items: []lms.AdjudicationItem{{Kind: "exact", Criterion: "Hold the inference slot."}}},
		})
	}()
	defer func() { cancel(); <-judgeDone }()
	waitFor(func(calls []queuedCall) bool {
		return len(calls) == 1 && calls[0].Priority == 0 && calls[0].Running
	})

	release := func() error {
		return os.WriteFile(filepath.Join(fixtureDir, "release"), nil, 0600)
	}
	var workerLog bytes.Buffer
	workerDone := make(chan struct{})
	retries := 0
	go func() {
		defer close(workerDone)
		compilePendingRules(log.New(&workerLog, "", 0), client, scope, rev, func(time.Duration) { retries++ })
	}()
	defer func() { _ = release(); <-workerDone }()
	calls := waitFor(func(calls []queuedCall) bool {
		return len(calls) == 2 && calls[0].Running && calls[1].Priority == 2 && !calls[1].Running
	})
	// Assert the real journal's classification budget while the foreground
	// owns the slot, without requiring a 15-second sleep in the test suite.
	if remaining := time.Until(calls[1].Expires); remaining <= lms.DefaultDeadline {
		t.Fatalf("queued classification has only %s left to dispatch and run", remaining)
	}
	before, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if rules := before.AllConstraints(); len(rules) != 1 || rules[0].Check != nil {
		t.Fatalf("wanted one pending rule while the judge holds the queue: %+v", rules)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	<-judgeDone
	if judgeErr != nil {
		t.Fatal(judgeErr)
	}
	<-workerDone
	after, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if rules := after.AllConstraints(); after.PromptRevision != rev || len(rules) != 1 || rules[0].Check == nil ||
		rules[0].Check.Kind != constraints.KindJudged || retries != 0 {
		t.Fatalf("worker did not store the classification at revision %d on its first attempt, rules=%+v, log=%s", rev, rules, workerLog.String())
	}
}
