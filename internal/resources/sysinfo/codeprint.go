package sysinfo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
)

const (
	codePrintWhole     = 1 << 20 // a larger file counts by its size and time
	codePrintRead      = 500     // so does every file after this many
	codePrintFiles     = 5000
	codePrintConverted = 16 << 20 // read of the files a content filter applies to
	codePrintDepth     = 5        // submodules inside submodules
	codePrintAtOnce    = 8        // Git processes running together, for a repository with many submodules
)

// runGit is Run of the Git gitexec picks, with its arguments and environment. It fetches nothing:
// a partial clone gets a missing object through a program its own configuration can name. An older
// Git does not know the first setting, and the second allows it no transport.
func runGit(timeout time.Duration, args ...string) (string, error) {
	env := append(gitexec.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none")
	return runEnv(timeout, env, gitexec.Path(), gitexec.Args(args...)...)
}

// CodePrint fingerprints the code a command runs: the files it names, and in a Git repository
// the commit and every changed or new file. Outside one, the files under dir. It changes when
// the code does, and "" means it could not be read within budget, or not without starting a program
// the project names. No content leaves this function.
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
	if !gitPrint(h, repo, end, codePrintDepth, make(chan struct{}, codePrintAtOnce)) {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// gitPrint adds a repository's commit and its changed and new files, then each submodule's, to h.
// The repository's configuration can name content filters, which Git starts to compare a file, so
// each one is switched off. slots limits how many Git processes run at once.
func gitPrint(h hash.Hash, repo string, end time.Time, depth int, slots chan struct{}) bool {
	git := func(args ...string) (string, error) {
		slots <- struct{}{}
		defer func() { <-slots }()
		return runGit(max(time.Until(end), time.Millisecond), append([]string{"-C", repo}, args...)...)
	}
	drivers, err := gitexec.FilterDrivers(git)
	if err != nil {
		return false
	}
	off := gitexec.FiltersOff(drivers)
	head, err := git("rev-parse", "HEAD^{tree}")
	if err != nil {
		head = "" // no commit yet
	}
	fmt.Fprintln(h, head)
	// Git would look inside a submodule with that submodule's configuration, filters included.
	out, err := git(append(off, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=dirty")...)
	if err != nil {
		return false
	}
	// These count whether or not the status lists them. A project can hold thousands, with more data
	// than a hook has time to read, so past an amount they count by size and time.
	converted, err := convertedFiles(git, drivers)
	if err != nil {
		return false
	}
	unread := int64(codePrintConverted)
	for i, name := range slices.Sorted(maps.Keys(converted)) {
		if time.Now().After(end) {
			return false
		}
		path, whole := filepath.Join(repo, name), false
		if fi, err := os.Lstat(path); err == nil && i < codePrintRead && fi.Size() <= min(unread, codePrintWhole) {
			whole, unread = true, unread-fi.Size()
		}
		hashFile(h, path, whole)
	}
	for i, e := range strings.Split(out, "\x00") {
		if time.Now().After(end) {
			return false
		}
		if len(e) < 4 || converted[e[3:]] {
			continue
		}
		if i > codePrintFiles {
			fmt.Fprintln(h, e) // too many to read: the list itself still counts
			continue
		}
		hashFile(h, filepath.Join(repo, e[3:]), i < codePrintRead)
	}
	if depth == 0 {
		return true
	}
	staged, err := git("ls-files", "--stage", "-z")
	if err != nil {
		return false
	}
	var paths []string
	for _, e := range strings.Split(staged, "\x00") {
		meta, path, _ := strings.Cut(e, "\t")
		if !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		sub := filepath.Join(repo, filepath.FromSlash(path))
		if fi, err := os.Lstat(sub); err != nil || !fi.IsDir() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(sub, ".git")); err != nil {
			continue // not checked out: Git would read the repository around it
		}
		paths = append(paths, path)
	}
	// Together: one after another, a few dozen submodules would outlast the time a hook has.
	prints := make([]hash.Hash, len(paths))
	var wg sync.WaitGroup
	for i, path := range paths {
		wg.Go(func() {
			if sub := sha256.New(); gitPrint(sub, filepath.Join(repo, filepath.FromSlash(path)), end, depth-1, slots) {
				prints[i] = sub
			}
		})
	}
	wg.Wait()
	for i, path := range paths {
		if prints[i] == nil {
			return false
		}
		fmt.Fprintf(h, "%s %x\n", path, prints[i].Sum(nil))
	}
	return true
}

// plainDriver is a filter name git's attribute pathspec can hold.
var plainDriver = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// convertedFiles is the tracked files that one of the filters applies to. With its filter off, such a
// file is listed as changed or not by its time alone, which any other Git command puts right, so a
// status cannot tell. A driver whose name a pathspec cannot hold is left to the status.
func convertedFiles(git func(...string) (string, error), drivers map[string]bool) (map[string]bool, error) {
	args := []string{"ls-files", "-z", "--"}
	for _, name := range slices.Sorted(maps.Keys(drivers)) {
		if plainDriver.MatchString(name) {
			args = append(args, ":(attr:filter="+name+")")
		}
	}
	converted := map[string]bool{}
	if len(args) == 3 {
		return converted, nil
	}
	out, err := git(args...)
	for _, name := range strings.Split(out, "\x00") {
		if name != "" {
			converted[name] = true
		}
	}
	return converted, err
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
		fmt.Fprintln(h, path, fi.Size(), fi.Mode().Perm(), fi.ModTime().UnixNano())
		return
	}
	fmt.Fprintln(h, path, fi.Size(), fi.Mode().Perm())
	if f, err := os.Open(path); err == nil {
		_, _ = io.Copy(h, f)
		f.Close()
	}
}
