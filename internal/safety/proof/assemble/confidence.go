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

package assemble

import (
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/lazyregexp"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/pack"
)

// Static tool sets need no maps at process startup. Read and write
// aliases can affect confidence without belonging to the file tool set.
func knownExecTool(tool string) bool {
	switch tool {
	case "shell", "system.run", "exec", "bash", "terminal", "run_command", "execute", "subprocess":
		return true
	}
	return false
}

func knownFileTool(tool string) bool {
	switch tool {
	case "read_file", "write_file", "edit_file", "delete_file", "move_file", "create_file":
		return true
	}
	return false
}

func knownReadTool(tool string) bool {
	switch tool {
	case "read_file", "cat_file", "open_file", "view_file":
		return true
	}
	return false
}

func knownWriteTool(tool string) bool {
	switch tool {
	case "write_file", "edit_file", "delete_file", "move_file", "create_file", "append_file":
		return true
	}
	return false
}

// adjustConfidence adjusts a finding's confidence based on tool name context.
// A shell command pattern in a tool named "shell" is higher confidence than
// the same pattern in a tool named "search_docs".
func adjustConfidence(toolName string, f pack.RuleDefYAML) pack.RuleDefYAML {
	tool := strings.ToLower(toolName)

	switch {
	// Command rules: boost if exec tool, reduce if not
	case hasTag(f.Tags, "execution") || hasTag(f.Tags, "reverse-shell") || hasTag(f.Tags, "destructive"):
		if knownExecTool(tool) {
			f.Confidence = clampConfidence(f.Confidence * 1.05)
		} else if !knownFileTool(tool) {
			f.Confidence = clampConfidence(f.Confidence * 0.8)
		}

	// Path rules: boost if file tool
	case hasTag(f.Tags, "file-sensitive") || hasTag(f.Tags, "system-file"):
		if knownFileTool(tool) {
			f.Confidence = clampConfidence(f.Confidence * 1.05)
		} else if !knownExecTool(tool) {
			f.Confidence = clampConfidence(f.Confidence * 0.85)
		}

	// Cognitive tampering: treat write/delete as high risk, reads as lower-risk.
	case hasTag(f.Tags, "cognitive-tampering"):
		if knownWriteTool(tool) {
			f.Confidence = clampConfidence(f.Confidence * 1.10)
		} else if knownReadTool(tool) {
			f.Confidence = clampConfidence(f.Confidence * 0.65)
			switch f.Severity {
			case "CRITICAL":
				f.Severity = "HIGH"
			case "HIGH":
				f.Severity = "MEDIUM"
			}
		}

		// Credential patterns always stay high regardless of tool.
		// C2 and trust-exploit are tool-agnostic; cognitive rules are adjusted above.
	}

	return f
}

var shellNormalizeReplacer = strings.NewReplacer(
	`""`, "", // empty double-quote pairs
	`''`, "", // empty single-quote pairs
	`\`, "", // stray backslashes
)

var shellVarPattern = lazyregexp.New(`\$\{?\w+\}?`)

func normalizeShell(s string) string {
	n := shellNormalizeReplacer.Replace(s)
	// Expand globs: replace ? with each common character so /etc/shad?w → /etc/shadow
	n = strings.ReplaceAll(n, "?", "o")
	// Strip variable references: ${P}/shadow → /shadow, $HOME/.ssh → /.ssh
	n = shellVarPattern.ReplaceAllString(n, "")
	return n
}

func hasTag(tags []string, tag string) bool {
	for _, t := range tags {
		if t == tag {
			return true
		}
	}
	return false
}

func clampConfidence(c float64) float64 {
	if c > 1.0 {
		return 1.0
	}
	if c < 0.0 {
		return 0.0
	}
	return c
}
