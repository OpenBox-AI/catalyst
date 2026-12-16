// Package inventory records local MCP server, tool and skill observations.
// The inventory retains the first known and latest fingerprints so local
// reports can show changes.
package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// File names under the safety directory.
const (
	FileName  = "inventory.json"
	lockName  = "inventory.lock"
	badSuffix = ".bad"
)

// Version is the inventory file's schema version.
const Version = 1

// lockWait bounds how long a caller waits for the inventory lock.
var lockWait = 2 * time.Second

// Trust states and sources.
const (
	StateTrusted = "trusted"
	StateDrifted = "drifted"
	StateRemoved = "removed"

	SourceFirstSeen = "first_seen"
)

// ErrCorrupt indicates an invalid inventory file. Update moves a corrupt file
// aside to inventory.json.bad when it can.
var ErrCorrupt = errors.New("inventory: file unreadable")

// Trust is one item's current and trusted fingerprints.
type Trust struct {
	Fingerprint        string    `json:"fingerprint"`
	TrustedFingerprint string    `json:"trusted_fingerprint"`
	TrustedAt          time.Time `json:"trusted_at"`
	TrustSource        string    `json:"trust_source"`
	State              string    `json:"state"`
}

// trustFirst trusts fp on first sight.
func trustFirst(fp string, now time.Time) Trust {
	return Trust{Fingerprint: fp, TrustedFingerprint: fp, TrustedAt: now.UTC(), TrustSource: SourceFirstSeen, State: StateTrusted}
}

// see records fp as the current fingerprint and derives the state.
func (t *Trust) see(fp string) {
	t.Fingerprint = fp
	if fp == t.TrustedFingerprint {
		t.State = StateTrusted
	} else {
		t.State = StateDrifted
	}
}

// Drifted reports whether the item changed since it was trusted.
func (t Trust) Drifted() bool { return t.State == StateDrifted }

// Identity is an MCP server's configured identity: how the agent starts or
// reaches it.
type Identity struct {
	Trust
	ConfigPath    string            `json:"config_path"`
	Fields        map[string]string `json:"fields"`
	TrustedFields map[string]string `json:"trusted_fields"`
}

// Tool is one MCP tool's definition as the transport lane saw it.
type Tool struct {
	Trust
	Fields        map[string]string `json:"fields,omitempty"`
	TrustedFields map[string]string `json:"trusted_fields,omitempty"`
	// Def and TrustedDef are the canonical definitions, for the local diff;
	// empty when the definition was too large to keep.
	Def        json.RawMessage `json:"def,omitempty"`
	TrustedDef json.RawMessage `json:"trusted_def,omitempty"`
	RemovedAt  *time.Time      `json:"removed_at,omitempty"`
}

// Server is one MCP server of one agent in one project.
type Server struct {
	Provider    string           `json:"provider"`
	ProjectRoot string           `json:"project_root"`
	Name        string           `json:"name"`
	Identity    *Identity        `json:"identity,omitempty"`
	Tools       map[string]*Tool `json:"tools,omitempty"`
}

// Skill is one skill file in one project.
type Skill struct {
	Trust
	ProjectRoot string `json:"project_root"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	// Text and TrustedText are the SKILL.md contents, for the local diff.
	Text        string `json:"text,omitempty"`
	TrustedText string `json:"trusted_text,omitempty"`
}

// Cursor is how far the inventory facts have been merged: the digest of the
// facts file's first line (which changes when the file rotates) and the
// offset read up to.
type Cursor struct {
	Head   string `json:"head"`
	Offset int64  `json:"offset"`
}

// Inventory is inventory.json.
type Inventory struct {
	V         int                `json:"v"`
	UpdatedAt time.Time          `json:"updated_at"`
	Servers   map[string]*Server `json:"servers"`
	Skills    map[string]*Skill  `json:"skills"`
	Facts     Cursor             `json:"facts_cursor"`
}

func empty() *Inventory {
	return &Inventory{V: Version, Servers: map[string]*Server{}, Skills: map[string]*Skill{}}
}

// ServerKey keys a server by agent, project root and name.
func ServerKey(provider, projectRoot, name string) string {
	return provider + "|" + projectRoot + "|" + name
}

// SkillKey keys a skill by project root and file path.
func SkillKey(projectRoot, path string) string { return projectRoot + "|" + path }

func (inv *Inventory) server(provider, root, name string) *Server {
	k := ServerKey(provider, root, name)
	s := inv.Servers[k]
	if s == nil {
		s = &Server{Provider: provider, ProjectRoot: root, Name: name}
		inv.Servers[k] = s
	}
	if s.Tools == nil {
		s.Tools = map[string]*Tool{}
	}
	return s
}

// Path is the inventory file in a safety directory.
func Path(dir string) string { return filepath.Join(dir, FileName) }

// Load reads the inventory without the lock (for display and posture). A
// missing file is empty; an unreadable one is ErrCorrupt (and left alone).
func Load(dir string) (*Inventory, error) {
	inv, err := read(Path(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return empty(), nil
	}
	return inv, err
}

func read(path string) (*Inventory, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	inv := empty()
	if err := json.Unmarshal(raw, inv); err != nil || inv.V != Version {
		return nil, ErrCorrupt
	}
	if inv.Servers == nil {
		inv.Servers = map[string]*Server{}
	}
	if inv.Skills == nil {
		inv.Skills = map[string]*Skill{}
	}
	for _, s := range inv.Servers {
		if s.Tools == nil {
			s.Tools = map[string]*Tool{}
		}
	}
	return inv, nil
}

// Update loads the inventory under its lock, applies fn and saves it (0600,
// written atomically). A corrupt file is moved to inventory.json.bad and
// ErrCorrupt returned. The next call starts a fresh inventory. When fn returns an error nothing is saved.
func Update(dir string, fn func(*Inventory) error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("inventory: %w", err)
	}
	l := flock.New(filepath.Join(dir, lockName), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	ok, err := l.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil || !ok {
		if err == nil {
			err = errors.New("timed out")
		}
		return fmt.Errorf("inventory: lock: %v", err)
	}
	defer func() { _ = l.Unlock() }()

	path := Path(dir)
	before, _ := os.ReadFile(path)
	inv, err := read(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		inv = empty()
	case errors.Is(err, ErrCorrupt):
		if rerr := os.Rename(path, path+badSuffix); rerr != nil {
			return fmt.Errorf("%w (and it could not be moved aside: %v)", ErrCorrupt, rerr)
		}
		return fmt.Errorf("%w; moved to %s", ErrCorrupt, path+badSuffix)
	case err != nil:
		return fmt.Errorf("inventory: %w", err)
	}
	if err := fn(inv); err != nil {
		return err
	}
	inv.V = Version
	raw, err := json.Marshal(inv)
	if err != nil {
		return fmt.Errorf("inventory: encode: %w", err)
	}
	if string(raw) == string(before) {
		return nil // nothing changed: no write on the hot path
	}
	inv.UpdatedAt = time.Now().UTC()
	if raw, err = json.Marshal(inv); err != nil {
		return fmt.Errorf("inventory: encode: %w", err)
	}
	if err := atomicfile.Write(path, raw, 0o600); err != nil {
		return fmt.Errorf("inventory: write: %w", err)
	}
	return nil
}

// Counts is the inventory's size, as posture reports it.
type Counts struct {
	Servers int `json:"servers"`
	Tools   int `json:"tools"`
	Skills  int `json:"skills"`
	Drifted int `json:"drifted"`
}

// Count sums the inventory: servers and tools that are not removed, skills,
// and how many of all of them changed since they were trusted.
func (inv *Inventory) Count() Counts {
	var c Counts
	for _, s := range inv.Servers {
		live := s.Identity != nil
		if s.Identity != nil && s.Identity.Drifted() {
			c.Drifted++
		}
		for _, t := range s.Tools {
			if t.State == StateRemoved {
				continue
			}
			live = true
			c.Tools++
			if t.Drifted() {
				c.Drifted++
			}
		}
		if live {
			c.Servers++
		}
	}
	for _, sk := range inv.Skills {
		c.Skills++
		if sk.Drifted() {
			c.Drifted++
		}
	}
	return c
}
