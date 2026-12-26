// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package semantic

import "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/bounded"

// The caps the projection cuts the fact-only sections at (sql_facts, kube),
// reported through FactOnlyCuts (T20 review P1-1, P3-2). The other
// projection limits fail the projection and are not cuts.
var (
	_ = bounded.Register("semantic.maxSQLFacts", bounded.Items, maxSQLFacts)
	_ = bounded.Register("semantic.maxSQLFactValues", bounded.Items, maxSQLFactValues)
	_ = bounded.Register("semantic.maxSQLFactStatements", bounded.Items, maxSQLFactStatements)
	_ = bounded.Register("semantic.maxKube", bounded.Items, maxKube)
	_ = bounded.Register("semantic.maxScalarBytes", bounded.Bytes, maxScalarBytes)
	_ = bounded.Register("semantic.maxArchiveLineages", bounded.Items, int(maxArchiveLineages))
	_ = bounded.Register("semantic.maxArgumentsPerCommand", bounded.Items, int(maxArgumentsPerCommand))
	_ = bounded.Register("semantic.maxArgvBytes", bounded.Bytes, int(maxArgvBytes))
	_ = bounded.Register("semantic.maxArgvItems", bounded.Items, int(maxArgvItems))
	_ = bounded.Register("semantic.maxArtifacts", bounded.Items, int(maxArtifacts))
	_ = bounded.Register("semantic.maxCommands", bounded.Items, int(maxCommands))
	_ = bounded.Register("semantic.maxComprehensionDepth", bounded.Depth, int(maxComprehensionDepth))
	_ = bounded.Register("semantic.maxDataFlows", bounded.Items, int(maxDataFlows))
	_ = bounded.Register("semantic.maxExpressionBytes", bounded.Bytes, int(maxExpressionBytes))
	_ = bounded.Register("semantic.maxExpressionNodes", bounded.Items, int(maxExpressionNodes))
	_ = bounded.Register("semantic.maxExpressionRunes", bounded.Items, int(maxExpressionRunes))
	_ = bounded.Register("semantic.maxIssues", bounded.Items, int(maxIssues))
	_ = bounded.Register("semantic.maxNetwork", bounded.Items, int(maxNetwork))
	_ = bounded.Register("semantic.maxOperationsPerCommand", bounded.Items, int(maxOperationsPerCommand))
	_ = bounded.Register("semantic.maxPaths", bounded.Items, int(maxPaths))
	_ = bounded.Register("semantic.maxRedirectsPerCommand", bounded.Items, int(maxRedirectsPerCommand))
	_ = bounded.Register("semantic.maxRegexBytes", bounded.Bytes, int(maxRegexBytes))
	_ = bounded.Register("semantic.maxRuleStaticCost", bounded.Time, int(maxRuleStaticCost))
	_ = bounded.Register("semantic.maxWrappersPerCommand", bounded.Items, int(maxWrappersPerCommand))
)
