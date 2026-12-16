package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

func finopsFailureEvent(t *testing.T, err error) (map[string]any, int) {
	t.Helper()
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: os.Getenv}
	code := a.finopsFailure(err)
	var event map[string]any
	if decodeErr := json.Unmarshal(out.Bytes(), &event); decodeErr != nil {
		t.Fatalf("decode %q: %v", out.String(), decodeErr)
	}
	return event, code
}

func TestFinopsFailureReportsBusyLedgerAsBusy(t *testing.T) {
	err := fmt.Errorf("%w: %w", finops.ErrUnavailable, finops.ErrBusy)
	event, exit := finopsFailureEvent(t, err)
	if event["code"] != "store_busy" {
		t.Fatalf("code = %v, want store_busy", event["code"])
	}
	if msg, _ := event["message"].(string); msg != "FinOps is busy updating its records. Try again in a moment." {
		t.Fatalf("message = %q", msg)
	}
	if exit != exitError {
		t.Fatalf("exit = %d, want %d", exit, exitError)
	}
}

func TestFinopsFailureKeepsUnavailableForOtherStoreErrors(t *testing.T) {
	event, _ := finopsFailureEvent(t, fmt.Errorf("%w: lock acquisition failed", finops.ErrUnavailable))
	if event["code"] != "store_unavailable" {
		t.Fatalf("code = %v, want store_unavailable", event["code"])
	}
}
