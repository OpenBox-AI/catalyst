package telemetryemit

import (
	"context"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineLaunchSurvivesAsyncDelivery(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(map[bool]string{false: "enriched", true: "closed"}[closed], func(t *testing.T) {
			arrived := make(chan string, 2)
			em := &Emitter{Mapper: codexMapper(), DID: func() string { return testDID }, Enrich: &Enricher{Enrich: func(context.Context, Call) Result { return Result{} }}, Deliver: func(ctx context.Context, ev client.DevEvent) bool {
				c, _ := launchcontext.FromContext(ctx)
				origin, ok := trace.OriginFrom(ctx)
				if !ok || origin.Provider != "codex" || origin.ThreadID != codexThread {
					t.Error("async delivery lost original producer thread")
				}
				arrived <- c.Reference(ev.SessionID)
				return true
			}}
			if closed {
				em.Close()
			}
			ctx, cancel := context.WithCancel(launchcontext.WithContext(context.Background(), launchcontext.Context{Provider: "codex", Bindings: map[string]string{codexThread: "reference"}}))
			cancel()
			if err := em.Emit(ctx, codexSSE(nil)); err != nil {
				t.Fatal(err)
			}
			em.Wait()
			for range 2 {
				if got := <-arrived; got != "reference" {
					t.Fatal("async delivery lost exact provenance")
				}
			}
		})
	}
}
