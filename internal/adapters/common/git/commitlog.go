package git

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// StampedCommit is a non-merge commit that carries at least one
// OpenBox-Session trailer.
type StampedCommit struct {
	SHA        string
	Subject    string
	AuthorTime time.Time
	Sessions   []string
}

// LineCount is a commit's lines added and removed, as `git log --shortstat`
// reports them.
type LineCount struct {
	Added   int64
	Removed int64
}

// maxHistoryBytes bounds one history read. A subject is the whole first
// paragraph folded onto one line, so its size is the author's choice; a read
// that hits this cap is reported as bounded rather than buffered whole.
const maxHistoryBytes = 32 << 20

// lineCountBatch bounds how many shas go on one command line.
const lineCountBatch = 500

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// readOnlyEnv is the environment for reading history: variables a git hook
// exports to point git at another repository are dropped, a partial clone may
// not fetch a missing object, no optional lock is taken, nothing prompts, and
// messages are untranslated so the stat summary parses.
func readOnlyEnv(base []string) []string {
	out := make([]string, 0, len(base)+5)
	for _, kv := range base {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_NO_LAZY_FETCH", "GIT_OPTIONAL_LOCKS", "GIT_TERMINAL_PROMPT", "LC_ALL", "LANGUAGE":
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "LANGUAGE=C")
}

// readHistory runs a read-only git command with readOnlyEnv, keeping at most
// maxHistoryBytes of its output.
func (g Git) readHistory(ctx context.Context, args ...string) (out []byte, truncated bool, err error) {
	base := g.Env
	if base == nil {
		base = os.Environ()
	}
	g.Env = readOnlyEnv(base)
	cmd := g.commandContext(ctx, args)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err = cmd.Start(); err != nil {
		return nil, false, err
	}
	data, _ := io.ReadAll(io.LimitReader(stdout, maxHistoryBytes+1))
	if len(data) > maxHistoryBytes {
		truncated = true
		data = data[:maxHistoryBytes]
	}
	_, _ = io.Copy(io.Discard, stdout) // drain so Wait cannot deadlock on a full pipe
	if err = cmd.Wait(); err != nil {
		return data, truncated, fmt.Errorf("git history read: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return data, truncated, nil
}

// StampedCommits reads at most limit non-merge commits reachable from HEAD or
// any local branch and committed at or after since, newest first, and returns
// the ones carrying an OpenBox-Session trailer. scanned is how many commits
// were read; bounded reports that more remained past the limit. It never
// fetches and writes nothing: no ref, no note, no lock.
func (g Git) StampedCommits(ctx context.Context, since time.Time, limit int) (commits []StampedCommit, scanned int, bounded bool, err error) {
	if limit <= 0 {
		return nil, 0, false, fmt.Errorf("history limit must be positive")
	}
	revs := []string{"--branches"}
	if _, _, e := g.readHistory(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); e == nil {
		revs = append(revs, "HEAD")
	} else if err = ctx.Err(); err != nil {
		return nil, 0, false, err
	}
	args := []string{"-c", "log.showSignature=false", "log", "--no-merges", "--no-color", "--no-notes", "--no-mailmap",
		"--since=" + since.UTC().Truncate(time.Second).Format(time.RFC3339),
		"--max-count=" + strconv.Itoa(limit+1),
		"--format=%H%x00%at%x00%(trailers:key=" + TrailerKey + ",valueonly,unfold,separator=%x1f)%x00%s"}
	args = append(append(args, revs...), "--")
	out, truncated, err := g.readHistory(ctx, args...)
	if err != nil {
		return nil, 0, false, err
	}
	lines := strings.Split(string(out), "\n")
	if truncated {
		lines = lines[:len(lines)-1] // the last line was cut
		bounded = true
	}
	for _, line := range lines {
		if line == "" {
			continue
		}
		if scanned == limit {
			bounded = true
			break
		}
		fields := strings.SplitN(line, "\x00", 4)
		if len(fields) != 4 || !fullSHA.MatchString(fields[0]) {
			return nil, 0, false, fmt.Errorf("unexpected git log line")
		}
		scanned++
		var sessions []string
		for _, s := range strings.Split(fields[2], "\x1f") {
			if s = strings.TrimSpace(s); s != "" {
				sessions = append(sessions, s)
			}
		}
		if len(sessions) == 0 {
			continue
		}
		unix, e := strconv.ParseInt(fields[1], 10, 64)
		if e != nil {
			return nil, 0, false, fmt.Errorf("unexpected author time %q", fields[1])
		}
		commits = append(commits, StampedCommit{SHA: fields[0], Subject: fields[3], AuthorTime: time.Unix(unix, 0).UTC(), Sessions: dedupe(sessions)})
	}
	return commits, scanned, bounded, nil
}

var (
	insertions = regexp.MustCompile(`(\d+) insertions?\(\+\)`)
	deletions  = regexp.MustCompile(`(\d+) deletions?\(-\)`)
)

// LineCounts returns each commit's lines added and removed from
// `git log --shortstat`. Only full shas are accepted, so no argument can be
// read as an option or a revision range.
func (g Git) LineCounts(ctx context.Context, shas []string) (map[string]LineCount, error) {
	for _, sha := range shas {
		if !fullSHA.MatchString(sha) {
			return nil, fmt.Errorf("not a full commit sha: %q", sha)
		}
	}
	counts := make(map[string]LineCount, len(shas))
	for start := 0; start < len(shas); start += lineCountBatch {
		batch := shas[start:min(start+lineCountBatch, len(shas))]
		args := append([]string{"-c", "log.showSignature=false", "log", "--no-walk=unsorted", "--no-color", "--no-notes", "--shortstat", "--format=%x00%H"}, batch...)
		out, truncated, err := g.readHistory(ctx, append(args, "--")...)
		if err != nil {
			return nil, err
		}
		if truncated {
			return nil, fmt.Errorf("line counts exceeded %d bytes", maxHistoryBytes)
		}
		for _, record := range strings.Split(string(out), "\x00")[1:] {
			sha, stat, _ := strings.Cut(record, "\n")
			var c LineCount
			if m := insertions.FindStringSubmatch(stat); m != nil {
				c.Added, _ = strconv.ParseInt(m[1], 10, 64)
			}
			if m := deletions.FindStringSubmatch(stat); m != nil {
				c.Removed, _ = strconv.ParseInt(m[1], 10, 64)
			}
			counts[strings.TrimSpace(sha)] = c
		}
	}
	for _, sha := range shas {
		if _, ok := counts[sha]; !ok {
			return nil, fmt.Errorf("no line count for %s", sha)
		}
	}
	return counts, nil
}
