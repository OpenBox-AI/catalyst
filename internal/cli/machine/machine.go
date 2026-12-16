// Package machine is how a verb talks to a program instead of a person: one
// JSON document per line on stdout, each carrying schema_version, while human
// text goes to stderr and exit codes keep their meaning. The desktop app reads
// stdout line by line, so a document must never span lines.
package machine

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// SchemaVersion is the major version of every machine document. A reader
// refuses a document whose version is absent or differs.
const SchemaVersion = 1

// reserved are the envelope keys a caller's fields may not overwrite.
var reserved = []string{"schema_version", "event", "ok", "code", "message"}

// Writer emits newline-delimited events. It is safe for concurrent use: each
// event is one Write of one complete line.
type Writer struct {
	mu  sync.Mutex
	out io.Writer
}

// NewWriter returns a Writer over out.
func NewWriter(out io.Writer) *Writer {
	return &Writer{out: out}
}

// Event writes {"schema_version":1,"event":name,...fields}.
func (w *Writer) Event(name string, fields map[string]any) error {
	return w.emit(fields, map[string]any{"event": name})
}

// Result writes the terminal "result" event with "ok".
func (w *Writer) Result(ok bool, fields map[string]any) error {
	return w.emit(fields, map[string]any{"event": "result", "ok": ok})
}

// Error writes an "error" event with a stable code and a human message.
func (w *Writer) Error(code, message string, fields map[string]any) error {
	return w.emit(fields, map[string]any{"event": "error", "code": code, "message": message})
}

func (w *Writer) emit(fields, envelope map[string]any) error {
	for _, k := range reserved {
		if _, ok := fields[k]; ok {
			return fmt.Errorf("machine: field %q is reserved for the envelope", k)
		}
	}
	doc := make(map[string]any, len(fields)+len(envelope)+1)
	for k, v := range fields {
		doc[k] = v
	}
	for k, v := range envelope {
		doc[k] = v
	}
	doc["schema_version"] = SchemaVersion
	line, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("machine: marshal %v event: %w", envelope["event"], err)
	}
	line = append(line, '\n')
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.out.Write(line); err != nil {
		return fmt.Errorf("machine: write: %w", err)
	}
	return nil
}

// Enabled reports whether args ask for machine output.
func Enabled(args []string) bool {
	for _, a := range args {
		if a == "--json" || a == "-json" {
			return true
		}
	}
	return false
}

// Document writes v, which must marshal to a JSON object, as one line with
// "schema_version" as its first key. It is the shape of every single-document
// --json output.
func Document(out io.Writer, v any) error {
	line, err := DocumentLine(v)
	if err != nil {
		return err
	}
	if _, err := out.Write(line); err != nil {
		return fmt.Errorf("machine: write: %w", err)
	}
	return nil
}

// DocumentLine is Document without the write: the newline-terminated bytes.
func DocumentLine(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("machine: marshal document: %w", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil || keys == nil {
		return nil, fmt.Errorf("machine: a document must be a JSON object")
	}
	if _, ok := keys["schema_version"]; ok {
		return nil, fmt.Errorf("machine: document already carries schema_version")
	}
	head := fmt.Sprintf(`{"schema_version":%d`, SchemaVersion)
	line := make([]byte, 0, len(raw)+len(head)+2)
	line = append(line, head...)
	if len(keys) > 0 {
		line = append(line, ',')
	}
	line = append(line, raw[1:]...)
	return append(line, '\n'), nil
}
