package trace

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTimelineExplicitRawCaptureIgnoresAmbientSwitch(t *testing.T) {
	SetContentCapture(func() bool { return true })
	defer SetContentCapture(nil)
	if _, ok := BodyWithCapture("private", false).(string); ok {
		t.Fatal("ambient capture enabled another provider")
	}
	SetContentCapture(func() bool { return false })
	if got, ok := BodyWithCapture("kept", true).(string); !ok || got != "kept" {
		t.Fatal("explicit capture was lost")
	}
}

func TestTimelineExistingBodyCaptureContract(t *testing.T) {
	defer SetContentCapture(nil)
	for _, enabled := range []bool{false, true} {
		SetContentCapture(func() bool { return enabled })
		for _, text := range []string{"", "timeline-capture-canary"} {
			b, err := json.Marshal(Body(text))
			if err != nil {
				t.Fatal(err)
			}
			if !enabled && strings.Contains(string(b), "timeline-capture-canary") {
				t.Fatal("disabled capture stored content")
			}
			if enabled && string(b) != `"`+text+`"` {
				t.Fatalf("captured empty/text lost: %s", b)
			}
		}
	}
}

func TestTimelineExistingWriterPreservesRecordedTime(t *testing.T) {
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	w := &Writer{Dir: t.TempDir(), Now: func() time.Time { return now }, Proc: "timeline-test"}
	w.Emit(Record{TS: now.Add(-time.Hour), Stage: StageHookIn, SessionID: "session", Detail: map[string]any{"stdin": Body("")}})
	rows, skipped, err := Read(w.Dir, nil)
	if err != nil || skipped != 0 || len(rows) != 1 {
		t.Fatalf("read: %v %d %d", err, skipped, len(rows))
	}
	if !rows[0].TS.Equal(now) || rows[0].Proc != "timeline-test" {
		t.Fatal("writer provenance changed")
	}
}

func TestTimelineContentCaptureIsExplicit(t *testing.T) {
	SetContentCapture(func() bool { return false })
	defer SetContentCapture(nil)
	SetRedactor(func(s string) string { return strings.ReplaceAll(s, "sensitive-canary", "[redacted]") })
	defer SetRedactor(nil)
	for _, tc := range []struct {
		name             string
		enabled, present bool
		value, state     string
	}{
		{"empty captured", true, true, "", "captured"},
		{"captured redacted", true, true, "sensitive-canary", "captured"},
		{"disabled", false, true, "sensitive-canary", "capture_disabled"},
		{"not supplied", true, false, "sensitive-canary", "provider_unreported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CaptureField(tc.value, tc.present, tc.enabled)
			if got.State != tc.state {
				t.Fatalf("state %s", got.State)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "sensitive-canary") {
				t.Fatal("content escaped redaction or capture gate")
			}
			if tc.enabled && tc.present && (!strings.Contains(string(raw), `"redacted":`) || !strings.Contains(string(raw), `"truncated":`)) {
				t.Fatal("captured processing flags must be explicit")
			}
			if tc.enabled && tc.present && got.Value == nil {
				t.Fatal("captured field lacks value, including empty string")
			}
			if (!tc.enabled || !tc.present) && got.Value != nil {
				t.Fatal("unavailable field retained value")
			}
			if tc.name == "captured redacted" && (got.Redacted == nil || !*got.Redacted) {
				t.Fatal("redaction not reported")
			}
		})
	}
}

func TestTimelineContentConcurrentProviderSettings(t *testing.T) {
	SetContentCapture(func() bool { return true })
	defer SetContentCapture(nil)
	results := make(chan ContentField, 64)
	for i := 0; i < 64; i++ {
		go func(enabled bool) { results <- CaptureField("private-provider-canary", true, enabled) }(i%2 == 0)
	}
	captured, disabled := 0, 0
	for i := 0; i < 64; i++ {
		got := <-results
		switch got.State {
		case "captured":
			captured++
		case "capture_disabled":
			disabled++
			if got.Value != nil {
				t.Fatal("provider capture setting leaked")
			}
		default:
			t.Fatal(got.State)
		}
	}
	if captured != 32 || disabled != 32 {
		t.Fatalf("capture counts %d/%d", captured, disabled)
	}
}

func TestTimelineContentBoundAndUnavailable(t *testing.T) {
	text := strings.Repeat("x", MaxBodyBytes-1) + "€tail"
	got := CaptureField(text, true, true)
	if (got.Truncated == nil || !*got.Truncated) || got.Bytes == nil || *got.Bytes != len(text) || got.Value == nil || len(*got.Value) >= MaxBodyBytes {
		t.Fatal("invalid body bound")
	}
	absent := CaptureField(text, false, true)
	if absent.Bytes != nil || absent.Truncated != nil || absent.Redacted != nil {
		t.Fatal("unknown field manufactured metadata")
	}
}
