// Package ruleclass keeps, on this machine only, what compilation said about
// each rule's applicability: whether it limits a single tool call (action),
// describes how work is carried out over time (workflow), or neither
// (unclear), with the command prefixes an action rule is limited to.
//
// The store is per-user state in the OpenBox home, never a repository file:
// rule and lock files keep their strict format, so an older engine reads a
// checkout this engine compiled. An entry is keyed by the rule file it came
// from, the rule's id, a hash of its text and the compile prompt version that
// classified it, so an edited rule or a new prompt finds no entry. A missing,
// unreadable or corrupt store, or an entry it does not recognise, means "not
// classified", which callers treat as today's behaviour, never as workflow.
package ruleclass

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// The classes compilation assigns.
const (
	Action   = "action"
	Workflow = "workflow"
	Unclear  = "unclear"
)

// FileName is the store, in the OpenBox home.
const FileName = "rule-classes.json"

// Bounds that keep a damaged or hostile store from costing a hook more than
// a read of a small file.
const (
	maxFileBytes  = 1 << 20
	maxEntries    = 2000
	MaxTriggers   = 4
	maxTriggerLen = 80
	storeVersion  = 1
	lockWait      = 5 * time.Second
)

// Valid reports a class compilation may assign.
func Valid(class string) bool {
	return class == Action || class == Workflow || class == Unclear
}

// Key names one classification. Source identifies the rule file (its
// resolved path), Rule the rule within it, Text is the rule's text and
// Version the compile prompt version that classified it.
type Key struct {
	Source, Rule, Text, Version string
}

// RuleID names a rule of a rule file in a key: its scope (repo or user) and
// its id.
func RuleID(scope, label string) string { return scope + ":" + label }

func (k Key) digest() string {
	sum := sha256.Sum256([]byte(strings.Join([]string{"openbox-rule-class/v1", k.Source, k.Rule, TextHash(k.Text), k.Version}, "\x00")))
	return hex.EncodeToString(sum[:])
}

// TextHash is the hash of a rule's text a key is bound to.
func TextHash(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return hex.EncodeToString(sum[:])
}

// Entry is one rule's stored class, with the command prefixes an action
// rule applies to ("gh pr create"); none means every action.
type Entry struct {
	Model    string   `json:"model,omitempty"`
	Class    string   `json:"class"`
	Subject  string   `json:"subject,omitempty"`
	Triggers []string `json:"triggers,omitempty"`
	// Work is the class of the part of a mixed rule that describes a way of
	// working (constraints.SplitMixedRule), read by itself. Empty when the
	// rule is not mixed or that part is not classified yet.
	Work    string    `json:"work,omitempty"`
	Updated time.Time `json:"updated"`
}

type file struct {
	Version int              `json:"version"`
	Entries map[string]Entry `json:"entries"`
}

// Path is the store in the OpenBox home.
func Path(home string) string { return filepath.Join(home, FileName) }

// NormalTriggers cleans the command prefixes compilation proposed: each is
// trimmed to single-spaced words, and an empty, over-long or repeated one is
// dropped. ok is false when a prefix cannot be kept as written, so the rule
// must not be narrowed by an incomplete list.
func NormalTriggers(triggers []string) (out []string, ok bool) {
	if len(triggers) > MaxTriggers {
		return nil, false
	}
	for _, t := range triggers {
		words := strings.Fields(t)
		if len(words) == 0 || len(words) > 6 || len(t) > maxTriggerLen || strings.ContainsAny(t, "|&;<>()$`\\\"'*?[]{}") {
			return nil, false
		}
		norm := strings.Join(words, " ")
		if !slices.Contains(out, norm) {
			out = append(out, norm)
		}
	}
	return out, true
}

// Snapshot is the store as one read found it. A caller that looks up several
// rules for one decision reads the file once; the next decision loads it
// again and so sees any class compiled since.
type Snapshot struct {
	entries map[string]Entry
}

// Load reads the store once. A missing, unreadable or corrupt store is an
// empty snapshot: every lookup in it finds no class.
func Load(home string) Snapshot {
	f, err := read(Path(home))
	if err != nil {
		return Snapshot{}
	}
	return Snapshot{entries: f.Entries}
}

// Lookup returns the stored class for k. ok is false for anything but a
// well-formed entry with a valid class.
func Lookup(home string, k Key) (Entry, bool) {
	return Load(home).Lookup(k)
}

// Lookup returns the class the snapshot holds for k, as the package-level
// Lookup does.
func (s Snapshot) Lookup(k Key) (Entry, bool) {
	e, ok := s.entries[k.digest()]
	if !ok || !Valid(e.Class) {
		return Entry{}, false
	}
	triggers, valid := NormalTriggers(e.Triggers)
	if !valid || (len(triggers) > 0 && e.Class != Action) {
		return Entry{}, false
	}
	if e.Class != Workflow || e.Subject != "ui" {
		e.Subject = ""
	}
	if !Valid(e.Work) {
		e.Work = ""
	}
	e.Triggers = triggers
	return e, true
}

// Put records a class for k. Only an action rule keeps triggers. Writers are
// serialised by a file lock and the store is replaced atomically, readable by
// its owner only. A store that cannot be parsed is replaced: it held nothing
// a reader could use.
func Put(ctx context.Context, home string, k Key, e Entry) error {
	if !Valid(e.Class) {
		return fmt.Errorf("rule class %q is not one of %s, %s, %s", e.Class, Action, Workflow, Unclear)
	}
	triggers, ok := NormalTriggers(e.Triggers)
	if !ok {
		return errors.New("rule class triggers are not plain command prefixes")
	}
	if e.Class != Action {
		triggers = nil
	}
	if e.Class != Workflow || e.Subject != "ui" {
		e.Subject = ""
	}
	e.Triggers = triggers
	if e.Updated.IsZero() {
		e.Updated = time.Now().UTC()
	}
	path := Path(home)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", home, err)
	}
	lk := flock.New(path+".lock", flock.SetPermissions(0o600))
	lockCtx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	locked, err := lk.TryLockContext(lockCtx, 25*time.Millisecond)
	if err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}
	if !locked {
		return fmt.Errorf("lock %s: another openbox command is writing it", path)
	}
	defer func() { _ = lk.Unlock() }()
	f, err := read(path)
	if err != nil {
		f = file{}
	}
	if f.Entries == nil {
		f.Entries = map[string]Entry{}
	}
	f.Version = storeVersion
	f.Entries[k.digest()] = e
	prune(f.Entries)
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	if err := atomicfile.Write(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// prune keeps the newest entries within the bound: an edited rule leaves its
// old entry behind, and nothing else removes it.
func prune(entries map[string]Entry) {
	if len(entries) <= maxEntries {
		return
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if c := entries[b].Updated.Compare(entries[a].Updated); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	for _, k := range keys[maxEntries:] {
		delete(entries, k)
	}
}

func read(path string) (file, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return file{}, err
	}
	if !info.Mode().IsRegular() {
		return file{}, fmt.Errorf("%s is not a regular file", path)
	}
	fh, err := os.Open(path)
	if err != nil {
		return file{}, err
	}
	defer fh.Close()
	raw, err := io.ReadAll(io.LimitReader(fh, maxFileBytes+1))
	if err != nil {
		return file{}, err
	}
	if len(raw) > maxFileBytes {
		return file{}, fmt.Errorf("%s is larger than %d bytes", path, maxFileBytes)
	}
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		return file{}, err
	}
	if f.Version != storeVersion {
		return file{}, fmt.Errorf("%s has unknown version %d", path, f.Version)
	}
	return f, nil
}
