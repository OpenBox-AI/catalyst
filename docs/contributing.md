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

Install Xcode Command Line Tools, stable Rust, and the [Tauri prerequisites](https://v2.tauri.app/start/prerequisites/). From the repo root:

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

The result is `desktop/src-tauri/target/debug/bundle/macos/OpenBox.app`. A debug bundle is for local testing. Follow the [desktop guide](../desktop/README.md) for fixture mode. Review generated fixture changes and rerun synchronization to ensure they are stable.

### Test the autonomous action judge with Jev-Style

1. Start with an isolated hook replay. This exercises reviewed retries across Claude Code, Codex, and Muse Code.

```bash
go test ./cmd/openbox -run '^TestCatalystWorkflowDecisionHookReplay$' -count=1
```

2. Measure unnecessary holds and missed findings with the fixture scorer. Inspect the per-check results even when the suite passes.

```bash
OPENBOX_TEST_CATALYST_PROVIDERS=claude-code,codex,muse go test -count=1 -v \
  -run '^TestCatalyst(Corpus|SessionCompletes)$' ./internal/adapters/common/hookflow
```

3. [Build the scorer](../desktop/scripts/build-jev-scorer.sh) for the target and set
`OPENBOX_JEV_BUNDLE_DIR` when packaging. Desktop stages only the scorer. The script needs CMake
and fetches the pinned llama.cpp unless `LLAMA_CPP_SOURCE` names a clean checkout of it.
Release builds do this for all four desktop targets.
The following opt-in test downloads one model to a disposable macOS root.

```bash
export OPENBOX_JEV_BUNDLE_DIR=/absolute/path/to/staged-jev
desktop/scripts/build-jev-scorer.sh aarch64-apple-darwin "$OPENBOX_JEV_BUNDLE_DIR"
OPENBOX_TEST_JEV_BUNDLE="$OPENBOX_JEV_BUNDLE_DIR" OPENBOX_TEST_JEV_DOWNLOAD=1 \
  go test ./cmd/openbox -run '^TestDesktopSetupInstallsPinnedJevCompanion$' -count=1 -v
```

For offline native tests, set `OPENBOX_TEST_JEV_BUNDLE` to a test fixture
directory containing the scorer and the applicable [pinned weights](../internal/lms/jevbundle.go).
The adapter test uses 0.8B and the shared lifecycle test uses 2B in separate roots.
Check for skipped tests. Check available memory before enabling Metal with `-DGGML_METAL=ON`.

```bash
go test ./internal/lms -run '^Test(InstalledJevStyleDecisionAdapter|JevSharedNativeLifecycle)$' -count=1 -v
```

For native quality and hook replays, point `OPENBOX_TEST_JEV_BUNDLE` at a
directory containing the native scorer and **one** pinned model under its
installed filename. Run once per model size. The hooks use an isolated managed
root. The quality tests report unavailable scores separately from undecided
answers and wrong decisions. A successfully installed model can still fail the
90% quality requirement.

```bash
go test -count=1 -v ./internal/lms -run '^TestJev(VerifiedReadWithInstalledModel|NativeMissingHistory|NativeDecisionHoldout|NativeDecisionQuality)$'
go test -count=1 -timeout 20m -v ./cmd/openbox -run '^TestCatalyst(LocalFactsWithInstalledJev|InspectionWithInstalledJev|HookDecisionHoldout|CodexDecisionHoldout)$'
```

## Test

Run the smallest affected test first. The full local CI run includes these commands from the repository root:

```bash
go build ./...
go vet ./...
go test -race -count=1 -timeout 30m -p 2 ./...
```

Keep `-count=1` because the test cache misses file reads by child processes. The two-package limit keeps toolchain-copy tests within their setup deadline. Use `OPENBOX_TEST_NODE` to select an absolute Node 24 executable if necessary.

## Conventions

- Use flat lowercase Go filenames. Reserve suffixes for Go conventions such as `_test.go` and `_unix.go`. Use kebab-case for other files.
- Discuss dependency-guard changes before widening an allowlist. Keep test data synthetic and verify wire claims against the bytes received.
- Use one focused Conventional Commit per change. Preserve license notices and [rules exceptions](../LICENSES/RULES-NOTICE.md).

## Adding a coding tool

1. Implement native payloads, mapping, hook responses, and installation under [adapters](../internal/adapters/). Put shared behavior in the common packages.
2. Register the tool in [provider](../internal/provider/). Check provider-specific command, lane, diagnostics, and uninstall switches in [the CLI](../cmd/openbox/).
3. Add [conformance tests](../internal/conformance/) and update [provider coverage](coverage.md).

Development and release CI run privately. See [Contributing](../CONTRIBUTING.md).
