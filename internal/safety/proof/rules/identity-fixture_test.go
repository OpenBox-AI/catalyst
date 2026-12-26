// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package rules

import (
	"os"
	"path/filepath"
)

// HardLinkFixture is an in-memory IdentityFunc for tests: File adds a single
// link file, Link gives several paths one inode. Paths match exactly.
type HardLinkFixture struct {
	ids  map[string]FileID
	next uint64
	// Calls counts Identity reads (a test of the one-stat bound).
	Calls int
}

// NewHardLinkFixture returns an empty fixture.
func NewHardLinkFixture() *HardLinkFixture {
	return &HardLinkFixture{ids: map[string]FileID{}}
}

// File records each path as its own file with one link.
func (f *HardLinkFixture) File(paths ...string) *HardLinkFixture {
	for _, p := range paths {
		f.next++
		f.ids[p] = FileID{Dev: 1, Ino: f.next, Links: 1}
	}
	return f
}

// Link records the paths as hard links of one file.
func (f *HardLinkFixture) Link(paths ...string) *HardLinkFixture {
	f.next++
	for _, p := range paths {
		f.ids[p] = FileID{Dev: 1, Ino: f.next, Links: uint64(len(paths))}
	}
	return f
}

// Identity implements IdentityFunc.
func (f *HardLinkFixture) Identity(path string) (FileID, bool) {
	f.Calls++
	id, ok := f.ids[path]
	return id, ok
}

// WriteHardLinkHome lays out a home on disk for identity tests (the disk
// twin of HardLinkFixture): each member, relative to home, becomes a one-line
// file, then each link name (relative to home) a hard link of its member.
// linked is false, with no error, when the file system makes no hard links
// (the caller skips).
func WriteHardLinkHome(home string, members []string, links map[string]string) (linked bool, err error) {
	for _, m := range members {
		p := filepath.Join(home, filepath.FromSlash(m))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return false, err
		}
		if err := os.WriteFile(p, []byte("k\n"), 0o600); err != nil {
			return false, err
		}
	}
	for name, member := range links {
		p := filepath.Join(home, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return false, err
		}
		if os.Link(filepath.Join(home, filepath.FromSlash(member)), p) != nil {
			return false, nil
		}
	}
	return true, nil
}
