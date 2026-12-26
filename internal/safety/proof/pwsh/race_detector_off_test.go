// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

//go:build !race

package pwsh

// raceDetector is false outside a -race build: the wall-clock bounds apply.
const raceDetector = false
