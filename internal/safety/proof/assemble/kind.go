// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0

// Modified by OpenBox AI in 2026: adapted for Catalyst.

package assemble

import (
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
)

func effectProofKind(kind string) proof.ProofKind {
	switch effects.Kind(kind) {
	case effects.KindRead:
		return proof.KindRead
	case effects.KindAppend:
		return proof.KindAppend
	case effects.KindDelete:
		return proof.KindDelete
	case effects.KindLink:
		return proof.KindLink
	case effects.KindExec, effects.KindOpaque:
		return proof.KindExec
	case effects.KindNetworkSend:
		return proof.KindSend
	case effects.KindNetworkFetch:
		return proof.KindFetch
	case effects.KindPermissionChange:
		return proof.KindPerm
	default:
		return proof.KindWrite
	}
}
