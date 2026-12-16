package hookflow

import (
	"context"
	"io"
	"log"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/sink"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// atrReceipt retains only the content-free finding until the final gate
// has delivered the native decision. The first-pass verdict is traced separately.
type atrReceipt struct {
	entry       store.Record
	sink        sink.Sink
	logger      *log.Logger
	afterRecord func(map[string]any)
}

// OnATRReceipt lets a cloud hook attach the confirmed outcome to a later
// observation and drain its finding after the final provider response.
func (d *RuntimeATRDecision) OnATRReceipt(fn func(map[string]any)) {
	if d != nil && d.receipt != nil {
		d.receipt.afterRecord = fn
	}
}

func (r *atrReceipt) afterWrite(stdout io.Writer, outcome string) {
	if r == nil {
		return
	}
	record := func(written bool) {
		if !written {
			outcome = "unavailable"
		}
		r.entry.Safety["outcome"] = outcome
		if err := r.sink.Record(context.Background(), r.entry.SessionRef, []store.Record{r.entry}); err != nil {
			r.logger.Printf("safety: ATR finding outcome not recorded: %v", err)
			return
		}
		if r.afterRecord != nil {
			r.afterRecord(parentOutcome([]store.Record{r.entry}))
		}
	}
	if outcome != "unavailable" {
		afterProviderWrite(stdout, record)
		return
	}
	record(true)
}

func afterProviderWrite(stdout io.Writer, record func(bool)) {
	if buf, ok := stdout.(*sessionWarningOutput); ok {
		if buf.finished {
			record(buf.delivered)
			return
		}
		previous := buf.afterWrite
		buf.afterWrite = func(written bool) {
			if previous != nil {
				previous(written)
			}
			record(written)
		}
		return
	}
	record(true)
}
