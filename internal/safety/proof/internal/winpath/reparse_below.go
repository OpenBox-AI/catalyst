// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package winpath

import (
	"errors"
	"fmt"
	"strings"
)

var errNotBelowRoot = errors.New("not below the root")

// SameWindowsPath compares two Windows paths case-insensitively as NTFS
// compares names (EqualNames, not Unicode folding: ), with
// the \\?\ (and \\?\UNC\) prefix, forward slashes and a trailing separator
// normalised.
func SameWindowsPath(a, b string) bool {
	return EqualNames(plainWindowsPath(a), plainWindowsPath(b))
}

// plainWindowsPath is path with backslashes, without the \\?\ prefix
// (\\?\UNC\server becomes \\server) and without a trailing separator other
// than a drive root's.
func plainWindowsPath(path string) string {
	path = strings.ReplaceAll(strings.TrimSpace(path), "/", `\`)
	switch {
	case len(path) >= 8 && strings.EqualFold(path[:8], `\\?\UNC\`):
		path = `\\` + path[8:]
	case strings.HasPrefix(path, `\\?\`):
		path = path[4:]
	}
	for len(path) > 3 && strings.HasSuffix(path, `\`) {
		path = path[:len(path)-1]
	}
	return path
}

// windowsRelativeBelow is the elements of path below root. Each element of
// root is compared with the element of path at its place by name, as NTFS
// compares names (EqualNames): a byte prefix under strings.EqualFold took a
// folder named with a Kelvin sign for the k-spelled folder beside it
// .
func windowsRelativeBelow(root, path string) ([]string, error) {
	rootParts := strings.Split(strings.TrimSuffix(root, `\`), `\`)
	pathParts := strings.Split(path, `\`)
	if len(pathParts) <= len(rootParts) {
		return nil, fmt.Errorf("%w: %s is not below %s", errNotBelowRoot, path, root)
	}
	for i, part := range rootParts {
		if !EqualNames(part, pathParts[i]) {
			return nil, fmt.Errorf("%w: %s is not below %s", errNotBelowRoot, path, root)
		}
	}
	parts := pathParts[len(rootParts):]
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, fmt.Errorf("%w: %s has an empty, . or .. element", errNotBelowRoot, path)
		}
	}
	return parts, nil
}
