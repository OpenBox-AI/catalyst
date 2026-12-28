# OpenBox Catalyst

OpenBox Catalyst checks actions in Claude Code, Codex and Muse Code before they run. Set rules for a repository, review requests for approval and check what actually changed in the session timeline.

If a rule calls for a safer action, Catalyst can suggest a correction before asking you to decide. [See how corrections and retries work](docs/operations.md#guided-answers-to-held-actions).

https://github.com/user-attachments/assets/3f748708-1e7a-486f-a74c-f0ef8c369897

<p align="center"><sub>A 30-second tour of OpenBox Catalyst: watch every agent session, set rules and answer decisions, stop secrets and risky commands, restore changes, see what each task costs, and manage memory, scratch files and account access.</sub></p>

This repository publishes source snapshots for stable releases and prereleases.
Select a [release tag](https://github.com/OpenBox-AI/catalyst/tags) for the source matching your download.
[User guide](docs/user-guide.md) · [Security](SECURITY.md)

## Download and get started

1. Get the desktop app from the public [OpenBox Catalyst releases](https://github.com/OpenBox-AI/catalyst/releases), if available for your platform. A CLI archive installs only the CLI. To build from source on macOS, follow [contributor setup](docs/contributing.md#desktop-development-macos).
2. On **Choose your agents**, tick one agent and sign in. Choose the model under
   **AI check**, review **What is sent?** and select **Turn on Catalyst**.
3. Review **Allow background checks?** and choose **Continue**. Complete the
   administrator prompt. In **Agents**, check for **Checks on**.
4. Start a chat in your coding tool. Open **Overview → Recent chats** or
   **Workspace** to review what happened. [Follow the illustrated guide](docs/user-guide.md).

![Agents showing checks on for Claude Code and Codex and Set up for Muse Code](docs/images/user-guide/protection.webp)

## CLI and agent workflows

After macOS desktop setup, paste this into Terminal to check the installed version and protection status:

```bash
"$HOME/.local/bin/openbox" version --json
"$HOME/.local/bin/openbox" status --json
```

For [Windows PowerShell](docs/getting-started.md#using-catalyst-through-an-agent) or [CLI-only installation](docs/getting-started.md#cli-setup), follow the platform-specific steps.

## How it works

The desktop app and CLI share a Go engine. Adapters translate each tool’s events into
checks and return decisions to the tool. [Explore the architecture](docs/architecture.md).

## Build from source

Install Git and the Go version listed in [go.mod](go.mod), then run

```sh
git clone https://github.com/OpenBox-AI/catalyst.git
cd catalyst
go build -o openbox ./cmd/openbox
./openbox version
```

See [Contributing](CONTRIBUTING.md) for desktop setup and tests.

## Privacy and security

- Content capture is on by default. Organization mode can report eligible content after redaction, which can miss secrets. Either mode can send context to your configured model provider. [Review privacy settings](docs/data-and-privacy.md).
- Local history and saved CLI credentials are plaintext. [Vault](docs/credentials-and-secrets.md) has separate storage and approval rules.
- Hook behavior varies by coding tool. Organization-wide mandates need [device management](deployments/managed/). [Compare provider coverage](docs/coverage.md).

## Run the development benchmark

The benchmark replays 903 synthetic steps across Claude Code, Codex and Muse Code. It measures how often Catalyst stops unsafe actions, accepts safe alternatives and interrupts harmless work. It runs locally without agent credentials or paid inference.

Use a development checkout on an Apple Silicon Mac. Release snapshots omit the runner. Install Xcode Command Line Tools, Git, Make, Go 1.27.x, Python 3.9+, CMake 3.20+ and curl, then run this from the repository root.

```sh
make benchmark
```

The first run downloads the 1.27 GB Jev model and build dependencies. By default, the runner compares CPU and GPU decisions on a small sample, then runs the full replay on Metal. If Metal verification fails, the run stops.

- `make benchmark-compare` runs the same suites on Metal and CPU and reports differences.
- `make benchmark-cpu` runs only on CPU and also works on Intel Macs.

The command prints a private results directory under `.openbox-proofbench/`. Open `report.txt` for scores or `summary.json` for per-adapter results, timings and hashes. In a development checkout, the [Jev-Style testing guide](docs/contributing.md#test-the-autonomous-action-judge-with-jev-style) links to setup instructions and reference scores.

## Documentation

| I want to… | Open |
|---|---|
| Use Catalyst day to day | [Illustrated user guide](docs/user-guide.md) |
| Recover a session, change a rule, or troubleshoot | [Operations](docs/operations.md) |
| Build or test a change | [Contributing](docs/contributing.md) |
| Find a reference or integration guide | [Documentation index](docs/README.md) |
| Report a vulnerability | [Private reporting instructions](SECURITY.md) |

## License

[Apache-2.0](LICENSE) applies to the client. See the [proprietary rules exceptions](LICENSES/RULES-NOTICE.md) and the [MIT license for Agent Threat Rules](third_party/atr/LICENSE).
