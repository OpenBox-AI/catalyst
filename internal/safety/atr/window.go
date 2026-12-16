package atr

import "unicode/utf8"

// Window sizes (REQ-ENG-005). They count UTF-8 bytes, where the TypeScript
// engine's 100,000 cap counts UTF-16 units (deviation bytes_not_utf16).
const (
	SyncHead       = 64 << 10
	SyncTail       = 16 << 10
	ChunkSize      = 64 << 10
	ChunkOverlap   = 8 << 10
	ScannerMaxScan = 4 << 20
)

// Deviation labels for windowed scans.
const (
	DeviationWindowSync    = "window_sync"
	DeviationWindowScanner = "window_scanner"
	DeviationBytesNotUTF16 = "bytes_not_utf16"
)

// SyncWindow is what the synchronous path scans: the whole text when it fits,
// else the head 64 KiB and the tail 16 KiB joined by a newline, with
// truncated set. Cuts fall on rune boundaries.
func SyncWindow(s string) (w string, truncated bool) {
	if len(s) <= SyncHead+SyncTail {
		return s, false
	}
	head := s[:runeStartAtOrBefore(s, SyncHead)]
	tail := s[runeStartAtOrAfter(s, len(s)-SyncTail):]
	return head + "\n" + tail, true
}

// ScannerChunks splits s into 64 KiB chunks overlapping by 8 KiB, up to the
// first 4 MiB; truncated is set when s is longer. A match shorter than the
// overlap that straddles a cut is inside one chunk.
func ScannerChunks(s string) (chunks []string, truncated bool) {
	if len(s) > ScannerMaxScan {
		s = s[:runeStartAtOrBefore(s, ScannerMaxScan)]
		truncated = true
	}
	if len(s) <= ChunkSize {
		return []string{s}, truncated
	}
	for start := 0; start < len(s); {
		end := start + ChunkSize
		if end >= len(s) {
			chunks = append(chunks, s[start:])
			break
		}
		end = runeStartAtOrBefore(s, end)
		chunks = append(chunks, s[start:end])
		next := runeStartAtOrBefore(s, end-ChunkOverlap)
		if next <= start {
			next = end
		}
		start = next
	}
	return chunks, truncated
}

func runeStartAtOrBefore(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func runeStartAtOrAfter(s string, i int) int {
	if i <= 0 {
		return 0
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}
