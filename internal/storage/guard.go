package storage

import (
	"os"
	"path/filepath"
	"strings"
)

// resolve cleans p and resolves its folder through any links, leaving the
// last element as it is: a link is recorded and moved as a link, never
// followed. A folder that does not exist yet is resolved as far as it does.
func resolve(p string) string {
	if !filepath.IsAbs(p) {
		return ""
	}
	p = filepath.Clean(p)
	if p == string(filepath.Separator) {
		return p
	}
	dir, base := filepath.Split(p)
	return filepath.Join(resolveDir(filepath.Clean(dir)), base)
}

// resolveDir resolves an existing folder fully, or the longest existing
// ancestor of a missing one with the rest appended.
func resolveDir(dir string) string {
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return r
	}
	parent := filepath.Dir(dir)
	if parent == dir {
		return dir
	}
	return filepath.Join(resolveDir(parent), filepath.Base(dir))
}

// TempRoots are the system's temporary folders, resolved: $TMPDIR, /tmp and
// /var/tmp. A path directly under one of them (never the root itself) is
// where shell scratch is attributed and from where it may be moved.
func TempRoots() []string {
	var out []string
	for _, r := range []string{os.TempDir(), "/tmp", "/var/tmp"} {
		if r == "" || !filepath.IsAbs(r) {
			continue
		}
		rr, err := filepath.EvalSymlinks(filepath.Clean(r))
		if err != nil {
			continue
		}
		dup := false
		for _, o := range out {
			dup = dup || o == rr
		}
		if !dup && rr != string(filepath.Separator) {
			out = append(out, rr)
		}
	}
	return out
}

// RepoRoot is the working tree p is in: the nearest folder at or above p that
// holds a .git entry, or "" when there is none. It never runs git.
func RepoRoot(p string) string {
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	p = resolveDir(filepath.Clean(p))
	for d := p; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

// projectRoot is the folder a session works in: its working tree, or the
// project folder itself when it is not in one.
func projectRoot(projectDir string) string {
	if r := RepoRoot(projectDir); r != "" {
		return r
	}
	if projectDir == "" || !filepath.IsAbs(projectDir) {
		return ""
	}
	return resolveDir(filepath.Clean(projectDir))
}

// zone is where a path is, as far as cleanup is concerned.
type zone int

const (
	zoneProtected zone = iota // never attributed, never moved
	zoneScratch               // inside the session's own scratch folder
	zoneTemp                  // under a temporary folder: attributed from the shell, movable
	zoneElsewhere             // created by a write tool elsewhere: attributed, asked about, never moved
)

// guard decides where p (resolved) is for a session whose repositories are
// roots and whose scratch folder is scratch. The reason says why a path is
// protected.
type guard struct {
	roots       []string
	scratch     string
	scratchBase string
	temps       []string
	userHome    string
	openboxHome string
}

func (s *Store) guardFor(sess *Session) guard {
	g := guard{scratchBase: resolveDir(s.scratchBase()), temps: TempRoots(), openboxHome: resolveDir(filepath.Dir(s.Root))}
	if h, err := os.UserHomeDir(); err == nil && filepath.IsAbs(h) {
		g.userHome = resolveDir(filepath.Clean(h))
	}
	if sess != nil {
		g.roots = sess.Roots
		g.scratch = sess.ScratchDir
	}
	return g
}

func (g guard) zone(p string) (zone, string) {
	if p == "" || !filepath.IsAbs(p) {
		return zoneProtected, "not an absolute path"
	}
	if strings.Count(p, string(filepath.Separator)) < 2 {
		return zoneProtected, "a top-level folder"
	}
	for _, r := range g.roots {
		if within(p, r) || within(r, p) {
			return zoneProtected, "the session's repository"
		}
	}
	if within(p, g.openboxHome) || within(g.openboxHome, p) {
		return zoneProtected, "the OpenBox home"
	}
	if g.userHome != "" && within(g.userHome, p) {
		return zoneProtected, "the home folder"
	}
	if g.scratch != "" && within(p, g.scratch) {
		return zoneScratch, ""
	}
	if within(g.scratchBase, p) || within(p, g.scratchBase) {
		return zoneProtected, "another session's scratch folder"
	}
	if g.userHome != "" && strictlyWithin(p, g.userHome) {
		rel, _ := filepath.Rel(g.userHome, p)
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			if strings.HasPrefix(part, ".") {
				return zoneProtected, "a dotfile in the home folder"
			}
		}
	}
	for _, t := range g.temps {
		if within(t, p) {
			return zoneProtected, "a temporary folder itself"
		}
		if strictlyWithin(p, t) {
			return zoneTemp, ""
		}
	}
	return zoneElsewhere, ""
}

// movable reports whether SessionEnd may move a path in zone z to the trash.
func movable(z zone) bool { return z == zoneScratch || z == zoneTemp }
