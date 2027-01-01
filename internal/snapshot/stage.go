package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// stageCfg is what every git call on a snapshot's temporary index carries: no
// end-of-line conversion, and no split index, which would write a shared index
// file into the real repository's git directory.
var stageCfg = []string{
	"-c", "core.autocrlf=false", "-c", "core.safecrlf=false",
	"-c", "core.splitIndex=false",
}

// stager builds one snapshot's tree.
type stager struct {
	ctx     context.Context
	top     string
	scratch string
	// objs holds the objects the snapshot adds; real is a copy of the real index
	// (stat data included) and next the index the snapshot's tree is written from.
	objs, real, next string
	// fileMode is core.fileMode: whether the exec bit on disk is the file's mode.
	fileMode bool
	// env carries the object directories and the commit identity.
	env []string
}

// git runs a git command with the given index file.
func (s *stager) git(index string, args ...string) ([]byte, error) {
	return s.gitInput(index, "", args...)
}

func (s *stager) gitInput(index, input string, args ...string) ([]byte, error) {
	env := append(append([]string{}, s.env...), "GIT_INDEX_FILE="+index)
	var in *strings.Reader
	if input != "" {
		in = strings.NewReader(input)
	}
	full := append(append([]string{}, stageCfg...), args...)
	if in == nil {
		return runGit(s.ctx, s.top, env, full...)
	}
	return runGitIn(s.ctx, s.top, env, in, full...)
}

// hashObjects runs git hash-object over files and returns one object id per
// file. The paths are passed as arguments, in batches, because git reads a path
// from standard input one line at a time and a name may hold a newline, a
// carriage return or a leading quote.
func hashObjects(ctx context.Context, dir string, env, cfg, flags, files []string) ([]string, error) {
	limit := 96 << 10
	if runtime.GOOS == "windows" {
		limit = 24 << 10
	}
	ids := make([]string, 0, len(files))
	for i := 0; i < len(files); {
		j, n := i, 0
		for j < len(files) && (j == i || n+len(files[j])+1 <= limit) {
			n += len(files[j]) + 1
			j++
		}
		args := append(append(append([]string{"-c", "core.safecrlf=false"}, cfg...), "hash-object"), flags...)
		args = append(args, "--")
		args = append(args, files[i:j]...)
		out, err := runGit(ctx, dir, env, args...)
		if err != nil {
			return nil, err
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) != j-i {
			return nil, fmt.Errorf("snapshot: hashed %d of %d files", len(lines), j-i)
		}
		ids = append(ids, lines...)
		i = j
	}
	return ids, nil
}

// job is one file whose bytes are to be stored as they are.
type job struct {
	path, mode string
	// file is what is read: the work tree file, or for a symlink a scratch file
	// that holds its target.
	file string
}

// workTreeEntries returns the files of the work tree the snapshot holds, as git
// add -A would choose them: every tracked file that still exists, every
// untracked file no ignore rule covers, and the force paths. A tracked file git
// reports as unchanged keeps the index's entry; every other file is stored as
// its bytes on disk, with no content conversion.
func (s *stager) workTreeEntries(force []string) (entries map[string]entry, same bool, err error) {
	// Three independent reads of the work tree and the index.
	var staged, changed, untracked []byte
	var errs [3]error
	var wg sync.WaitGroup
	for i, read := range []struct {
		out  *[]byte
		args []string
	}{
		{&staged, []string{"ls-files", "-s", "-z"}},
		// Git looks inside a submodule with the submodule's own configuration, whose
		// content filters nothing here has read, and a snapshot holds none of it.
		{&changed, []string{"diff-files", "-z", "--name-only", "--ignore-submodules=dirty"}},
		// A nested repository is listed as "dir/": it is not a file of this work
		// tree, and a snapshot never held one.
		{&untracked, []string{"ls-files", "-z", "--others", "--exclude-standard"}},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			*read.out, errs[i] = s.git(s.real, read.args...)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, false, err
		}
	}
	entries = map[string]entry{}
	unmerged := false
	var todo []string
	seen := map[string]bool{}
	add := func(p string) {
		if p != "" && !strings.HasSuffix(p, "/") && !seen[p] {
			seen[p] = true
			todo = append(todo, p)
		}
	}
	for _, rec := range bytes.Split(staged, []byte{0}) {
		meta, path, ok := bytes.Cut(rec, []byte{'\t'})
		if !ok {
			continue
		}
		f := strings.Fields(string(meta))
		if len(f) != 3 {
			continue
		}
		if f[2] == "0" {
			entries[string(path)] = entry{mode: f[0], sha: f[1]}
		} else {
			unmerged = true
			add(string(path)) // unmerged: the work tree file is what counts
		}
	}
	for _, p := range bytes.Split(changed, []byte{0}) {
		add(string(p))
	}
	for _, p := range bytes.Split(untracked, []byte{0}) {
		add(string(p))
	}
	for _, p := range force {
		add(p)
	}

	orig := make(map[string]entry, len(entries))
	for p, e := range entries {
		orig[p] = e
	}
	var jobs []job
	links := filepath.Join(s.scratch, "links")
	for _, p := range todo {
		base, tracked := entries[p]
		if tracked && base.mode == "160000" {
			continue // a submodule's commit is not the work tree's to save
		}
		abs := filepath.Join(s.top, filepath.FromSlash(p))
		info, err := os.Lstat(abs)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				delete(entries, p)
				continue
			}
			return nil, false, err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(abs)
			if err != nil {
				return nil, false, err
			}
			if err := os.MkdirAll(links, 0o700); err != nil {
				return nil, false, err
			}
			file := filepath.Join(links, strconv.Itoa(len(jobs)))
			if err := os.WriteFile(file, []byte(filepath.ToSlash(target)), 0o600); err != nil {
				return nil, false, err
			}
			jobs = append(jobs, job{p, "120000", file})
		case info.Mode().IsRegular():
			mode := "100644"
			switch {
			case tracked && base.mode == "120000" && runtime.GOOS == "windows":
				mode = "120000" // checked out as a plain file where symlinks are not available
			case s.fileMode:
				if info.Mode().Perm()&0o111 != 0 {
					mode = "100755"
				}
			case tracked && base.mode == "100755":
				mode = "100755"
			}
			jobs = append(jobs, job{p, mode, abs})
		default:
			delete(entries, p) // a directory, or a file type git does not store
		}
	}
	if err := s.store(jobs, entries); err != nil {
		return nil, false, err
	}
	return entries, !unmerged && maps.Equal(orig, entries), nil
}

// store writes each job's bytes into the new objects, unconverted, and records
// the entries.
func (s *stager) store(jobs []job, entries map[string]entry) error {
	if len(jobs) == 0 {
		return nil
	}
	files := make([]string, len(jobs))
	for i, j := range jobs {
		files[i] = j.file
	}
	env := append(append([]string{}, s.env...), "GIT_INDEX_FILE="+s.next)
	ids, err := hashObjects(s.ctx, s.top, env, nil, []string{"-w", "--no-filters"}, files)
	if err != nil {
		// A file that vanished between listing and reading is a removed file;
		// anything else is a real failure. Find which, one file at a time.
		ids = make([]string, len(jobs))
		for i, j := range jobs {
			one, err := hashObjects(s.ctx, s.top, env, nil, []string{"-w", "--no-filters"}, []string{j.file})
			if err != nil {
				if _, serr := os.Lstat(j.file); errors.Is(serr, fs.ErrNotExist) {
					continue
				}
				return err
			}
			ids[i] = one[0]
		}
	}
	for i, j := range jobs {
		if ids[i] == "" {
			delete(entries, j.path)
			continue
		}
		entries[j.path] = entry{mode: j.mode, sha: ids[i]}
	}
	return nil
}

// writeTree writes the tree of the entries through a fresh index.
func (s *stager) writeTree(entries map[string]entry) (string, error) {
	paths := make([]string, 0, len(entries))
	for p := range entries {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, p := range paths {
		e := entries[p]
		fmt.Fprintf(&b, "%s %s\t%s\x00", e.mode, e.sha, p)
	}
	if b.Len() > 0 {
		if _, err := s.gitInput(s.next, b.String(), "update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
	}
	out, err := s.git(s.next, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// keepUnreachable adds to the new objects every object of the trees that no ref
// of the real repository reaches. The trees in known are subtracted first: HEAD's
// own, which a ref reaches, and those of the repository's latest snapshot, which
// the private store keeps, so git does not walk what snapshots share. What is
// left is listed, and at worst includes an object only an older commit reaches,
// which is merely kept a second time. The objects are packed into the new
// objects, so they count toward the size cap like any other.
func (s *stager) keepUnreachable(known []string, trees ...string) error {
	skip := map[string]bool{}
	for _, k := range known {
		skip[k] = true
	}
	revs := []string{"rev-list", "--objects"}
	for _, t := range trees {
		if t != "" && !skip[t] {
			revs = append(revs, t)
			skip[t] = true
		}
	}
	if len(revs) == 2 {
		return nil // every tree is one a ref or an earlier snapshot keeps
	}
	for _, k := range known {
		if k != "" {
			revs = append(revs, "^"+k)
		}
	}
	out, err := runGit(s.ctx, s.top, s.env, append(revs, "--not", "--all")...)
	if err != nil {
		return err
	}
	var ids []string
	for _, line := range strings.Split(string(out), "\n") {
		id, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		if id == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.objs, id[:2], id[2:])); err == nil {
			continue // written by this snapshot already
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	list := strings.Join(ids, "\n") + "\n"
	// Stop before packing what cannot fit.
	sizes, err := runGitIn(s.ctx, s.top, s.env, strings.NewReader(list), "cat-file", "--batch-check=%(objectsize:disk)")
	if err != nil {
		return err
	}
	total, _ := dirSize(s.objs)
	for _, f := range strings.Fields(string(sizes)) {
		n, _ := strconv.ParseInt(f, 10, 64)
		total += n
	}
	if total > sizeCap {
		return ErrTooLarge
	}
	if err := os.MkdirAll(filepath.Join(s.objs, "pack"), 0o700); err != nil {
		return err
	}
	_, err = runGitIn(s.ctx, s.top, s.env, strings.NewReader(list), "pack-objects", "-q", filepath.Join(s.objs, "pack", "pack"))
	return err
}
