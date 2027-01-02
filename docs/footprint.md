# What Catalyst adds to your machine

1. Run `openbox doctor` to see the hooks, registered services and paths on this machine.
2. Check your mode below. Optional features change the footprint.
3. Before removal, review [what uninstall keeps](operations.md#uninstall).

## Personal mode

| Area | What changes |
|---|---|
| Hooks and services | Coding tools launch short-lived hooks. Setup installs the applicable telemetry receiver, safety scanner and resource service. Quitting Desktop leaves active protection running. [Resource service platforms](operations.md#the-resource-lane) |
| Check updates (macOS) | An administrator step adds a root service, `ai.openbox.check-updates`. It installs newer checks signed by OpenBox without asking again, and runs only while it handles a request. Its files are `/Library/LaunchDaemons/ai.openbox.check-updates.plist` and `/var/run/ai.openbox.check-updates.sock`. Uninstall removes both. How updates are checked |
| Coding tools | Desktop downloads selected runtimes. Setup registers provider-native hooks and telemetry settings. Claude Code and Codex use managed hook settings. Muse uses user settings on macOS/Linux and managed hooks on Windows. On macOS those settings run the administrator-owned engine. [Provider setup](getting-started.md#where-the-hooks-go) |
| Local files | Catalyst home holds settings, rules, history, workloads, trash and downloaded tools. The OS runtime folder holds trace records. The managed engine and hooks have separate installation paths. [Find local data](local-data-and-privacy.md#local-files) |
| Repositories | Governed repositories can acquire Git hooks, commit trailers and notes. Private repository rules live under Git’s common directory. These can survive uninstall. [Commit stamping](lineage.md#commit-stamping-is-automatic) |
| Local model | With the Jev scorer packaged, first setup downloads one verified model from the pinned OpenBox Catalyst GitHub release. The model occupies approximately 529 MB or 1.27 GB beside the protected engine. Inference runs locally. |
| Network | Configured models, runtime and price downloads, personal vault APIs and optional Desktop endpoints can use the network. Local governance history is not reported to an organization. [Personal mode boundaries](data-and-privacy.md#standalone-mode) |
| Optional macOS changes | Browser Chats trusts a relay CA and changes the proxy route. Personal vault accounts create Keychain items. Setup can exclude local history from Time Machine. [Relay](operations.md#the-relay-is-optional-macos) · [Backups](local-data-and-privacy.md#backups) |

## Organization mode

Organization mode adds the following to the Personal footprint.

| Area | What changes |
|---|---|
| Identity | Device-code login and tool enrollment create local credentials (encrypted on macOS, plaintext elsewhere), including a saved login and a workload private key per tool. [Credential locations](credentials-and-secrets.md#where-credentials-live) |
| Governance | Events and eligible content go to Core. Policy decisions, approvals, cached rule packs and a local delivery queue support governed calls. An organization can deploy managed policy separately. The administrator step also records each enrolled tool in an `enrollment` folder beside the protected engine; it holds the server address and no secret. [What Core receives](data-and-privacy.md#what-an-enforced-call-sends) |
| Optional team features | Team presence sends session summaries and caches peers. While the organization's plan lacks team presence, `multiplayer/team/state` under Catalyst home holds `needs_plan`. Team Vault enrollment records the device locally and uses the backend for grant operations. [Team presence](data-and-privacy.md#team-presence) · [Team Vault](data-and-privacy.md#team-vault) |

To inspect before changing anything, use these read-only commands.

```sh
openbox status --json
openbox doctor
openbox trace --list
```
