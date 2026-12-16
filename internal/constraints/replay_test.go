package constraints

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestReplayOpenboxFE replays the design_tokens check over merged pull
// requests of a frontend repo, to measure each pattern's precision before the
// check ships. It is skipped unless three paths are given:
//
//	OPENBOX_REPLAY_REPO  a clone holding every PR's merge and head commit
//	OPENBOX_REPLAY_PRS   `gh pr list --json number,mergeCommit,headRefOid` output
//	OPENBOX_REPLAY_OUT   the JSON-lines file every finding is written to
//
// Each PR's change is what the PR showed: the diff from where its head left
// the base branch (merge-base of the merge's first parent and the head) to the
// head. The allowlist is the @theme values of src/globals.css at the head, and
// the files covered are src/**/*.{ts,tsx,css}, as Compile sets them. Each
// file's change goes through CheckTokens unchanged, so a finding here is a
// finding the hook would report. Several PRs landed by one merge commit can
// contain each other; within such a group a finding already reported for a
// smaller PR number is not reported again.
func TestReplayOpenboxFE(t *testing.T) {
	repo, prsFile, outFile := os.Getenv("OPENBOX_REPLAY_REPO"), os.Getenv("OPENBOX_REPLAY_PRS"), os.Getenv("OPENBOX_REPLAY_OUT")
	if repo == "" || prsFile == "" || outFile == "" {
		t.Skip("set OPENBOX_REPLAY_REPO, OPENBOX_REPLAY_PRS and OPENBOX_REPLAY_OUT to replay the token patterns")
	}
	raw, err := os.ReadFile(prsFile)
	if err != nil {
		t.Fatalf("read PR list: %v", err)
	}
	var prs []struct {
		Number      int `json:"number"`
		MergeCommit struct {
			OID string `json:"oid"`
		} `json:"mergeCommit"`
		HeadRefOID string `json:"headRefOid"`
	}
	if err := json.Unmarshal(raw, &prs); err != nil {
		t.Fatalf("parse PR list: %v", err)
	}
	if len(prs) == 0 {
		t.Fatal("the PR list is empty")
	}
	sort.SliceStable(prs, func(i, j int) bool { return prs[i].Number < prs[j].Number })

	git := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, stderr.String())
		}
		return b
	}

	// The root is virtual so Canonical never resolves it against this disk.
	const root = "/replay/example-fe"
	out, err := os.Create(outFile)
	if err != nil {
		t.Fatalf("create output: %v", err)
	}
	defer out.Close()
	enc := json.NewEncoder(out)
	seenByMerge := map[string]map[string]bool{}
	total := 0
	for _, pr := range prs {
		mc, head := pr.MergeCommit.OID, pr.HeadRefOID
		if mc == "" || head == "" {
			t.Fatalf("PR %d has no merge commit or head", pr.Number)
		}
		base := strings.TrimSpace(string(git("merge-base", mc+"^1", head)))
		css, err := exec.Command("git", "-C", repo, "show", head+":src/globals.css").Output()
		if err != nil {
			css = nil // no globals.css at this head: nothing is allowlisted
		}
		var values []string
		for _, blk := range themeBlocks(string(css)) {
			values = append(values, declaredValues(blk)...)
		}
		c := Check{Kind: KindDesignTokens, Root: root, Allowlist: &TokenAllowlist{
			Sources: []string{root + "/src/globals.css"},
			Values:  values,
			Files:   []string{root + "/src/**/*.{ts,tsx,css}"},
		}}
		diff := git("diff", "-M", "-U0", "--no-color", "--no-ext-diff", base, head, "--", "src")
		seen := seenByMerge[mc]
		if seen == nil {
			seen = map[string]bool{}
			seenByMerge[mc] = seen
		}
		for _, fd := range parseReplayDiff(t, diff) {
			fc := FileChange{Path: root + "/" + fd.path, Op: OpEdit, Added: fd.addedText(), Removed: fd.removed, Coverage: CoverageFull}
			if fd.deleted {
				fc.Op = OpDelete
			}
			for _, f := range CheckTokens(c, fc) {
				if f.Result != ResultViolation {
					continue
				}
				pattern, value, _ := strings.Cut(strings.TrimPrefix(f.Reason, strings.Fields(f.Reason)[0]+" new "), " ")
				value = strings.TrimSuffix(value, " not in the design system")
				key := fd.path + "|" + pattern + "|" + value
				if seen[key] {
					continue
				}
				seen[key] = true
				line, text := fd.firstLine(pattern, value)
				if err := enc.Encode(replayHit{PR: pr.Number, MergeCommit: mc, Head: head, File: fd.path, Pattern: pattern,
					Value: value, Match: f.Match, New: newCount(f.Reason), Line: line, Text: text}); err != nil {
					t.Fatalf("write hit: %v", err)
				}
				total++
			}
		}
	}
	t.Logf("replayed %d PRs, %d findings written to %s", len(prs), total, outFile)
}

type replayHit struct {
	PR          int    `json:"pr"`
	MergeCommit string `json:"merge_commit"`
	Head        string `json:"head"`
	File        string `json:"file"`
	Pattern     string `json:"pattern"`
	Value       string `json:"value"`
	Match       string `json:"match"`
	New         int    `json:"new"`
	Line        int    `json:"line"`
	Text        string `json:"text"`
}

func newCount(reason string) int {
	n, _ := strconv.Atoi(strings.Fields(reason)[0])
	return n
}

type replayLine struct {
	n    int
	text string
}

type replayFile struct {
	path    string
	deleted bool
	added   []replayLine
	removed []string
}

func (f replayFile) addedText() []string {
	out := make([]string, len(f.added))
	for i, l := range f.added {
		out[i] = l.text
	}
	return out
}

// firstLine is the first added line carrying the (pattern, value) hit.
func (f replayFile) firstLine(pattern, value string) (int, string) {
	for _, l := range f.added {
		for _, h := range scanTokens([]string{l.text}, nil) {
			if h.key.pattern == pattern && h.key.value == value {
				return l.n, strings.TrimSpace(l.text)
			}
		}
	}
	return 0, ""
}

// parseReplayDiff reads `git diff -U0` output into per-file added lines (with
// their new-file line numbers) and removed lines.
func parseReplayDiff(t *testing.T, diff []byte) []replayFile {
	t.Helper()
	var files []replayFile
	var cur *replayFile
	newLine, inHunk := 0, false
	sc := bufio.NewScanner(bytes.NewReader(diff))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "diff --git "):
			files = append(files, replayFile{})
			cur = &files[len(files)-1]
			inHunk = false
		case cur == nil:
		case !inHunk && strings.HasPrefix(l, "+++ "):
			if p := strings.TrimPrefix(l, "+++ "); p != "/dev/null" {
				cur.path = path.Clean(strings.TrimPrefix(p, "b/"))
			}
		case !inHunk && strings.HasPrefix(l, "--- "):
			if p := strings.TrimPrefix(l, "--- "); cur.path == "" && p != "/dev/null" {
				cur.path = path.Clean(strings.TrimPrefix(p, "a/"))
			}
		case !inHunk && strings.HasPrefix(l, "deleted file mode"):
			cur.deleted = true
		case strings.HasPrefix(l, "@@ "):
			var oldSpec, newSpec string
			if _, err := fmt.Sscanf(l, "@@ %s %s", &oldSpec, &newSpec); err != nil {
				t.Fatalf("hunk header %q: %v", l, err)
			}
			start, _, _ := strings.Cut(strings.TrimPrefix(newSpec, "+"), ",")
			n, err := strconv.Atoi(start)
			if err != nil {
				t.Fatalf("hunk header %q: %v", l, err)
			}
			newLine, inHunk = n, true
		case inHunk && strings.HasPrefix(l, "+"):
			cur.added = append(cur.added, replayLine{newLine, l[1:]})
			newLine++
		case inHunk && strings.HasPrefix(l, "-"):
			cur.removed = append(cur.removed, l[1:])
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read diff: %v", err)
	}
	return files
}
