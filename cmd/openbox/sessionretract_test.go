package main

import (
	"context"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
)

const testRecordUID = "0b6f7c4e-6a3a-4c8e-9a8a-1f2d3c4b5a69"

func TestRetractRecordConfirmsThenRetracts(t *testing.T) {
	a, out, _ := testApp(nil)
	a.newPrompt = func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"n"}}, nil }
	d := retractDeps{
		login:   func(context.Context) (string, error) { t.Fatal("declined, no sign-in"); return "", nil },
		retract: func(context.Context, string, string) error { t.Fatal("declined, nothing sent"); return nil },
	}
	if code := a.retractRecord(context.Background(), testRecordUID, d); code != exitOK || !strings.Contains(out.String(), "Nothing was sent") {
		t.Fatalf("decline: code=%d out=%s", code, out)
	}

	a, out, _ = testApp(nil)
	a.newPrompt = func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"y"}}, nil }
	var got string
	d = retractDeps{
		login: func(context.Context) (string, error) { return "user-jwt", nil },
		retract: func(_ context.Context, tok, uid string) error {
			got = tok + "|" + uid
			return nil
		},
	}
	if code := a.retractRecord(context.Background(), testRecordUID, d); code != exitOK || got != "user-jwt|"+testRecordUID ||
		!strings.Contains(out.String(), "Retracted "+testRecordUID) {
		t.Fatalf("retract: code=%d got=%q out=%s", code, got, out)
	}
}

func TestRetractRecordNamesTheRefusal(t *testing.T) {
	for status, want := range map[int]string{403: "only its author or a publisher", 404: "was not found"} {
		a, _, errb := testApp(nil)
		a.newPrompt = func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"y"}}, nil }
		d := retractDeps{
			login:   func(context.Context) (string, error) { return "user-jwt", nil },
			retract: func(context.Context, string, string) error { return &backend.APIError{StatusCode: status} },
		}
		if code := a.retractRecord(context.Background(), testRecordUID, d); code == exitOK || !strings.Contains(errb.String(), want) {
			t.Fatalf("%d: code=%d stderr=%s", status, code, errb)
		}
	}
}

func TestSessionRetractNeedsARecordUID(t *testing.T) {
	isolateHomeUnbound(t)
	a, _, errb := testApp(nil)
	if code := a.run([]string{"session", "retract", "not-a-uuid"}); code == exitOK || !strings.Contains(errb.String(), "usage: openbox session retract") {
		t.Fatalf("code=%d stderr=%s", code, errb)
	}
}

func TestPublishSendsSupersedes(t *testing.T) {
	a, out, _ := testApp(nil)
	a.newPrompt = func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"y"}}, nil }
	var gotBody map[string]any
	d := publishDeps{
		login: func(context.Context) (string, error) { return "user-jwt", nil },
		post:  func(_ context.Context, _, _ string, body any) error { gotBody = body.(map[string]any); return nil },
	}
	tgt := publishTestTarget()
	tgt.supersedes = testRecordUID
	if code := a.publishContext(context.Background(), tgt, false, d); code != exitOK {
		t.Fatalf("code=%d", code)
	}
	if gotBody["supersedes_record_uid"] != testRecordUID || !strings.Contains(out.String(), "It replaces record "+testRecordUID) {
		t.Fatalf("body=%v out=%s", gotBody, out)
	}
}

func TestPublishSupersedesIsValidated(t *testing.T) {
	isolateHomeUnbound(t)
	for _, args := range [][]string{
		{"session", "publish", "--supersedes", "nope", "--text", "x"},
		{"session", "propose", "--supersedes", testRecordUID, "--text", "x"},
	} {
		a, _, errb := testApp(nil)
		if code := a.run(args); code == exitOK || !strings.Contains(errb.String(), "--supersedes") {
			t.Fatalf("%v: code=%d stderr=%s", args, code, errb)
		}
	}
}

// TestStandaloneRefusesSharing a standalone install never contacts a server,
// so publish, propose and retract refuse before any sign-in.
func TestStandaloneRefusesSharing(t *testing.T) {
	runStandaloneInit(t, "claude-code")
	for _, args := range [][]string{
		{"session", "publish", "--text", "x", "--audience", "org"},
		{"session", "propose", "--text", "x"},
		{"session", "retract", testRecordUID},
	} {
		a, _, errb := testApp(nil)
		if code := a.run(args); code == exitOK || !strings.Contains(errb.String(), "standalone mode") {
			t.Fatalf("%v: code=%d stderr=%s", args, code, errb)
		}
	}
}
