# Contributing

## Set up

1. Install Git, Python 3, a SHA-256 utility, and the Go toolchain in [go.mod](../go.mod). The full Go suite also needs Node 24.15 or newer **24.x** and npm.
2. Clone the repo and install the locked dependencies. For a release fix, select the release tag first.

```bash
git clone https://github.com/OpenBox-AI/catalyst.git
cd catalyst
go mod download
npm ci --prefix desktop
go run ./cmd/openbox version
```

3. Work from the repository root. Building does not install hooks. Use a dedicated test account for onboarding, installation, and live desktop checks. On macOS, use the packaged sidecar for protected changes because a plain Go build lacks the helper's signing identity.

### Desktop development (macOS)

Install Xcode Command Line Tools, CMake 3.20+, stable Rust, and the [Tauri prerequisites](https://v2.tauri.app/start/prerequisites/). From the repo root:

```bash
rustup component add clippy
cd desktop
npm run sync-fixtures
npm test
npm run lint
cargo test --locked --manifest-path src-tauri/Cargo.toml
cargo clippy --locked --manifest-path src-tauri/Cargo.toml --all-targets -- -D warnings
cargo test --locked --manifest-path native/Cargo.toml
npm run tauri build -- --debug --bundles app
```

The result is `desktop/src-tauri/target/debug/bundle/macos/Catalyst.app`. A debug bundle is for local testing. Follow the [desktop guide](../desktop/README.md) for fixture mode. Review generated fixture changes and rerun synchronization to ensure they are stable.

### Test the autonomous action judge with Jev-Style

Native builds need CMake 3.20+ and a C++ toolchain. Windows GPU builds also
need a matching Vulkan SDK. Check the [scorer builder](../desktop/scripts/build-jev-scorer.sh)
for target requirements. To exercise the shared decision flow locally, run
this test from the repository root.

```sh
go test ./cmd/openbox -run '^TestCatalystWorkflowDecisionHookReplay$' -count=1
```

## Conventions

- Use flat lowercase Go filenames. Reserve suffixes for Go conventions such as `_test.go` and `_unix.go`. Use kebab-case for other files.
- Discuss dependency-guard changes before widening an allowlist. Keep test data synthetic and verify wire claims against the bytes received.
- Use one focused Conventional Commit per change. Preserve license notices and [rules exceptions](../LICENSES/RULES-NOTICE.md).

## Adding a coding tool

1. Implement native payloads, mapping, hook responses, and installation under [adapters](../internal/adapters/). Put shared behavior in the common packages.
2. Register the tool in [provider](../internal/provider/). Check provider-specific command, lane, diagnostics, and uninstall switches in [the CLI](../cmd/openbox/).
3. Add [conformance tests](../internal/conformance/) and update [provider coverage](coverage.md).

