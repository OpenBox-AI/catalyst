package rulechoice

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// Witnesses freezes only the last authenticated generation of each rule during
// an administrator-approved rotation. Each digest binds the original signed
// choice to its old generation. It contains no rule text or raw filesystem paths.
type Witnesses map[string]Witness
type Witness struct {
	Pin        string `json:"pin"`
	Generation string `json:"generation"`
	Anchor     string `json:"anchor"`
}

func homeID(path string) string        { return fmt.Sprintf("%x", sha256.Sum256([]byte(path))) }
func witnessKey(home, k string) string { return homeID(home + "\x00" + k) }
func generationDigest(epoch string, n uint64, nonce string) string {
	return homeID(epoch + "\x00" + strconv.FormatUint(n, 10) + "\x00" + nonce)
}

// RecoveryExport carries scope names only over the installer pipes. The permanent
// manifest contains hashed lookup keys and generation digests only.
type RecoveryExport struct {
	Entries Witnesses           `json:"entries"`
	Scopes  map[string][]string `json:"scopes"`
}

func scopeHomeID(scope string) (string, error) {
	if filepath.IsAbs(scope) && filepath.Clean(scope) == scope && filepath.Base(scope) == FileName {
		return homeID(scope), nil
	}
	if !strings.HasPrefix(scope, "rule-choice-overflow:") {
		return "", nil
	}
	p := strings.Split(scope, ":")
	if len(p) != 3 || !digestString(p[1]) {
		return "", errors.New("invalid rule choice overflow scope")
	}
	i, err := strconv.Atoi(p[2])
	if err != nil || i < 0 || i >= overflowBuckets {
		return "", errors.New("invalid rule choice bucket")
	}
	return p[1], nil
}

// Export carries a superseding choice or reset even if its file vanished.
// Without a live generation a previous witness becomes a permanent tombstone.
func (w Witnesses) Export(pin string, doc weakening.Doc) (RecoveryExport, error) {
	e := RecoveryExport{Witnesses{}, map[string][]string{}}
	if _, err := approvalsig.ParsePublicKey(pin); err != nil {
		return e, err
	}
	for k := range w {
		e.Entries[k] = Witness{}
	}
	for scope, g := range doc {
		home, err := scopeHomeID(scope)
		if err != nil {
			return e, err
		}
		if home == "" {
			continue
		}
		if err := (weakening.Doc{scope: g}).Check(); err != nil {
			return e, err
		}
		for k, n := range g.Gens {
			if !digestString(k) || n == 0 || g.Nonces[k] == "" {
				return e, errors.New("invalid protected rule choice generation")
			}
			id := witnessKey(home, k)
			live := generationDigest(g.Epoch, n, g.Nonces[k])
			if e.Entries[id].Pin != "" {
				return e, errors.New("duplicate protected rule choice generation")
			}
			next := Witness{Pin: pin, Generation: live}
			if old := w[id]; old.Anchor == live {
				next.Pin = old.Pin
				next.Generation = old.Generation
			}
			e.Entries[id] = next
			e.Scopes[scope] = append(e.Scopes[scope], k)
		}
	}
	return e, nil
}

// Anchor binds every inherited record to a freshly provisioned generation
// under the new authority. Later choices advance this same key.
func (e RecoveryExport) Anchor(store weakening.NonceStore, nonce func() (string, error)) (Witnesses, error) {
	for scope, keys := range e.Scopes {
		home, err := scopeHomeID(scope)
		if err != nil || home == "" {
			return nil, errors.New("invalid recovery scope")
		}
		steps := make([]weakening.Step, 0, len(keys))
		for _, k := range keys {
			if !digestString(k) || e.Entries[witnessKey(home, k)].Pin == "" {
				return nil, errors.New("invalid rule choice for recovery")
			}
			v, err := nonce()
			if err != nil {
				return nil, err
			}
			steps = append(steps, weakening.Step{Key: k, Nonce: v})
		}
		doc, err := store.AdvanceSteps(scope, steps)
		if err != nil {
			return nil, err
		}
		g := doc[scope]
		for _, step := range steps {
			if g.Gens[step.Key] != 1 || g.Nonces[step.Key] != step.Nonce {
				return nil, errors.New("new rule choice generation did not verify")
			}
			id := witnessKey(home, step.Key)
			w := e.Entries[id]
			w.Anchor = generationDigest(g.Epoch, 1, step.Nonce)
			e.Entries[id] = w
		}
	}
	return e.Entries, e.Entries.Validate()
}

func digestString(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == sha256.Size*2 && err == nil
}

func (w Witnesses) Validate() error {
	if w == nil {
		return errors.New("missing rule choice witnesses")
	}
	for k, v := range w {
		if digestString(k) && v == (Witness{}) {
			continue
		}
		if !digestString(k) || !digestString(v.Generation) || !digestString(v.Anchor) {
			return errors.New("invalid rule choice witness")
		}
		if _, err := approvalsig.ParsePublicKey(v.Pin); err != nil {
			return err
		}
	}
	return nil
}

func (w Witness) verifies(e entry, k string, g weakening.Generations) bool {
	if g.Gens[k] == 0 || w.Anchor != generationDigest(g.Epoch, g.Gens[k], g.Nonces[k]) {
		return false
	}
	f := e.Fields
	if f.Generation == 0 || w.Generation != generationDigest(f.Epoch, f.Generation, f.Nonce) {
		return false
	}
	pk, err := approvalsig.ParsePublicKey(w.Pin)
	if err != nil {
		return false
	}
	msg, err := approvalsig.Message(kind, f)
	return err == nil && approvalsig.VerifyWith(pk, msg, e.Seal) == nil
}

// RecoveryStore is installed by the native engine only. Its read must use
// administrator-owned, current-pin and user-bound state. Writes share the
// update lock so a rotation's snapshot is taken between complete choices.
type RecoveryStore interface {
	ReadWitnesses() (Witnesses, error)
	LockChoiceWrite() (func(), error)
}

var recoveryStore RecoveryStore

func SetRecoveryStore(store RecoveryStore) func() {
	old := recoveryStore
	recoveryStore = store
	return func() { recoveryStore = old }
}
