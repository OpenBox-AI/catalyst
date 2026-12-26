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

package pack

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	decide "github.com/openbox-ai/openbox-shift-left/internal/safety/proof"
)

// The bundled packs carry no tiers.yaml: each keeps
// the built-in column and its manifest names its tier. A copy that carries
// its tier's built-in column as tiers.yaml loads it, and the
// column names the pack's own tier.

// A tiers.yaml that does not pass decide's schema check refuses the pack
// with invalid_tiers; a pack without one loads with no column.
func TestRulePackTiersAreChecked(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pack")
	if err := os.CopyFS(dir, os.DirFS("defaults")); err != nil {
		t.Fatal(err)
	}
	write := func(rel, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rp, err := LoadRulePack(dir)
	if err != nil {
		t.Fatalf("pack without tiers.yaml: %v", err)
	}
	if rp.Tiers != nil {
		t.Fatal("pack without tiers.yaml got a column")
	}
	write(decide.TiersFile, "version: 1\ntier: default\nrows:\n  - id: truncated\n    per_user: {floor: allow, levels: false}\n    managed: {floor: alert, levels: false}\n")
	_, err = LoadRulePack(dir)
	var packErr *RulePackError
	if !errors.As(err, &packErr) || packErr.Code != "invalid_tiers" {
		t.Fatalf("silent-allow tiers.yaml: err = %v, want invalid_tiers", err)
	}
}
