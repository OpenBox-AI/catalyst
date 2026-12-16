package atr

import (
	"strings"
	"testing"
)

func TestPanGuardRuntimeWindowsUseUTF16(t *testing.T) {
	atLimit := strings.Repeat("水", 98_000) + strings.Repeat("📚", 1000)
	chunks, truncated := runtimeWindows(atLimit)
	if truncated || len(chunks) != 1 || chunks[0] != atLimit {
		t.Fatal("an input at the 100,000 UTF-16 unit limit must stay whole")
	}
	chunks, truncated = runtimeWindows(atLimit + "x")
	if truncated || len(chunks) != 4 {
		t.Fatalf("windows = %d, truncated = %v, want four windows", len(chunks), truncated)
	}
	if got := utf16Len(chunks[0]); got != 30_000 {
		t.Fatalf("first window = %d UTF-16 units, want 30,000", got)
	}
	if _, got := splitUTF16(chunks[0], 24_000); got != strings.Repeat("水", 6000) || !strings.HasPrefix(chunks[1], got) {
		t.Fatal("window overlap differs from the upstream 6,000-unit overlap")
	}
	if left, right := splitUTF16("x📚y", 2); left != "x�" || right != "�y" {
		t.Fatalf("split = %q, %q, want a replacement at each lone surrogate", left, right)
	}
	input := strings.Repeat("x", 23_999) + "📚" + strings.Repeat("x", 5_998) + "📚y" + strings.Repeat("x", 80_000)
	chunks, _ = runtimeWindows(input)
	if got := utf16Len(chunks[0]); got != 30_000 || !strings.HasSuffix(chunks[0], "�") {
		t.Fatalf("first split window = %d units; want 30,000 ending in a replacement", got)
	}
	if !strings.HasPrefix(chunks[1], "�"+strings.Repeat("x", 5_998)+"📚y") {
		t.Fatal("second window must start at UTF-16 position 24,000")
	}
	prefix, rest := splitUTF16(strings.Repeat("x", proxyScanLimitUnits-1)+"📚y", proxyScanLimitUnits)
	if utf16Len(prefix) != proxyScanLimitUnits || !strings.HasSuffix(prefix, "�") || rest != "�y" {
		t.Fatal("proxy prefix did not retain its exact UTF-16 length")
	}
}
