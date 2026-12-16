package multiplayer

import (
	"os"
	"path/filepath"
	"time"
)

// fileCache lives for one room query. Multiple paths and peers can refer to
// the same edit history. Stat each spelling at most once, including misses.
type fileCache map[string]os.FileInfo

func (files fileCache) stat(root, rel string) os.FileInfo {
	if !filepath.IsAbs(root) || !filepath.IsLocal(rel) {
		return nil
	}
	name := filepath.Join(root, rel)
	info, ok := files[name]
	if !ok {
		info, _ = os.Stat(name)
		files[name] = info
	}
	return info
}

func (files fileCache) same(rootA, relA, rootB, relB string) bool {
	a := files.stat(rootA, relA)
	if a == nil {
		return false
	}
	b := files.stat(rootB, relB)
	return b != nil && os.SameFile(a, b)
}

// A checkout can reserve paths before they exist. A matching name in
// another checkout needs independent filesystem evidence.
func (files fileCache) shared(root, other, p string) bool {
	return root == other || files.same(root, ".", other, ".") || files.same(root, p, other, p)
}

// standingIn gathers priority evidence for one target, including edits
// through other names. Keep the latest edit and the earliest first edit.
func (files fileCache) standingIn(root, p, other string, claims []Claim, edits []Edit, now time.Time) standing {
	var st standing
	for _, c := range claims {
		if Covers(c.Path, p) {
			st.pathClaim = &c
			if !files.shared(root, other, p) {
				continue
			}
		} else if !files.same(root, p, other, c.Path) {
			continue
		}
		if st.claim == nil || c.At.Before(st.claim.At) {
			st.claim = &c
		}
	}
	target := files.stat(root, p)
	for _, e := range edits {
		if now.Sub(e.At) >= IdleAfter {
			continue
		}
		if e.Path == p {
			st.pathEdit = e.At
		}
		if target == nil || !target.Mode().IsRegular() || !files.same(root, p, other, e.Path) {
			continue
		}
		if st.editedFile.IsZero() || e.At.After(st.editedFile) {
			st.editedFile, st.editPath = e.At, e.Path
		}
		if st.editedFirst.IsZero() || e.First.Before(st.editedFirst) {
			st.editedFirst = e.First
		}
	}
	return st
}
