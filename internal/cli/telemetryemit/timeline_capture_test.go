package telemetryemit

import (
	"encoding/json"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"strings"
	"sync"
	"testing"
)

func TestTimelineRawCaptureIsProviderSpecific(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	trace.SetContentCapture(func() bool { return true })
	t.Cleanup(func() { trace.SetContentCapture(nil) })
	var wg sync.WaitGroup
	for _, name := range []string{"codex", "muse"} {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			e := &Emitter{Mapper: New("", Policy{}).WithToolName(name), CaptureContent: func(p string) bool { return p == "muse" }}
			e.traceOutcome("recorded", "", telemetry.Record{Attrs: map[string]string{"body": "capture-canary-" + name}})
		}(name)
	}
	wg.Wait()
	rows, _, err := trace.Read(dir, nil)
	if err != nil || len(rows) != 2 {
		t.Fatal("missing raw diagnostics")
	}
	for _, r := range rows {
		b, _ := json.Marshal(r)
		s := string(b)
		if strings.Contains(s, "capture-canary-codex") {
			t.Fatal("cross-provider raw capture leak")
		}
		if r.Provider == "muse" && !strings.Contains(s, "capture-canary-muse") {
			t.Fatal("enabled provider content missing")
		}
	}
}
