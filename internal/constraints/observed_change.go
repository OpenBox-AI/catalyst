package constraints

import (
	"slices"
	"strings"
)

// ChangedLines are the lines the change takes out and puts in. A whole-file
// write lists the entire file on both sides, for the checks that read it
// whole; here a line that stays in the file is in neither.
func (fc FileChange) ChangedLines() (removed, added []string) {
	if fc.Op != OpWrite || len(fc.Removed) == 0 || len(fc.Added) == 0 {
		return fc.Removed, fc.Added
	}
	diff := ObservedChange(fc.Path, "", fc.Op, "", strings.Join(fc.Removed, "\n"), strings.Join(fc.Added, "\n"))
	if diff.Reason != "diff_limit" {
		return diff.Removed, diff.Added
	}
	// The files are too large to align. Lines both have, counted, stayed.
	return without(fc.Removed, fc.Added), without(fc.Added, fc.Removed)
}

// without is ls less one line for each equal line of other.
func without(ls, other []string) []string {
	have := make(map[string]int, len(other))
	for _, l := range other {
		have[l]++
	}
	var out []string
	for _, l := range ls {
		if have[l] > 0 {
			have[l]--
			continue
		}
		out = append(out, l)
	}
	return out
}

// ObservedChange converts a before and after measurement into the same
// per-file evidence used by preflight checks. Text is supplied only when
// both sides were captured without loss.
func ObservedChange(path, oldPath, op, reason string, before, after string) FileChange {
	change := FileChange{Path: path, CanonicalPath: path, OldPath: oldPath, OldCanonicalPath: oldPath,
		Op: op, Coverage: CoverageFull}
	if reason != "" {
		change.Coverage, change.Reason = CoveragePathOnly, reason
		return change
	}
	if before == after {
		return change
	}
	oldLines, newLines := lines(before), lines(after)
	prefix := 0
	for prefix < min(len(oldLines), len(newLines)) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldTail, newTail := len(oldLines), len(newLines)
	for oldTail > prefix && newTail > prefix && oldLines[oldTail-1] == newLines[newTail-1] {
		oldTail--
		newTail--
	}
	left, right := oldLines[prefix:oldTail], newLines[prefix:newTail]
	// The common prefix/suffix deals with a contiguous edit in linear
	// time. Use an LCS for disjoint edits, within a bounded work budget.
	if len(left) > 0 && len(right) > 0 && len(left) > 250_000/len(right) {
		change.Coverage, change.Reason = CoveragePathOnly, "diff_limit"
		return change
	}
	switch {
	case len(left) == 0:
		change.addRun(right)
	case len(right) == 0:
		change.Removed = left
	default:
		stride := len(right) + 1
		lcs := make([]int, (len(left)+1)*stride)
		for i := len(left) - 1; i >= 0; i-- {
			for j := len(right) - 1; j >= 0; j-- {
				at := i*stride + j
				if left[i] == right[j] {
					lcs[at] = lcs[at+stride+1] + 1
				} else {
					lcs[at] = max(lcs[at+stride], lcs[at+1])
				}
			}
		}
		start := 0
		for i, j := 0, 0; i < len(left) || j < len(right); {
			switch {
			case i < len(left) && j < len(right) && left[i] == right[j]:
				if j > start {
					change.addRun(right[start:j])
				}
				i++
				j++
				start = j
			case i < len(left) && (j == len(right) || lcs[(i+1)*stride+j] >= lcs[i*stride+j+1]):
				change.Removed = append(change.Removed, left[i])
				i++
			default:
				j++
			}
		}
		if start < len(right) {
			change.addRun(right[start:])
		}
	}
	if len(change.Added) == 0 && len(change.Removed) == 0 {
		// FileChange represents lines, without their final delimiter.
		change.Coverage, change.Reason = CoveragePathOnly, "line_endings_only"
	}
	if slices.ContainsFunc(change.Added, skipMarker.MatchString) {
		change.priorTests = testNames(lines(before))
	}
	return change
}
