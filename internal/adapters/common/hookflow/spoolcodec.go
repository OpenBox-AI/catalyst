package hookflow

import (
	"encoding/json"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
)

// The optional local envelope preserves the original flat event shape. Ordinary
// event serialization, including remote payloads and diagnostic bodies, omits it.
func marshalSpoolEvent(ev client.DevEvent) ([]byte, error) {
	var origin *client.EventProvenance
	if validEventProvenance(ev) {
		origin = ev.LocalProvenance
	}
	return json.Marshal(struct {
		client.DevEvent
		Binding string                  `json:"_openbox_delivery_binding,omitempty"`
		Origin  *client.EventProvenance `json:"_openbox_local_provenance,omitempty"`
	}{ev, ev.QueueBinding, origin})
}

func unmarshalSpoolEvent(data []byte, ev *client.DevEvent) error {
	if err := json.Unmarshal(data, ev); err != nil {
		return err
	}
	ev.LocalProvenance = nil
	var envelope struct {
		Binding string          `json:"_openbox_delivery_binding"`
		Origin  json.RawMessage `json:"_openbox_local_provenance"`
	}
	ev.QueueBinding = ""
	if json.Unmarshal(data, &envelope) != nil {
		return nil
	}
	ev.QueueBinding = envelope.Binding
	if len(envelope.Origin) == 0 {
		return nil
	}
	var origin client.EventProvenance
	if json.Unmarshal(envelope.Origin, &origin) != nil {
		return nil
	}
	ev.LocalProvenance = &origin
	if !validEventProvenance(*ev) {
		ev.LocalProvenance = nil
	}
	return nil
}
