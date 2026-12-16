package shellcmd

import (
	"runtime"
	"strings"
)

// FoldsCase reports whether path comparisons fold case. The default
// filesystems of macOS (APFS) and Windows (NTFS) take names that differ only
// in case for one name, so ~/.OPENBOX is ~/.openbox there. A case-sensitive
// volume on either is then over-matched, which is the safe direction for a
// guard. It is a variable so that a test can run both arms on any system.
var FoldsCase = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// FoldCase is s as a path comparison sees it: lower-cased where FoldsCase,
// unchanged elsewhere. Compare two paths, or find one in a text, by their
// FoldCase forms.
func FoldCase(s string) string {
	if !FoldsCase {
		return s
	}
	return strings.ToLower(s)
}
