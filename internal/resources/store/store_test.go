//go:build darwin || linux

package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

func TestMigrateFromVersion1(t *testing.T) {
	dir := t.TempDir()
	old := `{"leases":{"a":{"id":"a","session":"s","kind":"cluster"}},"learned_mb":{"cluster":0.4,"cargo-build":2048},
	         "resources":{"kind:x":{"id":"kind:x","orphan_since":"2026-01-01T00:00:00Z"}}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	st, notes := LoadState(dir, now)
	if st.Version != model.StateVersion || len(notes) != 3 {
		t.Fatalf("version %d, notes %v", st.Version, notes)
	}
	if !st.Leases["a"].LastUsed.Equal(now) || st.Leases["a"].Evidence == "" {
		t.Error("v1 lease not migrated")
	}
	if _, ok := st.Learned["cluster"]; ok || st.Learned["cargo-build"] != 2048 {
		t.Errorf("learned not cleaned: %v", st.Learned)
	}
	if st.Resources["kind:x"].OrphanSince != nil {
		t.Error("orphan clock survived a restart")
	}
	if st.Approvals == nil || st.Touches == nil {
		t.Error("maps not initialised")
	}
}

func TestBadStateIsKeptAside(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "state.json"), []byte("{not json"), 0o600)
	st, notes := LoadState(dir, time.Now())
	if st.Leases == nil || len(notes) != 1 || !strings.Contains(notes[0], "did not parse") {
		t.Fatalf("notes %v", notes)
	}
	m, _ := filepath.Glob(filepath.Join(dir, "state.json.invalid-*"))
	if len(m) != 1 {
		t.Fatal("the unreadable state was not kept aside")
	}
}

func TestSaverDebouncesAndFlushesOnClose(t *testing.T) {
	dir := t.TempDir()
	s := NewSaver(dir, time.Hour, nil) // never ticks during the test
	s.Queue([]byte(`{"version":1}`))
	s.Queue([]byte(`{"version":2}`))
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err == nil {
		t.Fatal("written before the interval")
	}
	s.Close()
	b, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	if string(b) != `{"version":2}` {
		t.Fatalf("got %q, want the latest queued state", b)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ".state.json.tmp-*")); len(m) != 0 {
		t.Fatal("temp file left behind")
	}
}

func TestConfigFirstRunIsScaledAndBadConfigKept(t *testing.T) {
	dir := t.TempDir()
	cfg, _ := LoadConfig(dir, 64*1024)
	if cfg.HeadroomGB != 3 {
		t.Errorf("64 GB headroom = %v, want 3", cfg.HeadroomGB)
	}
	// Later loads keep what the file says, even on a different machine size.
	cfg2, _ := LoadConfig(dir, 8*1024)
	if cfg2.HeadroomGB != 3 {
		t.Errorf("config re-scaled on load: %v", cfg2.HeadroomGB)
	}
	_ = os.WriteFile(filepath.Join(dir, "config.json"), []byte("{oops"), 0o644)
	_, notes := LoadConfig(dir, 16*1024)
	if len(notes) != 1 {
		t.Fatalf("bad config not reported: %v", notes)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "config.json.invalid-*")); len(m) != 1 {
		t.Fatal("bad config not kept aside")
	}
}

func TestRotatingFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "events.log")
	r := NewRotatingFile(p, 100, 2)
	for i := 0; i < 30; i++ {
		_, _ = r.Write([]byte("0123456789\n"))
	}
	r.Close()
	for _, f := range []string{p, p + ".1", p + ".2"} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s missing", f)
		}
	}
	if _, err := os.Stat(p + ".3"); err == nil {
		t.Error("kept more files than asked")
	}
	if fi, _ := os.Stat(p); fi.Size() > 100 {
		t.Errorf("current file is %d bytes, over the limit", fi.Size())
	}
}

// A file written before only safe variables were kept loses the rest when it is loaded.
func TestLoadDropsStoredCredentials(t *testing.T) {
	dir := t.TempDir()
	env := `["DATABASE_URL=postgres://a:SYNTH@db/x","DB_PASS=SYNTH","STRIPE_KEY=SYNTH","ENCRYPTION_KEY=SYNTH","GH_PAT=SYNTH","MYSQL_PWD=SYNTH","PATH=/bin"]`
	res := `{"id":"srv:1","detail":"node s.js --password SYNTH","restart_argv":["node","s.js"],"restart_env":` + env + `}`
	old := `{"version":3,"resources":{"srv:1":` + res + `},"stopped":[{"resource":` + res + `},{"resource":{"id":"srv:2","detail":"node s.js --db postgres://app:SYNTH","restart_argv":["node","--password=SYNTH"]}}],
		"leases":{"a":{"id":"a","cmd":"DB_PASS=SYNTH npm run build","purpose":"auto: DB_PASS=SYNTH npm run build"}},
		"leftovers":{"9":{"pid":9,"argv":["x"],"env":` + env + `}}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := LoadState(dir, time.Now())
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "SYNTH") {
		t.Fatalf("a stored credential is still there: %s", b)
	}
	r := st.Stopped[0].Resource
	if len(r.RestartArgv) != 2 || strings.Join(r.RestartEnv, " ") != "PATH=/bin" || len(r.RestartWithout) != 6 || len(st.Leftovers["9"].Without) != 6 {
		t.Fatalf("a restart lost what it needs: %+v", r)
	}
}

// Logs written before commands were stored without secrets lose the commands, once.
func TestLoadCleansCommandsFromLogs(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "resources")
	if err := os.MkdirAll(filepath.Join(dir, "receipts"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	grant := "2026-12-30 10:00:00 GRANT a compose 2.0 GB to s (claude): auto: DB_PASSWORD=SYNTH docker compose up -d\n"
	files := []string{filepath.Join(dir, "events.log"), filepath.Join(dir, "events.log.1"), filepath.Join(home, "resources.log"), filepath.Join(dir, "receipts", "p.txt")}
	write(files[0], grant+"2026-12-30 10:00:01 HEAVY session s grew; recorded as lease b (last command: cat > .env <<EOF\n# 2026-12-30 prod\nPASS=SYNTH\n\nEOF)\n2026-12-30 10:00:02 RUNAWAY stopped ./load.sh --password SYNTH of s\n2026-12-30 10:00:02 OVERRIDE from Terminal: allow one run of ./load.sh SYNTH\n2026-12-30 10:00:02 GRANT c heavy 1.0 GB to s (claude): my tests\n")
	write(files[1], grant)
	write(files[2], `time=x level=INFO msg="GRANT a (claude): auto: DB_PASSWORD=SYNTH docker" event=GRANT`+"\n"+`time=x level=INFO msg="RUNAWAY stopped ./load.sh --password \"SYNTH\" of s" event=RUNAWAY`+"\n")
	write(files[3], "2026-12-30 10:00  compose  asked 2.0 GB  used 1.0 GB  next time ask 1.2 GB  DB_PASSWORD=SYNTH docker compose up -d\n")
	write(filepath.Join(dir, "state.json"), `{"version":3,"leases":{"a":{"id":"a","kind":"compose","cmd":"x SYNTH","purpose":"auto: x SYNTH"},"b":{"id":"b","purpose":"my tests"}},"incidents":[{"id":"i","command":"./load.sh --password SYNTH"}],"waiters":[{"kind":"compose","cmd":"x SYNTH","purpose":"auto: x SYNTH"}]}`)
	// A file that can't be cleaned is tried again at the next start.
	blocked := filepath.Join(dir, "receipts", "blocked.txt")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if st, notes := LoadState(dir, time.Now()); len(st.UncleanedLogs) != 1 || !strings.Contains(strings.Join(notes, "\n"), "blocked.txt") {
		t.Errorf("after a failure: %q, notes %q", st.UncleanedLogs, notes)
	} else if b, err := json.Marshal(st); err != nil {
		t.Fatal(err)
	} else {
		write(filepath.Join(dir, "state.json"), string(b))
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	write(blocked, "2026-12-30 10:00  compose  asked 2.0 GB  used 1.0 GB  next time ask 1.2 GB  x SYNTH\n")
	files = append(files, blocked)
	st, _ := LoadState(dir, time.Now())
	if b, _ := json.Marshal(st); len(st.UncleanedLogs) != 0 || st.Version != model.StateVersion || strings.Contains(string(b), "SYNTH") || st.Leases["b"].Purpose != "my tests" {
		t.Errorf("a stored command is still there: %s", b)
	}
	for _, p := range files {
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), "SYNTH") || !strings.Contains(string(b), "[command removed]") {
			t.Errorf("%s still has a command: %s", p, b)
		}
	}
	if b, _ := os.ReadFile(files[0]); !strings.Contains(string(b), ": my tests\n") {
		t.Errorf("a stated purpose was lost: %s", b)
	}
	write(filepath.Join(dir, "state.json"), `{"version":4}`)
	write(files[0], grant)
	LoadState(dir, time.Now())
	if b, _ := os.ReadFile(files[0]); string(b) != grant {
		t.Error("a current log was changed")
	}
}
