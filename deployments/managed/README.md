# Manage provider hooks on a fleet

Use these templates with your MDM or configuration management system. Local setup installs Catalyst's hook entries. IT owns the fleet's permissions, sandbox settings, and rollout. An administrator can remove a local installation.

## Where Catalyst's hooks go

| Provider | macOS and Linux | Windows |
|---|---|---|
| [Claude Code](claude-code/managed-settings.json) | macOS uses `/Library/Application Support/ClaudeCode/managed-settings.json`. Linux uses `/etc/claude-code/managed-settings.json`. | `C:\Program Files\ClaudeCode\managed-settings.json` |
| [Codex](codex/README-mdm.md) | `/etc/codex/requirements.toml` | The requirements file under `%ProgramData%\OpenAI\Codex`, or the location set by machine policy. |
| [Muse Code](muse/README-mdm.md) | User-level hooks. Administrator policy cannot carry the hooks. | `%ProgramFiles%\muse\hooks.json`. Verify on the target runtime. |

The [path resolver](../../internal/adapters/common/devconfig/managedpaths.go) owns the paths. Each managed handler must name the administrator-owned engine by absolute path. On macOS this is `/Library/Application Support/OpenBox/bin/openbox`, on Linux `/opt/openbox/bin/openbox`, and on Windows `%ProgramFiles%\OpenBox\openbox.exe`.

## Deploying

1. Back up existing managed files. Merge other owners' entries and retain stricter settings. A commented example does not set policy.
2. Choose the provider template. Replace the engine placeholder in every handler. Keep the engine and its parent directory writable only by administrators. Preserve the `--managed` marker.
3. For Codex, keep the managed block markers, enable hooks, and allow the gated hook at least 30 seconds to respond. On macOS and Linux, keep the `|| /bin/sh -c` part of the gated commands. It stops the action when the engine is missing or killed. A timeout still lets the action run. For Claude Code, deploy version 2.1.295 or later. Setup does not check the version, and an older one can let an action through when a hook times out or cannot start. For Muse, follow the [platform-specific checks](muse/README-mdm.md).
4. Deploy to a test machine first. Use the normal device-management channel to distribute the validated configuration.

## Organization destinations

Set `base_url` (Core) and `backend_url` in the [managed Catalyst policy](openbox/dev.json).
Add both names to `locked` to require those destinations. A cloud mode lock
alone selects a mode. Unlocked addresses supply enrollment defaults.
Use absolute HTTPS base URLs, including any deployment path prefix. A missing
or invalid locked address or unreadable policy blocks credentialed requests.
Configure the final URLs directly. Credentialed requests do not follow
redirects. A deployment can use a separate issuer. Its token and revocation
endpoints must share the issuer's origin, including its port.

On macOS and Windows, administrator approval may be needed before first
sign-in to provision the protected engine and signing key. Desktop installs
selected hooks in a later step. Linux lacks equivalent protected confirmation.
Use administrator-managed endpoint locks there.

When changing the organization or deployment, or upgrading an unverified
legacy installation, run `openbox auth`. Confirm the organization, Core and
backend addresses before approving replacement. Sign in again and run
`openbox init --provider <tool>` for each affected tool. Never copy credentials
or caches between deployments.

Stored identities ignore `OPENBOX_BASE_URL` and `OPENBOX_BACKEND_URL`.
For CI, supply `OPENBOX_API_KEY`, `OPENBOX_WORKLOAD_PRIVATE_KEY` and
`OPENBOX_AGENT_ID` together. Only a complete environment identity selects
deployment addresses from the environment. Managed locks still apply.

## Enrollment records

The administrator step that installs an enrolled tool's hooks also records the
enrollment, for that account and tool, in the administrator-owned `enrollment`
folder beside the engine's folder. The record holds the enrolled server address
and no secret. Hooks that run the administrator-owned engine then stay in cloud
mode and deny gated actions if `~/.openbox` is moved or removed, or names another
server or another agent. `openbox init` updates the record. Personal setup and uninstall remove
it. Each needs the administrator step.

An install from an earlier release has no record until `openbox init` runs
again. `openbox doctor` names each enrolled tool without one. On macOS, Muse's
hooks stay in the developer's Muse settings but run the administrator-owned
engine, and its enrollment is recorded. Muse on Linux has no administrator-owned
hooks, so nothing is recorded for it. The
[managed policy template](openbox/dev.json) locks `mode` to `cloud`, which gives
the same protection to every account on the machine without a record. Remove
that lock only where personal installs are allowed.

## Environment overrides

A project's settings can set variables for the hooks it runs. On an account
that is enrolled or has a personal install, hooks that run the administrator-owned engine
or any released engine therefore ignore
`OPENBOX_HOME`, an identity or address in the environment, `OPENBOX_MODE`,
`OPENBOX_SNAPSHOTS`, `OPENBOX_CHECK_READS`, `SSL_CERT_FILE`, `SSL_CERT_DIR` and
the variables that move halts, approvals, sessions, traces and audit files. They use the home folder the
operating system records for the account.

The certificate variables would otherwise replace the system's trusted
certificates on macOS, Windows and Linux. Install a company certificate
authority in the system store. The checks that run a coding tool as a judge get
no certificate variables either. Hooks still use `HTTPS_PROXY`: a proxy without
a trusted certificate can stop a policy check, which then denies, but cannot
read or answer it. `openbox doctor` reports both.

An account counts as enrolled when any tool is enrolled in that folder. A
saved login alone does not count. An account has a personal install when any
tool there is set up in standalone mode. A managed hook that finds no identity on such an account, on
one with an [enrollment record](#enrollment-records), or under a policy that locks `mode` to `cloud`, denies gated actions. An account with
neither keeps only the local safety check.

For CI runners that keep an enrollment but bring a job identity, add this to the
[managed Catalyst policy](openbox/dev.json) and lock `base_url` and `backend_url`:

```json
"allow_environment_override": true
```

It has no effect in a developer's own `dev.json`. Do not deploy it to developer
machines.

Limits:

- An enrollment kept only in a custom `OPENBOX_HOME` is not recognized, so
  hooks follow the environment. Lock `mode`, `base_url` and `backend_url` there.
- A personal install kept only in a custom `OPENBOX_HOME` is not recognized
  either, so a project can move its hooks. Run `openbox init` without
  `OPENBOX_HOME`. If the account's own folder also has an install, hooks use
  that one.
- Muse on Linux, and any hook left from an earlier release, runs the
  developer's own copy of the engine. A released copy ignores these variables
  too, but the agent runs as the same user and can replace the copy. Copies
  older than 0.3.3 and development builds follow the environment. Update
  Catalyst and run `openbox init`.
- On Linux, hooks look the account up in `/etc/passwd`, then with `getent`. If
  neither knows it, hooks follow the environment and deny when they find no
  identity. Lock `mode` where accounts come from a directory service.
- On Linux, `openbox init` records a config folder moved with
  `XDG_CONFIG_HOME`, and hooks use the record. After an upgrade without `init`,
  halts are still shared with that folder, but commits and services can miss
  sessions until you run `openbox init` again.

## Verify

```sh
openbox doctor
openbox status --json
```

Verify the actual hook in each target tool. A managed status establishes where Catalyst found its entries. It does not certify every fleet policy or every native failure path. See [provider coverage](../../docs/coverage.md).
