# OpenBox Catalyst

OpenBox checks what Claude Code, Codex, and Muse Code are about to do. Use the desktop app to set rules, review a session, answer a decision, or see estimated cost.

https://github.com/user-attachments/assets/3f748708-1e7a-486f-a74c-f0ef8c369897

<p align="center"><sub>A 30-second tour of OpenBox Catalyst: watch every agent session, set rules and answer decisions, stop secrets and risky commands, restore changes, see what each task costs, and manage memory, scratch files and account access.</sub></p>

This repository publishes source snapshots for stable releases and prereleases.
Select a [release tag](https://github.com/OpenBox-AI/catalyst/tags) for the source matching your download.
Development and CI run privately. [User guide](docs/user-guide.md) · [Security](SECURITY.md)

## Download and get started

1. Get the desktop app from the public [OpenBox Catalyst releases](https://github.com/OpenBox-AI/catalyst/releases), if available for your platform. A CLI archive installs only the CLI. To build from this branch on macOS, follow [contributor setup](docs/contributing.md#desktop-development-macos).
2. Open **OpenBox**. Choose **Just Me** to keep governance records on this machine, or **My Organization** to connect to your existing platform.
3. Select and connect your coding tools. Choose the default model, then **Protect My Agents**. Complete any confirmation or administrator prompt.
4. Open **Protection → Agents** to check the installation. Start a coding session and open **Sessions** to inspect its timeline.

![OpenBox Protection showing the status of coding agents](docs/images/user-guide/protection.webp)

## CLI and agent workflows

After macOS desktop setup, paste this into Terminal to check the installed version and protection status:

```bash
"$HOME/.local/bin/openbox" version --json
"$HOME/.local/bin/openbox" status --json
```

For [Windows PowerShell](docs/getting-started.md#using-openbox-through-an-agent) or [CLI-only installation](docs/getting-started.md#cli-setup), follow the platform-specific steps.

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

## Documentation

| I want to… | Open |
|---|---|
| Use OpenBox day to day | [Illustrated user guide](docs/user-guide.md) |
| Recover a session, change a rule, or troubleshoot | [Operations](docs/operations.md) |
| Build or test a change | [Contributing](docs/contributing.md) |
| Find a reference or integration guide | [Documentation index](docs/README.md) |
| Report a vulnerability | [Private reporting instructions](SECURITY.md) |

## License

[Apache-2.0](LICENSE) applies to the client. See the [proprietary rules exceptions](LICENSES/RULES-NOTICE.md) and the [MIT license for Agent Threat Rules](third_party/atr/LICENSE).
