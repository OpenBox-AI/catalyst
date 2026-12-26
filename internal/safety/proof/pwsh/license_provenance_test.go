// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package pwsh

import (
	"os"
	"strings"
	"testing"
)

func TestParserLicenseProvenance(t *testing.T) {
	raw, err := os.ReadFile("../../../../LICENSES/THIRD-PARTY-GO.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"f260eb9c31ec72c5282f98e5ea24d9be4f8d7536",
		"7c77a44a8acd9b41fdc209864a8016b3d430b5d0e09309818d5b7444336df744",
		"https://github.com/PowerShell/PowerShell/blob/v7.6.6/LICENSE.txt",
		"Copyright (c) Microsoft Corporation.",
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("missing PowerShell attribution %q", want)
		}
	}
}
