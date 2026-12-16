package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// This opt-in drill uses the daemon's normal signal shutdown and a separate
// crash run. Both executables receive a fresh environment and disposable homes.
func TestPackagedTelemetry(t *testing.T) {
	old, next := os.Getenv("OPENBOX_DRILL_PREVIOUS"), os.Getenv("OPENBOX_DRILL_CANDIDATE")
	if old == "" || next == "" {
		t.Skip("set OPENBOX_DRILL_PREVIOUS and OPENBOX_DRILL_CANDIDATE to absolute CLI paths")
	}
	if !filepath.IsAbs(old) || !filepath.IsAbs(next) {
		t.Fatal("CLI paths must be absolute")
	}
	w := newDocCacheWorld(t, time.Now().UTC())
	command := func(ctx context.Context, home, bin string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "OPENBOX_HOME=" + home, "OPENBOX_CONFIG=" + filepath.Join(home, "dev.json"), "OPENBOX_TRACE_DIR=" + filepath.Join(home, "trace"), "XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "CLAUDE_CONFIG_DIR=" + filepath.Join(home, "claude"), "CODEX_HOME=" + filepath.Join(home, "codex"), "TZ=UTC", "PATH=" + filepath.Join(home, "bin")}
		cmd.Env = append(cmd.Env, "TMPDIR="+home, "TEMP="+home, "TMP="+home)
		if runtime.GOOS == "windows" {
			cmd.Env = append(cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"), "USERPROFILE="+home, "APPDATA="+filepath.Join(home, "config"), "LOCALAPPDATA="+filepath.Join(home, "local"))
		}
		return cmd
	}
	cli := func(home, bin, input string, args ...string) any {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c := command(ctx, home, bin, args...)
		c.Stdin = strings.NewReader(input)
		b, err := c.Output()
		if err != nil {
			t.Fatalf("%v: %v, stdout=%s", args, err, b)
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	start := func(home, bin string) (int, func(bool)) {
		t.Helper()
		cmd := command(context.Background(), home, bin, "telemetry", "--addr", "127.0.0.1:0", "--shutdown-grace", "1s")
		logFile, err := os.CreateTemp(home, "daemon-*.log")
		if err != nil {
			t.Fatal(err)
		}
		defer logFile.Close()
		cmd.Stderr = logFile
		cmd.Stdout = logFile
		prepareDrillDaemon(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		stopped := false
		stop := func(crash bool) {
			t.Helper()
			if stopped {
				return
			}
			stopped = true
			if crash {
				_ = cmd.Process.Kill()
			} else {
				if err := stopDrillDaemon(cmd); err != nil {
					t.Errorf("signal daemon shutdown: %v", err)
					_ = cmd.Process.Kill()
				}
			}
			select {
			case err := <-done:
				if !crash && err != nil {
					b, _ := os.ReadFile(logFile.Name())
					t.Errorf("daemon shutdown: %v: %s", err, b)
				}
			case <-time.After(8 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				t.Error("daemon timed out on shutdown")
			}
		}
		t.Cleanup(func() { stop(true) })
		return cmd.Process.Pid, stop
	}
	open := func(home string) *sql.DB {
		t.Helper()
		path := filepath.ToSlash(readindex.Path(home))
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_pragma=busy_timeout(1000)"}
		db, err := sql.Open("sqlite", uri.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	wait := func(desc string, predicate func() bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !predicate() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", desc)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	beat := func(db *sql.DB) int64 {
		var n int64
		_ = db.QueryRow("SELECT value FROM meta WHERE key='ingest_heartbeat_at'").Scan(&n)
		return n
	}
	units := func(db *sql.DB) int {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM finops_units").Scan(&n); err != nil {
			return -1
		}
		return n
	}
	docsReady := func(db *sql.DB, existing bool) bool {
		keys := make([]string, 0, 8)
		for _, spec := range sessionListDocs {
			keys = append(keys, docKey(spec.args...))
		}
		if existing {
			for _, ref := range w.refs {
				keys = append(keys, docKey("timeline", "--session-ref", ref, "--from-end"))
			}
			keys = append(keys, docKey("finops", "summary", "--query-stdin", canonicalJSON(t, w.finopsQuery())))
		}
		for _, key := range keys {
			var n int
			if err := db.QueryRow("SELECT count(*) FROM v1_doc WHERE key=?", key).Scan(&n); err != nil || n != 1 {
				return false
			}
		}
		return true
	}
	type usage struct {
		Disk int64 `json:"disk_bytes"`
		Peak int64 `json:"peak_bytes"`
	}
	sample := func(pid int) usage {
		t.Helper()
		var u usage
		if p := os.Getenv("OPENBOX_WRITE_SAMPLE"); p != "" {
			b, err := exec.Command(p, strconv.Itoa(pid)).Output()
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &u); err != nil {
				t.Fatal(err)
			}
		}
		return u
	}
	var token string
	snapshot := func(bin string) []any {
		t.Helper()
		args := []string{"timeline", "--json", "--no-ingest", "--session-ref", w.refs[0]}
		if token != "" {
			check := cli(w.home, bin, "", append(args, "--check-snapshot", token)...).(map[string]any)
			if check["valid"] != true || check["has_new_evidence"] != false {
				t.Fatalf("invalid or superseded snapshot: %v", check)
			}
			args = append(args, "--snapshot", token)
		}
		timeline := cli(w.home, bin, "", append(args, "--from-end")...).(map[string]any)
		token = timeline["snapshot"].(string)
		return []any{cli(w.home, bin, w.finopsQuery(), "finops", "summary", "--json", "--query-stdin", "--no-worker"),
			cli(w.home, bin, "", "session", "list", "--json", "--no-ingest", "--as-of", w.now.Truncate(time.Second).Format(time.RFC3339)), timeline}
	}

	// A new home has no store. The first real candidate tick must create it.
	fresh := t.TempDir()
	_, stop := start(fresh, next)
	freshDB := open(fresh)
	wait("fresh daemon heartbeat", func() bool { return beat(freshDB) > 0 && docsReady(freshDB, false) })
	stop(false)
	freshSummary := cli(fresh, next, "{}", "finops", "summary", "--json", "--query-stdin", "--no-worker")
	if !reflect.DeepEqual(freshSummary, cli(fresh, old, "{}", "finops", "summary", "--json", "--query-stdin", "--no-worker")) {
		t.Fatal("previous reader disagrees on fresh accounting")
	}

	store, err := finops.Open(w.home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	record := func(id, provider string) {
		t.Helper()
		st, err := store.Status()
		if err != nil {
			t.Fatal(err)
		}
		err = store.Record(finops.Observation{ID: id, Epoch: st.Epoch, Provider: provider, Project: "doc-project", SessionID: "doc-session", SourceID: "native", CanonicalID: id, Lane: "otel", Granularity: "call", Model: "unpriced-test-model", Purpose: "coding", SourceTime: w.now, ObservedAt: w.now, Raw: finops.Tokens{Total: finops.Ptr(2)}, Evidence: "synthetic"})
		if err != nil {
			t.Fatal(err)
		}
	}
	record("baseline", "codex")
	db := open(w.home)
	_, stop = start(w.home, old)
	wait("baseline daemon projection", func() bool { return beat(db) > 0 && units(db) == 2 && docsReady(db, true) })
	stop(false)
	before := snapshot(old)
	prevBeat := beat(db)
	pid, stop := start(w.home, next)
	wait("upgraded daemon heartbeat", func() bool { return beat(db) > prevBeat && docsReady(db, true) })
	if !reflect.DeepEqual(before, snapshot(next)) {
		t.Fatal("candidate upgrade changed public summary, session list or timeline")
	}

	// Hold a reader across the writer commit. It sees its old complete view
	// while another reader on the pool sees all three units.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow("SELECT count(*) FROM finops_units").Scan(&n); err != nil || n != 2 {
		t.Fatalf("pinned units %d: %v", n, err)
	}
	startUsage := sample(pid)
	at := time.Now()
	record("addition", "muse")
	wait("independent append", func() bool { return units(db) == 3 })
	elapsed := time.Since(at)
	endUsage := sample(pid)
	if err := tx.QueryRow("SELECT count(*) FROM finops_units").Scan(&n); err != nil || n != 2 {
		t.Fatalf("pinned reader saw %d: %v", n, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	t.Logf("candidate append accepted=1 visibility=%s physical_bytes=%d lifetime_peak_bytes=%d sampler=%t", elapsed, endUsage.Disk-startUsage.Disk, endUsage.Peak, os.Getenv("OPENBOX_WRITE_SAMPLE") != "")

	// An injected error at publication leaves an accepted event outstanding.
	// Require two daemon passes with this fault active, then crash and recover.
	if _, err := db.Exec("CREATE TRIGGER interrupt_publish BEFORE INSERT ON finops_meta BEGIN SELECT RAISE(ABORT,'drill interruption'); END"); err != nil {
		t.Fatal(err)
	}
	w.usage(t, store, "restart")
	for i := 0; i < 2; i++ {
		prev := beat(db)
		wait("faulted daemon tick", func() bool { return beat(db) > prev })
	}
	if n := units(db); n != 3 {
		t.Fatalf("interrupted projection published %d units", n)
	}
	stop(true)
	if _, err := db.Exec("DROP TRIGGER interrupt_publish"); err != nil {
		t.Fatal(err)
	}
	_, stop = start(w.home, next)
	wait("restarted candidate", func() bool { return units(db) == 4 && docsReady(db, true) })
	var providers int
	if err := db.QueryRow("SELECT COUNT(DISTINCT provider) FROM finops_units").Scan(&providers); err != nil || providers != 3 {
		t.Fatalf("mixed provider count=%d: %v", providers, err)
	}
	final := snapshot(next)
	stop(false)
	if !reflect.DeepEqual(final, snapshot(old)) {
		t.Fatal("previous CLI rollback differs from candidate")
	}
	if err := store.Rebuild(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(final, snapshot(old)) {
		t.Fatal("previous CLI disagrees after rebuilding derived rows")
	}
}
