package decision

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/gofrs/flock"
)

// This journal is deliberately outside the findings directory. Core only
// receives the original, versioned safety records.
const (
	FileName   = "decisions.jsonl"
	maxLine    = 64 << 10
	maxJournal = 4 << 20
	maxAge     = 7 * 24 * time.Hour
)

type Record struct {
	At            time.Time `json:"at"`
	ID            string    `json:"id"`
	EngineVersion string    `json:"engine_version"`
	Input
	Verdict
	Truncated bool `json:"truncated,omitempty"`
}

func digest(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func NewRecord(in Input, v Verdict) Record {
	return Record{At: time.Now().UTC(), ID: rand.Text(), EngineVersion: EngineVersion, Input: in, Verdict: v}
}

func Write(dir string, in Input, v Verdict) error { return WriteRecord(dir, NewRecord(in, v)) }

var evidenceRef = regexp.MustCompile(`^[a-f0-9]{16,64}$`)

// Validate excludes free text and unknown evidence formats from the local
// log. Replay must select the same row and action before serialization.
func (r Record) Validate() error {
	bad := errors.New("invalid local security decision")
	if (r.Jev != "" && !r.Jev.valid()) || r.At.IsZero() || r.EngineVersion != EngineVersion || r.Lane == "" || r.ID == "" || r.Verdict != Evaluate(r.Input) {
		return bad
	}
	labels := func(keys ...string) bool {
		for _, k := range keys {
			if k != "" && !label.MatchString(k) {
				return false
			}
		}
		return true
	}
	if !labels(r.ID, r.Lane, r.Preset, r.Tier, r.Deployment) {
		return bad
	}
	for id, m := range r.Modes {
		if id == "" || !labels(id) || (m.Mode != "enforce" && m.Mode != "monitor" && m.Mode != "off") {
			return bad
		}
	}
	for _, f := range r.Findings {
		if f.Source == "" || f.Check == "" || !labels(f.Source, f.Class, f.Certainty, f.Reach, f.Severity, f.Check) ||
			(f.RuleID != "" && !ValidRuleID(f.RuleID)) {
			return bad
		}
		if w := f.Observation; w != nil && (f.Source != "proof" || !labels(w.Set) || len(w.Filesystem) != 64 || !evidenceRef.MatchString(w.Filesystem) || w.Confidence < 0 || w.Confidence > 1000) {
			return bad
		}
		for _, ref := range f.Evidence {
			if !evidenceRef.MatchString(ref) {
				return bad
			}
		}
	}
	return nil
}

// A large result can contain thousands of distinct matches. Keep the winner
// and an explicit truncation flag, never a silently clipped partial JSON line.
func (r Record) line() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if len(b)+1 >= maxLine && r.Index >= 0 {
		f := r.Findings[r.Index]
		if len(f.Evidence) > 1 && f.Observation == nil {
			f.Evidence = f.Evidence[:1]
		}
		r.Findings, r.Index, r.Truncated = []Finding{f}, 0, true
		b, err = json.Marshal(r)
	}
	if err != nil || len(b)+1 >= maxLine {
		return nil, errors.New("oversized local decision")
	}
	return append(b, '\n'), nil
}

// WriteRecord serializes hook processes with a bounded wait. A journal
// failure never changes a policy action. Age is enforced on the next write.
func WriteRecord(dir string, r Record) error {
	line, err := r.line()
	if err != nil {
		return err
	}
	if dir == "" {
		return errors.New("missing safety directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(dir, FileName+".lock"), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	ok, err := lock.TryLockContext(ctx, 2*time.Millisecond)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("decision journal busy")
	}
	defer lock.Unlock()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := prune(root, FileName, time.Now().Add(-maxAge), len(line)); err != nil {
		return err
	}
	f, err := root.OpenFile(FileName, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(line)
	return errors.Join(err, f.Close())
}

// eachLine visits lines until visit returns false. A line over maxLine is
// visited as nil, so damaged content cannot block the rest of a journal.
func eachLine(r io.Reader, visit func([]byte) bool) error {
	b := bufio.NewReaderSize(r, maxLine)
	for {
		line, err := b.ReadSlice('\n')
		long := err == bufio.ErrBufferFull
		for err == bufio.ErrBufferFull {
			_, err = b.ReadSlice('\n')
		}
		if err != nil && err != io.EOF {
			return err
		}
		if long {
			line = nil
		}
		if (long || len(line) > 0) && !visit(bytes.TrimSuffix(line, []byte("\n"))) || err == io.EOF {
			return nil
		}
	}
}

func prune(root *os.Root, name string, cutoff time.Time, incoming int) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("decision journal is not a regular file")
	}
	if info.Size() == 0 {
		return nil
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	if info.Size() > maxJournal {
		if _, err := f.Seek(-maxJournal, io.SeekEnd); err != nil {
			return err
		}
	}
	var kept bytes.Buffer
	first, current := true, false
	err = eachLine(f, func(line []byte) bool {
		var head struct {
			At time.Time `json:"at"`
		}
		fresh := json.Unmarshal(line, &head) == nil && !head.At.Before(cutoff)
		if first && fresh && info.Size()+int64(incoming) <= maxJournal {
			current = true
			return false
		}
		first = false
		if fresh {
			kept.Write(line)
			kept.WriteByte('\n')
		}
		return true
	})
	if err != nil || current {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// Leave headroom so a full journal does not compact on every append.
	for kept.Len()+incoming > maxJournal/2 {
		_, _ = kept.ReadBytes('\n')
	}
	tmp := "decisions-" + rand.Text()
	out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = kept.WriteTo(out)
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}
