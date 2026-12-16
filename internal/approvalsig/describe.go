package approvalsig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// Helpers for a kind's Describer and ResealRule.

// DecodeBody decodes body, a record's signed fields as JSON, into v, a
// pointer to the record's fields struct, and refuses a body that is not
// exactly v's encoding (an unknown or repeated field, another spelling of
// a value): what a describer then shows is the very record a signature
// over body covers.
func DecodeBody(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("not a record: %v", err)
	}
	if dec.More() {
		return errors.New("not a record: trailing data")
	}
	again, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("not a record: %v", err)
	}
	if !bytes.Equal(again, body) {
		return errors.New("not a record in its signed form")
	}
	return nil
}

// Quote is one of a record's values as a consent window shows it: in
// quotes, on one line, every character that is not plainly visible (a line
// break, a direction override) escaped, so a value cannot pass for another
// line of the window. With max > 0 it is cut to max runes first, marked by
// a trailing "…"; cut only free text (a reason, a label), never what the
// record matches on.
func Quote(s string, max int) string {
	if r := []rune(s); max > 0 && len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return strconv.QuoteToGraphic(s)
}
