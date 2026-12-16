package sessionstate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// Recording pins are shared with producers that know only the native session
// ID. An undecided fork temporarily retains its start metadata for replay.
// List only reads state envelopes, so a pin alone never becomes a session row.
func (st Store) recordingPath(id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(st.Dir, hex.EncodeToString(sum[:])+".recording")
}

func isRecordingPin(name string) bool {
	stem, ok := strings.CutSuffix(name, ".recording")
	return ok && stateName.MatchString(stem+".json")
}

// RecordingPin is the on-disk choice shared by hooks and telemetry for one session.
type RecordingPin string

const (
	RecordSession     RecordingPin = "record"
	ExcludeSession    RecordingPin = "exclude"
	SuggestionSession RecordingPin = "suggest"
	forkPrefix                     = "fork\n"
	maxRecordingPin                = 32 << 10
)

// ForkRecording defers the start of a transcript-free fork until its first prompt.
func ForkRecording(start json.RawMessage) RecordingPin {
	return RecordingPin(forkPrefix + string(start))
}

func (p RecordingPin) ForkStart() string {
	start, ok := strings.CutPrefix(string(p), forkPrefix)
	if !ok {
		return ""
	}
	return start
}

func (p RecordingPin) valid() bool {
	return p == RecordSession || p == ExcludeSession || p == SuggestionSession ||
		(len(p) <= maxRecordingPin && json.Valid([]byte(p.ForkStart())))
}

func (st Store) Recording(id string) (RecordingPin, error) {
	path := st.recordingPath(id)
	data, err := devconfig.ReadRegularNoFollow(path, maxRecordingPin)
	if err != nil {
		return "", err
	}
	pin := RecordingPin(data)
	if !pin.valid() {
		return "", errors.New("sessionstate: malformed recording pin")
	}
	// These two decisions are final. A refresh of a provisional decision
	// could otherwise race a prompt and overwrite its classification.
	if pin == RecordSession || pin == ExcludeSession {
		if info, err := os.Lstat(path); err == nil && time.Since(info.ModTime()) >= 24*time.Hour {
			_ = atomicfile.Write(path, data, 0o600)
		}
	}
	return pin, nil
}

func (st Store) RecordingExcluded(id string) (bool, error) {
	pin, err := st.Recording(id)
	return err == nil && pin != RecordSession, err
}

// PinRecording fixes the origin across concurrent hook processes.
func (st Store) PinRecording(id string, pin RecordingPin) (RecordingPin, error) {
	if id == "" || len(id) > 256 || strings.ContainsAny(id, "\x00\r\n") || !pin.valid() {
		return "", errors.New("sessionstate: invalid recording pin")
	}
	if _, err := createPin(st.recordingPath(id), string(pin)); err != nil {
		return "", err
	}
	return st.Recording(id)
}

// ResolveForkRecording discards the deferred start for a suggestion, or
// releases it to exactly one caller for an ordinary fork. A real later
// prompt can make a suggestion fork visible. A home exclusion is final.
func (st Store) ResolveForkRecording(id string, decision RecordingPin) (current, previous RecordingPin, err error) {
	if decision != RecordSession && decision != SuggestionSession {
		return "", "", errors.New("sessionstate: invalid fork recording decision")
	}
	path := st.recordingPath(id)
	lock := flock.New(strings.TrimSuffix(path, ".recording")+".lock", flock.SetPermissions(0600))
	ctx, cancel := context.WithTimeout(context.Background(), lockTimeout)
	defer cancel()
	ok, err := lock.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil || !ok {
		return "", "", fmt.Errorf("sessionstate: lock fork recording decision: %w", errors.Join(err, ctx.Err()))
	}
	defer lock.Unlock()
	pin, err := st.Recording(id)
	if err != nil || pin == RecordSession || pin == ExcludeSession || pin == decision {
		return pin, "", err
	}
	if err := atomicfile.Write(path, []byte(decision), 0600); err != nil {
		return pin, "", err
	}
	return decision, pin, nil
}
