// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package fixtureroot

import (
	"sync"
	"sync/atomic"
)

// A remote request or a replay has no authority to inspect this host's
// files. Unread scopes that restriction to the caller and any workers
// launched via Go. Ordinary calls pay one atomic load. On Linux and Windows
// the worker is pinned to its thread for the lifetime of this scope.
var (
	unreadActive atomic.Int64
	// unreadIDs counts, by key (unreadKey), the Unread calls the goroutine
	// of that key is inside. Only the goroutine itself changes its entry.
	unreadIDs sync.Map // uint64 -> int
)

// Unread runs fn with no file system for the goroutine that runs it.
func Unread(fn func()) {
	// Keep the thread pinned until its entry is removed. Register the unlock
	// immediately so even a panic while setting up the entry releases it.
	unlock := lockUnreadKey()
	defer unlock()
	id := unreadKey()
	depth, _ := unreadIDs.Load(id)
	n, _ := depth.(int)
	unreadIDs.Store(id, n+1)
	unreadActive.Add(1)
	defer func() {
		if n <= 0 {
			unreadIDs.Delete(id)
		} else {
			unreadIDs.Store(id, n)
		}
		unreadActive.Add(-1)
	}()
	fn()
}

// Unreadable reports whether the calling goroutine runs inside Unread.
func Unreadable() bool {
	if unreadActive.Load() == 0 {
		return false
	}
	depth, _ := unreadIDs.Load(unreadKey())
	n, _ := depth.(int)
	return n > 0
}

// Go starts fn in a new goroutine that reads as its caller does: inside
// Unread when the caller is.
func Go(fn func()) {
	if !Unreadable() {
		go fn()
		return
	}
	go Unread(fn)
}
