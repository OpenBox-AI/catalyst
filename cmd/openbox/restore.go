package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	snaps "github.com/openbox-ai/openbox-shift-left/internal/snapshot"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"golang.org/x/term"
)

const restoreUsage = `usage: openbox restore --list [--json]
       openbox restore <snapshot> [--dry-run] [--json]
       openbox restore <snapshot> --diff <path> [--json]
       openbox restore <snapshot> --overwrite-changed [--conflicts-digest <digest>] [--json]

Before a local destructive git command (reset --hard, clean -fd, checkout or
restore of the work tree) OpenBox saves the work tree and lets the command run.
"restore" puts the files back. A file that holds what the command left (what it
wrote, or nothing for a file it removed) is put back as it was. It never
overwrites a file that differs from that, which is work done after the command
or, where the command's result could not be read beforehand, may be the
command's own output, unless you pass --overwrite-changed; the work tree as it is
then is saved first, so the restore can be undone too. It writes files only: a
removal that git rm staged stays staged.

--overwrite-changed replaces only the differing files you were shown. In a
terminal it lists them and asks. Without one, pass the "conflicts_digest" of
"openbox restore <snapshot> --dry-run --json" as --conflicts-digest: if those
files are no longer exactly the same, nothing is written.`

// restoreSchemaVersion is the version of the `--json` documents of `openbox
// restore`, which the desktop app reads (one object on one line).
const restoreSchemaVersion = 1

type restoreDoc struct {
	SchemaVersion int            `json:"schema_version"`
	Snapshot      snaps.Snapshot `json:"snapshot"`
	DryRun        bool           `json:"dry_run"`
	Plan          []snaps.Change `json:"plan"`
	// ConflictsDigest identifies the files changed since the command and what
	// each holds (see snaps.Plan.ConflictsDigest); it is absent when there are none.
	ConflictsDigest string        `json:"conflicts_digest,omitempty"`
	Result          *snaps.Result `json:"result,omitempty"`
	// StagedRemovals are restored files whose removal is staged in the index
	// (git rm): the restore writes the work tree only, so the removal stays.
	StagedRemovals []string `json:"staged_removals,omitempty"`
}

// restoreMain is `openbox restore`.
func restoreMain(args []string, stdin *os.File, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("openbox restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	list := fs.Bool("list", false, "list the saved snapshots")
	dry := fs.Bool("dry-run", false, "show what would be restored and change nothing")
	over := fs.Bool("overwrite-changed", false, "also overwrite files changed after the command ran")
	digest := fs.String("conflicts-digest", "", "the conflicts_digest of the dry run whose changed files --overwrite-changed may replace")
	asJSON := fs.Bool("json", false, "print JSON")
	diffPath := fs.String("diff", "", "show what restoring would change in one file of the plan (a path from --dry-run), and change nothing")
	// Flags may follow the snapshot id, so the operands are set apart first;
	// the one flag that takes a value brings its value along.
	var flags, operands []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "-"):
			flags = append(flags, a)
			if (a == "--conflicts-digest" || a == "-conflicts-digest" || a == "--diff" || a == "-diff") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		default:
			operands = append(operands, a)
		}
	}
	if code, ok := parseFlags(fs, append(flags, operands...)); !ok {
		return code
	}
	// Listing and a dry run only read. Writing files back is the developer's
	// act: the governed agent never applies a restore.
	if *diffPath != "" && (*list || *over || *digest != "") {
		fmt.Fprintln(stderr, "restore: --diff only reads; it goes with a snapshot id alone")
		return exitUsage
	}
	if !*list && !*dry && *diffPath == "" {
		if err := agentSessionRefusal(os.Getenv); err != nil {
			fmt.Fprintf(stderr, "error: `openbox restore`: %v\n", err)
			return exitError
		}
	}
	home, err := devconfig.Home()
	if err != nil {
		fmt.Fprintln(stderr, "restore:", err)
		return exitError
	}
	if *list {
		if fs.NArg() != 0 {
			fmt.Fprintln(stderr, restoreUsage)
			return exitUsage
		}
		return restoreList(home, *asJSON, stdout, stderr)
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, restoreUsage)
		return exitUsage
	}
	snap, err := snaps.Find(home, fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "restore:", err)
		return exitError
	}
	if *digest != "" && !*over {
		fmt.Fprintln(stderr, "restore: --conflicts-digest goes with --overwrite-changed")
		return exitUsage
	}
	ctx := context.Background()
	o := snaps.Options{Home: home, Session: snap.Session}
	plan, err := snaps.PlanRestore(ctx, home, snap)
	if err != nil {
		fmt.Fprintln(stderr, "restore:", err)
		return exitError
	}
	if *diffPath != "" {
		return restoreDiff(ctx, home, plan, *diffPath, *asJSON, stdout, stderr)
	}
	conflicts := plan.Conflicts()
	doc := restoreDoc{SchemaVersion: restoreSchemaVersion, Snapshot: snap, DryRun: *dry, ConflictsDigest: plan.ConflictsDigest()}
	if !*dry {
		overwrite, previewed := *over, *digest
		if overwrite && len(conflicts) > 0 {
			if stdin != nil && stdinIsTerminal(stdin) {
				// What is shown here is what is replaced: the set is checked again
				// right before anything is written. A digest from an earlier look
				// that is no longer this set is refused without asking.
				if previewed == "" || previewed == doc.ConflictsDigest {
					fmt.Fprintf(stderr, "%s and will be overwritten:\n", conflictPhrase(conflicts))
					for _, c := range conflicts {
						fmt.Fprintln(stderr, "  ", c.Path)
					}
					fmt.Fprint(stderr, "Overwrite them? The current versions are saved first. [y/N] ")
					var ans string
					fmt.Fscanln(stdin, &ans)
					overwrite = strings.EqualFold(strings.TrimSpace(ans), "y") || strings.EqualFold(strings.TrimSpace(ans), "yes")
					previewed = doc.ConflictsDigest
				}
			} else if previewed == "" {
				fmt.Fprintln(stderr, "restore: --overwrite-changed needs --conflicts-digest, the conflicts_digest of `openbox restore "+snap.ID+" --dry-run --json`, so that only the files you saw are replaced")
				return exitUsage
			}
		}
		var res snaps.Result
		if overwrite {
			plan, res, err = snaps.ApplyIfUnchanged(ctx, o, snap, true, previewed)
		} else {
			res, err = snaps.Apply(ctx, o, plan, false)
		}
		if err != nil {
			fmt.Fprintln(stderr, "restore:", err)
			return exitError
		}
		doc.ConflictsDigest = plan.ConflictsDigest()
		doc.Result = &res
		trace.Emit(trace.Record{SessionID: snap.Session, Stage: trace.StageSnapshotRestore, Outcome: restoreOutcome(res),
			Detail: map[string]any{"id": snap.ID, "restored": len(res.Restored), "deleted": len(res.Deleted),
				"refused": len(res.Refused), "failed": len(res.Failed), "overwrote_changed": overwrite && len(conflicts) > 0 && !res.StalePreview,
				"stale_preview": res.StalePreview}})
	}
	doc.Plan = plan.Changes
	doc.StagedRemovals = plan.StagedRemovals
	if doc.Plan == nil {
		doc.Plan = []snaps.Change{}
	}
	if *asJSON {
		// The document is the status: files that could not be written are in
		// result.failed, and the app reads documents only from a command that exited 0.
		if err := json.NewEncoder(stdout).Encode(doc); err != nil {
			fmt.Fprintln(stderr, "restore:", err)
			return exitError
		}
		return exitOK
	}
	printRestore(stdout, doc)
	if doc.Result != nil && (len(doc.Result.Failed) > 0 || doc.Result.StalePreview) {
		return exitError
	}
	return exitOK
}

func restoreOutcome(r snaps.Result) string {
	switch {
	case len(r.Failed) > 0:
		return "failed"
	case r.StalePreview:
		return "stale"
	case len(r.Refused) > 0:
		return "partial"
	}
	return "ok"
}

func restoreList(home string, asJSON bool, stdout, stderr io.Writer) int {
	all, err := snaps.List(home)
	if err != nil {
		fmt.Fprintln(stderr, "restore:", err)
		return exitError
	}
	if asJSON {
		if all == nil {
			all = []snaps.Snapshot{}
		}
		if err := json.NewEncoder(stdout).Encode(map[string]any{"schema_version": restoreSchemaVersion, "snapshots": all,
			"store_bytes": snaps.StoreSize(home)}); err != nil {
			fmt.Fprintln(stderr, "restore:", err)
			return exitError
		}
		return exitOK
	}
	if len(all) == 0 {
		fmt.Fprintln(stdout, "No snapshots. OpenBox saves one before a command deletes files or discards changes in a Git project.")
		return exitOK
	}
	userHome, _ := os.UserHomeDir()
	for _, s := range all {
		fmt.Fprintf(stdout, "%s  %s  %s  %d files  %s\n", s.ID, s.Created.Local().Format("2006-01-02 15:04"), tildePath(s.Repo, userHome),
			s.Files, strings.Join(shortRules(s.Trigger), ", "))
	}
	fmt.Fprintf(stdout, "\n%d snapshots, %s on disk, kept %d days.\n", len(all), humanBytes(snaps.StoreSize(home)), int(snaps.Retention.Hours()/24))
	return exitOK
}

func printRestore(w io.Writer, d restoreDoc) {
	userHome, _ := os.UserHomeDir()
	s := d.Snapshot
	fmt.Fprintf(w, "Snapshot %s, taken %s in %s (%s)\n", s.ID, s.Created.Local().Format("2006-01-02 15:04"), tildePath(s.Repo, userHome),
		strings.Join(shortRules(s.Trigger), ", "))
	if r := d.Result; r != nil && r.StalePreview {
		fmt.Fprintf(w, "The files that differ are no longer the ones you were shown, so nothing was written. Look again with `openbox restore %s --dry-run`.\n", s.ID)
		return
	}
	if len(d.Plan) == 0 {
		fmt.Fprintln(w, "Nothing to restore: every file already matches the snapshot.")
		return
	}
	var restore, del int
	var conflicts []snaps.Change
	for _, c := range d.Plan {
		switch c.Action {
		case snaps.ActionRestore:
			restore++
		case snaps.ActionDelete:
			del++
		case snaps.ActionConflict:
			conflicts = append(conflicts, c)
		}
	}
	changed, unverified := splitConflicts(conflicts)
	r := d.Result
	if r == nil {
		// A dry run: nothing has been written. The files restored are the ones
		// that hold what the command left; the others differ from it.
		fmt.Fprintf(w, "Would restore %d file(s) the command left changed or removed, remove %d it brought back; %d changed after the command", restore, del, changed)
		if unverified > 0 {
			fmt.Fprintf(w, ", %d differ from what the command is known to leave (newer work, or the command's own output)", unverified)
		}
		fmt.Fprintln(w, ".")
		for _, c := range d.Plan {
			label := map[snaps.Action]string{snaps.ActionRestore: "restore", snaps.ActionDelete: "remove", snaps.ActionConflict: "changed"}[c.Action]
			if c.Action == snaps.ActionConflict && c.Reason != snaps.ReasonChangedAfterCommand {
				label = "differs"
			}
			fmt.Fprintf(w, "  %-9s %s\n", label, c.Path)
		}
		printStagedRemovals(w, d.StagedRemovals, "Restoring puts")
		return
	}
	fmt.Fprintf(w, "Restored %d file(s), removed %d.\n", len(r.Restored), len(r.Deleted))
	for _, p := range r.Restored {
		fmt.Fprintf(w, "  %-9s %s\n", "restored", p)
	}
	for _, p := range r.Deleted {
		fmt.Fprintf(w, "  %-9s %s\n", "removed", p)
	}
	if len(r.Refused) > 0 {
		fmt.Fprintf(w, "\n%s were left alone. To replace them, run `openbox restore %s --overwrite-changed` in a terminal, or pass --conflicts-digest from a dry run with --json.\n", refusedPhrase(d.Plan, r.Refused), s.ID)
	}
	if len(r.Failed) > 0 {
		fmt.Fprintf(w, "\n%d file(s) could not be written: %s\n", len(r.Failed), strings.Join(r.Failed, ", "))
	}
	printStagedRemovals(w, d.StagedRemovals, "Restoring put")
	if r.Safety != "" {
		fmt.Fprintf(w, "\nThe files as they were are saved as snapshot %s.\n", r.Safety)
	}
	if r.HeadMoved != "" {
		fmt.Fprintf(w, "\nHEAD was at %s when the snapshot was taken; restore puts files back, not the branch.\n", r.HeadMoved[:min(12, len(r.HeadMoved))])
	}
}

// splitConflicts counts the conflicts whose file was changed after the command
// (its result was recorded, and the file holds neither that nor the snapshot's
// version) apart from those that merely differ, where the result was not known.
func splitConflicts(conflicts []snaps.Change) (changed, unverified int) {
	for _, c := range conflicts {
		if c.Reason == snaps.ReasonChangedAfterCommand {
			changed++
		} else {
			unverified++
		}
	}
	return changed, unverified
}

// conflictPhrase says what is true of a set of conflicts: "changed after the
// command" only for files known to be, and otherwise that they differ from what
// the command is known to leave, which may be the command's own output.
func conflictPhrase(conflicts []snaps.Change) string {
	changed, unverified := splitConflicts(conflicts)
	switch {
	case unverified == 0:
		return fmt.Sprintf("%d file(s) changed after the command", changed)
	case changed == 0:
		return fmt.Sprintf("%d file(s) differ from what the command is known to leave (newer work, or the command's own output)", unverified)
	}
	return fmt.Sprintf("%d file(s) changed after the command and %d differ from what it is known to leave", changed, unverified)
}

// refusedPhrase is conflictPhrase for the plan's conflicts that were refused.
func refusedPhrase(plan []snaps.Change, refused []string) string {
	skipped := map[string]bool{}
	for _, p := range refused {
		skipped[p] = true
	}
	var cs []snaps.Change
	for _, c := range plan {
		if c.Action == snaps.ActionConflict && skipped[c.Path] {
			cs = append(cs, c)
		}
	}
	return conflictPhrase(cs)
}

// printStagedRemovals says what a restore leaves alone in the index: it writes
// files only, so the removal git rm staged is still there.
func printStagedRemovals(w io.Writer, paths []string, verb string) {
	if len(paths) == 0 {
		return
	}
	fmt.Fprintf(w, "\ngit staged the removal of %d of these file(s). %s them back in the work tree and leaves the removal staged, so git lists them as deleted and untracked; unstage it with `git restore --staged -- <path>`:\n", len(paths), verb)
	for _, p := range paths {
		fmt.Fprintf(w, "  %s\n", p)
	}
}

func shortRules(rules []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range rules {
		r = strings.TrimPrefix(r, "dangerous_commands/")
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

func tildePath(p, home string) string {
	if home != "" {
		if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.Join("~", rel)
		}
	}
	return p
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// stdinIsTerminal is isTerminal; a test substitutes a pipe for the terminal.
var stdinIsTerminal = isTerminal

// isTerminal asks the system, not the file's mode: the null device, which the
// desktop app gives as the input, is a character device too.
func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}

// reportSnapshots is the doctor row for the snapshot store: how many
// snapshots it holds and how large it is. A machine with none prints nothing.
func (a *app) reportSnapshots() {
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	all, err := snaps.List(home)
	if err != nil || len(all) == 0 {
		return
	}
	a.row("snapshots", "%d, %s on disk (kept %d days, capped at %s; `openbox restore --list`)", len(all), humanBytes(snaps.StoreSize(home)),
		int(snaps.Retention.Hours()/24), humanBytes(snaps.MaxStoreBytes))
}

// restoreDiffDoc is `openbox restore <snapshot> --diff <path> --json`: what restoring would change in
// one file of the plan, from the file as it is now to the snapshot's version.
type restoreDiffDoc struct {
	SchemaVersion int            `json:"schema_version"`
	Snapshot      snaps.Snapshot `json:"snapshot"`
	snaps.FileDiff
}

// restoreDiff prints one planned file's diff. It only reads, like a dry run.
func restoreDiff(ctx context.Context, home string, plan snaps.Plan, path string, asJSON bool, stdout, stderr io.Writer) int {
	d, err := snaps.DiffChange(ctx, home, plan, filepath.ToSlash(filepath.Clean(path)))
	if err != nil {
		fmt.Fprintln(stderr, "restore:", err)
		if errors.Is(err, snaps.ErrNotPlanned) {
			return exitUsage
		}
		return exitError
	}
	if asJSON {
		raw, err := json.Marshal(restoreDiffDoc{SchemaVersion: restoreSchemaVersion, Snapshot: plan.Snapshot, FileDiff: d})
		if err != nil {
			fmt.Fprintln(stderr, "restore:", err)
			return exitError
		}
		fmt.Fprintln(stdout, string(raw))
		return exitOK
	}
	switch {
	case d.Binary:
		fmt.Fprintf(stdout, "%s is a binary file; restoring would replace it.\n", d.Path)
	case d.TooLarge:
		fmt.Fprintf(stdout, "%s is too large to compare here; restoring would replace it.\n", d.Path)
	case d.Diff == "":
		fmt.Fprintf(stdout, "%s: restoring would not change its content.\n", d.Path)
	default:
		fmt.Fprint(stdout, d.Diff)
	}
	return exitOK
}
