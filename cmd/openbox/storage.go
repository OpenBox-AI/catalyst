package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

const storageUsage = `Usage: openbox storage <command>
  status [--json]                         what sessions created, and what is in the trash
  restore <id>... | --session KEY | --all [--json]
                                          move trash items back where they were
  empty <id> --confirm TOKEN [--json]      confirm a preview of one trash item
  config [--cleanup on|off] [--retention-days N] [--session-tmpdir on|off] [--json]
         [--session-gib N] [--total-gib N] [--critical-gib N] [--free-percent N]
  preview ACTION KEY [--json]             inspect keep, finish, release, retry, restore or empty
  apply ACTION KEY TOKEN [--json]         confirm a fresh preview
  purge [--json]                          remove trash items past the retention now
  collect --provider P --session S --generation N [--json]
                                          record a hook end without moving mixed files`

// openStorage is the store of this OpenBox home; a variable for tests.
var openStorage = func() (*storage.Store, error) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	return storage.Open(home), nil
}

func (a *app) runStorage(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(a.stderr, storageUsage)
		return exitUsage
	}
	switch args[0] {
	case "preview", "apply", "restore", "empty", "purge", "config":
		if code, stop := a.refuseInAgentSession("openbox storage " + args[0]); stop {
			return code
		}
	}
	st, err := openStorage()
	if err != nil {
		fmt.Fprintln(a.stderr, "storage:", err)
		return exitError
	}
	switch args[0] {
	case "preview", "apply":
		return storageAction(st, args[0], args[1:], a.stdout, a.stderr)
	case "status":
		return storageStatus(st, args[1:], a.stdout, a.stderr)
	case "restore":
		return storageRestore(st, args[1:], a.stdout, a.stderr)
	case "empty":
		return storageEmpty(st, args[1:], a.stdout, a.stderr)
	case "config":
		return storageConfig(st, args[1:], a.stdout, a.stderr)
	case "purge":
		return storagePurge(st, args[1:], a.stdout, a.stderr)
	case "collect":
		return a.storageCollect(st, args[1:], a.stdout, a.stderr)
	case "help", "-h", "--help":
		fmt.Fprintln(a.stdout, storageUsage)
		return exitOK
	default:
		fmt.Fprintf(a.stderr, "openbox storage: unknown command %q\n%s\n", args[0], storageUsage)
		return exitUsage
	}
}

// parseInterspersed parses flags that may come before, between or after the
// positional arguments, and returns the positional ones.
func parseInterspersed(fs *flag.FlagSet, args []string) (pos []string, code int, ok bool) {
	for {
		if code, ok := parseFlags(fs, args); !ok {
			return nil, code, false
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, exitOK, true
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

func printJSON(w, stderr io.Writer, v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintln(stderr, "storage:", err)
		return exitError
	}
	fmt.Fprintf(w, "%s\n", b)
	return exitOK
}

func storageStatus(st *storage.Store, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("storage status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON (one object on one line)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	s, err := st.Status()
	if err != nil {
		fmt.Fprintln(stderr, "storage:", err)
		return exitError
	}
	if *asJSON {
		return printJSON(stdout, stderr, s)
	}
	if !s.Supported {
		fmt.Fprintln(stdout, "storage cleanup: not supported on this platform")
	}
	on := "on"
	if !s.Config.Cleanup {
		on = "off"
	}
	fmt.Fprintf(stdout, "cleanup: %s; trash kept %d days; session TMPDIR %v\n", on, s.Config.RetentionDays, s.Config.SessionTmpdir)
	fmt.Fprintf(stdout, "trash: %d item(s), %s\n", len(s.Trash), humanBytes(s.TrashBytes))
	for _, it := range s.Trash {
		purge := ""
		if it.RestoreOnly {
			purge = " (restore only; move was not verified)"
		} else if it.PurgeAt != nil {
			purge = " (purged " + it.PurgeAt.Local().Format("2006-01-02") + ")"
		}
		fmt.Fprintf(stdout, "  %s  %-6s %9s  %s%s\n", it.ID, it.Via, humanBytes(it.Bytes), it.OriginalPath, purge)
	}
	open := 0
	for _, ss := range s.Sessions {
		if ss.EndedAt == nil {
			open++
		}
	}
	fmt.Fprintf(stdout, "sessions: %d recorded, %d not ended; %s held now\n", len(s.Sessions), open, humanBytes(s.LiveBytes))
	fmt.Fprintf(stdout, "estimated at %s, incomplete %v, unknown %d (%s), pending %s, protected %s, failed %s\n", s.ScannedAt, s.Incomplete, s.UnknownCount, humanBytes(s.UnknownBytes), humanBytes(s.PendingBytes), humanBytes(s.ProtectedBytes), humanBytes(s.FailedBytes))
	if len(s.Warnings) > 0 {
		fmt.Fprintln(stdout, "Storage warnings", strings.Join(s.Warnings, ", "))
	}
	for _, ss := range s.Sessions {
		state := "open"
		if ss.EndedAt != nil {
			state = "ended " + ss.EndedAt.Local().Format("2006-01-02 15:04")
		}
		live := 0
		for _, t := range ss.Tracked {
			if t.Exists {
				live++
			}
		}
		fmt.Fprintf(stdout, "  %s  %-11s %s  scratch %s, %d path(s) still there\n", ss.Key, ss.Provider, state, humanBytes(ss.ScratchBytes), live)
	}
	if s.LastPurge != nil {
		fmt.Fprintf(stdout, "last purge: %s, %d removed\n", s.LastPurge.At.Local().Format("2006-01-02 15:04"), s.LastPurge.Removed)
	}
	return exitOK
}

// storageRestoreDoc is `restore --json`.
type storageRestoreDoc struct {
	SchemaVersion int                 `json:"schema_version"`
	Restored      []storage.Item      `json:"restored"`
	Failed        []storageFailedItem `json:"failed"`
}

type storageFailedItem struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

func storageRestore(st *storage.Store, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("storage restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	session := fs.String("session", "", "restore every item of this session (its key, from status)")
	all := fs.Bool("all", false, "restore everything in the trash")
	ids, code, ok := parseInterspersed(fs, args)
	if !ok {
		return code
	}
	if len(ids) == 0 && *session == "" && !*all {
		fmt.Fprintln(stderr, "openbox storage restore: name the items (ids from `openbox storage status`), --session KEY or --all")
		return exitUsage
	}
	if *session != "" || *all {
		items, err := st.Items()
		if err != nil {
			fmt.Fprintln(stderr, "storage:", err)
			return exitError
		}
		for _, it := range items {
			if *all || it.SessionKey == *session {
				ids = append(ids, it.ID)
			}
		}
	}
	doc := storageRestoreDoc{SchemaVersion: storage.SchemaVersion, Restored: []storage.Item{}, Failed: []storageFailedItem{}}
	for _, id := range ids {
		it, err := st.Restore(id)
		if err != nil {
			doc.Failed = append(doc.Failed, storageFailedItem{ID: id, Error: err.Error()})
			continue
		}
		doc.Restored = append(doc.Restored, it)
	}
	if *asJSON {
		if c := printJSON(stdout, stderr, doc); c != exitOK {
			return c
		}
	} else {
		for _, it := range doc.Restored {
			fmt.Fprintf(stdout, "restored %s\n", it.OriginalPath)
		}
	}
	// Failures go to stderr with --json too: a caller that reads only the
	// exit status and stderr (the desktop's bridge) still learns why.
	for _, f := range doc.Failed {
		fmt.Fprintf(stderr, "not restored %s: %s\n", f.ID, f.Error)
	}
	if len(doc.Failed) > 0 {
		return exitError
	}
	return exitOK
}

func storageEmpty(st *storage.Store, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("storage empty", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	token := fs.String("confirm", "", "token from storage preview empty ID")
	ids, code, ok := parseInterspersed(fs, args)
	if !ok {
		return code
	}
	if len(ids) != 1 || len(*token) != 64 {
		fmt.Fprintln(stderr, "openbox storage empty: preview one item and supply --confirm TOKEN, nothing was removed")
		return exitUsage
	}
	item, err := st.Action("empty", ids[0], *token)
	if err != nil {
		fmt.Fprintln(stderr, "storage:", err)
		return exitError
	}
	now := time.Now
	if st.Now != nil {
		now = st.Now
	}
	res := storage.EmptyResult{SchemaVersion: storage.SchemaVersion, Removed: ids, Bytes: item.Bytes, At: now().UTC()}
	if *asJSON {
		return printJSON(stdout, stderr, res)
	}
	fmt.Fprintf(stdout, "removed %d item(s), %s\n", len(res.Removed), humanBytes(res.Bytes))
	return exitOK
}

// storageConfigDoc is `config --json`.
type storageConfigDoc struct {
	SchemaVersion int `json:"schema_version"`
	storage.Config
}

func storageConfig(st *storage.Store, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("storage config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	cleanup := fs.String("cleanup", "", "on or off: the scratch folder, the record, the Stop request and the move at SessionEnd")
	session := fs.Int("session-gib", 0, "session warning in GiB")
	total := fs.Int("total-gib", 0, "total warning in GiB")
	critical := fs.Int("critical-gib", 0, "critical warning in GiB")
	free := fs.Int("free-percent", 0, "low disk warning in percent")
	days := fs.Int("retention-days", 0, fmt.Sprintf("days a trashed item is kept (1-%d)", storage.MaxRetentionDays))
	tmpdir := fs.String("session-tmpdir", "", "on or off: point TMPDIR at the scratch folder where the agent allows it (Claude Code)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	c, err := st.LoadConfig()
	if err != nil {
		fmt.Fprintln(stderr, "storage:", err)
		return exitError
	}
	changed := false
	onOff := func(name, v string, dst *bool) bool {
		switch strings.ToLower(v) {
		case "":
			return true
		case "on", "true":
			*dst, changed = true, true
		case "off", "false":
			*dst, changed = false, true
		default:
			fmt.Fprintf(stderr, "openbox storage config: --%s takes on or off\n", name)
			return false
		}
		return true
	}
	if !onOff("cleanup", *cleanup, &c.Cleanup) || !onOff("session-tmpdir", *tmpdir, &c.SessionTmpdir) {
		return exitUsage
	}
	invalid := false
	fs.Visit(func(f *flag.Flag) {
		var dst *int
		var value int
		switch f.Name {
		case "session-gib":
			dst, value = &c.SessionGiB, *session
		case "total-gib":
			dst, value = &c.TotalGiB, *total
		case "critical-gib":
			dst, value = &c.CriticalGiB, *critical
		case "free-percent":
			dst, value = &c.FreePercent, *free
		default:
			return
		}
		if value <= 0 {
			invalid = true
		}
		*dst, changed = value, true
	})
	if invalid {
		fmt.Fprintln(stderr, "storage: warning thresholds must be positive")
		return exitUsage
	}
	if *days != 0 {
		c.RetentionDays, changed = *days, true
	}
	if changed {
		if err := st.SaveConfig(c); err != nil {
			fmt.Fprintln(stderr, "storage:", err)
			return exitError
		}
	}
	if *asJSON {
		return printJSON(stdout, stderr, storageConfigDoc{SchemaVersion: storage.SchemaVersion, Config: c})
	}
	fmt.Fprintf(stdout, "cleanup %v, retention %d days, session TMPDIR %v\n", c.Cleanup, c.RetentionDays, c.SessionTmpdir)
	return exitOK
}

func storagePurge(st *storage.Store, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("storage purge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	rec, err := st.Purge()
	if *asJSON {
		if c := printJSON(stdout, stderr, rec); c != exitOK {
			return c
		}
	} else {
		fmt.Fprintf(stdout, "purged %d item(s), %s\n", rec.Removed, humanBytes(rec.Bytes))
	}
	if err != nil {
		fmt.Fprintln(stderr, "storage:", err)
		return exitError
	}
	return exitOK
}

func (a *app) storageCollect(st *storage.Store, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("storage collect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	provider := fs.String("provider", "", "the coding tool (claude-code, codex, muse)")
	session := fs.String("session", "", "the tool's session id")
	var generation uint64
	fs.Func("generation", "run generation observed by the SessionEnd hook", func(value string) error {
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil || n == 0 || generation != 0 {
			return errors.New("provide one positive decimal generation")
		}
		generation = n
		return nil
	})
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *provider == "" || *session == "" {
		fmt.Fprintln(stderr, "openbox storage collect: --provider and --session are required")
		return exitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "openbox storage collect: unexpected positional arguments")
		return exitUsage
	}
	var res storage.CollectResult
	var err error
	if generation != 0 {
		res, err = st.CollectGeneration(*provider, *session, generation)
	} else {
		if code, stop := a.refuseInAgentSession("openbox storage collect"); stop {
			return code
		}
		fmt.Fprintln(stderr, "storage collect requires the observed run generation")
		return exitUsage
	}
	if err != nil {
		fmt.Fprintln(stderr, "storage:", err)
		if errors.Is(err, storage.ErrUnsupported) {
			return exitError
		}
	}
	if *asJSON {
		return printJSON(stdout, stderr, res)
	}
	for _, it := range res.Trashed {
		fmt.Fprintf(stdout, "trashed %s  %s\n", it.ID, it.OriginalPath)
	}
	for _, e := range res.Left {
		fmt.Fprintf(stdout, "left %s: %s\n", e.Path, e.Left)
	}
	if err != nil {
		return exitError
	}
	return exitOK
}
