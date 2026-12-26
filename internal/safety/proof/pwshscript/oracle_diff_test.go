// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package pwshscript

func mustParse(text string, d Dialect) *Script {
	sc, _ := Parse(text, Options{Dialect: d})
	return sc
}

// diffProjection returns "" when the two projections match structurally, else
// the name of the first disagreement bucket.
