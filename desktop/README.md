# OpenBox desktop app

Use the [user guide](../docs/user-guide.md) to install and operate Desktop. This page is for developers working on the Tauri shell, React screens or native package.

[Develop locally](#develop) · [Preview safely in a browser](#the-web-page)

## How it talks to OpenBox

The CLI owns governance and writes. The native runner accepts allowlisted commands, and the read-only store bridge can serve versioned history views. A missing or stale view falls back to the supported CLI read or refresh. The hooks keep working when the desktop window closes.

```mermaid
flowchart LR
  ui["Desktop screen"] --> bridge["Tauri bridge"]
  bridge -->|cached history| store[("Read-only views")]
  bridge -->|commands and fallback reads| cli["OpenBox CLI"]
  cli -->|reads and writes| state[("Local OpenBox state")]
```

[CLI bridge](src/cli/bridge.ts) · [Native command validation](src-tauri/src/argv.rs) · [Store reader](src-tauri/src/store.rs)

## Information architecture

| Work on | Start here |
|---|---|
| Navigation and screens | [Shell](src/Shell.tsx), [screen implementations](src/screens/) and the [user guide](../docs/user-guide.md) |
| Activity, decisions and session history | [Timeline contract](../api/timeline.v1.schema.json), [bridge types](src/cli/timeline-types.ts) and [timeline screen](src/screens/SessionTimeline.tsx) |
| Live peers and handoffs | [Live Now](src/screens/LiveNow.tsx) and [coordination boundaries](../docs/architecture.md#coordination-and-vault) |
| Protection, Vault and resources | [Capabilities and platform limits](../docs/capabilities.md) |
| Backup, restore and export | [Data controls](../docs/local-data-and-privacy.md) |
| Per-page tours | [Tour steps](src/ui/tours.ts), [tour engine](src/ui/tour.ts) and onboarding tours |

## Commit stamping

Desktop shows Git hook readiness and whether each agent can record commits. These checks answer different questions. Follow [commit stamping and verification](../docs/lineage.md#commit-stamping-is-automatic) before claiming a commit is attributable.

## Wording

Use **Personal** and **Organization** for modes, **Protected** for an active agent and **Paused** when protection is paused. Use title case for buttons, menus, tabs and dialog titles. Use sentence case for descriptions, labels and errors. Add an ellipsis when the action first needs more input.

Use `useDevice()` for “this Mac” or “this PC” and [platform strings](src/platform/strings.ts) for system prompts and keyboard shortcuts. The browser preview follows the browser’s operating system. To check both sets of wording on one computer, open [the Windows simulation](http://127.0.0.1:1430/?data=sim&os=windows) or [the macOS simulation](http://127.0.0.1:1430/?data=sim&os=macos). The same `os` option works with fixtures. It changes the wording only.

In the Windows desktop app, Resources, Storage, Vault and Settings → Browser Chats are disabled. Hover or focus a disabled entry to see **Upcoming**. Setup keeps **Add to Vault** disabled and lets you continue without entering a key. The [Tauri platform](src/platform/tauri.ts) controls availability separately from preview wording.

## Appearance

The app follows the system appearance until the user chooses a theme. Compose screens from the [app kit](src/ui/) and [stock shadcn components](src/components/ui/). Keep upstream tokens unchanged, use the [theme mapping](src/styles/theme.css) and run the [component stock check](scripts/shadcn-stock-check.sh) for component changes.

## Session alignment

Show the hook's last observed session policy, its source and its observation time separately from the current configured mode. An environment override can make them differ. Treat an inconclusive check, a developer decision and an observed execution as distinct. [Coverage](../docs/coverage.md#desktop-coverage-observations)

## Security baseline

The webview has no general-purpose shell or filesystem access. Keep checks in the [native command boundary](src-tauri/src/argv.rs) even when the UI validates inputs. For approval-sensitive work test the paired, signed helper. A plain Go build cannot establish its identity. [Contributor invariants](../docs/contributor-invariants.md)

## Administrator steps and notifications

1. Startup inspects prerequisites. **Protect My Agents** starts the [native setup transaction](src-tauri/src/setup.rs) after any model confirmation. A separate runner prepares Jev alongside local installation. Both finish before the combined administrator step. Interrupted setup uses the saved recovery journal.
2. An existing install compares its CLI and helpers with the bundle and preserves a newer compatible runtime. On a configured Mac with active protection, upgrade also repairs a missing resource service. [Startup upgrade](src-tauri/src/startup_upgrade.rs)
3. Use the [administrator boundary](src-tauri/src/admin.rs) for managed hooks or protected changes. Quitting Desktop leaves protection active. Explicit Pause persists until Resume.
4. Test [notifications](src-tauri/src/notify.rs), optional analytics and [user-submitted feedback](src-tauri/src/feedback.rs) with their own consent and delivery paths. Browser fixtures do not exercise native prompts.

## Develop

Follow [contributor setup](../docs/contributing.md#desktop-development-macos) for Go,
Node, Rust and macOS prerequisites. Run these commands from `desktop/`:

```bash
npm ci
./scripts/sync-fixtures.sh          # after a CLI golden changes
npx vitest run                    # UI tests against the CLI's JSON goldens
npm run lint                      # typecheck
cargo test --locked --manifest-path src-tauri/Cargo.toml  # runner, allow-list and installer tests
npm run web:build                 # dist-web/openbox-web.html: the simulated app, one offline file
```

Run one interactive route at a time, from `desktop/`, and stop its server with
Ctrl-C when finished:

```bash
npm run tauri dev                 # compiles the bundled CLI, then runs the app
```

When testing sign-in with `npm run tauri dev`, the identity provider can use HTTP on
`localhost` or a loopback IP address. Packaged apps require HTTPS for sign-in links.

Or use `npm run web` for the browser UI on `http://127.0.0.1:1430` (see below).
The browser UI is live by default and can change your actual OpenBox setup.
Use `http://127.0.0.1:1430/?data=sim` to work with the in-memory simulation.

### The web page

From `desktop/`, run `npm run web`, then choose a URL. Stop the server with Ctrl-C.

| Data source | URL | Effect |
|---|---|---|
| Simulation | `http://127.0.0.1:1430/?data=sim` | In-memory setup and changes. No developer state is read or written. |
| Fixtures | `http://127.0.0.1:1430/?data=fixtures&section=Sessions` | Repeatable screen states for visual checks. |
| Live (default) | `http://127.0.0.1:1430/` | Executes the installed CLI or `OPENBOX_BIN`. Writes change the real machine. |

Native installation, notifications and updates need the installed app. `npm run web:build` produces the offline simulation. [Live bridge](src/web/live/server.ts) · [Fixture options](src/web/fixtures.ts)
