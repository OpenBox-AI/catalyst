package secrets

import "unicode/utf8"

// Scan windows for text a tool returned: scanned whole up to 40 KiB, else
// its first 32 KiB and last 8 KiB, marked truncated.
const (
	headWindow = 32 << 10
	tailWindow = 8 << 10
)

// Windowed runs detect over a long body's head and tail windows (cut on rune
// boundaries), or over the whole body when it is short; truncated says the
// middle was not scanned.
func Windowed(detect func(string) []Hit, text string) (hits []Hit, truncated bool) {
	if len(text) <= headWindow+tailWindow {
		return detect(text), false
	}
	head := text[:headWindow]
	for len(head) > 0 && !utf8.RuneStart(text[len(head)]) {
		head = head[:len(head)-1]
	}
	tail := text[len(text)-tailWindow:]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return append(detect(head), detect(tail)...), true
}

// Scan windows for an input a check scans whole: windows of scanWindow
// bytes, each starting scanStride after the last, so neighbours share
// scanWindow-scanStride bytes. The overlap is longer than any secret the
// scanner matches (a 4096-bit PEM private key is about 3.2 KiB), so a
// secret that straddles one window's end lies whole inside the next.
const (
	scanWindow = 32 << 10
	scanStride = 24 << 10
)

// scanWindows runs detect over every window of text (cut on rune
// boundaries) and returns each distinct hit once: a secret in an overlap
// is found by both windows.
func scanWindows(text string, detect func(string) []Hit) []Hit {
	if len(text) <= scanWindow {
		return detect(text)
	}
	var out []Hit
	seen := map[Hit]bool{}
	for start := 0; start < len(text); start += scanStride {
		for start > 0 && start < len(text) && !utf8.RuneStart(text[start]) {
			start--
		}
		end := min(start+scanWindow, len(text))
		for end < len(text) && !utf8.RuneStart(text[end]) {
			end--
		}
		for _, h := range detect(text[start:end]) {
			if !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
		if end == len(text) {
			break
		}
	}
	return out
}
