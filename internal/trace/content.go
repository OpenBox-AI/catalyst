package trace

// ContentField records availability separately from text. Value is a pointer
// because captured empty text is different from content the provider omitted.
type ContentField struct {
	WithheldReason string  `json:"withheld_reason,omitempty"`
	State          string  `json:"state"`
	Value          *string `json:"value,omitempty"`
	Bytes          *int    `json:"bytes,omitempty"`
	Redacted       *bool   `json:"redacted,omitempty"`
	Truncated      *bool   `json:"truncated,omitempty"`
}

// CaptureField uses the attributed provider's capture decision. Unlike Body,
// it never consults the process-wide switch, so concurrent daemon records
// cannot inherit another provider's setting. Content is redacted before it
// is bounded; unknown fields do not acquire an invented byte count.
func CaptureField(value string, present, capture bool) ContentField {
	if !present {
		return ContentField{State: "provider_unreported"}
	}
	n := len(value)
	field := ContentField{State: "capture_disabled", Bytes: &n}
	if !capture {
		return field
	}
	field.State = "captured"
	// Match Body's bounded scan, including its margin across the cut.
	head := utf8Head(value, MaxBodyBytes+redactMargin)
	safe := redact(head)
	redacted := safe != head
	field.Redacted = &redacted
	truncated := len(value) > len(head) || len(safe) > MaxBodyBytes
	field.Truncated = &truncated
	safe = utf8Head(safe, MaxBodyBytes)
	field.Value = &safe
	return field
}
