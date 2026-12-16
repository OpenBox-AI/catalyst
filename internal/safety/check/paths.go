package check

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// ExpandHome expands a leading "~" or "~/" to home. "~user" is left alone.
func ExpandHome(p, home string) string {
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return p
}

// CanonicalPath resolves p against cwd (after expanding "~"), cleans it and
// resolves symlinks on the longest prefix that exists, so a missing file keeps
// its resolved parent and its cleaned remainder.
func CanonicalPath(p, cwd, home string) string {
	if p == "" {
		return ""
	}
	p = ExpandHome(p, home)
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	return resolveExisting(p)
}

func resolveExisting(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	var rest []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		rest = append(rest, filepath.Base(cur))
		if parent == cur {
			return p
		}
		if _, err := os.Lstat(parent); err == nil {
			r, err := filepath.EvalSymlinks(parent)
			if err != nil {
				return p
			}
			for i := len(rest) - 1; i >= 0; i-- {
				r = filepath.Join(r, rest[i])
			}
			return r
		}
		cur = parent
	}
}

// Within reports whether p is dir itself or below it; both must be clean and
// absolute.
func Within(p, dir string) bool {
	if dir == "" {
		return false
	}
	if p == dir || dir == "/" {
		return true
	}
	return strings.HasPrefix(p, strings.TrimRight(dir, "/")+"/")
}

// tempDirs is TempDirs' source: systemTempDirs, or a fixed list a replay
// sets (SetTempDirs).
var tempDirs = systemTempDirs

// TempDirs are the system's temporary directories, each in its written and
// canonical form.
func TempDirs() []string { return tempDirs() }

// SetTempDirs makes TempDirs report dirs and returns the function that
// restores the system's. It is a seam for the replay corpus, whose fixture
// home and checkouts sit under the real temporary directory.
func SetTempDirs(dirs []string) (restore func()) {
	prev := tempDirs
	tempDirs = func() []string { return dirs }
	return func() { tempDirs = prev }
}

// systemTempDirs are this system's temporary directories (tempDirsFor).
func systemTempDirs() []string {
	return tempDirsFor(runtime.GOOS, os.Getenv, os.TempDir())
}

// tempDirsFor are the temporary directories of macOS, Linux and Windows:
// TMPDIR, TEMP and TMP; on Unix also os.TempDir, /tmp and /var/tmp; on
// Windows %LOCALAPPDATA%\Temp, never os.TempDir (GetTempPath falls back to
// the whole profile folder when TMP and TEMP are unset). Each is cleaned
// and canonical, absolute and never a volume root.
func tempDirsFor(goos string, getenv func(string) string, osTemp string) []string {
	cands := []string{getenv("TMPDIR"), getenv("TEMP"), getenv("TMP")}
	if goos == "windows" {
		if local := getenv("LOCALAPPDATA"); local != "" {
			cands = append(cands, filepath.Join(local, "Temp"))
		}
	} else {
		cands = append(cands, osTemp, "/tmp", "/var/tmp")
	}
	var out []string
	for _, c := range cands {
		if c == "" {
			continue
		}
		for _, d := range []string{filepath.Clean(c), resolveExisting(filepath.Clean(c))} {
			if d == "" || !filepath.IsAbs(d) || filepath.Dir(d) == d || slices.Contains(out, d) {
				continue
			}
			out = append(out, d)
		}
	}
	return out
}

// Inside reports whether p is dir itself or below it, on any platform's
// separators (filepath.Rel, so case and volume follow the OS). Both must
// be absolute.
func Inside(p, dir string) bool {
	if p == "" || dir == "" || !filepath.IsAbs(p) || !filepath.IsAbs(dir) {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// UnderTemp reports whether p, an absolute path, is below one of the
// system's temporary directories, in its written or canonical form.
func UnderTemp(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	for _, form := range []string{filepath.Clean(p), resolveExisting(filepath.Clean(p))} {
		for _, base := range TempDirs() {
			if form != base && Inside(form, base) {
				return true
			}
		}
	}
	return false
}

// Scratch reports a directory or file that is scratch space for project: a
// path under the system's temporary directory and outside project (a
// throwaway review or build worktree, mktemp -d, an agent's scratchpad).
// A path inside the project is never scratch, wherever the project is.
func Scratch(p, project string) bool {
	if !UnderTemp(p) {
		return false
	}
	if project == "" {
		return true
	}
	// Neither inside the project nor holding it: a temporary directory
	// that contains the project is the project's own tree.
	cp, cproj := resolveExisting(filepath.Clean(p)), resolveExisting(filepath.Clean(project))
	return !Inside(p, project) && !Inside(cp, cproj) && !Inside(project, p) && !Inside(cproj, cp)
}
