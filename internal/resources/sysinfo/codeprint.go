package sysinfo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
)

const (
	codePrintWhole = 1 << 20 // a larger file counts by its size and time
	codePrintRead  = 500     // so does every file after this many
	codePrintFiles = 5000
)

// runGit is Run of the Git gitexec picks, with its arguments and environment.
func runGit(timeout time.Duration, args ...string) (string, error) {
	return runEnv(timeout, gitexec.Environ(), gitexec.Path(), gitexec.Args(args...)...)
}

// CodePrint fingerprints the code a command runs: the files it names, and in a Git repository
// the commit and every changed or new file. Outside one, the files under dir. It changes when
// the code does, and "" means it could not be read within budget. No content leaves this function.
func CodePrint(repo, dir string, named []string, budget time.Duration) string {
	h, end := sha256.New(), time.Now().Add(budget)
	late := func() bool { return time.Now().After(end) }
	for _, f := range named {
		if !filepath.IsAbs(f) {
			f = filepath.Join(dir, f)
		}
		hashFile(h, f, true)
	}
	if repo == "" {
		return walkPrint(h, dir, late)
	}
	head, err := runGit(max(time.Until(end), time.Millisecond), "-C", repo, "rev-parse", "HEAD^{tree}")
	if err != nil {
		head = "" // no commit yet
	}
	fmt.Fprintln(h, head)
	out, err := runGit(max(time.Until(end), time.Millisecond), "-C", repo, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all")
	if err != nil {
		return ""
	}
	for i, e := range strings.Split(out, "\x00") {
		if late() {
			return ""
		}
		if len(e) < 4 {
			continue
		}
		if i > codePrintFiles {
			fmt.Fprintln(h, e) // too many to read: the list itself still counts
			continue
		}
		hashFile(h, filepath.Join(repo, e[3:]), i < codePrintRead)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func walkPrint(h hash.Hash, dir string, late func() bool) string {
	if dir == "" {
		return ""
	}
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if late() {
			return os.ErrDeadlineExceeded
		}
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if b := d.Name(); p != dir && (strings.HasPrefix(b, ".") || b == "node_modules" || b == "Library") {
				return filepath.SkipDir
			}
			return nil
		}
		if n++; n > codePrintFiles {
			return filepath.SkipAll
		}
		hashFile(h, p, n < codePrintRead)
		return nil
	})
	if err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func hashFile(h hash.Hash, path string, whole bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		fmt.Fprintln(h, path, "absent")
		return
	}
	if !fi.Mode().IsRegular() {
		fmt.Fprintln(h, path, fi.Mode().Type())
		return
	}
	if !whole || fi.Size() > codePrintWhole {
		fmt.Fprintln(h, path, fi.Size(), fi.ModTime().UnixNano())
		return
	}
	fmt.Fprintln(h, path, fi.Size(), fi.Mode().Perm())
	if f, err := os.Open(path); err == nil {
		_, _ = io.Copy(h, f)
		f.Close()
	}
}
