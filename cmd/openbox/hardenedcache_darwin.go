//go:build darwin

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// Every write of the seal generations to the Keychain checks that the
// binaries named in the item's access list are hardened (checkAccessList runs
// codesign twice for each), and a demotion's lift writes from the hook that
// notices it, so the same binaries would be checked by one hook process after
// another. Only administrator-owned binaries are ever named (rootOwnedBinaries),
// so they are hashed and checked where they are: nothing but an administrator
// can swap such a file between the hash and codesign, and a copy in a folder
// the agent owns would be the weaker thing. A binary that passed is remembered
// by the hash of its content: the hardened-runtime flag and the entitlements
// are inside the signed file, so the same bytes give the same answer. The
// memory is a file in the OpenBox home that the agent can write, so each entry
// is signed with the approval key (an entry the agent writes does not verify
// and the binary is checked in full); only a pass is remembered, never a
// failure; any problem reading the binary or the file is a full check. Within
// a process the whole check runs once for a set of binaries, not once per item
// written.
const hardenedKind = "codesign.hardened"

// hardenedCacheFile is the memory's name in the OpenBox home.
const hardenedCacheFile = "hardened-runtime.json"

// maxHardenedEntries bounds the memory: the engine and the running binary, with
// room for the ones they replace.
const maxHardenedEntries = 16

type hardenedFields struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type hardenedEntry struct {
	hardenedFields
	Sig string `json:"sig"`
}

// hardenedChecked is the set of binaries this process already passed.
var hardenedChecked struct {
	mu  sync.Mutex
	key string
}

// checkAccessListRemembered is checkAccessList for the binaries not already
// remembered as having passed it for their present content.
func checkAccessListRemembered(trusted []string) error {
	key := hardenedKey(trusted)
	hardenedChecked.mu.Lock()
	passed := hardenedChecked.key == key
	hardenedChecked.mu.Unlock()
	if passed {
		return nil
	}
	if err := checkAccessListFile(trusted); err != nil {
		return err
	}
	hardenedChecked.mu.Lock()
	hardenedChecked.key = key
	hardenedChecked.mu.Unlock()
	return nil
}

// hardenedKey identifies the binaries and the state they are in, so a binary
// replaced during a long-lived process is not taken for the one that passed.
func hardenedKey(trusted []string) string {
	var b strings.Builder
	for _, p := range trusted {
		b.WriteString(p)
		if fi, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "|%d|%d", fi.Size(), fi.ModTime().UnixNano())
		}
		b.WriteByte(0)
	}
	return b.String()
}

func checkAccessListFile(trusted []string) error {
	path, err := hardenedCachePath()
	if err != nil {
		return checkAccessList(trusted)
	}
	entries := readHardenedEntries(path)
	changed := false
	for _, bin := range trusted {
		sum, err := fileSHA256(bin)
		if err != nil {
			// Not readable here: the full check on the binary itself, and no
			// memory of it.
			if err := checkAccessList([]string{bin}); err != nil {
				return err
			}
			continue
		}
		if rememberedHardened(entries, bin, sum) {
			continue
		}
		if err := checkAccessList([]string{bin}); err != nil {
			return err
		}
		sig, err := approvalsig.Seal(hardenedKind, hardenedFields{Path: bin, SHA256: sum})
		if err != nil {
			continue
		}
		entries = withHardened(entries, hardenedEntry{hardenedFields{Path: bin, SHA256: sum}, sig})
		changed = true
	}
	if changed {
		writeHardenedEntries(path, entries)
	}
	return nil
}

func hardenedCachePath() (string, error) {
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, hardenedCacheFile), nil
}

func readHardenedEntries(path string) []hardenedEntry {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 1<<20 {
		return nil
	}
	var entries []hardenedEntry
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	return entries
}

func rememberedHardened(entries []hardenedEntry, path, sum string) bool {
	for _, e := range entries {
		if e.Path == path && e.SHA256 == sum && approvalsig.Check(hardenedKind, e.hardenedFields, e.Sig) == nil {
			return true
		}
	}
	return false
}

// withHardened puts e in entries in place of the earlier entry of its path, and
// keeps the newest maxHardenedEntries.
func withHardened(entries []hardenedEntry, e hardenedEntry) []hardenedEntry {
	out := make([]hardenedEntry, 0, len(entries)+1)
	for _, old := range entries {
		if old.Path != e.Path {
			out = append(out, old)
		}
	}
	out = append(out, e)
	if len(out) > maxHardenedEntries {
		out = out[len(out)-maxHardenedEntries:]
	}
	return out
}

// writeHardenedEntries is best effort: a memory that cannot be written costs
// the next process a full check.
func writeHardenedEntries(path string, entries []hardenedEntry) {
	raw, err := json.Marshal(entries)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	_ = atomicfile.Write(path, append(raw, '\n'), 0o600)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
