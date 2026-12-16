// Package atrcorpus embeds the vendored Agent Threat Rules corpus (MIT; see
// LICENSE) at one pinned tag: the rule files, the generated catalogue and the
// provenance files. It lives outside internal/ because go:embed cannot reach a
// parent directory; only the ATR engine and the atr-* tools may import it.
//
// Nothing here is edited by hand: the corpus changes only through the
// reviewed corpus-bump change described in README.md.
package atrcorpus

import "embed"

// FS holds LICENSE, TAG, SOURCE, rules.json and rules/<category>/<id>.yaml.
//
//go:embed LICENSE TAG SOURCE rules.json rules
var FS embed.FS

// Tag and Commit pin the corpus; they equal the TAG file and SOURCE's commit.
const (
	Tag    = "v4.3.1"
	Commit = "2930afc985d6faec0c16fdf09427d76ad3201472"
)
