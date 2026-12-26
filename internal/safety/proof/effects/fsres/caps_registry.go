// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package fsres

import "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/bounded"

var _ = bounded.Register("fsres.maxLinkDepth", bounded.Depth, int(maxLinkDepth))
