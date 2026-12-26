// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package pwshscript

import (
	"fmt"
)

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }

func fmtSscan(s string, a ...any) (int, error) { return fmt.Sscan(s, a...) }
