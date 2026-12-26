package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// FileDiff is what restoring one planned file would change in it: from what the work tree holds now
// to the snapshot's version (nothing, for a file the restore deletes). Diff is a unified diff with
// "-" for what the current file loses and "+" for what comes back; it is empty when Binary or
// TooLarge says why there is none.
type FileDiff struct {
	Path   string `json:"path"`
	Action Action `json:"action"`
	Reason string `json:"reason,omitempty"`
	// CurrentAbsent and SnapshotAbsent say a side has no file at all.
	CurrentAbsent  bool   `json:"current_absent,omitempty"`
	SnapshotAbsent bool   `json:"snapshot_absent,omitempty"`
	Binary         bool   `json:"binary,omitempty"`
	TooLarge       bool   `json:"too_large,omitempty"`
	Added          int    `json:"added"`
	Removed        int    `json:"removed"`
	Diff           string `json:"diff,omitempty"`
}

// Bounds of a diff: a side over diffMaxBytes, or a comparison over diffMaxCells line pairs, is
// reported TooLarge rather than diffed.
const (
	diffMaxBytes = 1 << 20
	diffMaxCells = 4_000_000
	diffContext  = 3
)

// ErrNotPlanned is a diff asked for a file the restore would not touch.
var ErrNotPlanned = errors.New("the restore does not change this file")

// DiffChange compares the work tree's file with the snapshot's version for one change of plan. It
// only reads: the snapshot's object store and the work tree file.
func DiffChange(ctx context.Context, home string, plan Plan, path string) (FileDiff, error) {
	var change *Change
	for i := range plan.Changes {
		if plan.Changes[i].Path == path {
			change = &plan.Changes[i]
			break
		}
	}
	if change == nil {
		return FileDiff{}, fmt.Errorf("%s: %w", path, ErrNotPlanned)
	}
	d := FileDiff{Path: change.Path, Action: change.Action, Reason: change.Reason}
	var snap []byte
	if change.Blob == "" {
		d.SnapshotAbsent = true
	} else {
		data, err := runGit(ctx, "", nil, "--git-dir="+privateDir(home, plan.Snapshot.Repo), "cat-file", "blob", change.Blob)
		if err != nil {
			return d, fmt.Errorf("read the snapshot's %s: %w", path, err)
		}
		snap = data
	}
	cur, absent, err := readWorkFile(filepath.Join(plan.Snapshot.Repo, filepath.FromSlash(change.Path)))
	if err != nil {
		return d, err
	}
	d.CurrentAbsent = absent
	switch {
	case len(cur) > diffMaxBytes || len(snap) > diffMaxBytes:
		d.TooLarge = true
	case bytes.IndexByte(cur, 0) >= 0 || bytes.IndexByte(snap, 0) >= 0:
		d.Binary = true
	default:
		text, added, removed, ok := unifiedDiff(change.Path, splitLines(string(cur)), splitLines(string(snap)))
		d.TooLarge = !ok
		d.Diff, d.Added, d.Removed = text, added, removed
	}
	return d, nil
}

// readWorkFile reads a work tree file without following a final symlink: a link's content is its
// target, as git stores it.
func readWorkFile(abs string) (data []byte, absent bool, err error) {
	info, err := os.Lstat(longPath(abs))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(longPath(abs))
		return []byte(target), false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s is not a regular file", abs)
	}
	if info.Size() > diffMaxBytes {
		return make([]byte, diffMaxBytes+1), false, nil // only its size matters
	}
	data, err = os.ReadFile(longPath(abs))
	return data, false, err
}

// splitLines keeps each line's newline, so a missing final newline shows as a change.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

type diffOp struct {
	kind byte // ' ', '-', '+'
	line string
}

// unifiedDiff diffs a (the current file) against b (the snapshot's) by longest common subsequence;
// ok is false when the comparison is over diffMaxCells.
func unifiedDiff(path string, a, b []string) (text string, added, removed int, ok bool) {
	n, m := len(a), len(b)
	if (n+1)*(m+1) > diffMaxCells {
		return "", 0, 0, false
	}
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		// Within a change, what goes before what comes, as git shows it.
		case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, diffOp{'-', a[i]})
			removed++
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			added++
			j++
		}
	}
	if added == 0 && removed == 0 {
		return "", 0, 0, true
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s (now)\n+++ b/%s (after restore)\n", path, path)
	// Hunks: each changed op with diffContext unchanged lines around it.
	for start := 0; start < len(ops); {
		for start < len(ops) && ops[start].kind == ' ' {
			start++
		}
		if start == len(ops) {
			break
		}
		lo := max(0, start-diffContext)
		end, quiet := start, 0
		for k := start; k < len(ops); k++ {
			if ops[k].kind == ' ' {
				quiet++
				if quiet > 2*diffContext {
					break
				}
			} else {
				quiet = 0
				end = k
			}
		}
		hi := min(len(ops), end+1+diffContext)
		aStart, bStart := 1, 1
		for _, op := range ops[:lo] {
			if op.kind != '+' {
				aStart++
			}
			if op.kind != '-' {
				bStart++
			}
		}
		aLen, bLen := 0, 0
		for _, op := range ops[lo:hi] {
			if op.kind != '+' {
				aLen++
			}
			if op.kind != '-' {
				bLen++
			}
		}
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", hunkRange(aStart, aLen), hunkRange(bStart, bLen))
		for _, op := range ops[lo:hi] {
			out.WriteByte(op.kind)
			out.WriteString(op.line)
			if !strings.HasSuffix(op.line, "\n") {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
		start = hi
	}
	return out.String(), added, removed, true
}

// hunkRange is a unified diff range: "start,len", where an empty side starts one line earlier.
func hunkRange(start, length int) string {
	if length == 0 {
		return fmt.Sprintf("%d,0", start-1)
	}
	if length == 1 {
		return fmt.Sprintf("%d", start)
	}
	return fmt.Sprintf("%d,%d", start, length)
}
