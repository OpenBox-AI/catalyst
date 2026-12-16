package devconfig

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

// HomeIdentity says which OpenBox home this process acts on and whether it
// is the account's real one. The answer is the binary's own, at run time,
// from the paths and the operating system, never from the text of the
// command that started it: whatever spelling a command used to point
// OPENBOX_HOME, HOME or USERPROFILE somewhere (an env option, a shell's
// startup script, a link planted a moment before), this is the home the
// process is about to use.
type HomeIdentity struct {
	// Home is the OpenBox home as the process resolves it (Home()).
	Home string
	// Canonical is Home with every link followed; for a path that does not
	// exist yet, its nearest existing parent is.
	Canonical string
	// Real are the canonical OpenBox homes of the account that runs this
	// process: <home>/.openbox for the home the operating system records
	// for the account and for the one the environment names.
	Real []string
	// IsReal is set when Canonical is, holds or sits inside one of Real, or
	// is the same directory as one of them.
	IsReal bool
}

// AccountHomes are the home directories of the account running this
// process, canonical, as the operating system records them (the passwd
// entry on Unix, the profile folder on Windows) and, when it differs, as
// the environment names it (os.UserHomeDir). Both count: where the
// operating system's record is unavailable (a build without cgo on macOS)
// the environment's is all there is, and where both exist and differ, a
// process cannot tell which is the account's own, so neither is a
// throwaway.
func AccountHomes() []string {
	var out []string
	add := func(h string) {
		if h == "" || !filepath.IsAbs(h) {
			return
		}
		c := CanonicalPath(h)
		for _, have := range out {
			if have == c {
				return
			}
		}
		out = append(out, c)
	}
	if u, err := user.Current(); err == nil {
		add(u.HomeDir)
	}
	if h, err := os.UserHomeDir(); err == nil {
		add(h)
	}
	return out
}

// ResolveHomeIdentity resolves the OpenBox home this process uses and
// compares it with the account's real one.
func ResolveHomeIdentity() (HomeIdentity, error) {
	home, err := Home()
	if err != nil {
		return HomeIdentity{}, err
	}
	id := HomeIdentity{Home: home, Canonical: CanonicalPath(home)}
	for _, h := range AccountHomes() {
		id.Real = append(id.Real, filepath.Join(h, ".openbox"))
	}
	for _, real := range id.Real {
		if sameOrNested(id.Canonical, real) || sameOrNested(real, id.Canonical) || sameDir(id.Canonical, real) {
			id.IsReal = true
		}
	}
	return id, nil
}

// CanonicalPath is p with every link followed. A path that does not exist
// yet is resolved through its nearest existing parent, so a link planted
// above a folder that is about to be made still leads where it leads.
func CanonicalPath(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for cur := p; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func sameOrNested(path, root string) bool {
	if path == root {
		return true
	}
	return strings.HasPrefix(path, strings.TrimRight(root, string(filepath.Separator))+string(filepath.Separator))
}

func sameDir(a, b string) bool {
	ai, err1 := os.Stat(a)
	bi, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(ai, bi)
}
