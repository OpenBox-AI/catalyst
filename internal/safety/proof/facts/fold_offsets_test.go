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

package facts

import (
	"strings"
	"testing"
)

// an offset found in a case-folded copy of a text cuts the text
// itself. U+023A lowers to a 3-byte letter (the copy grows: the cut runs past
// the end and panics); U+212A and U+0130 lower to ASCII k and i (the copy
// shrinks: the cut lands early and a reading is missed).
const (
	RegressionGrow   = "\u023a"
	RegressionKelvin = "\u212a"
	RegressionDotI   = "\u0130"
)

func RegressionNoPanic(t *testing.T, name string, run func()) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("%s panicked: %v", name, recovered)
		}
	}()
	run()
}

func RegressionInput(text string) Input {
	return Input{Tool: "Bash", Command: text, CWD: "/home/u/work", ActiveHome: "/home/u"}
}

func TestRegressionAzureRoleAssignmentGrowingLetterDoesNotPanic(t *testing.T) {
	resource := "/subscriptions/" + strings.Repeat(RegressionGrow, 64) +
		"/providers/Microsoft.Authorization/roleAssignments/x"
	RegressionNoPanic(t, "exactAzureRoleAssignmentIdentity", func() {
		parent, _, ok := exactAzureRoleAssignmentIdentity(resource)
		if want := "/subscriptions/" + strings.Repeat(RegressionGrow, 64); ok && parent != want {
			t.Errorf("exactAzureRoleAssignmentIdentity(%q) parent %q, want %q", resource, parent, want)
		}
	})
}

// ASCII text reads as before (the fold is the same byte for byte).
