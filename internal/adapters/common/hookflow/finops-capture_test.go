package hookflow

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestFinopsCaptureSurvivesTransientWriterContention(t *testing.T) {
	for _, stage := range []string{"status", "enqueue"} {
		t.Run(stage, func(t *testing.T) {
			store := finopsTestStore(t)
			status, err := store.Status()
			if err != nil {
				t.Fatal(err)
			}
			home, _ := devconfig.Home()
			path := filepath.Join(t.TempDir(), "source.jsonl")
			if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			lock := flock.New(filepath.Join(home, "finops", "writer.lock"))
			if err := lock.Lock(); err != nil {
				t.Fatal(err)
			}
			unlocked := make(chan error, 1)
			time.AfterFunc(80*time.Millisecond, func() { unlocked <- lock.Unlock() })
			if stage == "status" {
				CollectFinopsSource(FinopsSource{Provider: "claude-code", SessionID: "native", Checkout: t.TempDir(), Path: path}, nil)
			} else {
				enqueueFinopsCollection(store, finops.CollectionRequest{Kind: "source", Epoch: status.Epoch, Provider: "claude-code", SessionID: "native", Checkout: t.TempDir(), Path: path, Size: -1})
			}
			if err := <-unlocked; err != nil {
				t.Fatal(err)
			}
			queued, err := store.PendingCollections(status.Epoch, 10)
			if err != nil || len(queued) != 1 {
				t.Fatalf("%s capture lost during transient contention: queued=%d err=%v", stage, len(queued), err)
			}
		})
	}
}

func TestFinopsCaptureContentionExhaustionIsReported(t *testing.T) {
	store := finopsTestStore(t)
	status, _ := store.Status()
	home, _ := devconfig.Home()
	traceDir := withTraceDir(t)
	lock := flock.New(filepath.Join(home, "finops", "writer.lock"))
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	start := time.Now()
	result := CollectFinopsSource(FinopsSource{Provider: "claude-code", SessionID: "native", Checkout: t.TempDir(), Path: "/PRIVATE_PATH_CANARY"}, nil)
	if result.Outcome != "failed" || result.Stage != "status" || result.ErrorClass != "contention_exhausted" || result.Attempts < 2 {
		t.Fatalf("contention disposition: %+v", result)
	}
	if time.Since(start) > time.Second {
		t.Fatal("capture exceeded bounded wait")
	}
	activity := NewTraceActivity("claude-code", "Stop")
	result.Trace(activity)
	rows, _, err := trace.Read(traceDir, func(r trace.Record) bool { return r.Stage == "finops.capture" })
	if err != nil || len(rows) != 1 || rows[0].HookInvocationID != activity.InvocationID || rows[0].ErrClass != "contention_exhausted" {
		t.Fatalf("missing independent trace: %+v %v", rows, err)
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "PRIVATE_PATH_CANARY") {
		t.Fatal("capture trace contains path")
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	queued, err := store.PendingCollections(status.Epoch, 10)
	if err != nil || len(queued) != 0 {
		t.Fatal("failed capture claimed queue success")
	}
}

func TestFinopsCaptureDoesNotRetryOtherFailures(t *testing.T) {
	for _, failure := range []error{finops.ErrUnavailable, finops.ErrEpoch, finops.ErrDisabled, finops.ErrInvalid} {
		attempts := 0
		got := retryFinopsCapture(time.Now().Add(finopsCaptureRetryWindow), &attempts, func() error { return failure })
		if !errors.Is(got, failure) || attempts != 1 {
			t.Fatal("noncontention failure retried")
		}
	}
}

func TestFinopsCaptureKeepsRequestBoundaryAndRejectsExpiredRequest(t *testing.T) {
	store := finopsTestStore(t)
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	expired := time.Now().UTC().AddDate(0, 0, -finops.DefaultRetentionDays-1)
	req := finops.CollectionRequest{Kind: "source", Epoch: status.Epoch, Provider: "claude-code", SessionID: "native", Checkout: t.TempDir(), Size: -1, ObservedAt: expired}
	attempts := 0
	err = enqueueFinopsCollectionBefore(store, req, time.Now().Add(finopsCaptureRetryWindow), &attempts)
	if !errors.Is(err, finops.ErrEpoch) || attempts != 1 {
		t.Fatalf("request older than retention admitted: %v, attempts=%d", err, attempts)
	}
	req.ObservedAt = time.Now().UTC()
	attempts = 0
	if err = enqueueFinopsCollectionBefore(store, req, time.Now().Add(finopsCaptureRetryWindow), &attempts); err != nil {
		t.Fatal(err)
	}
	first, err := store.PendingCollections(status.Epoch, 10)
	if err != nil || len(first) != 1 || !first[0].ObservedAt.Equal(req.ObservedAt) {
		t.Fatalf("request boundary changed: %+v %v", first, err)
	}
	if err = store.CompleteCollection(status.Epoch, first[0].ID); err != nil {
		t.Fatal(err)
	}
	if err = enqueueFinopsCollectionBefore(store, req, time.Now().Add(finopsCaptureRetryWindow), &attempts); err != nil {
		t.Fatal(err)
	}
	pending, err := store.PendingCollections(status.Epoch, 10)
	if err != nil || len(pending) != 0 {
		t.Fatal("completed request replay queued twice")
	}
}
