# Rules notice: open client, closed rules

This repository holds two kinds of material under different terms.

## Client code: Apache License 2.0

Everything in this repository is licensed under the [Apache License 2.0](../LICENSE), except the files
listed below.

## OpenBox rules: proprietary

The following files are proprietary to OpenBox AI. They are not licensed under the Apache License 2.0,
and no licence to copy, modify or redistribute them separately from an official OpenBox release is
granted:

| Path | What it is |
|---|---|
| `internal/safety/blocklist/release/blocklist.json` | the measured block list: the rules OpenBox promotes to block in the hook |
| `internal/safety/blocklist/release/*.sig` | the development signatures over the block list and the check catalogue; a release build links the release signatures at build time instead |
| `internal/safety/builtin/catalogue/checks.json` | the built-in check catalogue metadata: titles, severities, categories, preset modes |

Each release ships these files signed. The `openbox` binary checks the signatures offline against a
public key compiled into it. This is a build-integrity check: it detects a binary assembled from rule
files the release did not sign. It is not tamper-proofing against someone who controls the machine.

Development builds made from this repository embed these files signed with a throwaway development
key. Only an official release carries the release signatures, which the release workflow makes at
tag time and links into the binary; they are never committed. After editing `blocklist.json` or
`checks.json`, re-sign the development files with `go run ./tools/blocklist-sign dev`.

## Third-party rules: MIT

The vendored Agent Threat Rules corpus under `third_party/atr/` stays under its own
[MIT licence](../third_party/atr/LICENSE). Choosing which of those rules the block list promotes is
OpenBox's work; the rules themselves remain MIT.

The PanGuard proxy verdict policy, the guard daemon's response-action ceiling, and local skill checks adapted in
`internal/safety/atr/runtime-verdict.go` and
`internal/safety/systemscan/panguard-*.go` retain the
[PanGuard MIT notice](../third_party/panguard/LICENSE).
