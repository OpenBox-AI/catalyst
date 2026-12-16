package hookflow

import (
	"os"
	"strings"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	obdecision "github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// TranscriptTailBytes is how much of the end of a session transcript an
// adapter reads to find what the agent wrote before a call.
const TranscriptTailBytes = 256 << 10

// ReadTranscriptTail returns the last TranscriptTailBytes of the transcript at
// path as whole lines: a first line cut by the window is dropped. It reports
// nothing for a path that cannot be read, so a missing or moved transcript
// leaves the judge with the action alone.
func ReadTranscriptTail(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	start := max(0, info.Size()-TranscriptTailBytes)
	buf := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && len(buf) > 0 {
		return nil
	}
	lines := strings.Split(string(buf), "\n")
	if start > 0 && len(lines) > 0 {
		lines = lines[1:]
	}
	return lines
}

// PrepareReasoning makes the agent's own words ready for the judge: secrets
// redacted, then the last MaxReasoningBytes kept, since that is what the
// call follows from. The text stays the agent's: the judge reads it as data.
func PrepareReasoning(text string) string {
	text = strings.TrimSpace(RedactText(obdecision.NewRedactor(), text))
	if len(text) <= constraints.MaxReasoningBytes {
		return text
	}
	cut := len(text) - constraints.MaxReasoningBytes
	for cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut++
	}
	return strings.TrimSpace(text[cut:])
}
