// Package lmstrace records the local inference timeline in a bounded, locked journal.
package lmstrace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const (
	ConfigName     = "lms-trace.json"
	MaxFileBytes   = 4 << 20
	MaxFiles       = 4
	MaxDetailBytes = 64 << 10
)

type Config struct {
	Enabled   bool   `json:"enabled"`
	Directory string `json:"directory"`
}

func ConfigPath() (string, error) {
	home, err := devconfig.Home()
	return filepath.Join(home, ConfigName), err
}

func Load() Config {
	path, err := ConfigPath()
	if err != nil {
		return Config{}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}
	}
	var c Config
	if json.Unmarshal(b, &c) != nil || !filepath.IsAbs(c.Directory) {
		return Config{}
	}
	return c
}

func Enabled() bool { return Load().Enabled }

var redactor = sync.OnceValue(decision.NewRedactor)

// SafeDetail redacts strings before bounding the serialized object. The hash
// identifies the redacted body, never an unredacted credential.
func SafeDetail(v any) map[string]any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return map[string]any{"unavailable": "cannot encode detail"}
	}
	var value any
	if json.Unmarshal(b, &value) != nil {
		return nil
	}
	value = redact(value)
	b, _ = json.Marshal(value)
	if len(b) > MaxDetailBytes {
		sum := sha256.Sum256(b)
		head := b[:16<<10]
		for !utf8.Valid(head) {
			head = head[:len(head)-1]
		}
		return map[string]any{"truncated": true, "bytes": len(b), "sha256": hex.EncodeToString(sum[:]), "head": string(head)}
	}
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return map[string]any{"value": value}
}

func redact(v any) any {
	switch x := v.(type) {
	case string:
		s, _, _ := redactor().RedactText(x)
		return s
	case []any:
		for i := range x {
			x[i] = redact(x[i])
		}
	case map[string]any:
		for k, val := range x {
			x[k] = redact(val)
		}
	}
	return v
}

// Emit is observational: a full disk or invalid config cannot change a
// governance decision. Contention is bounded to 50 ms, never a model retry.
func Emit(r trace.Record) {
	c := Load()
	if !c.Enabled {
		return
	}
	r.TS, r.PID, r.Proc = time.Now().UTC(), os.Getpid(), "lms-client"
	r.Lane = "local_model"
	// A summary may carry model text (the goal an extraction set).
	r.Summary, _, _ = redactor().RedactText(r.Summary)
	if len(r.Summary) > MaxSummaryBytes {
		r.Summary = strings.ToValidUTF8(r.Summary[:MaxSummaryBytes], "") + "…"
	}
	r.Detail = SafeDetail(r.Detail)
	if r.Err != "" {
		r.Err, _, _ = redactor().RedactText(r.Err)
	}
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	_ = appendRecord(c.Directory, append(b, '\n'), r.TS, devconfig.RetentionWindow())
}

// Timeline writes r to the local trace every process writes (internal/trace),
// which is always on and which `openbox trace` and the app's Timeline read:
// the goal changes, drift reminders, re-tells and end-of-run reviews the
// developer follows there. It is not written to the opt-in journal as well,
// so a reader of both never sees it twice. Its Summary is redacted and
// bounded here (the trace redacts only Detail and Err) and must carry no
// prompt, goal or message text unless trace.ContentKept; content in Detail
// goes through trace.Body, which keeps it by size only while content
// capture is off.
func Timeline(r trace.Record) {
	r.Summary, _, _ = redactor().RedactText(r.Summary)
	if len(r.Summary) > MaxSummaryBytes {
		r.Summary = strings.ToValidUTF8(r.Summary[:MaxSummaryBytes], "") + "…"
	}
	trace.Emit(r)
}

// MaxSummaryBytes bounds a record's Summary.
const MaxSummaryBytes = 512

// appendRecord appends line to the journal under dir, first removing every
// file older than the retain window and then the oldest beyond MaxFiles.
func appendRecord(dir string, line []byte, now time.Time, retain time.Duration) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(dir, ".write.lock"))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	ok, err := lock.TryLockContext(ctx, time.Millisecond)
	if err != nil || !ok {
		return err
	}
	defer lock.Close()
	names, err := filepath.Glob(filepath.Join(dir, "trace-*.jsonl"))
	if err != nil {
		return err
	}
	oldest := now.Add(-retain)
	var kept []string
	for _, name := range names {
		fi, err := os.Lstat(name)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if fileStarted(name, fi.ModTime()).Before(oldest) || fi.ModTime().Before(oldest) {
			_ = os.Remove(name)
			continue
		}
		kept = append(kept, name)
	}
	sort.Strings(kept)
	name := ""
	if len(kept) > 0 {
		last := kept[len(kept)-1]
		if fi, err := os.Stat(last); err == nil && fi.Size()+int64(len(line)) <= MaxFileBytes && fileStarted(last, fi.ModTime()).UTC().Format("2006-01-02") == now.UTC().Format("2006-01-02") {
			name = last
		}
	}
	if name == "" {
		name = filepath.Join(dir, fmt.Sprintf("trace-%020d-%06d.jsonl", now.UnixNano(), os.Getpid()))
		kept = append(kept, name)
	}
	for len(kept) > MaxFiles {
		_ = os.Remove(kept[0])
		kept = kept[1:]
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	_, err = f.Write(line)
	return err
}

func fileStarted(path string, fallback time.Time) time.Time {
	parts := strings.Split(filepath.Base(path), "-")
	if len(parts) >= 2 {
		if ns, err := strconv.ParseInt(parts[1], 10, 64); err == nil && len(parts[1]) == 20 {
			return time.Unix(0, ns)
		}
	}
	return fallback
}

func IsRecord(r trace.Record) bool {
	return strings.HasPrefix(r.Stage, "lms.") || (r.Stage == trace.StageGateVerdict && r.Detail["source"] == "local_constraints")
}
