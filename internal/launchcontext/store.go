// Package launchcontext binds local producer provenance to a supervised launch.
// It is not authentication against other programs running as the same OS user.
package launchcontext

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

const (
	Env              = "OPENBOX_LAUNCH_CONTEXT"
	Header           = "X-OpenBox-Launch"
	Lease            = 2 * time.Minute
	RenewEvery       = 30 * time.Second
	RetirementGrace  = 5 * time.Second
	SuspensionLease  = 24 * time.Hour
	maxLaunches      = 128
	maxPruneBytes    = 4 << 20
	registryLockName = "registry.lock"
	maxBytes         = 1 << 20
	maxSessions      = 4096
)

var ErrUnattributed = errors.New("launch context unavailable or incompatible")

type Context struct {
	Suspended bool              `json:"suspended,omitempty"`
	Version   int               `json:"version"`
	ID        string            `json:"id"`
	Provider  string            `json:"provider"`
	AgentID   string            `json:"agent_id"`
	Checkout  string            `json:"checkout"`
	ExpiresAt time.Time         `json:"expires_at"`
	Retired   bool              `json:"retired,omitempty"`
	Bindings  map[string]string `json:"bindings"`
	Conflicts map[string]bool   `json:"conflicts,omitempty"`
}

func (c Context) Reference(native string) string {
	if c.Conflicts[native] {
		return ""
	}
	return c.Bindings[native]
}

// Store is a private, bounded file registry. Bearer values are never persisted.
type Store struct {
	Dir string
	Now func() time.Time
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func tokenID(token string) (string, error) {
	if len(token) != 64 {
		return "", ErrUnattributed
	}
	b, err := hex.DecodeString(token)
	if err != nil || len(b) != 32 {
		return "", ErrUnattributed
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (s Store) directory(create bool) error {
	if !filepath.IsAbs(s.Dir) {
		return ErrUnattributed
	}
	if create {
		if err := os.MkdirAll(s.Dir, 0700); err != nil {
			return err
		}
	}
	fi, err := os.Lstat(s.Dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm()&0077 != 0 {
		return ErrUnattributed
	}
	return nil
}

func (s Store) Create(scope sessionstate.Scope) (string, Context, error) {
	if err := s.directory(true); err != nil {
		return "", Context{}, err
	}
	var token string
	var created Context
	err := s.registryLock(func() error {
		if err := s.pruneForCreate(); err != nil {
			return err
		}
		var err error
		token, created, err = s.createUnlocked(scope)
		return err
	})
	return token, created, err
}

func (s Store) createUnlocked(scope sessionstate.Scope) (string, Context, error) {
	validation := scope
	validation.SessionID = "launch"
	if validation.Validate() != nil || scope.Provider != "codex" {
		return "", Context{}, ErrUnattributed
	}
	if err := s.directory(true); err != nil {
		return "", Context{}, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", Context{}, err
	}
	token := hex.EncodeToString(raw)
	id, _ := tokenID(token)
	c := Context{Version: 1, ID: id, Provider: scope.Provider, AgentID: scope.AgentID, Checkout: scope.Checkout, ExpiresAt: s.now().Add(Lease), Bindings: map[string]string{}}
	f, err := os.OpenFile(filepath.Join(s.Dir, id+".json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", Context{}, err
	}
	b, err := json.Marshal(c)
	if err == nil {
		_, err = f.Write(b)
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(filepath.Join(s.Dir, id+".json"))
		return "", Context{}, err
	}
	return token, c, nil
}

func (s Store) read(id string) (Context, error) { return s.readData(id, true) }

func (s Store) readData(id string, live bool) (Context, error) {
	if err := s.directory(false); err != nil {
		return Context{}, ErrUnattributed
	}
	path := filepath.Join(s.Dir, id+".json")
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
		return Context{}, ErrUnattributed
	}
	b, err := devconfig.ReadRegularNoFollow(path, maxBytes)
	if err != nil {
		return Context{}, ErrUnattributed
	}
	var c Context
	if json.Unmarshal(b, &c) != nil || c.Version != 1 || c.ID != id || c.ExpiresAt.IsZero() || c.Bindings == nil || (c.Retired && c.Suspended) || len(c.Bindings) > maxSessions {
		return Context{}, ErrUnattributed
	}
	if live {
		maximum := Lease
		if c.Suspended {
			maximum = SuspensionLease
		}
		if !c.ExpiresAt.After(s.now()) || c.ExpiresAt.After(s.now().Add(maximum+time.Second)) {
			return Context{}, ErrUnattributed
		}
	}
	v := sessionstate.Scope{Provider: c.Provider, AgentID: c.AgentID, Checkout: c.Checkout, SessionID: "launch"}
	if v.Validate() != nil || c.Provider != "codex" {
		return Context{}, ErrUnattributed
	}
	for native, ref := range c.Bindings {
		v.SessionID = native
		if v.Validate() != nil || ref != "sref1_"+v.Key() {
			return Context{}, ErrUnattributed
		}
	}
	return c, nil
}

func (s Store) Resolve(token string) (Context, error) {
	id, err := tokenID(token)
	if err != nil {
		return Context{}, err
	}
	return s.read(id)
}

func (s Store) withLock(token string, fn func(string) error) error {
	id, err := tokenID(token)
	if err != nil {
		return err
	}
	return s.registryLock(func() error { return fn(id) })
}

func (s Store) registryLock(fn func() error) error {
	if err := s.directory(false); err != nil {
		return err
	}
	path := filepath.Join(s.Dir, registryLockName)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_ = f.Close()
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
		return ErrUnattributed
	}
	lock := flock.New(path)
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	acquired, err := lock.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil || !acquired {
		_ = lock.Close()
		return ErrUnattributed
	}
	defer lock.Close()
	return fn()
}

func (s Store) write(c Context) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if len(b) > maxBytes {
		return ErrUnattributed
	}
	return atomicfile.Write(filepath.Join(s.Dir, c.ID+".json"), b, 0600)
}

func (s Store) Bind(token string, scope sessionstate.Scope) (Context, error) {
	var result Context
	err := s.withLock(token, func(id string) error {
		c, err := s.read(id)
		if err != nil {
			return err
		}
		if scope.Validate() != nil {
			return ErrUnattributed
		}
		if scope.Provider != c.Provider || scope.AgentID != c.AgentID || scope.Checkout != c.Checkout {
			if _, exists := c.Bindings[scope.SessionID]; exists {
				if c.Conflicts == nil {
					c.Conflicts = map[string]bool{}
				}
				c.Conflicts[scope.SessionID] = true
				if err = s.write(c); err != nil {
					return err
				}
			}
			return ErrUnattributed
		}
		if c.Conflicts[scope.SessionID] {
			return ErrUnattributed
		}
		ref := "sref1_" + scope.Key()
		if previous, exists := c.Bindings[scope.SessionID]; exists && previous != ref {
			return ErrUnattributed
		}
		if len(c.Bindings) >= maxSessions && c.Bindings[scope.SessionID] == "" {
			return ErrUnattributed
		}
		c.Bindings[scope.SessionID] = ref
		if err = s.write(c); err != nil {
			return err
		}
		result = c
		return nil
	})
	return result, err
}

func (s Store) Renew(token string) error {
	return s.withLock(token, func(id string) error {
		c, err := s.read(id)
		if err != nil {
			return err
		}
		if c.Retired {
			return ErrUnattributed
		}
		c.Suspended = false
		c.ExpiresAt = s.now().Add(Lease)
		return s.write(c)
	})
}

// Retire permits already-buffered exports briefly after the child exits. The
// digest record expires without retaining a bearer or a cleanup process.
func (s Store) Retire(token string) error {
	return s.withLock(token, func(id string) error {
		c, err := s.read(id)
		if err != nil {
			return err
		}
		c.Retired = true
		c.Suspended = false
		deadline := s.now().Add(RetirementGrace)
		if c.ExpiresAt.After(deadline) {
			c.ExpiresAt = deadline
		}
		return s.write(c)
	})
}

func (s Store) Revoke(token string) error {
	return s.withLock(token, func(id string) error {
		err := os.Remove(filepath.Join(s.Dir, id+".json"))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
}

// Suspend keeps exact bindings usable for buffered exports while the terminal
// job is stopped. Repeated stops cannot slide an existing suspension deadline.
func (s Store) Suspend(token string) error {
	return s.withLock(token, func(id string) error {
		c, err := s.read(id)
		if err != nil {
			return err
		}
		if c.Retired {
			return ErrUnattributed
		}
		if c.Suspended {
			return nil
		}
		c.Suspended = true
		c.ExpiresAt = s.now().Add(SuspensionLease)
		return s.write(c)
	})
}

func (s Store) pruneForCreate() error {
	dir, err := os.Open(s.Dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(maxLaunches + 16)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(entries) >= maxLaunches+16 {
		return ErrUnattributed
	}
	remaining := 0
	bytesRead := int64(0)
	deadline := time.Now().Add(100 * time.Millisecond)
	for _, entry := range entries {
		if entry.Name() == registryLockName {
			continue
		}
		remaining++
		if time.Now().After(deadline) {
			return ErrUnattributed
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || len(id) != 64 {
			continue
		}
		if _, err := hex.DecodeString(id); err != nil {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			continue
		}
		bytesRead += info.Size()
		if bytesRead > maxPruneBytes {
			return ErrUnattributed
		}
		c, err := s.readData(id, false)
		if err != nil || c.ExpiresAt.After(s.now()) {
			continue
		}
		if err := os.Remove(filepath.Join(s.Dir, entry.Name())); err != nil {
			return err
		}
		remaining--
	}
	if remaining >= maxLaunches {
		return ErrUnattributed
	}
	return nil
}
