package hookflow

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

var (
	errWorktreeParentChanged = errors.New("worktree directory changed during scan")
	errWorktreeLinkedParent  = errors.New("worktree directory has a symlink ancestor")
)

// Git usually lists siblings together. Hold their directory open for metadata
// checks, then verify its identity before accepting the observations. Handoff
// hashes through this handle. Content capture uses the original checkout root.
type worktreeStatDirectory struct {
	root, dir *os.Root
	parent    string
	info      os.FileInfo
}

func (d *worktreeStatDirectory) stat(path string) (os.FileInfo, error) {
	parent := filepath.Dir(path)
	if d.dir == nil || d.parent != parent {
		if !d.release() {
			return nil, errWorktreeParentChanged
		}
		full := filepath.Join(d.root.Name(), parent)
		if constraints.Canonical(full) != full {
			return nil, errWorktreeLinkedParent
		}
		d.parent = parent
		if parent == "." {
			d.dir = d.root
		} else {
			dir, err := d.root.OpenRoot(parent)
			if err != nil {
				return nil, err
			}
			info, err := dir.Stat(".")
			if err != nil {
				dir.Close()
				return nil, err
			}
			d.dir, d.info = dir, info
		}
	}
	return d.dir.Lstat(filepath.Base(path))
}

func (d *worktreeStatDirectory) release() bool {
	if d.dir == nil || d.dir == d.root {
		d.dir = nil
		return true
	}
	current, err := d.root.Lstat(d.parent)
	full := filepath.Join(d.root.Name(), d.parent)
	ok := err == nil && os.SameFile(current, d.info) && constraints.Canonical(full) == full
	d.dir.Close()
	d.dir = nil
	return ok
}

// Only successfully measured regular files outside the timestamp uncertainty
// window are eligible. Content and capture decisions never enter this file.
type worktreeStamp struct {
	Mode                 fs.FileMode
	Size, Stamp, Changed int64
	Inode, Digest        string
	EditedInWindow       bool `json:",omitempty"`
}

type worktreeStampCache struct {
	Version int
	Files   map[string]worktreeStamp
}

func loadWorktreeStamps(root string) (map[string]worktreeStamp, string) {
	dir, err := worktreeObservationDir()
	stamps := make(map[string]worktreeStamp)
	if err != nil {
		return stamps, ""
	}
	path := filepath.Join(dir, "stamps-"+constraints.TextHash(root)+".json")
	raw, err := devconfig.ReadRegularNoFollow(path, maxWorktreeRegistry)
	if err == nil {
		var cache worktreeStampCache
		if json.Unmarshal(raw, &cache) == nil && cache.Version == worktreeDigestVersion &&
			cache.Files != nil && len(cache.Files) <= maxObservedPaths {
			stamps = cache.Files
		}
	}
	return stamps, path
}

func saveWorktreeStamps(path string, stamps map[string]worktreeStamp) {
	if path == "" || os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	data, err := json.Marshal(worktreeStampCache{Version: worktreeDigestVersion, Files: stamps})
	if err == nil && len(data) <= maxWorktreeRegistry {
		_ = atomicWriteFile(path, data, 0600)
	}
}

func cachedWorktreeFile(s worktreeStamp, id string, changed int64, info os.FileInfo, started time.Time, prior *worktreeSnapshot, path string, capture bool, textBudget *int) (worktreeFile, bool) {
	cutoff := started.Add(-2 * time.Second)
	if id == "" || s.Inode != id || s.Size != info.Size() || s.Mode != info.Mode() ||
		changed == 0 || s.Changed != changed || changed >= cutoff.UnixNano() ||
		s.Stamp != info.ModTime().UnixNano() || !info.ModTime().Before(cutoff) ||
		!info.Mode().IsRegular() || !worktreeRegistryKey.MatchString(s.Digest) {
		return worktreeFile{}, false
	}
	f := worktreeFile{Mode: s.Mode, Size: s.Size, Stamp: s.Stamp, Digest: s.Digest, Reason: "content_capture_off"}
	if capture {
		f.Reason = "content_unavailable"
		if prior != nil {
			old := prior.Files[path]
			if old.Digest == s.Digest && old.Text != nil && len(*old.Text) <= *textBudget {
				f.Text, f.Reason = old.Text, ""
				*textBudget -= len(*old.Text)
			}
		}
	}
	return f, true
}
