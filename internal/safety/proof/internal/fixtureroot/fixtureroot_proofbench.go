// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

//go:build proofbench

package fixtureroot

import (
	"os"
	"path"
	"strings"
)

// mutableRoots are the trees other processes write to while a benchmark runs.
// Everything else a decision reads (/etc, the fixture home, the policy files)
// is the same on every box.
var mutableRoots = []string{"/tmp", "/var/tmp", "/dev/shm", "/private/tmp", "/private/var/tmp"}

func fixtureRoot() string {
	r := os.Getenv("PROOFBENCH_FIXTURE_ROOT")
	if r == "" {
		return ""
	}
	if !path.IsAbs(r) || path.Clean(r) == "/" {
		return "-"
	}
	return path.Clean(r)
}

// Map sends a path under a mutable system root to the fixture tree.
func Map(name string) string {
	if Unreadable() {
		return ""
	}
	root := fixtureRoot()
	if root == "-" {
		return ""
	}
	observe(name)
	if root == "" {
		return name
	}
	for _, m := range mutableRoots {
		if name == m || strings.HasPrefix(name, m+"/") {
			if clean := path.Clean(name); clean != m && !strings.HasPrefix(clean, m+"/") {
				return ""
			}
			return root + name
		}
	}
	return name
}

// Unmap undoes Map for a path a read returned (a link target, a resolved path).
func Unmap(name string) string {
	root := fixtureRoot()
	if root != "" && strings.HasPrefix(name, root+"/") {
		return name[len(root):]
	}
	return name
}
