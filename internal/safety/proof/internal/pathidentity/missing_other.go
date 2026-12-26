// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

//go:build !windows

package pathidentity

func sameMissingPath(left, right string) bool {
	return left == right
}
