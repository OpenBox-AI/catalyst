// Package rulelock reads and writes the machine-owned lockfile beside a
// version-2 rule file: constraints.lock.yaml in the private repository
// store, and ~/.openbox/rules.lock.yaml beside the
// developer's ~/.openbox/rules.yaml. The CLI is its only writer; people edit
// the rule text, never this file.
//
// Each entry holds one rule's compiled (or corrected, or migrated) check,
// keyed by the rule's id. Its key is a hash of the text and scope it was
// compiled from and of the model and prompt version that compiled it; an
// entry whose key no longer matches its rule leaves the rule uncompiled. The
// lockfile is outside every rule identity: deleting it loses only checks,
// never a rule_uid or a rule_revision_uid.
package rulelock

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/google/uuid"
	"go.yaml.in/yaml/v3"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
)

// Version is the original lockfile format, retained for unscoped checks.
const Version = 1

// A lock with selectors requires a reader that understands operation scope.
const selectorVersion = 2

// Methods an entry records: an exact check blocks per the rule; a judged one
// only ever asks the developer.
const (
	MethodExact  = "exact"
	MethodJudged = "judged"
)

// CorrectedByMigration marks an entry whose check was carried over from a
// version-1 typed rule.
const CorrectedByMigration = "migration"

// lockWait bounds how long a writer waits for another writer to finish.
const lockWait = 5 * time.Second

// MaxFileBytes bounds a lockfile read; 200 rules with examples fit easily.
const MaxFileBytes = 2 << 20

// checkRevisionNamespace is the fixed UUIDv5 namespace of check revisions.
var checkRevisionNamespace = uuid.MustParse("a3f1d6c2-7b9e-4c0d-8e5f-2a6b4c8d0e17")

// Entry is one rule's compiled check.
type Entry struct {
	Selector         *rulefile.MCPSelector `yaml:"selector,omitempty" json:"selector,omitempty"`
	ID               string                `yaml:"id" json:"id"`
	Key              string                `yaml:"key" json:"key"`
	Model            string                `yaml:"model" json:"model"`
	PromptVersion    string                `yaml:"prompt_version" json:"prompt_version"`
	Method           string                `yaml:"method" json:"method"`
	Check            map[string]any        `yaml:"check" json:"check"`
	Explanation      string                `yaml:"explanation" json:"explanation"`
	CheckRevisionUID string                `yaml:"check_revision_uid" json:"check_revision_uid"`
	CorrectedBy      *string               `yaml:"corrected_by" json:"corrected_by"`
}

// File is a whole lockfile.
type File struct {
	Version int     `yaml:"version" json:"version"`
	Entries []Entry `yaml:"entries" json:"entries"`
}

// PathFor is the lockfile beside a rule file: rules.yaml -> rules.lock.yaml.
func PathFor(ruleFile string) string {
	return strings.TrimSuffix(ruleFile, filepath.Ext(ruleFile)) + ".lock.yaml"
}

// Key is the hash an entry is compiled under: the rule's normalised text and
// scope, the model that compiled it and the compile prompt's version.
func Key(text string, scopePaths []string, model, promptVersion string) string {
	return key(text, rulefile.Trigger{Paths: scopePaths}, model, promptVersion)
}

func key(text string, scope rulefile.Trigger, model, promptVersion string) string {
	b, err := decide.Canonical(map[string]any{
		"text": text, "scope": scope.Projection(), "model": model, "prompt_version": promptVersion,
	})
	if err != nil {
		// Canonical fails only on a value it cannot encode; strings and a
		// list of strings always encode.
		panic(fmt.Sprintf("rulelock key: %v", err))
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CheckRevisionUID is the id of one check of one rule. It changes only when
// the check does, so recompiling to the same check keeps it.
func CheckRevisionUID(id string, check map[string]any) (string, error) {
	b, err := decide.Canonical(check)
	if err != nil {
		return "", fmt.Errorf("check revision: %w", err)
	}
	sum := sha256.Sum256(b)
	return uuid.NewSHA1(checkRevisionNamespace, []byte("check-revision\x00"+id+"\x00"+hex.EncodeToString(sum[:]))).String(), nil
}

func entryRevision(id string, check map[string]any, selector *rulefile.MCPSelector) (string, error) {
	if selector != nil {
		check = map[string]any{"check": check, "selector": rulefile.Trigger{Selector: selector}.Projection()["selector"]}
	}
	return CheckRevisionUID(id, check)
}

func (f File) wireVersion() int {
	for _, e := range f.Entries {
		if e.Selector != nil {
			return selectorVersion
		}
	}
	return Version
}

// Lookup returns the rule's entry when it is fresh: present, and compiled
// from the rule's current text and scope.
func (f File) Lookup(r rulefile.FileRule) (Entry, bool) {
	for _, e := range f.Entries {
		if e.ID == r.Label {
			if e.Selector != nil {
				if f.Version != selectorVersion || r.Trigger.Selector == nil || *e.Selector != *r.Trigger.Selector {
					return e, false
				}
			} else if r.Trigger.Selector != nil {
				return e, false
			}
			return e, e.Key == key(r.Instruction, r.Trigger, e.Model, e.PromptVersion)
		}
	}
	return Entry{}, false
}

// Put records a rule's check: it validates and normalises the check, keys
// the entry to the rule's current text and scope, sets its check revision
// and replaces any earlier entry for the rule.
func (f *File) Put(r rulefile.FileRule, e Entry, model, promptVersion string) error {
	if e.Method != MethodExact && e.Method != MethodJudged {
		return fmt.Errorf("rule %s: method must be %s or %s", r.Label, MethodExact, MethodJudged)
	}
	norm, _, err := rulefile.NormaliseCheck(e.Check)
	if err != nil {
		return fmt.Errorf("rule %s: %w", r.Label, err)
	}
	e.Selector = nil
	if r.Trigger.Selector != nil {
		sel := *r.Trigger.Selector
		if err := sel.Validate(); err != nil {
			return err
		}
		e.Selector = &sel
	}
	rev, err := entryRevision(r.Label, norm, e.Selector)
	if err != nil {
		return err
	}
	e.ID, e.Check, e.CheckRevisionUID = r.Label, norm, rev
	e.Model, e.PromptVersion = model, promptVersion
	e.Key = key(r.Instruction, r.Trigger, model, promptVersion)
	defer func() { f.Version = f.wireVersion() }()
	for i := range f.Entries {
		if f.Entries[i].ID == r.Label {
			f.Entries[i] = e
			return nil
		}
	}
	f.Entries = append(f.Entries, e)
	return nil
}

// Apply attaches each fresh entry's check to its version-2 rule and returns
// the rules; a rule with no fresh entry stays uncompiled. Version-1 rules
// carry their own check and are returned unchanged. An entry whose check is
// invalid fails the whole file, as a rule file does.
func (f File) Apply(rules []rulefile.FileRule) ([]rulefile.FileRule, error) {
	out := slices.Clone(rules)
	for i := range out {
		if out[i].Format != 2 {
			continue
		}
		e, fresh := f.Lookup(out[i])
		if !fresh {
			continue
		}
		if err := out[i].SetCheck(e.Check); err != nil {
			return nil, fmt.Errorf("lock entry %s: %w", e.ID, err)
		}
	}
	return out, nil
}

// Uncompiled lists the ids of version-2 rules with no fresh entry.
func (f File) Uncompiled(rules []rulefile.FileRule) []string {
	var out []string
	for _, r := range rules {
		if r.Format != 2 {
			continue
		}
		if _, fresh := f.Lookup(r); !fresh {
			out = append(out, r.Label)
		}
	}
	return out
}

// Read reads a lockfile; a missing file is an empty lock.
func Read(path string) (File, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return File{Version: Version}, nil
	}
	if err != nil {
		return File{}, fmt.Errorf("read %s: %w", path, err)
	}
	return Parse(raw)
}

// Parse decodes and validates a lockfile's bytes.
func Parse(raw []byte) (File, error) {
	if len(raw) > MaxFileBytes {
		return File{}, fmt.Errorf("lockfile is larger than %d bytes", MaxFileBytes)
	}
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return File{}, fmt.Errorf("lockfile is not valid: %w", err)
	}
	if f.Version != f.wireVersion() {
		return File{}, fmt.Errorf("lockfile version must be %d", f.wireVersion())
	}
	if f.Version == selectorVersion {
		if err := checkSelectorScalars(raw, f); err != nil {
			return File{}, err
		}
	}
	seen := map[string]bool{}
	for i, e := range f.Entries {
		switch {
		case e.ID == "":
			return File{}, fmt.Errorf("lockfile entries[%d]: id is required", i)
		case seen[e.ID]:
			return File{}, fmt.Errorf("lockfile entries[%d]: id %s repeats", i, e.ID)
		case e.Method != MethodExact && e.Method != MethodJudged:
			return File{}, fmt.Errorf("lockfile entries[%d] (%s): method must be %s or %s", i, e.ID, MethodExact, MethodJudged)
		case e.Key == "":
			return File{}, fmt.Errorf("lockfile entries[%d] (%s): key is required", i, e.ID)
		}
		if e.Selector != nil {
			if err := e.Selector.Validate(); err != nil {
				return File{}, fmt.Errorf("lock entry %s: %w", e.ID, err)
			}
			rev, err := entryRevision(e.ID, e.Check, e.Selector)
			if err != nil || rev != e.CheckRevisionUID {
				return File{}, fmt.Errorf("lock entry %s: selector check revision mismatch", e.ID)
			}
		}
		seen[e.ID] = true
	}
	return f, nil
}

// The YAML decoder silently truncates floats when filling integer fields.
// Verify the original numeric tokens before accepting a scoped lock, even
// if the coerced revision would match the saved check.
func checkSelectorScalars(raw []byte, f File) error {
	var wire struct {
		Entries []struct {
			Selector yaml.Node `yaml:"selector"`
		} `yaml:"entries"`
	}
	if err := yaml.Unmarshal(raw, &wire); err != nil || len(wire.Entries) != len(f.Entries) {
		return errors.New("invalid lock selector entries")
	}
	for i, e := range f.Entries {
		if e.Selector == nil {
			continue
		}
		fields := wire.Entries[i].Selector.Content
		versionOK, thresholdOK := false, e.Selector.Version == 1
		for j := 0; j+1 < len(fields); j += 2 {
			key, value := fields[j].Value, fields[j+1]
			switch key {
			case "version":
				versionOK = value.ShortTag() == "!!int" && value.Value == strconv.Itoa(e.Selector.Version)
			case "review_above_pence":
				thresholdOK = e.Selector.Version == 2 && value.ShortTag() == "!!int" && value.Value == strconv.FormatInt(e.Selector.ReviewAbovePence, 10)
			}
		}
		if !versionOK || !thresholdOK {
			return fmt.Errorf("lockfile entries[%d]: invalid selector version or threshold", i)
		}
	}
	return nil
}

// Marshal encodes a lockfile.
func Marshal(f File) ([]byte, error) {
	f.Version = f.wireVersion()
	if f.Entries == nil {
		f.Entries = []Entry{}
	}
	var b bytes.Buffer
	b.WriteString("# Written by OpenBox. Do not edit: change the rule text instead.\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(f); err != nil {
		return nil, fmt.Errorf("encode lockfile: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode lockfile: %w", err)
	}
	return b.Bytes(), nil
}

// Write replaces the lockfile atomically under its file lock.
func Write(path string, f File) error {
	return Update(path, func(cur *File) error {
		*cur = f
		return nil
	})
}

// LockPathFor is the file lock that serialises writers of the lockfile at
// path. It lives in the user's cache directory, keyed by a hash of the
// lockfile's resolved path, so nothing but the rule file and its lockfile is
// ever left in a repository.
func LockPathFor(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("lock %s: %w", path, err)
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(dir, filepath.Base(abs))
	}
	cache, err := os.UserCacheDir()
	if err != nil || cache == "" {
		cache = os.TempDir()
	}
	dir := filepath.Join(cache, "openbox", "rule-locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", dir, err)
	}
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+".lock"), nil
}

// Update reads, changes and rewrites the lockfile atomically, holding its
// file lock across the whole read-modify-write so two writers never lose
// each other's entries.
func Update(path string, change func(*File) error) error {
	return UpdateContext(context.Background(), path, change)
}

// UpdateContext lets cancelled compilation stop waiting for storage.
func UpdateContext(parent context.Context, path string, change func(*File) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	lockPath, err := LockPathFor(path)
	if err != nil {
		return err
	}
	lk := flock.New(lockPath, flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(parent, lockWait)
	defer cancel()
	ok, err := lk.TryLockContext(ctx, 25*time.Millisecond)
	if err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}
	if !ok {
		return fmt.Errorf("lock %s: another openbox command is writing it", path)
	}
	defer func() { _ = lk.Unlock() }()
	cur, err := Read(path)
	if err != nil {
		return err
	}
	if err := change(&cur); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := Marshal(cur)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if rulefile.InPrivateRepoStore(path) {
		mode = 0o600
	}
	if err := atomicfile.Write(path, data, mode); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
