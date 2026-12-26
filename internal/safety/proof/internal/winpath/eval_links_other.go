// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

//go:build !windows

package winpath

import "path/filepath"

// evalLinks is filepath.EvalSymlinks: only Windows has links (junctions)
// that it does not follow.
func evalLinks(path string) (string, error) { return filepath.EvalSymlinks(path) }

// finalPath is evalLinks: no drive letters to keep.
func finalPath(path string) (string, error) { return evalLinks(path) }
