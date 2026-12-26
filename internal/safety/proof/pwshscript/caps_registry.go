// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package pwshscript

import "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/bounded"

// The caps of this reader package, one line each (the cap
// registry: bounded.Register, checked by bounded.TestCapRegistry). A new
// max* cap this package compares a count against is added here.
var (
	_ = bounded.Register("pwshscript.maxDepth", bounded.Depth, int(maxDepth))
	_ = bounded.Register("pwshscript.maxInput", bounded.Items, int(maxInput))
	_ = bounded.Register("pwshscript.maxPortNesting", bounded.Depth, maxPortNesting)
)
