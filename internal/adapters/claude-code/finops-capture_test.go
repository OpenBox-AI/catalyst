package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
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

func TestFinopsRunHookStopRecoversAfterContention(t *testing.T) {
	turnEnv(t, true)
	home, _ := devconfig.Home()
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	on := true
	status, err = store.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	path := filepath.Join(t.TempDir(), "native.jsonl")
	ev := &HookEvent{SessionID: "native-session", Source: "startup", Cwd: t.TempDir(), TranscriptPath: path, PromptID: "prompt-one"}
	for _, hook := range []HookName{HookSessionStart, HookUserPromptSubmit} {
		collectFinopsHook(hook, ev, ev.Cwd, "")
		drainFinopsTestCollections(t, store)
	}
	line := fmt.Sprintf(`{"timestamp":%q,"message":{"id":"call-one","model":"claude-sonnet-4-5","usage":{"input_tokens":10,"output_tokens":4,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano))
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	ev.HookEventName = "Stop"
	payload, _ := json.Marshal(ev)
	lock := flock.New(filepath.Join(home, "finops", "writer.lock"))
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Unlock() })
	var out bytes.Buffer
	RunHook("Stop", strings.NewReader(string(payload)), &out, nopLogger())
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == "finops.capture" })
	if err != nil || len(rows) != 1 || rows[0].Outcome != "failed" || rows[0].ErrClass != "contention_exhausted" || rows[0].Attempt < 3 {
		t.Fatalf("Stop did not exhaust contention retries: %+v %v", rows, err)
	}
	if rows[0].EventType != "Stop" || rows[0].SessionID != ev.SessionID || rows[0].HookInvocationID == "" {
		t.Fatalf("uncorrelated contention failure: %+v", rows[0])
	}
	if out.Len() != 0 {
		t.Fatalf("contention changed Stop output: %q", out.String())
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	RunHook("Stop", strings.NewReader(string(payload)), &out, nopLogger())
	if out.Len() != 0 {
		t.Fatalf("capture changed Stop output: %q", out.String())
	}
	drainFinopsTestCollections(t, store)
	summary, err := store.Summary(finops.Query{})
	if err != nil || summary.Coding.Tokens.Total == nil || *summary.Coding.Tokens.Total != 19 {
		t.Fatalf("native call lost: %+v %v", summary.Coding, err)
	}
	RunHook("Stop", strings.NewReader(string(payload)), &out, nopLogger())
	drainFinopsTestCollections(t, store)
	summary, err = store.Summary(finops.Query{})
	if err != nil || summary.Coding.Tokens.Total == nil || *summary.Coding.Tokens.Total != 19 {
		t.Fatal("repeated Stop duplicated native call")
	}
	rows, _, err = trace.Read(dir, func(r trace.Record) bool { return r.Stage == "finops.capture" })
	if err != nil || len(rows) != 3 {
		t.Fatalf("capture outcomes absent: %+v %v", rows, err)
	}
	for _, r := range rows[1:] {
		if r.Outcome != "queued" || r.EventType != "Stop" || r.SessionID != ev.SessionID || r.HookInvocationID == "" || r.Detail["source_readable"] != true {
			t.Fatalf("uncorrelated capture: %+v", r)
		}
	}
}
