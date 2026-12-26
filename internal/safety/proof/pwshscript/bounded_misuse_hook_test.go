// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package pwshscript

import "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/bounded"

// A misused bound Counter panics where it is made in this package's tests
// (bounded.TestAdopters checks every package that imports bounded).
func init() { bounded.PanicOnMisuse(true) }
