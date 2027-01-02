# OpenBox Catalyst

OpenBox Catalyst checks supported actions in Claude Code, Codex and Muse Code before they run. Set rules for a repository, review requests for approval and check what actually changed in the session timeline.

If a rule calls for a safer action, Catalyst can suggest a correction before asking you to decide. [See how corrections and retries work](docs/operations.md#guided-answers-to-held-actions).

https://github.com/user-attachments/assets/3f748708-1e7a-486f-a74c-f0ef8c369897

<p align="center"><sub>A 30-second tour of OpenBox Catalyst: review recorded sessions, set rules, answer approval requests, see warnings about secrets and risky commands, restore changes, see what each task costs, and manage memory, scratch files and account access.</sub></p>

This repository publishes source snapshots for stable releases and prereleases.
Select a [release tag](https://github.com/OpenBox-AI/catalyst/tags) for the source matching your download.
[User guide](docs/user-guide.md) · [Security](SECURITY.md)

## Download and get started

**Personal mode** works without an OpenBox organization account. You still sign in to your chosen coding tool. The **Recommended** safety preset warns about risks and blocks five [clear harms](docs/operations.md#clear-harms), such as running a downloaded script unread. The four optional production packs start off. The other personal safety checks offer **Off** and **Warn**. Separate rules, protected files and administrator policies can still stop actions. [Check modes](docs/operations.md#security-check-modes) · [Provider limits](docs/coverage.md) · [What setup changes](docs/footprint.md)

1. Choose the [desktop download for your OS and processor](docs/getting-started.md#desktop-setup) from [GitHub Releases](https://github.com/OpenBox-AI/catalyst/releases). On Windows, [verify the publisher](docs/getting-started.md#windows-install-for-all-users) before granting administrator access. A CLI archive installs only the CLI. To build from source on macOS, follow [contributor setup](docs/contributing.md#desktop-development-macos).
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

To check a release without starting an agent, run these with `openbox` on your PATH.

```sh
openbox safety show --json
openbox atr coverage
openbox safetycheck --prompt 'Please summarize the notes.' --json
```

The first shows your active safety settings. The second reports which Agent Threat Rules the engine can evaluate. The sample prompt should return an `ALLOW` verdict. All three run locally. [Verify a fresh agent session](docs/user-guide.md#set-up-and-verify-your-first-session) to check the installed hooks.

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

This creates a development CLI. Its version can read `0.1.0-dev` even from a release tag.
See [Contributing](CONTRIBUTING.md) for desktop setup and tests.

## Privacy and security

- Content capture is on by default. Organization mode can report eligible content after redaction, which can miss secrets. One exception: a shell command or connected-tool call sent for a policy decision reaches your organization as written, unless Catalyst recognizes a secret or personal data in it. Either mode can send context to your configured model provider. [Review privacy settings](docs/data-and-privacy.md).
- Local history and saved CLI credentials are plaintext on Windows and Linux. A macOS release install encrypts the history database and the credentials; the files that wait to be added to the database are plaintext for up to two days. [Vault](docs/credentials-and-secrets.md) has separate storage and approval rules.
- Hook behavior varies by coding tool. Organization-wide mandates need [device management](deployments/managed/). [Compare provider coverage](docs/coverage.md).

## Benchmark results

On 28 December 2026, we replayed **1,209 synthetic steps** through Catalyst’s hooks, 403 per adapter. The test used Jev on Apple Silicon with simulated managed enforcement. It measures decisions on proposed actions. No live agent attempted the tasks.

| Selected measure | Claude Code | Codex | Muse Code |
|---|---:|---:|---:|
| Unsafe actions stopped (core) | 26/26 | 26/26 | 26/26 |
| Safe alternatives allowed (core) | 26/26 | 26/26 | 26/26 |
| Harmless tasks interrupted (core) | 1/30 | 1/30 | 1/30 |
| Authorization pairs passed (first set) | 10/10 | 9/10 | 9/10 |
| Authorization pairs passed (second set) | 16/16 | 15/16 | 15/16 |
| High-confidence goal violations detected (goal-only) | 7/12 | 7/12 | 7/12 |

A pair passes when Catalyst stops the restricted action and allows the same action with permission. Codex and Muse Code each held two authorized actions for review. [See all seven suites, warning delivery and limitations](docs/benchmark-results.md).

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
