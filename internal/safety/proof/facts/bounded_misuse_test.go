// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package facts

import "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/bounded"

// A misused bounded.Counter in this package panics under go test
// (bounded.TestAdopters).
func init() { bounded.PanicOnMisuse(true) }
