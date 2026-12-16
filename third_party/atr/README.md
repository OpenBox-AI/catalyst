# Agent Threat Rules corpus (vendored)

Upstream: https://github.com/Agent-Threat-Rule/agent-threat-rules, licensed MIT (`LICENSE`, copied
verbatim). Pinned at the tag in `TAG`; `SOURCE` records the URL, tag, commit, the sha256 of the
codeload tarball for that tag, and the earlier tag whose rule files are byte-identical.

The [PanGuard dependency snapshots](releases/SOURCES.txt) pin the rule inputs
for each PanGuard-compatible scan and runtime entry point. The catalogue
and independent Organization block lists use the corpus described below.

| Path | What | Produced by |
|---|---|---|
| `rules/` | the upstream rule files, byte-identical to the pinned commit | copied from a clone |
| `reference/src/` | the upstream TypeScript engine sources the Go engine is ported from; read-only reference, never built here | copied from a clone |
| `SHA256SUMS` | checksums of `rules/`, `reference/` and `LICENSE` (`shasum -a 256 -c SHA256SUMS`) | `find rules reference LICENSE -type f \| sort \| xargs shasum -a 256` |
| `rules.json` | the catalogue: one row per rule (id, title, category, severity, status, `effective`, source type, condition fields, references, lane, `sync_eligible`, `engine_gap`, `pattern_hash`, file) | `go run ./tools/atr-catalogue` |
| `oracle/` | per-case verdicts of the upstream TypeScript engine, the held-out set, and `run.sh`, which regenerates them in an isolated container | `tools/atr-catalogue/oracle/RUNBOOK.md` |
| `corpus.go` | package `atrcorpus`: embeds `LICENSE`, `TAG`, `SOURCE`, `rules.json` and `rules/` | hand-written shim |

`effective` means the rule's status is neither `draft` nor `deprecated` (the definition upstream's
`stats.json` uses). `pattern_hash` is sha256 over the rule's regex patterns, sorted and joined with
NUL. Without a measured lanes file, `lane` is a provisional Go `regexp` compile probe and
`sync_eligible` equals `lane == "re2"`; the ATR engine's lanes file replaces all three lane fields.

Upstream code is untrusted: it is never executed on a developer machine. The oracle is generated
inside a container with no network and a read-only checkout (see the runbook).

Bump only through the reviewed corpus-bump change: vendor the new tag, regenerate `SHA256SUMS`, the
catalogue, the oracle, the lane table and the parity report, update `Tag` and `Commit` in
`corpus.go`, and review the catalogue diff. Never edit a vendored file by hand.
