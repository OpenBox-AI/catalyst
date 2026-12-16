package store

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestKeys_DeviceKeyCreated0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows access and key creation are covered by TestWindowsPrivateDirectory")
	}
	resetCurrent()
	if _, _, err := Fingerprint("secret", "x"); err != ErrNoDevice {
		t.Fatalf("Fingerprint before EnsureDevice: %v, want ErrNoDevice", err)
	}
	dir := filepath.Join(t.TempDir(), "safety")
	d, err := EnsureDevice(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := mode(t, filepath.Join(dir, "device.key")); m != 0o600 {
		t.Errorf("device.key mode %o, want 600", m)
	}
	if m := mode(t, dir); m != 0o700 {
		t.Errorf("safety dir mode %o, want 700", m)
	}
	again, err := EnsureDevice(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.KeyID() != d.KeyID() {
		t.Error("a second EnsureDevice made a new key")
	}
	if _, _, err := Fingerprint("secret", "x"); err != nil {
		t.Errorf("Fingerprint after EnsureDevice: %v", err)
	}
	// A loosened file is tightened back on load.
	if err := os.Chmod(filepath.Join(dir, "device.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureDevice(dir); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, filepath.Join(dir, "device.key")); m != 0o600 {
		t.Errorf("device.key mode %o after reload, want 600", m)
	}
}

func TestKeys_KeyIDIsSHA256Prefix(t *testing.T) {
	d, err := EnsureDevice(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, id, err := d.Key()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := NewDeviceForKey(key)
	if id != want.KeyID() || len(id) != 16 {
		t.Fatalf("key_id %q, want %q", id, want.KeyID())
	}
	key[0] ^= 0xFF
	if k2, _, _ := d.Key(); k2[0] == key[0] {
		t.Error("Key returned the internal slice")
	}
}

func TestKeys_ConcurrentCreateOneKey(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d, err := EnsureDevice(dir)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = d.KeyID()
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("racing creators produced different keys: %v", ids)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("safety dir holds %d entries after the race, want only device.key", len(entries))
	}
}

type fingerprintVectors struct {
	Vectors []struct {
		Key, KeyID, Kind, Match, Fingerprint, SessionRef, Source, RuleID, Locator, FindingID string
	} `json:"vectors"`
}

func loadVectors(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	// The fixture uses snake_case keys; map them onto the struct fields.
	raw = []byte(strings.NewReplacer(`"key_id"`, `"KeyID"`, `"session_ref"`, `"SessionRef"`, `"rule_id"`, `"RuleID"`,
		`"finding_id"`, `"FindingID"`, `"dedupe_key"`, `"DedupeKey"`, `"device_key"`, `"DeviceKey"`).Replace(string(raw)))
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

func TestKeys_FingerprintVectors(t *testing.T) {
	var fv fingerprintVectors
	loadVectors(t, "fingerprint-vectors.json", &fv)
	if len(fv.Vectors) == 0 {
		t.Fatal("no vectors")
	}
	for _, v := range fv.Vectors {
		key, err := hex.DecodeString(v.Key)
		if err != nil {
			t.Fatal(err)
		}
		d, err := NewDeviceForKey(key)
		if err != nil {
			t.Fatal(err)
		}
		fp, id := d.Fingerprint(v.Kind, v.Match)
		if id != v.KeyID || fp != v.Fingerprint {
			t.Errorf("%s|%s: fp %s key_id %s, want %s %s", v.Kind, v.Match, fp, id, v.Fingerprint, v.KeyID)
		}
	}
	// The process-wide path gives the same value once the key is on disk.
	v := fv.Vectors[0]
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "device.key"), []byte(v.Key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureDevice(dir); err != nil {
		t.Fatal(err)
	}
	if fp, id, err := Fingerprint(v.Kind, "  "+strings.ToUpper(v.Match)+" "); err != nil || fp != v.Fingerprint || id != v.KeyID {
		t.Errorf("Fingerprint(trimmed, upper-cased) = %s %s %v", fp, id, err)
	}
}

func TestFindings_DedupeKeyAndFindingIDVectors(t *testing.T) {
	var fv fingerprintVectors
	loadVectors(t, "fingerprint-vectors.json", &fv)
	for _, v := range fv.Vectors {
		if got := FindingID(v.SessionRef, v.Source, v.RuleID, v.Fingerprint, v.Locator); got != v.FindingID {
			t.Errorf("FindingID %s, want %s", got, v.FindingID)
		}
	}
	var sv struct {
		Vectors []struct {
			SessionRef, RuleID, Fingerprint, DedupeKey, Source, Locator, FindingID, File string
		} `json:"vectors"`
	}
	loadVectors(t, "session-ref-vectors.json", &sv)
	if len(sv.Vectors) == 0 {
		t.Fatal("no session-ref vectors")
	}
	for _, v := range sv.Vectors {
		if got := DedupeKey(v.SessionRef, v.RuleID, v.Fingerprint); got != v.DedupeKey {
			t.Errorf("DedupeKey %s, want %s", got, v.DedupeKey)
		}
		if got := FindingID(v.SessionRef, v.Source, v.RuleID, v.Fingerprint, v.Locator); got != v.FindingID {
			t.Errorf("FindingID %s, want %s", got, v.FindingID)
		}
		if got := "findings/" + filepath.Base(FindingsFile("/x", v.SessionRef)); got != v.File {
			t.Errorf("file %s, want %s", got, v.File)
		}
	}
}

// record builds a valid record for tests.
func record(ref, rule, fp, reqID string) Record {
	return Record{
		V: RecordVersion, TS: time.Now().UTC(), SessionRef: ref, Provider: "claude-code", RequestID: reqID,
		DedupeKey: DedupeKey(ref, rule, fp),
		Safety: map[string]any{
			"finding_id": FindingID(ref, "scanner", rule, fp, reqID), "rule_id": rule, "corpus_version": "atr-v4.2.4",
			"category": "tool-poisoning", "severity": "high", "checkpoint": "tool_result", "mode": "monitor",
			"outcome": "watched", "truncated": false, "source": "scanner", "fingerprint": fp, "key_id": "630dcd2966c43366",
		},
	}
}

var fp1 = strings.Repeat("a", 64)

func TestFindings_SessionRefMatchesFile(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"../x", "a/b", "", ".."} {
		if err := Append(dir, bad, record("ok", "ATR-2026-00714", fp1, "0123456789abcdef")); err == nil {
			t.Errorf("Append accepted session_ref %q", bad)
		}
	}
	if err := Append(dir, "sess-a", record("sess-b", "ATR-2026-00714", fp1, "0123456789abcdef")); err == nil {
		t.Error("Append wrote a record into another session's file")
	}
	if err := Append(dir, "sess-a", record("sess-a", "ATR-2026-00714", fp1, "0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, FindingsFile(dir, "sess-a")); runtime.GOOS != "windows" && m != 0o600 {
		t.Errorf("findings file mode %o", m)
	}
	// A forged line naming another session is not read from this file.
	forged, _ := json.Marshal(record("sess-b", "ATR-2026-00714", fp1, "0123456789abcdef"))
	f, _ := os.OpenFile(FindingsFile(dir, "sess-a"), os.O_APPEND|os.O_WRONLY, 0)
	f.Write(append(forged, '\n'))
	f.Close()
	recs, err := ReadAll(dir, time.Time{})
	if err != nil || len(recs) != 1 || recs[0].SessionRef != "sess-a" {
		t.Fatalf("ReadAll = %d records, %v", len(recs), err)
	}
}

func TestFindings_SessionRefNeverProviderPrefixed(t *testing.T) {
	dir := t.TempDir()
	if err := Append(dir, "claude-code:5f0c1e2a", record("claude-code:5f0c1e2a", "ATR-2026-00714", fp1, "0123456789abcdef")); err == nil {
		t.Fatal("a provider-prefixed session_ref was accepted")
	}
	if ValidSessionRef("codex:abc") || !ValidSessionRef("conv-1a2b3c4d5e6f7081") || !ValidSessionRef("5f0c1e2a-7b3d-4c8e-9a1f-2d6b8e0c4a71") {
		t.Error("ValidSessionRef disagrees with the canonical form")
	}
}

func TestFindings_DrainTryLockSkipsWhenHeld(t *testing.T) {
	dir := t.TempDir()
	if err := Append(dir, "s1", record("s1", "ATR-2026-00714", fp1, "0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	l := flock.New(lockPath(FindingsFile(dir, "s1")))
	if ok, err := l.TryLock(); !ok || err != nil {
		t.Fatalf("lock: %v", err)
	}
	start := time.Now()
	n, skipped, err := Drain(dir, "s1", func(Record) error { t.Error("emitted while the lock was held"); return nil })
	if err != nil || !skipped || n != 0 {
		t.Fatalf("Drain = %d %t %v, want skipped", n, skipped, err)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Errorf("Drain waited %v on a held lock", time.Since(start))
	}
	l.Unlock()
	n, skipped, err = Drain(dir, "s1", func(Record) error { return nil })
	if err != nil || skipped || n != 1 {
		t.Fatalf("Drain after unlock = %d %t %v", n, skipped, err)
	}
	if n, _, _ := Drain(dir, "s1", func(Record) error { return nil }); n != 0 {
		t.Errorf("a second drain re-emitted %d", n)
	}
}

func TestFindings_DrainEmitsOnceAcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	const records = 40
	var want []string
	for i := 0; i < records; i++ {
		fp := fmt.Sprintf("%064x", i+1)
		rec := record("shared", "ATR-2026-00714", fp, fmt.Sprintf("%016x", i))
		// The hook and the scanner both recorded each finding.
		if err := AppendAll(dir, "shared", []Record{rec}); err != nil {
			t.Fatal(err)
		}
		dup := rec
		dup.RequestID = fmt.Sprintf("%016x", i+1000)
		if err := Append(dir, "shared", dup); err != nil {
			t.Fatal(err)
		}
		want = append(want, rec.DedupeKey)
	}
	out := filepath.Join(t.TempDir(), "emitted.txt")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var cmds []*exec.Cmd
	for i := 0; i < 2; i++ {
		cmd := exec.Command(exe, "-test.run=^$")
		cmd.Env = append(os.Environ(), childDrainEnv+"="+dir+"|shared|"+out)
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	for _, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatalf("child drain: %v", err)
		}
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(string(raw))
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("emitted %d keys across two processes, want each of %d once", len(got), len(want))
	}
}

// One record out of shape costs only itself: the rest of its batch is
// written, and the error names what was skipped.
func TestFindings_AppendAllKeepsValidRecordsOfABatch(t *testing.T) {
	dir := t.TempDir()
	good1 := record("sess-a", "ATR-2026-00714", fp1, "0123456789abcdef")
	bad := record("sess-a", "secret_in_tool_call/1password-secret-key", strings.Repeat("b", 64), "0123456789abcdee")
	other := record("sess-b", "ATR-2026-00714", strings.Repeat("c", 64), "0123456789abcded")
	good2 := record("sess-a", "secret_in_tool_call/onepassword-secret-key", strings.Repeat("d", 64), "0123456789abcdec")
	err := AppendAll(dir, "sess-a", []Record{good1, bad, other, good2})
	if err == nil || !strings.Contains(err.Error(), "rule_id") || !strings.Contains(err.Error(), "sess-b") {
		t.Fatalf("AppendAll = %v, want an error naming the bad rule id and the foreign session", err)
	}
	recs, rerr := ReadAll(dir, time.Time{})
	if rerr != nil {
		t.Fatal(rerr)
	}
	var rules []string
	for _, r := range recs {
		rules = append(rules, r.Safety["rule_id"].(string))
	}
	sort.Strings(rules)
	if strings.Join(rules, ",") != "ATR-2026-00714,secret_in_tool_call/onepassword-secret-key" {
		t.Fatalf("written rules = %v, want the two valid records", rules)
	}
}

// The renamed 1Password detectors fit the rule id shape; the gitleaks ids
// they come from do not.
func TestRecord_OnePasswordRuleIDShape(t *testing.T) {
	for id, ok := range map[string]bool{
		"secret_in_prompt/onepassword-secret-key":               true,
		"secret_in_tool_call/onepassword-service-account-token": true,
		"secret_in_prompt/1password-secret-key":                 false,
	} {
		r := record("sess-a", id, fp1, "0123456789abcdef")
		if got := r.Validate() == nil; got != ok {
			t.Errorf("Validate(%s) ok = %v, want %v", id, got, ok)
		}
	}
}

// A hook's drain carries the scanner's and the proxy's findings in its
// session file with its own, once per enrollment, and never another
// enrollment's.
func TestFindings_DrainHookCarriesHooklessOrigins(t *testing.T) {
	dir := t.TempDir()
	own, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mk := func(origin, fp, req string) Record {
		r := record("sess-a", "ATR-2026-00714", fp, req)
		r.Origin = origin
		return r
	}
	recs := []Record{
		mk(own, strings.Repeat("1", 64), "0000000000000001"),
		mk(OriginScanner, strings.Repeat("2", 64), "0000000000000002"),
		mk(OriginProxy, strings.Repeat("3", 64), "0000000000000003"),
		mk(other, strings.Repeat("4", 64), "0000000000000004"),
		mk("", strings.Repeat("5", 64), "0000000000000005"),
	}
	if err := AppendAll(dir, "sess-a", recs); err != nil {
		t.Fatal(err)
	}
	var got []string
	n, _, err := DrainHook(dir, "sess-a", own, func(r Record) error { got = append(got, r.Origin); return nil })
	if err != nil || n != 3 {
		t.Fatalf("DrainHook = %d %v (%v), want own, scanner and proxy", n, err, got)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != own+",proxy,scanner" {
		t.Fatalf("drained origins %v", got)
	}
	if n, _, _ := DrainHook(dir, "sess-a", own, func(Record) error { return nil }); n != 0 {
		t.Fatalf("a second drain re-emitted %d", n)
	}
	// Another enrollment emits the hookless findings under its own cursor.
	if n, _, _ := DrainHook(dir, "sess-a", other, func(Record) error { return nil }); n != 3 {
		t.Fatalf("the other enrollment drained %d, want its own plus scanner and proxy", n)
	}
	// The origin-less drain keeps reading only origin-less records.
	if n, _, _ := Drain(dir, "sess-a", func(Record) error { return nil }); n != 1 {
		t.Fatalf("Drain emitted %d, want only the origin-less record", n)
	}
}

func TestRecord_OriginShape(t *testing.T) {
	for origin, ok := range map[string]bool{"": true, OriginScanner: true, OriginProxy: true,
		strings.Repeat("a", 64): true, "hook": false, "SCANNER": false} {
		r := record("sess-a", "ATR-2026-00714", fp1, "0123456789abcdef")
		r.Origin = origin
		if got := r.Validate() == nil; got != ok {
			t.Errorf("origin %q valid = %v, want %v", origin, got, ok)
		}
	}
}

// AppendUnique records a finding once per dedupe key, whichever writer saw
// it first; AppendAll keeps every request's copy.
func TestFindings_AppendUniqueOncePerDedupeKey(t *testing.T) {
	dir := t.TempDir()
	hook := record("sess-a", "secret_in_tool_result", fp1, "0123456789abcdef")
	relay := record("sess-a", "secret_in_tool_result", fp1, "0123456789abcdee")
	if err := AppendUnique(dir, "sess-a", []Record{hook}); err != nil {
		t.Fatal(err)
	}
	other := record("sess-a", "secret_in_tool_result", strings.Repeat("e", 64), "0123456789abcdee")
	if n, err := AppendUniqueCount(dir, "sess-a", []Record{relay, other, other}); err != nil || n != 1 {
		t.Fatalf("actual appends = %d, %v, want 1", n, err)
	}
	recs, err := ReadAll(dir, time.Time{})
	if err != nil || len(recs) != 2 || recs[0].RequestID != hook.RequestID || recs[1].DedupeKey != other.DedupeKey {
		t.Fatalf("ReadAll = %+v, %v; want the first copy and the other finding", recs, err)
	}
	if err := AppendAll(dir, "sess-a", []Record{relay}); err != nil {
		t.Fatal(err)
	}
	if recs, _ := ReadAll(dir, time.Time{}); len(recs) != 3 {
		t.Fatalf("AppendAll dropped a repeat: %d records", len(recs))
	}
}
